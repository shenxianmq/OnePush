package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"runtime"
	"strings"
	"sync"
	"time"
)

var (
	authKDFSem            = make(chan struct{}, min(4, max(2, runtime.NumCPU())))
	errInvalidCredentials = errors.New("用户名或密码错误")
	errCredentialsChanged = errors.New("凭据已变更，请重试")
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

func (s *Store) snapshotAuth() (AuthAccount, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.state.Auth == nil {
		return AuthAccount{}, false
	}
	return *s.state.Auth, true
}

func (s *Store) authMatchesLocked(snap AuthAccount) bool {
	return s.state.Auth != nil &&
		s.state.Auth.Username == snap.Username &&
		s.state.Auth.PasswordSalt == snap.PasswordSalt &&
		s.state.Auth.PasswordHash == snap.PasswordHash
}

func (s *Store) Authenticate(username, password, persist, userAgent string) (AuthSession, error) {
	u := strings.TrimSpace(username)
	snap, ok := s.snapshotAuth()
	if !ok {
		return AuthSession{}, errors.New("auth not initialized")
	}
	authKDFSem <- struct{}{}
	matched := subtle.ConstantTimeCompare([]byte(u), []byte(snap.Username)) == 1 &&
		verifyPassword(password, snap.PasswordSalt, snap.PasswordHash)
	<-authKDFSem
	if !matched {
		return AuthSession{}, errInvalidCredentials
	}

	tok, err := randomHex(24)
	if err != nil {
		return AuthSession{}, err
	}
	now := time.Now().UTC()
	var expiresAt int64
	switch strings.ToLower(strings.TrimSpace(persist)) {
	case "7d":
		persist, expiresAt = "7d", now.Add(7*24*time.Hour).Unix()
	case "30d":
		persist, expiresAt = "30d", now.Add(30*24*time.Hour).Unix()
	case "session":
		persist, expiresAt = "session", now.Add(24*time.Hour).Unix()
	default:
		persist, expiresAt = "permanent", 0
	}
	sess := AuthSession{
		Token: tok, Username: snap.Username, Persist: persist,
		ExpiresAt: expiresAt, CreatedAt: now, UserAgent: strings.TrimSpace(userAgent),
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.authMatchesLocked(snap) {
		return AuthSession{}, errCredentialsChanged
	}
	prev := append([]AuthSession(nil), s.state.Sessions...)
	s.pruneExpiredSessionsLocked(now.Unix())
	s.state.Sessions = append([]AuthSession{sess}, s.state.Sessions...)
	if len(s.state.Sessions) > maxActiveSessions {
		s.state.Sessions = s.state.Sessions[:maxActiveSessions]
	}
	if err := s.saveLocked(); err != nil {
		s.state.Sessions = prev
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
	defer s.mu.Unlock()
	prev := append([]AuthSession(nil), s.state.Sessions...)
	filtered := make([]AuthSession, 0, len(s.state.Sessions))
	changed := false
	for _, sess := range s.state.Sessions {
		if subtle.ConstantTimeCompare([]byte(sess.Token), []byte(token)) == 1 {
			changed = true
			continue
		}
		filtered = append(filtered, sess)
	}
	if !changed {
		return nil
	}
	s.state.Sessions = filtered
	if err := s.saveLocked(); err != nil {
		s.state.Sessions = prev
		return err
	}
	return nil
}

func (s *Store) UpdateCredentials(currentPassword, newUsername, newPassword, keepSessionToken string) (string, error) {
	newUsername = strings.TrimSpace(newUsername)
	if newUsername == "" {
		return "", errors.New("用户名不能为空")
	}
	if len([]rune(newUsername)) > 32 {
		return "", errors.New("用户名不能超过 32 个字符")
	}
	if newPassword != "" && len(newPassword) < 4 {
		return "", errors.New("新密码至少需要 4 位")
	}

	snap, hasAuth := s.snapshotAuth()
	if !hasAuth {
		return "", errors.New("当前密码不正确")
	}
	authKDFSem <- struct{}{}
	ok := verifyPassword(currentPassword, snap.PasswordSalt, snap.PasswordHash)
	var newSalt, newHash string
	var hashErr error
	if ok && newPassword != "" {
		newSalt, newHash, hashErr = hashPassword(newPassword)
	}
	<-authKDFSem
	if !ok {
		return "", errors.New("当前密码不正确")
	}
	if hashErr != nil {
		return "", hashErr
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.authMatchesLocked(snap) {
		return "", errCredentialsChanged
	}
	prevAuth, prevSessions := *s.state.Auth, append([]AuthSession(nil), s.state.Sessions...)
	s.state.Auth.Username = newUsername
	if newPassword != "" {
		s.state.Auth.PasswordSalt, s.state.Auth.PasswordHash = newSalt, newHash
	}
	s.state.Auth.UpdatedAt = time.Now().UTC()

	updated := make([]AuthSession, 0, len(s.state.Sessions))
	for _, sess := range s.state.Sessions {
		if newPassword != "" && (keepSessionToken == "" || subtle.ConstantTimeCompare([]byte(sess.Token), []byte(keepSessionToken)) != 1) {
			continue
		}
		sess.Username = newUsername
		updated = append(updated, sess)
	}
	s.state.Sessions = updated

	if err := s.saveLocked(); err != nil {
		*s.state.Auth, s.state.Sessions = prevAuth, prevSessions
		return "", err
	}
	return newUsername, nil
}

func (s *Store) ValidatePushToken(candidate string) bool {
	candidate = strings.TrimSpace(candidate)
	if candidate == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tokenOverride != "" && subtle.ConstantTimeCompare([]byte(candidate), []byte(s.tokenOverride)) == 1 {
		return true
	}
	for i := range s.state.PushTokens {
		if subtle.ConstantTimeCompare([]byte(candidate), []byte(s.state.PushTokens[i].Token)) == 1 {
			now := time.Now().UTC()
			s.state.PushTokens[i].LastUsedAt = &now
			return true
		}
	}
	return false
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
	defer s.mu.RUnlock()
	out := make([]PushToken, len(s.state.PushTokens))
	copy(out, s.state.PushTokens)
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
	defer s.mu.Unlock()
	s.state.PushTokens = append([]PushToken{item}, s.state.PushTokens...)
	if err := s.saveLocked(); err != nil {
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
	defer s.mu.Unlock()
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
		return false, nil
	}
	s.state.PushTokens = filtered
	return true, s.saveLocked()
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

type loginOutcome int

const (
	loginReleased loginOutcome = iota
	loginFailed
	loginSucceeded
)

type loginWindow struct {
	fails    int
	inflight int
	resetAt  time.Time
}

type loginRateLimiter struct {
	mu       sync.Mutex
	maxFails int
	window   time.Duration
	entries  map[string]loginWindow
}

func (l *loginRateLimiter) reserve(ip string, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.entries[ip]
	if ok && !now.Before(e.resetAt) {
		e.fails = 0
		e.resetAt = time.Time{}
	}
	if e.fails+e.inflight >= l.maxFails {
		retryAfter := time.Second
		if now.Before(e.resetAt) {
			retryAfter = e.resetAt.Sub(now)
		}
		return false, retryAfter
	}
	if !ok && len(l.entries) >= 4096 {
		for k, v := range l.entries {
			if v.inflight == 0 {
				delete(l.entries, k)
			}
		}
	}
	e.inflight++
	l.entries[ip] = e
	return true, 0
}

func (l *loginRateLimiter) finish(ip string, now time.Time, outcome loginOutcome) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.entries[ip]
	if !ok {
		return
	}
	if e.inflight > 0 {
		e.inflight--
	}
	switch outcome {
	case loginSucceeded:
		e.fails = 0
		e.resetAt = time.Time{}
	case loginFailed:
		if !now.Before(e.resetAt) {
			e.fails = 1
			e.resetAt = now.Add(l.window)
		} else {
			e.fails++
		}
	}
	if e.inflight == 0 && (e.fails == 0 || !now.Before(e.resetAt)) {
		delete(l.entries, ip)
		return
	}
	l.entries[ip] = e
}
