package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAuthenticateAndUpdateDoNotHoldWriteLockDuringPBKDF2(t *testing.T) {
	store, _, err := LoadOrCreateStore(filepath.Join(t.TempDir(), "state.json"), "tok")
	if err != nil {
		t.Fatalf("load store: %v", err)
	}

	// Deterministic synchronization barrier proof:
	// Hold RLock across failed Authenticate & UpdateCredentials.
	// If either acquired s.mu.Lock() before/during PBKDF2, this would deadlock.
	store.mu.RLock()
	authStarted := make(chan struct{})
	authDone := make(chan struct{})
	go func() {
		defer close(authDone)
		close(authStarted)
		if _, err := store.Authenticate(defaultAdminUsername, "wrong-pass", "7d", "test"); err == nil {
			t.Errorf("expected error for wrong password")
		}
		if _, err := store.UpdateCredentials("wrong-pass", "newadmin", "newpass123", ""); err == nil {
			t.Errorf("expected error for wrong current password")
		}
	}()
	<-authStarted
	// Concurrent readers while Authenticate/UpdateCredentials are executing PBKDF2.
	if got := store.AuthUsername(); got != defaultAdminUsername {
		store.mu.RUnlock()
		t.Fatalf("AuthUsername = %q, want %q", got, defaultAdminUsername)
	}
	_ = store.ListMessages()

	select {
	case <-authDone:
	case <-time.After(30 * time.Second):
		store.mu.RUnlock()
		t.Fatal("Authenticate/UpdateCredentials blocked on write lock while RLock was held")
	}
	store.mu.RUnlock()
}

func TestUpdateCredentialsConcurrentModification(t *testing.T) {
	t.Run("password_change_conflict", func(t *testing.T) {
		store, _, err := LoadOrCreateStore(filepath.Join(t.TempDir(), "state.json"), "tok")
		if err != nil {
			t.Fatalf("load store: %v", err)
		}

		// Deterministic 2-party barrier: both goroutines must snapshot the same old credentials
		// before either proceeds to commit.
		var snapBarrier sync.WaitGroup
		snapBarrier.Add(2)
		store.afterAuthSnapshotHook = func() {
			snapBarrier.Done()
			snapBarrier.Wait()
		}

		var (
			wg       sync.WaitGroup
			mu       sync.Mutex
			success  int
			failures int
		)
		for i := 0; i < 2; i++ {
			wg.Add(1)
			newPass := fmt.Sprintf("newpass-%d", i)
			go func() {
				defer wg.Done()
				_, err := store.UpdateCredentials(defaultAdminPassword, "admin", newPass, "")
				mu.Lock()
				defer mu.Unlock()
				if err == nil {
					success++
				} else {
					failures++
				}
			}()
		}
		wg.Wait()

		if success != 1 || failures != 1 {
			t.Fatalf("expected 1 success and 1 conflict, got success=%d failures=%d", success, failures)
		}
	})

	t.Run("username_only_change_conflict", func(t *testing.T) {
		store, _, err := LoadOrCreateStore(filepath.Join(t.TempDir(), "state.json"), "tok")
		if err != nil {
			t.Fatalf("load store: %v", err)
		}

		var snapBarrier sync.WaitGroup
		snapBarrier.Add(2)
		store.afterAuthSnapshotHook = func() {
			snapBarrier.Done()
			snapBarrier.Wait()
		}

		names := []string{"alice", "bob"}
		var (
			wg       sync.WaitGroup
			mu       sync.Mutex
			success  int
			failures int
			winner   string
		)
		for _, n := range names {
			wg.Add(1)
			target := n
			go func() {
				defer wg.Done()
				u, err := store.UpdateCredentials(defaultAdminPassword, target, "", "")
				mu.Lock()
				defer mu.Unlock()
				if err == nil {
					success++
					winner = u
				} else {
					failures++
				}
			}()
		}
		wg.Wait()

		if success != 1 || failures != 1 {
			t.Fatalf("expected 1 username update success and 1 conflict, got success=%d failures=%d", success, failures)
		}
		if got := store.AuthUsername(); got != winner {
			t.Fatalf("stored username = %q, want winner %q", got, winner)
		}
	})
}

func TestLoginRateLimitIPv6BucketIdleResetAndNoLockoutEviction(t *testing.T) {
	t.Run("ipv6_slash64_shared_bucket", func(t *testing.T) {
		lim := newLoginRateLimiter()
		now := time.Now()
		lim.now = func() time.Time { return now }

		for i := 1; i <= loginLimitMaxTries; i++ {
			ip := fmt.Sprintf("2001:db8:abcd:1::%x", i)
			if ok, _ := lim.Allow(ip); !ok {
				t.Fatalf("attempt %d from %s unexpectedly blocked", i, ip)
			}
			lim.RecordFailure(ip)
		}
		// 6th address in the same /64 must share the bucket and be rejected.
		if ok, _ := lim.Allow("2001:db8:abcd:1::9999"); ok {
			t.Fatal("expected 6th IPv6 address in same /64 to be rate-limited")
		}
		// Different /64 must still be allowed.
		if ok, _ := lim.Allow("2001:db8:abcd:2::1"); !ok {
			t.Fatal("expected different IPv6 /64 to be allowed")
		}
	})

	t.Run("idle_expiry_resets_stale_failures", func(t *testing.T) {
		lim := newLoginRateLimiter()
		now := time.Now()
		lim.now = func() time.Time { return now }

		ip := "203.0.113.50"
		for i := 0; i < loginLimitMaxTries-1; i++ {
			if ok, _ := lim.Allow(ip); !ok {
				t.Fatalf("attempt %d unexpectedly blocked", i+1)
			}
			lim.RecordFailure(ip)
		}
		// Advance past staleTTL; previous failures must reset instead of accumulating.
		now = now.Add(lim.staleTTL + time.Second)
		if ok, _ := lim.Allow(ip); !ok {
			t.Fatal("expected attempt after staleTTL to be allowed")
		}
		lim.RecordFailure(ip)
		// Another attempt immediately after should still be allowed (not locked out at failure #1).
		if ok, _ := lim.Allow(ip); !ok {
			t.Fatal("expected stale failures to have been reset, not immediately locked out")
		}
	})

	t.Run("full_table_never_evicts_active_lockouts", func(t *testing.T) {
		lim := newLoginRateLimiter()
		lim.maxEntries = 2
		now := time.Now()
		lim.now = func() time.Time { return now }

		lockIP := func(ip string) {
			for i := 0; i < loginLimitMaxTries; i++ {
				now = now.Add(time.Millisecond)
				lim.Allow(ip)
				lim.RecordFailure(ip)
			}
		}

		// Case A: 1 locked + 1 unlocked -> new IP evicts unlocked, preserves locked.
		lockIP("198.51.100.1")
		now = now.Add(time.Millisecond)
		lim.Allow("198.51.100.2") // unlocked

		now = now.Add(time.Millisecond)
		if ok, _ := lim.Allow("198.51.100.3"); !ok {
			t.Fatal("expected new IP to evict unlocked entry")
		}
		if ok, _ := lim.Allow("198.51.100.1"); ok {
			t.Fatal("active lockout 198.51.100.1 was evicted")
		}

		// Case B: all entries actively locked -> new IP must fail closed, no lockout evicted.
		lockIP("198.51.100.3")
		now = now.Add(time.Millisecond)
		if ok, _ := lim.Allow("198.51.100.4"); ok {
			t.Fatal("expected fail-closed when table is 100% active lockouts")
		}
		if len(lim.entries) != 2 {
			t.Fatalf("entries = %d, want 2", len(lim.entries))
		}
		if ok, _ := lim.Allow("198.51.100.1"); ok {
			t.Fatal("active lockout 198.51.100.1 lost")
		}
		if ok, _ := lim.Allow("198.51.100.3"); ok {
			t.Fatal("active lockout 198.51.100.3 lost")
		}
	})
}

func TestClientIPTrustedProxyRightToLeftXFF(t *testing.T) {
	store, _, err := LoadOrCreateStore(filepath.Join(t.TempDir(), "state.json"), "tok")
	if err != nil {
		t.Fatalf("load store: %v", err)
	}
	srv, err := NewServer(store, NewPushSender(store, "push@example.com"))
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	srv.trustedProxies = parseTrustedProxies("172.17.0.0/16")

	// 1. Direct untrusted peer: ignore XFF and X-Real-IP completely.
	reqDirect := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	reqDirect.RemoteAddr = "203.0.113.10:1234"
	reqDirect.Header.Set("X-Forwarded-For", "1.1.1.1")
	reqDirect.Header.Set("X-Real-IP", "2.2.2.2")
	if got := srv.clientIP(reqDirect); got != "203.0.113.10" {
		t.Fatalf("direct clientIP = %q, want 203.0.113.10", got)
	}

	// 2. Loopback trusted proxy: strip trusted hops from right to left, ignore spoofed leftmost & X-Real-IP.
	reqLoopback := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	reqLoopback.RemoteAddr = "127.0.0.1:4321"
	reqLoopback.Header.Set("X-Forwarded-For", "9.9.9.9, 198.51.100.7, 127.0.0.1")
	reqLoopback.Header.Set("X-Real-IP", "8.8.8.8")
	if got := srv.clientIP(reqLoopback); got != "198.51.100.7" {
		t.Fatalf("loopback proxy clientIP = %q, want 198.51.100.7", got)
	}

	// 3. Docker bridge trusted proxy: strip trusted CIDR from right to left.
	reqBridge := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	reqBridge.RemoteAddr = "172.17.0.2:5555"
	reqBridge.Header.Set("X-Forwarded-For", "6.6.6.6, 198.51.100.8, 172.17.0.1")
	if got := srv.clientIP(reqBridge); got != "198.51.100.8" {
		t.Fatalf("docker proxy clientIP = %q, want 198.51.100.8", got)
	}

	// 4. Multi-line X-Forwarded-For headers merged in order, then stripped right-to-left.
	reqMultiXFF := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	reqMultiXFF.RemoteAddr = "127.0.0.1:4321"
	reqMultiXFF.Header.Add("X-Forwarded-For", "9.9.9.9, 198.51.100.42")
	reqMultiXFF.Header.Add("X-Forwarded-For", "172.17.0.5, 127.0.0.1")
	if got := srv.clientIP(reqMultiXFF); got != "198.51.100.42" {
		t.Fatalf("multi-line XFF clientIP = %q, want 198.51.100.42", got)
	}

	// 5. Trusted proxy without XFF does not trust X-Real-IP; falls back to peer IP.
	reqNoXFF := httptest.NewRequest(http.MethodPost, "/api/auth/login", nil)
	reqNoXFF.RemoteAddr = "127.0.0.1:4321"
	reqNoXFF.Header.Set("X-Real-IP", "8.8.8.8")
	if got := srv.clientIP(reqNoXFF); got != "127.0.0.1" {
		t.Fatalf("trusted proxy without XFF clientIP = %q, want 127.0.0.1", got)
	}
}

func TestLoginPBKDF2ConcurrencySemaphore(t *testing.T) {
	store, _, err := LoadOrCreateStore(filepath.Join(t.TempDir(), "state.json"), "tok")
	if err != nil {
		t.Fatalf("load store: %v", err)
	}
	srv, err := NewServer(store, NewPushSender(store, "push@example.com"))
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	// Create a valid session first so we can test /api/auth/credentials too.
	sess, err := store.Authenticate(defaultAdminUsername, defaultAdminPassword, "7d", "test")
	if err != nil {
		t.Fatalf("authenticate: %v", err)
	}

	// Saturate semaphore with capacity 1 and short timeout -> fast 429 without running PBKDF2.
	srv.pbkdf2Sem = make(chan struct{}, 1)
	srv.pbkdf2Sem <- struct{}{}
	srv.authAcquireTimeout = 20 * time.Millisecond

	req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"username":"admin","password":"password"}`))
	req.RemoteAddr = "203.0.113.77:1234"
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("saturated PBKDF2 semaphore on login: got %d, want 429", rec.Code)
	}
	if rec.Header().Get("Retry-After") != "1" {
		t.Fatalf("Retry-After = %q, want 1", rec.Header().Get("Retry-After"))
	}

	credReq := httptest.NewRequest(http.MethodPost, "/api/auth/credentials", strings.NewReader(`{"current_password":"password","new_username":"alice","new_password":"newpass"}`))
	credReq.Header.Set("X-Session-Token", sess.Token)
	credRec := httptest.NewRecorder()
	srv.ServeHTTP(credRec, credReq)
	if credRec.Code != http.StatusTooManyRequests {
		t.Fatalf("saturated PBKDF2 semaphore on credentials: got %d, want 429", credRec.Code)
	}
	if credRec.Header().Get("Retry-After") != "1" {
		t.Fatalf("credentials Retry-After = %q, want 1", credRec.Header().Get("Retry-After"))
	}
}

type deadlineRecorder struct {
	*httptest.ResponseRecorder
	readDeadline  time.Time
	writeDeadline time.Time
}

func (d *deadlineRecorder) SetReadDeadline(t time.Time) error {
	d.readDeadline = t
	return nil
}

func (d *deadlineRecorder) SetWriteDeadline(t time.Time) error {
	d.writeDeadline = t
	return nil
}

func TestNewHTTPServerAndPerRouteDeadlines(t *testing.T) {
	srv := newHTTPServer(":8787", http.NewServeMux())
	if srv.ReadHeaderTimeout != 10*time.Second {
		t.Fatalf("ReadHeaderTimeout = %v, want 10s", srv.ReadHeaderTimeout)
	}
	if srv.ReadTimeout != 0 {
		t.Fatalf("ReadTimeout = %v, want 0 (per-route deadlines handle body-bearing routes)", srv.ReadTimeout)
	}
	if srv.WriteTimeout != 30*time.Second {
		t.Fatalf("WriteTimeout = %v, want 30s", srv.WriteTimeout)
	}
	if srv.IdleTimeout != 60*time.Second {
		t.Fatalf("IdleTimeout = %v, want 60s", srv.IdleTimeout)
	}

	store, _, err := LoadOrCreateStore(filepath.Join(t.TempDir(), "state.json"), "tok")
	if err != nil {
		t.Fatalf("load store: %v", err)
	}
	app, err := NewServer(store, NewPushSender(store, "push@example.com"))
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	// Bodyless GET routes must NOT set a 15s read deadline (which would cancel r.Context on slow GET /push/...).
	recGET := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	reqGET := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	app.ServeHTTP(recGET, reqGET)
	if !recGET.readDeadline.IsZero() {
		t.Fatalf("GET route unexpectedly set read deadline: %v", recGET.readDeadline)
	}

	// Body-bearing non-upload route gets ~15s read deadline.
	now := time.Now()
	recPOST := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	reqPOST := httptest.NewRequest(http.MethodPost, "/api/push", strings.NewReader(`{}`))
	app.ServeHTTP(recPOST, reqPOST)
	if d := recPOST.readDeadline.Sub(now); d < 10*time.Second || d > 20*time.Second {
		t.Fatalf("POST route read deadline = %v, want ~15s", d)
	}

	// Upload route gets ~60s read & write deadlines so 8 MiB uploads are not truncated at 15s.
	now = time.Now()
	recUpload := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	reqUpload := httptest.NewRequest(http.MethodPost, "/api/upload", nil)
	app.ServeHTTP(recUpload, reqUpload)
	if d := recUpload.readDeadline.Sub(now); d < 50*time.Second || d > 70*time.Second {
		t.Fatalf("upload route read deadline = %v, want ~60s", d)
	}
	if d := recUpload.writeDeadline.Sub(now); d < 50*time.Second || d > 70*time.Second {
		t.Fatalf("upload route write deadline = %v, want ~60s", d)
	}
}
