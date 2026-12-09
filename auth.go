package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"net/netip"
	"runtime"
	"strings"
	"sync"
	"time"
)

const (
	defaultAdminUsername = "admin"
	defaultAdminPassword = "password"
	pbkdf2Iterations     = 100000
	maxActiveSessions    = 32
)

type AuthAccount struct {
	Username     string    `json:"username"`
	PasswordSalt string    `json:"password_salt"`
	PasswordHash string    `json:"password_hash"`
	UpdatedAt    time.Time `json:"updated_at"`
}

type AuthSession struct {
	Token     string    `json:"token"`
	Username  string    `json:"username"`
	Persist   string    `json:"persist"`    // permanent | 30d | 7d | session
	ExpiresAt int64     `json:"expires_at"` // 0 = permanent
	CreatedAt time.Time `json:"created_at"`
	UserAgent string    `json:"user_agent,omitempty"`
}

type PushToken struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Token      string     `json:"token"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at,omitempty"`
}

func pbkdf2SHA256(password, salt []byte, iter, keyLen int) []byte {
	hashLen := sha256.Size
	numBlocks := (keyLen + hashLen - 1) / hashLen
	out := make([]byte, 0, numBlocks*hashLen)
	for block := 1; block <= numBlocks; block++ {
		mac := hmac.New(sha256.New, password)
		mac.Write(salt)
		mac.Write([]byte{byte(block >> 24), byte(block >> 16), byte(block >> 8), byte(block)})
		u := mac.Sum(nil)
		t := append([]byte(nil), u...)
		for i := 1; i < iter; i++ {
			mac.Reset()
			mac.Write(u)
			u = mac.Sum(nil)
			for j := range t {
				t[j] ^= u[j]
			}
		}
		out = append(out, t...)
	}
	return out[:keyLen]
}

func hashPassword(password string) (saltHex string, hashHex string, err error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", "", err
	}
	dk := pbkdf2SHA256([]byte(password), salt, pbkdf2Iterations, 32)
	return hex.EncodeToString(salt), hex.EncodeToString(dk), nil
}

func verifyPassword(password, saltHex, expectedHashHex string) bool {
	salt, err := hex.DecodeString(saltHex)
	if err != nil || len(salt) == 0 {
		return false
	}
	expected, err := hex.DecodeString(expectedHashHex)
	if err != nil || len(expected) == 0 {
		return false
	}
	dk := pbkdf2SHA256([]byte(password), salt, pbkdf2Iterations, len(expected))
	return subtle.ConstantTimeCompare(dk, expected) == 1
}

func (s *Store) ensureAuthInitializedLocked() (bool, error) {
	dirty := false
	if s.state.Auth == nil || strings.TrimSpace(s.state.Auth.Username) == "" || s.state.Auth.PasswordHash == "" {
		salt, hash, err := hashPassword(defaultAdminPassword)
		if err != nil {
			return false, err
		}
		s.state.Auth = &AuthAccount{
			Username:     defaultAdminUsername,
			PasswordSalt: salt,
			PasswordHash: hash,
			UpdatedAt:    time.Now().UTC(),
		}
		dirty = true
	}
	if s.state.Sessions == nil {
		s.state.Sessions = []AuthSession{}
	}
	if s.state.PushTokens == nil {
		s.state.PushTokens = []PushToken{}
	}
	// Migrate legacy api_token into PushTokens once so existing scripts stay intact.
	if len(s.state.PushTokens) == 0 && strings.TrimSpace(s.state.APIToken) != "" {
		id, err := randomHex(6)
		if err != nil {
			return false, err
		}
		s.state.PushTokens = append(s.state.PushTokens, PushToken{
			ID:        id,
			Name:      "默认令牌",
			Token:     strings.TrimSpace(s.state.APIToken),
			CreatedAt: time.Now().UTC(),
		})
		dirty = true
	}
	return dirty, nil
}

func (s *Store) AuthUsername() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.state.Auth == nil || s.state.Auth.Username == "" {
		return defaultAdminUsername
	}
	return s.state.Auth.Username
}

func (s *Store) Authenticate(username, password, persist, userAgent string) (AuthSession, error) {
	u := strings.TrimSpace(username)

	s.mu.RLock()
	if s.state.Auth == nil {
		s.mu.RUnlock()
		return AuthSession{}, errors.New("auth not initialized")
	}
	authUser := s.state.Auth.Username
	authSalt := s.state.Auth.PasswordSalt
	authHash := s.state.Auth.PasswordHash
	s.mu.RUnlock()

	userMatch := subtle.ConstantTimeCompare([]byte(u), []byte(authUser)) == 1
	passMatch := verifyPassword(password, authSalt, authHash)
	if !userMatch || !passMatch {
		return AuthSession{}, errors.New("用户名或密码错误")
	}

	tok, err := randomHex(24)
	if err != nil {
		return AuthSession{}, err
	}
	now := time.Now().UTC()
	var expiresAt int64
	switch strings.ToLower(strings.TrimSpace(persist)) {
	case "7d":
		persist = "7d"
		expiresAt = now.Add(7 * 24 * time.Hour).Unix()
	case "30d":
		persist = "30d"
		expiresAt = now.Add(30 * 24 * time.Hour).Unix()
	case "session":
		persist = "session"
		expiresAt = now.Add(24 * time.Hour).Unix()
	default:
		persist = "permanent"
		expiresAt = 0
	}

	s.mu.Lock()
	if s.state.Auth == nil ||
		subtle.ConstantTimeCompare([]byte(s.state.Auth.Username), []byte(authUser)) != 1 ||
		subtle.ConstantTimeCompare([]byte(s.state.Auth.PasswordSalt), []byte(authSalt)) != 1 ||
		subtle.ConstantTimeCompare([]byte(s.state.Auth.PasswordHash), []byte(authHash)) != 1 {
		s.mu.Unlock()
		return AuthSession{}, errors.New("用户名或密码错误")
	}

	sess := AuthSession{
		Token:     tok,
		Username:  s.state.Auth.Username,
		Persist:   persist,
		ExpiresAt: expiresAt,
		CreatedAt: now,
		UserAgent: strings.TrimSpace(userAgent),
	}

	s.pruneExpiredSessionsLocked(now.Unix())
	s.state.Sessions = append([]AuthSession{sess}, s.state.Sessions...)
	if len(s.state.Sessions) > maxActiveSessions {
		s.state.Sessions = s.state.Sessions[:maxActiveSessions]
	}
	s.mu.Unlock()

	if err := s.SaveNow(); err != nil {
		return AuthSession{}, err
	}
	return sess, nil
}

func (s *Store) ValidateSession(token string) (AuthSession, bool) {
	token = strings.TrimSpace(token)
	if token == "" {
		return AuthSession{}, false
	}
	now := time.Now().Unix()
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, sess := range s.state.Sessions {
		if subtle.ConstantTimeCompare([]byte(sess.Token), []byte(token)) == 1 {
			if sess.ExpiresAt != 0 && now > sess.ExpiresAt {
				return AuthSession{}, false
			}
			return sess, true
		}
	}
	return AuthSession{}, false
}

func (s *Store) RevokeSession(token string) error {
	token = strings.TrimSpace(token)
	if token == "" {
		return nil
	}
	s.mu.Lock()
	filtered := s.state.Sessions[:0]
	changed := false
	for _, sess := range s.state.Sessions {
		if subtle.ConstantTimeCompare([]byte(sess.Token), []byte(token)) == 1 {
			changed = true
			continue
		}
		filtered = append(filtered, sess)
	}
	if !changed {
		s.mu.Unlock()
		// If a previous state write (e.g. an earlier failed revoke) left unsynced state,
		// retry persisting now instead of reporting false success.
		s.flushMu.Lock()
		needsSync := s.dirtyGen > s.flushedGen
		s.flushMu.Unlock()
		if needsSync {
			return s.SaveNow()
		}
		return nil
	}
	s.state.Sessions = filtered
	// Mark dirty inside s.mu.Lock() so a concurrent RevokeSession cannot see
	// "!changed && dirtyGen <= flushedGen" and report false success before persistence finishes.
	s.flushMu.Lock()
	s.dirtyGen++
	s.flushMu.Unlock()
	s.mu.Unlock()
	return s.persistSnapshot()
}

func (s *Store) UpdateCredentials(currentPassword, newUsername, newPassword, keepSessionToken string) (string, error) {
	newUsername = strings.TrimSpace(newUsername)
	if newUsername == "" {
		return "", errors.New("用户名不能为空")
	}
	if len([]rune(newUsername)) > 32 {
		return "", errors.New("用户名不能超过 32 个字符")
	}

	s.mu.RLock()
	if s.state.Auth == nil {
		s.mu.RUnlock()
		return "", errors.New("当前密码不正确")
	}
	oldUser := s.state.Auth.Username
	oldSalt := s.state.Auth.PasswordSalt
	oldHash := s.state.Auth.PasswordHash
	s.mu.RUnlock()

	if s.afterAuthSnapshotHook != nil {
		s.afterAuthSnapshotHook()
	}

	if !verifyPassword(currentPassword, oldSalt, oldHash) {
		return "", errors.New("当前密码不正确")
	}

	var newSalt, newHash string
	if newPassword != "" {
		if len(newPassword) < 4 {
			return "", errors.New("新密码至少需要 4 位")
		}
		var err error
		newSalt, newHash, err = hashPassword(newPassword)
		if err != nil {
			return "", err
		}
	}

	s.mu.Lock()
	if s.state.Auth == nil ||
		subtle.ConstantTimeCompare([]byte(s.state.Auth.Username), []byte(oldUser)) != 1 ||
		subtle.ConstantTimeCompare([]byte(s.state.Auth.PasswordSalt), []byte(oldSalt)) != 1 ||
		subtle.ConstantTimeCompare([]byte(s.state.Auth.PasswordHash), []byte(oldHash)) != 1 {
		s.mu.Unlock()
		return "", errors.New("凭据已被其他请求修改，请重试")
	}

	s.state.Auth.Username = newUsername
	if newPassword != "" {
		s.state.Auth.PasswordSalt = newSalt
		s.state.Auth.PasswordHash = newHash
	}
	s.state.Auth.UpdatedAt = time.Now().UTC()

	// Keep active session (updated username), invalidate other sessions if password changed.
	if newPassword != "" {
		kept := make([]AuthSession, 0, 1)
		for _, sess := range s.state.Sessions {
			if keepSessionToken != "" && subtle.ConstantTimeCompare([]byte(sess.Token), []byte(keepSessionToken)) == 1 {
				sess.Username = newUsername
				kept = append(kept, sess)
			}
		}
		s.state.Sessions = kept
	} else {
		for i := range s.state.Sessions {
			s.state.Sessions[i].Username = newUsername
		}
	}
	s.mu.Unlock()

	if err := s.SaveNow(); err != nil {
		return "", err
	}
	return newUsername, nil
}

func (s *Store) ValidatePushToken(candidate string) bool {
	candidate = strings.TrimSpace(candidate)
	if candidate == "" {
		return false
	}
	s.mu.RLock()
	if s.tokenOverride != "" && subtle.ConstantTimeCompare([]byte(candidate), []byte(s.tokenOverride)) == 1 {
		s.mu.RUnlock()
		return true
	}
	var matchedID string
	for i := range s.state.PushTokens {
		if subtle.ConstantTimeCompare([]byte(candidate), []byte(s.state.PushTokens[i].Token)) == 1 {
			matchedID = s.state.PushTokens[i].ID
			break
		}
	}
	if matchedID == "" {
		s.mu.RUnlock()
		return false
	}

	// Update lastUsed inside RLock so DeletePushToken (under Lock) cannot race and leave an orphaned ID.
	nowNano := time.Now().UTC().UnixNano()
	s.lastUsedMu.Lock()
	if s.lastUsed == nil {
		s.lastUsed = make(map[string]int64)
	}
	if nowNano > s.lastUsed[matchedID] {
		s.lastUsed[matchedID] = nowNano
	}
	s.lastUsedMu.Unlock()
	s.mu.RUnlock()

	s.markDirty()
	return true
}

func (s *Store) LookupPushTokenName(candidate string) string {
	candidate = strings.TrimSpace(candidate)
	if candidate == "" {
		return ""
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for i := range s.state.PushTokens {
		if subtle.ConstantTimeCompare([]byte(candidate), []byte(s.state.PushTokens[i].Token)) == 1 {
			return strings.TrimSpace(s.state.PushTokens[i].Name)
		}
	}
	return ""
}

func (s *Store) ListPushTokens() []PushToken {
	s.mu.RLock()
	out := make([]PushToken, len(s.state.PushTokens))
	copy(out, s.state.PushTokens)
	s.mu.RUnlock()

	s.lastUsedMu.Lock()
	for i := range out {
		if ts, ok := s.lastUsed[out[i].ID]; ok && ts > 0 {
			if out[i].LastUsedAt == nil || ts > out[i].LastUsedAt.UnixNano() {
				t := time.Unix(0, ts).UTC()
				out[i].LastUsedAt = &t
			}
		}
	}
	s.lastUsedMu.Unlock()
	return out
}

func (s *Store) CreatePushToken(name string) (PushToken, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = "外部工具令牌"
	}
	if len([]rune(name)) > 32 {
		name = string([]rune(name)[:32])
	}
	id, err := randomHex(6)
	if err != nil {
		return PushToken{}, err
	}
	tok, err := randomHex(18)
	if err != nil {
		return PushToken{}, err
	}
	item := PushToken{
		ID:        id,
		Name:      name,
		Token:     "one_" + tok,
		CreatedAt: time.Now().UTC(),
	}

	s.mu.Lock()
	s.state.PushTokens = append([]PushToken{item}, s.state.PushTokens...)
	s.mu.Unlock()

	if err := s.SaveNow(); err != nil {
		return PushToken{}, err
	}
	return item, nil
}

func (s *Store) DeletePushToken(id string) (bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return false, nil
	}
	s.mu.Lock()
	filtered := s.state.PushTokens[:0]
	removed := false
	for _, item := range s.state.PushTokens {
		if item.ID == id {
			removed = true
			continue
		}
		filtered = append(filtered, item)
	}
	if !removed {
		s.mu.Unlock()
		return false, nil
	}
	s.state.PushTokens = filtered
	s.lastUsedMu.Lock()
	delete(s.lastUsed, id)
	s.lastUsedMu.Unlock()
	s.mu.Unlock()
	return true, s.SaveNow()
}

func (s *Store) pruneExpiredSessionsLocked(nowUnix int64) {
	active := s.state.Sessions[:0]
	for _, sess := range s.state.Sessions {
		if sess.ExpiresAt == 0 || sess.ExpiresAt > nowUnix {
			active = append(active, sess)
		}
	}
	s.state.Sessions = active
}

const (
	loginLimitMaxEntries = 4096
	loginLimitWindow     = time.Minute
	loginLimitMaxTries   = 5
	loginLimitBaseLock   = 30 * time.Second
	loginLimitMaxLock    = 15 * time.Minute
	loginLimitStaleTTL   = 15 * time.Minute
)

type loginLimitEntry struct {
	attempts     int
	windowStart  time.Time
	failures     int
	blockedUntil time.Time
	lastSeen     time.Time
}

// loginRateLimiter enforces bounded per-IP login rate limiting and failure backoff
// before expensive PBKDF2 verification runs, preventing credential-stuffing CPU DoS and map OOM.
type loginRateLimiter struct {
	mu          sync.Mutex
	entries     map[string]*loginLimitEntry
	maxEntries  int
	window      time.Duration
	maxAttempts int
	baseLock    time.Duration
	maxLock     time.Duration
	staleTTL    time.Duration
	now         func() time.Time
}

func newLoginRateLimiter() *loginRateLimiter {
	return &loginRateLimiter{
		entries:     make(map[string]*loginLimitEntry),
		maxEntries:  loginLimitMaxEntries,
		window:      loginLimitWindow,
		maxAttempts: loginLimitMaxTries,
		baseLock:    loginLimitBaseLock,
		maxLock:     loginLimitMaxLock,
		staleTTL:    loginLimitStaleTTL,
		now:         time.Now,
	}
}

func pbkdf2ConcurrencyLimit() int {
	n := runtime.NumCPU()
	if n < 2 {
		return 2
	}
	if n > 4 {
		return 4
	}
	return n
}

// normalizeLoginLimitKey canonicalizes IPv4 (including IPv4-mapped IPv6) and buckets
// IPv6 addresses by /64 prefix so attackers rotating interface IDs share one budget.
func normalizeLoginLimitKey(ip string) string {
	raw := strings.TrimSpace(ip)
	if raw == "" {
		return "unknown"
	}
	addr, err := netip.ParseAddr(raw)
	if err != nil {
		return raw
	}
	addr = addr.Unmap()
	if addr.Is4() {
		return addr.String()
	}
	return netip.PrefixFrom(addr, 64).Masked().String()
}

func (l *loginRateLimiter) Allow(ip string) (bool, time.Duration) {
	key := normalizeLoginLimitKey(ip)
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	entry, ok := l.entries[key]
	if ok {
		if now.Before(entry.blockedUntil) {
			entry.lastSeen = now
			return false, entry.blockedUntil.Sub(now)
		}
		if now.Sub(entry.lastSeen) >= l.staleTTL {
			entry.attempts = 0
			entry.failures = 0
			entry.windowStart = now
			entry.blockedUntil = time.Time{}
		} else if now.Sub(entry.windowStart) >= l.window {
			entry.attempts = 0
			entry.windowStart = now
		}
		entry.lastSeen = now
		if entry.attempts >= l.maxAttempts {
			retry := l.window - now.Sub(entry.windowStart)
			if retry < time.Second {
				retry = time.Second
			}
			return false, retry
		}
		entry.attempts++
		return true, 0
	}

	if !l.evictIfNeededLocked(now) {
		return false, l.baseLock
	}
	l.entries[key] = &loginLimitEntry{
		attempts:    1,
		windowStart: now,
		lastSeen:    now,
	}
	return true, 0
}

func (l *loginRateLimiter) RecordFailure(ip string) {
	key := normalizeLoginLimitKey(ip)
	l.mu.Lock()
	defer l.mu.Unlock()

	now := l.now()
	entry, ok := l.entries[key]
	if !ok {
		if !l.evictIfNeededLocked(now) {
			return
		}
		entry = &loginLimitEntry{
			attempts:    1,
			windowStart: now,
		}
		l.entries[key] = entry
	} else if !now.Before(entry.blockedUntil) && now.Sub(entry.lastSeen) >= l.staleTTL {
		entry.attempts = 1
		entry.failures = 0
		entry.windowStart = now
		entry.blockedUntil = time.Time{}
	}
	entry.lastSeen = now
	entry.failures++
	if entry.failures >= l.maxAttempts {
		shift := entry.failures - l.maxAttempts
		if shift > 5 {
			shift = 5
		}
		lockFor := l.baseLock << shift
		if lockFor > l.maxLock {
			lockFor = l.maxLock
		}
		entry.blockedUntil = now.Add(lockFor)
	}
}

func (l *loginRateLimiter) Reset(ip string) {
	if strings.TrimSpace(ip) == "" {
		return
	}
	key := normalizeLoginLimitKey(ip)
	l.mu.Lock()
	delete(l.entries, key)
	l.mu.Unlock()
}

// evictIfNeededLocked frees a slot without ever evicting actively locked entries.
// Returns false if all slots are occupied by active lockouts (caller must fail closed).
func (l *loginRateLimiter) evictIfNeededLocked(now time.Time) bool {
	if len(l.entries) < l.maxEntries {
		return true
	}
	for k, e := range l.entries {
		if now.Before(e.blockedUntil) {
			continue
		}
		if (e.failures == 0 && now.Sub(e.lastSeen) >= l.window) || now.Sub(e.lastSeen) >= l.staleTTL {
			delete(l.entries, k)
		}
	}
	if len(l.entries) < l.maxEntries {
		return true
	}
	var oldestKey string
	var oldestTime time.Time
	found := false
	for k, e := range l.entries {
		if now.Before(e.blockedUntil) {
			continue
		}
		if !found || e.lastSeen.Before(oldestTime) {
			oldestKey = k
			oldestTime = e.lastSeen
			found = true
		}
	}
	if !found {
		return false
	}
	delete(l.entries, oldestKey)
	return true
}
