package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestLoginRateLimitTrustedProxyBodyLimitAndDiskErrorExclusion(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	store, _, err := LoadOrCreateStore(statePath, "")
	if err != nil {
		t.Fatalf("load store: %v", err)
	}
	t.Setenv("TRUSTED_PROXIES", "10.0.0.0/8,127.0.0.1")
	srv, err := NewServer(store, NewPushSender(store, "test@local"))
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	// Untrusted peer must ignore spoofed XFF.
	reqUntrusted := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	reqUntrusted.RemoteAddr = "198.51.100.20:1234"
	reqUntrusted.Header.Set("X-Forwarded-For", "203.0.113.9")
	if got := srv.clientIP(reqUntrusted); got != "198.51.100.20" {
		t.Fatalf("untrusted peer IP = %q, want 198.51.100.20", got)
	}

	// Trusted peer extracts rightmost non-trusted XFF IP.
	reqTrusted := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	reqTrusted.RemoteAddr = "10.1.2.3:5678"
	reqTrusted.Header.Set("X-Forwarded-For", "1.1.1.1, 203.0.113.7, 10.9.9.9")
	if got := srv.clientIP(reqTrusted); got != "203.0.113.7" {
		t.Fatalf("trusted proxy client IP = %q, want 203.0.113.7", got)
	}

	// Body > 8KiB rejected with 413.
	bigBody := `{"username":"admin","password":"` + strings.Repeat("a", 9*1024) + `"}`
	recBig := httptest.NewRecorder()
	rBig := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(bigBody))
	rBig.RemoteAddr = "198.51.100.30:1111"
	srv.ServeHTTP(recBig, rBig)
	if recBig.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized login status = %d, want 413", recBig.Code)
	}

	// 5 wrong passwords trigger 429 on 6th attempt.
	for i := 0; i < 5; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"username":"admin","password":"wrong"}`))
		req.RemoteAddr = "198.51.100.40:2222"
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d status = %d, want 401", i+1, rec.Code)
		}
	}
	recLimited := httptest.NewRecorder()
	reqLimited := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"username":"admin","password":"password"}`))
	reqLimited.RemoteAddr = "198.51.100.40:2222"
	srv.ServeHTTP(recLimited, reqLimited)
	if recLimited.Code != http.StatusTooManyRequests {
		t.Fatalf("6th attempt status = %d, want 429", recLimited.Code)
	}

	// Disk save error during valid login returns 500 and NEVER counts as password failure.
	origPath := store.path
	store.mu.Lock()
	store.path = filepath.Join(dir, "blocker-dir")
	store.mu.Unlock()
	if err := os.MkdirAll(filepath.Join(dir, "blocker-dir.tmp"), 0o700); err != nil {
		t.Fatalf("mkdir blocker: %v", err)
	}
	for i := 0; i < 7; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"username":"admin","password":"password"}`))
		req.RemoteAddr = "198.51.100.50:3333"
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("disk-error login %d status = %d, want 500 (must not lock out)", i+1, rec.Code)
		}
	}
	store.mu.Lock()
	store.path = origPath
	store.mu.Unlock()

	recOK := httptest.NewRecorder()
	reqOK := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"username":"admin","password":"password"}`))
	reqOK.RemoteAddr = "198.51.100.50:3333"
	srv.ServeHTTP(recOK, reqOK)
	if recOK.Code != http.StatusOK {
		t.Fatalf("login after disk recovery status = %d, want 200", recOK.Code)
	}
}

func TestSinglePushWritesOnceAtomicallyAndPersistsLastUsedAt(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	store, _, err := LoadOrCreateStore(statePath, "")
	if err != nil {
		t.Fatalf("load store: %v", err)
	}
	tok, err := store.CreatePushToken("ci-bot")
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	infoBefore, err := os.Stat(statePath)
	if err != nil {
		t.Fatalf("stat before: %v", err)
	}
	time.Sleep(15 * time.Millisecond)

	// ValidatePushToken alone must not rewrite state.json.
	if !store.ValidatePushToken(tok.Token) {
		t.Fatalf("expected push token valid")
	}
	infoAfterValidate, err := os.Stat(statePath)
	if err != nil {
		t.Fatalf("stat after validate: %v", err)
	}
	if !infoAfterValidate.ModTime().Equal(infoBefore.ModTime()) {
		t.Fatalf("ValidatePushToken unexpectedly wrote state.json")
	}

	// Single push writes state.json once with both message and LastUsedAt persisted synchronously.
	srv, err := NewServer(store, NewPushSender(store, "test@local"))
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/push", bytes.NewBufferString(`{"title":"hello","body":"world"}`))
	req.Header.Set("Authorization", "Bearer "+tok.Token)
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("push status = %d, body=%s", rec.Code, rec.Body.String())
	}

	reloaded, _, err := LoadOrCreateStore(statePath, "")
	if err != nil {
		t.Fatalf("reload store: %v", err)
	}
	msgs := reloaded.ListMessages()
	if len(msgs) != 1 || msgs[0].Title != "hello" {
		t.Fatalf("expected persisted message immediately after 200, got %+v", msgs)
	}
	tokens := reloaded.ListPushTokens()
	var found *PushToken
	for i := range tokens {
		if tokens[i].ID == tok.ID {
			found = &tokens[i]
			break
		}
	}
	if found == nil || found.LastUsedAt == nil {
		t.Fatalf("expected push token LastUsedAt persisted alongside message")
	}
}

func TestRemoveSubscriptionsIfMatchAndLogoutFailureRetention(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	store, _, err := LoadOrCreateStore(statePath, "")
	if err != nil {
		t.Fatalf("load store: %v", err)
	}
	subOld := DeviceSubscription{Endpoint: "https://push.example/dev1", P256dh: "old-p256", Auth: "old-auth"}
	subNew := DeviceSubscription{Endpoint: "https://push.example/dev1", P256dh: "new-p256", Auth: "new-auth"}
	if _, err := store.UpsertSubscription(subNew); err != nil {
		t.Fatalf("upsert subNew: %v", err)
	}
	// Stale 410 for old keys must NOT remove the re-subscribed device with new keys.
	removed, err := store.RemoveSubscriptionsIfMatch([]DeviceSubscription{subOld})
	if err != nil || removed != 0 {
		t.Fatalf("stale key removal removed=%d err=%v, want 0", removed, err)
	}
	if len(store.ListSubscriptions()) != 1 {
		t.Fatalf("new subscription should remain")
	}
	// Matching endpoint+keys removes it.
	removed, err = store.RemoveSubscriptionsIfMatch([]DeviceSubscription{subNew})
	if err != nil || removed != 1 {
		t.Fatalf("matching key removal removed=%d err=%v, want 1", removed, err)
	}

	// Logout write failure returns 500, keeps session valid, does not clear cookie.
	sess, err := store.Authenticate("admin", "password", "7d", "test-ua")
	if err != nil {
		t.Fatalf("authenticate: %v", err)
	}
	srv, err := NewServer(store, NewPushSender(store, "test@local"))
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	store.mu.Lock()
	store.path = filepath.Join(dir, "logout-fail")
	store.mu.Unlock()
	if err := os.MkdirAll(filepath.Join(dir, "logout-fail.tmp"), 0o700); err != nil {
		t.Fatalf("mkdir logout-fail.tmp: %v", err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/auth/logout", nil)
	req.Header.Set("X-Session-Token", sess.Token)
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("logout write fail status = %d, want 500", rec.Code)
	}
	if len(rec.Result().Cookies()) != 0 {
		t.Fatalf("logout failure must not clear session cookie")
	}
	if _, ok := store.ValidateSession(sess.Token); !ok {
		t.Fatalf("session must stay intact after failed logout save")
	}
}

func TestAuthConcurrentKDFAndCredentialsRace(t *testing.T) {
	if cap(authKDFSem) < 2 || cap(authKDFSem) > 4 {
		t.Fatalf("authKDFSem cap = %d, want 2..4", cap(authKDFSem))
	}
	dir := t.TempDir()
	store, _, err := LoadOrCreateStore(filepath.Join(dir, "state.json"), "")
	if err != nil {
		t.Fatalf("load store: %v", err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = store.Authenticate("admin", "password", "session", "ua")
		}()
	}
	// Concurrent read must proceed without deadlock.
	_ = store.AuthUsername()
	_ = store.ListMessages()
	wg.Wait()

	// Verify UpdateCredentials works cleanly outside lock.
	newName, err := store.UpdateCredentials("password", "admin2", "newpass123", "")
	if err != nil || newName != "admin2" {
		t.Fatalf("UpdateCredentials failed: name=%q err=%v", newName, err)
	}
	if _, err := store.Authenticate("admin2", "newpass123", "session", "ua"); err != nil {
		t.Fatalf("Authenticate with new credentials failed: %v", err)
	}
}

func TestLoginRateLimiterConcurrentReservePreventsBurst(t *testing.T) {
	limiter := &loginRateLimiter{maxFails: 5, window: 5 * time.Minute, entries: make(map[string]loginWindow)}
	now := time.Now()
	const burst = 12
	start := make(chan struct{})
	var wg sync.WaitGroup
	var mu sync.Mutex
	allowed, rejected := 0, 0
	for i := 0; i < burst; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			ok, _ := limiter.reserve("198.51.100.88", now)
			mu.Lock()
			if ok {
				allowed++
			} else {
				rejected++
			}
			mu.Unlock()
		}()
	}
	close(start)
	wg.Wait()
	if allowed != 5 || rejected != burst-5 {
		t.Fatalf("concurrent reserve allowed=%d rejected=%d, want 5 and %d", allowed, rejected, burst-5)
	}
	// Release 1 (storage error) -> frees 1 slot without adding failure; fail 4 -> 1 slot left.
	limiter.finish("198.51.100.88", now, loginReleased)
	for i := 0; i < 4; i++ {
		limiter.finish("198.51.100.88", now, loginFailed)
	}
	if ok, _ := limiter.reserve("198.51.100.88", now); !ok {
		t.Fatalf("expected 5th slot available after 4 failures and 1 release")
	}
	if ok, _ := limiter.reserve("198.51.100.88", now); ok {
		t.Fatalf("expected 6th concurrent attempt rejected while 5th is inflight")
	}
	// Success clears failure history and releases slot.
	limiter.finish("198.51.100.88", now, loginSucceeded)
	if ok, _ := limiter.reserve("198.51.100.88", now); !ok {
		t.Fatalf("expected slot available after login success")
	}
	limiter.finish("198.51.100.88", now, loginReleased)

	// End-to-end concurrent HTTP login burst against same IP must not exceed 5 attempts.
	dir := t.TempDir()
	st, _, err := LoadOrCreateStore(filepath.Join(dir, "state.json"), "")
	if err != nil {
		t.Fatalf("load store: %v", err)
	}
	srv, err := NewServer(st, NewPushSender(st, "test@local"))
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	httpStart := make(chan struct{})
	var httpWG sync.WaitGroup
	var codeMu sync.Mutex
	counts := map[int]int{}
	for i := 0; i < burst; i++ {
		httpWG.Add(1)
		go func() {
			defer httpWG.Done()
			<-httpStart
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"username":"admin","password":"wrong"}`))
			req.RemoteAddr = "198.51.100.99:4444"
			srv.ServeHTTP(rec, req)
			codeMu.Lock()
			counts[rec.Code]++
			codeMu.Unlock()
		}()
	}
	close(httpStart)
	httpWG.Wait()
	if counts[http.StatusUnauthorized] != 5 || counts[http.StatusTooManyRequests] != burst-5 {
		t.Fatalf("HTTP concurrent burst status counts = %v, want 5x401 and %dx429", counts, burst-5)
	}
}
