package main

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestValidatePushTokenUsesRLockAndCoalescesFlush(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	store, _, err := LoadOrCreateStore(statePath, "")
	if err != nil {
		t.Fatalf("load store: %v", err)
	}
	defer store.Close()

	tok, err := store.CreatePushToken("bench-token")
	if err != nil {
		t.Fatalf("create push token: %v", err)
	}

	// Deterministic proof that ValidatePushToken does not acquire write lock:
	// hold RLock while validating; if ValidatePushToken called s.mu.Lock(), this would deadlock.
	store.mu.RLock()
	done := make(chan bool, 1)
	go func() {
		done <- store.ValidatePushToken(tok.Token)
	}()
	select {
	case ok := <-done:
		if !ok {
			store.mu.RUnlock()
			t.Fatal("ValidatePushToken returned false for valid token")
		}
	case <-time.After(3 * time.Second):
		store.mu.RUnlock()
		t.Fatal("ValidatePushToken blocked on write lock while RLock was held")
	}
	store.mu.RUnlock()

	// ListPushTokens immediately reflects the updated LastUsedAt before disk flush.
	tokens := store.ListPushTokens()
	var found *PushToken
	for i := range tokens {
		if tokens[i].ID == tok.ID {
			found = &tokens[i]
			break
		}
	}
	if found == nil || found.LastUsedAt == nil {
		t.Fatalf("expected LastUsedAt to be immediately visible in ListPushTokens, got %+v", found)
	}

	// Flush must persist LastUsedAt to disk with 0600 permissions.
	if err := store.Flush(); err != nil {
		t.Fatalf("flush: %v", err)
	}
	info, err := os.Stat(statePath)
	if err != nil {
		t.Fatalf("stat state file: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("state file perm = %#o, want 0600", perm)
	}

	reloaded, _, err := LoadOrCreateStore(statePath, "")
	if err != nil {
		t.Fatalf("reload store: %v", err)
	}
	defer reloaded.Close()

	var persisted *PushToken
	for _, item := range reloaded.ListPushTokens() {
		if item.ID == tok.ID {
			cp := item
			persisted = &cp
			break
		}
	}
	if persisted == nil || persisted.LastUsedAt == nil {
		t.Fatalf("expected LastUsedAt to be persisted after Flush, got %+v", persisted)
	}
}

func TestStoreCoalescedAsyncFlushAndSyncSecurityWrites(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	store, _, err := LoadOrCreateStore(statePath, "")
	if err != nil {
		t.Fatalf("load store: %v", err)
	}
	store.flushInterval = 40 * time.Millisecond
	defer store.Close()

	// Security write (CreatePushToken) must persist immediately without waiting for timer.
	tok, err := store.CreatePushToken("sec-token")
	if err != nil {
		t.Fatalf("create token: %v", err)
	}
	reloadedSec, _, err := LoadOrCreateStore(statePath, "")
	if err != nil {
		t.Fatalf("reload after security write: %v", err)
	}
	reloadedSec.Close()
	foundSec := false
	for _, item := range reloadedSec.ListPushTokens() {
		if item.ID == tok.ID {
			foundSec = true
			break
		}
	}
	if !foundSec {
		t.Fatal("expected CreatePushToken to be synchronously persisted immediately")
	}

	// Burst of AddMessage calls coalesced into async flush.
	const burst = 50
	for i := 0; i < burst; i++ {
		if _, err := store.AddMessage(NewMessageInput{
			Title: fmt.Sprintf("msg-%d", i),
			Body:  "coalesced payload",
			Group: "perf",
		}); err != nil {
			t.Fatalf("add message %d: %v", i, err)
		}
	}

	// Wait for coalesced timer to fire.
	deadline := time.Now().Add(2 * time.Second)
	for {
		reloaded, _, err := LoadOrCreateStore(statePath, "")
		if err == nil {
			count := len(reloaded.ListMessages())
			reloaded.Close()
			if count == burst {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for coalesced async flush to persist %d messages", burst)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) Do(req *http.Request) (*http.Response, error) {
	return f(req)
}

func testPushSubscription(endpoint string) DeviceSubscription {
	// Valid uncompressed P-256 public key (65 bytes, 0x04 prefix) and 16-byte auth secret.
	// Using a valid point on P-256 generated via standard key material.
	p256dh := base64.RawURLEncoding.EncodeToString([]byte{
		0x04,
		0x6b, 0x17, 0xd1, 0xf2, 0xe1, 0x2c, 0x42, 0x47, 0xf8, 0xbc, 0xe6, 0xe5, 0x63, 0xa4, 0x40, 0xf2,
		0x77, 0x03, 0x7d, 0x81, 0x2d, 0xeb, 0x33, 0xa0, 0xf4, 0xa1, 0x39, 0x45, 0xd8, 0x98, 0xc2, 0x96,
		0x4f, 0xe3, 0x42, 0xe2, 0xfe, 0x1a, 0x7f, 0x9b, 0x8e, 0xe7, 0xeb, 0x4a, 0x7c, 0x0f, 0x9e, 0x16,
		0x2b, 0xce, 0x33, 0x57, 0x6b, 0x31, 0x5e, 0xce, 0xcb, 0xb6, 0x40, 0x68, 0x37, 0xbf, 0x51, 0xf5,
	})
	auth := base64.RawURLEncoding.EncodeToString([]byte("0123456789abcdef"))
	return DeviceSubscription{
		Endpoint: endpoint,
		P256dh:   p256dh,
		Auth:     auth,
	}
}

func TestPushSenderHTTP2TransportAndBoundedRetryQueue(t *testing.T) {
	statePath := filepath.Join(t.TempDir(), "state.json")
	store, _, err := LoadOrCreateStore(statePath, "tok")
	if err != nil {
		t.Fatalf("load store: %v", err)
	}
	defer store.Close()

	sender := NewPushSender(store, "push@test.local")
	defer sender.Close(context.Background())

	// Verify HTTP/2 connection pool transport settings.
	hc, ok := sender.httpClient.(*http.Client)
	if !ok {
		t.Fatalf("expected *http.Client, got %T", sender.httpClient)
	}
	tr, ok := hc.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport, got %T", hc.Transport)
	}
	if !tr.ForceAttemptHTTP2 || tr.MaxIdleConns < 64 || tr.MaxIdleConnsPerHost < 32 {
		t.Fatalf("unexpected transport pool config: ForceAttemptHTTP2=%v MaxIdleConns=%d MaxIdleConnsPerHost=%d",
			tr.ForceAttemptHTTP2, tr.MaxIdleConns, tr.MaxIdleConnsPerHost)
	}

	// Register 3 subscriptions:
	// - ep500: fails twice with 503 then succeeds with 201
	// - ep400: fails with 400 (must NOT retry)
	// - ep410: fails with 410 (must NOT retry, must be removed)
	const (
		ep500 = "https://push.example/ep500"
		ep400 = "https://push.example/ep400"
		ep410 = "https://push.example/ep410"
	)
	for _, ep := range []string{ep500, ep400, ep410} {
		if _, err := store.UpsertSubscription(testPushSubscription(ep)); err != nil {
			t.Fatalf("upsert sub %s: %v", ep, err)
		}
	}

	var calls500, calls400, calls410 atomic.Int32
	sender.retryBaseDelay = 10 * time.Millisecond
	sender.retryMax = 3
	sender.retryWorkers = 2
	sender.retryQueueCap = 16
	sender.httpClient = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.String() {
		case ep500:
			n := calls500.Add(1)
			code := http.StatusServiceUnavailable
			if n >= 3 {
				code = http.StatusCreated
			}
			return &http.Response{
				StatusCode: code,
				Body:       io.NopCloser(strings.NewReader("")),
				Header:     make(http.Header),
			}, nil
		case ep400:
			calls400.Add(1)
			return &http.Response{
				StatusCode: http.StatusBadRequest,
				Body:       io.NopCloser(strings.NewReader("bad request")),
				Header:     make(http.Header),
			}, nil
		case ep410:
			calls410.Add(1)
			return &http.Response{
				StatusCode: http.StatusGone,
				Body:       io.NopCloser(strings.NewReader("gone")),
				Header:     make(http.Header),
			}, nil
		default:
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader("")),
				Header:     make(http.Header),
			}, nil
		}
	})

	msg, err := store.AddMessage(NewMessageInput{Title: "retry-test", Body: "body"})
	if err != nil {
		t.Fatalf("add message: %v", err)
	}
	res := sender.Broadcast(context.Background(), msg)
	if res.Removed != 1 {
		t.Fatalf("expected 1 expired subscription removed (410), got %d", res.Removed)
	}

	deadline := time.Now().Add(2 * time.Second)
	for calls500.Load() < 3 {
		if time.Now().After(deadline) {
			t.Fatalf("expected ep500 to be retried to 3 attempts, got %d", calls500.Load())
		}
		time.Sleep(15 * time.Millisecond)
	}
	// Give a small grace window to ensure 400 and 410 are never retried.
	time.Sleep(50 * time.Millisecond)
	if got := calls400.Load(); got != 1 {
		t.Fatalf("expected 400 endpoint not to be retried (1 call), got %d", got)
	}
	if got := calls410.Load(); got != 1 {
		t.Fatalf("expected 410 endpoint not to be retried (1 call), got %d", got)
	}
}

func TestPushWriteThroughputComparison(t *testing.T) {
	const n = 200

	// Baseline: simulate pre-optimization double sync fsync per push (ValidatePushToken + AddMessage).
	basePath := filepath.Join(t.TempDir(), "baseline.json")
	baseStore, _, err := LoadOrCreateStore(basePath, "")
	if err != nil {
		t.Fatalf("load baseline store: %v", err)
	}
	defer baseStore.Close()

	startBase := time.Now()
	for i := 0; i < n; i++ {
		if err := baseStore.SaveNow(); err != nil {
			t.Fatalf("baseline save 1: %v", err)
		}
		if err := baseStore.SaveNow(); err != nil {
			t.Fatalf("baseline save 2: %v", err)
		}
	}
	baseDur := time.Since(startBase)

	// Optimized: ValidatePushToken (RLock + atomic memory) + AddMessage (coalesced 200ms flush) + final Flush.
	optPath := filepath.Join(t.TempDir(), "opt.json")
	optStore, _, err := LoadOrCreateStore(optPath, "")
	if err != nil {
		t.Fatalf("load opt store: %v", err)
	}
	defer optStore.Close()

	tok, err := optStore.CreatePushToken("throughput")
	if err != nil {
		t.Fatalf("create token: %v", err)
	}

	startOpt := time.Now()
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		idx := i
		go func() {
			defer wg.Done()
			if !optStore.ValidatePushToken(tok.Token) {
				t.Errorf("token validation failed at %d", idx)
				return
			}
			if _, err := optStore.AddMessage(NewMessageInput{
				Title: fmt.Sprintf("t-%d", idx),
				Body:  "throughput body",
				Group: "bench",
			}); err != nil {
				t.Errorf("add message failed at %d: %v", idx, err)
			}
		}()
	}
	wg.Wait()
	if err := optStore.Flush(); err != nil {
		t.Fatalf("opt flush: %v", err)
	}
	optDur := time.Since(startOpt)

	baseQPS := float64(n) / baseDur.Seconds()
	optQPS := float64(n) / optDur.Seconds()
	speedup := float64(baseDur) / float64(optDur)
	t.Logf("OnePush %d pushes: baseline(2x sync fsync)=%v (%.1f QPS) vs optimized(RLock+coalesced+Flush)=%v (%.1f QPS), speedup=%.1fx",
		n, baseDur, baseQPS, optDur, optQPS, speedup)

	if speedup < 5.0 {
		t.Fatalf("expected >=5x speedup over double sync fsync, got %.2fx", speedup)
	}
}

func TestPushSenderCloseDrainsQueuedRetry(t *testing.T) {
	store, _, err := LoadOrCreateStore(filepath.Join(t.TempDir(), "state.json"), "tok")
	if err != nil {
		t.Fatalf("load store: %v", err)
	}
	defer store.Close()

	const ep = "https://push.example/drain-503"
	if _, err := store.UpsertSubscription(testPushSubscription(ep)); err != nil {
		t.Fatalf("upsert: %v", err)
	}

	var calls atomic.Int32
	sender := NewPushSender(store, "push@test.local")
	sender.retryBaseDelay = 40 * time.Millisecond
	sender.retryMax = 3
	sender.retryWorkers = 1
	sender.httpClient = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		n := calls.Add(1)
		code := http.StatusServiceUnavailable
		// 503 -> 503 -> 201 multi-hop retry drain during Close(ctx)
		if n >= 3 {
			code = http.StatusCreated
		}
		return &http.Response{
			StatusCode: code,
			Body:       io.NopCloser(strings.NewReader("")),
			Header:     make(http.Header),
		}, nil
	})

	msg, err := store.AddMessage(NewMessageInput{Title: "drain", Body: "body"})
	if err != nil {
		t.Fatalf("add message: %v", err)
	}
	_ = sender.Broadcast(context.Background(), msg)

	// Immediately call Close with generous drain deadline while retry is in backoff.
	drainCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	sender.Close(drainCtx)

	if got := calls.Load(); got != 3 {
		t.Fatalf("expected Close to drain multi-hop retries (503->503->201 = 3 attempts), got %d", got)
	}
	if dropped := sender.droppedOnTimeout.Load(); dropped != 0 {
		t.Fatalf("expected 0 droppedOnTimeout, got %d", dropped)
	}
}

func TestPushRetrySkipsUnsubscribedAndPreservesRotatedSubscription(t *testing.T) {
	store, _, err := LoadOrCreateStore(filepath.Join(t.TempDir(), "state.json"), "tok")
	if err != nil {
		t.Fatalf("load store: %v", err)
	}
	defer store.Close()

	subUnsub := testPushSubscription("https://push.example/unsub-during-backoff")
	subRotate := testPushSubscription("https://push.example/rotate-during-backoff")
	if _, err := store.UpsertSubscription(subUnsub); err != nil {
		t.Fatalf("upsert subUnsub: %v", err)
	}
	if _, err := store.UpsertSubscription(subRotate); err != nil {
		t.Fatalf("upsert subRotate: %v", err)
	}

	var unsubCalls, rotateCalls atomic.Int32
	sender := NewPushSender(store, "push@test.local")
	sender.retryBaseDelay = 80 * time.Millisecond
	sender.retryMax = 2
	sender.retryWorkers = 2
	sender.httpClient = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.String() {
		case subUnsub.Endpoint:
			unsubCalls.Add(1)
		case subRotate.Endpoint:
			rotateCalls.Add(1)
		}
		return &http.Response{
			StatusCode: http.StatusServiceUnavailable,
			Body:       io.NopCloser(strings.NewReader("")),
			Header:     make(http.Header),
		}, nil
	})

	msg, err := store.AddMessage(NewMessageInput{Title: "identity", Body: "body"})
	if err != nil {
		t.Fatalf("add message: %v", err)
	}
	_ = sender.Broadcast(context.Background(), msg)

	// During backoff: unsubscribe subUnsub, and rotate auth key for subRotate.
	if _, err := store.RemoveSubscription(subUnsub.Endpoint); err != nil {
		t.Fatalf("remove subUnsub: %v", err)
	}
	rotated := subRotate
	rotated.Auth = base64.RawURLEncoding.EncodeToString([]byte("fedcba9876543210"))
	if _, err := store.UpsertSubscription(rotated); err != nil {
		t.Fatalf("rotate subRotate: %v", err)
	}

	drainCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	sender.Close(drainCtx)

	if got := unsubCalls.Load(); got != 1 {
		t.Fatalf("expected unsubscribed endpoint to have 0 retries (1 total call), got %d", got)
	}
	if got := rotateCalls.Load(); got != 1 {
		t.Fatalf("expected rotated endpoint old-key retry to be skipped (1 total call), got %d", got)
	}
	// Verify conditional removal does NOT remove the rotated subscription when given old keys.
	if removed, err := store.RemoveSubscriptionIfMatch(subRotate); err != nil || removed {
		t.Fatalf("expected old-key RemoveSubscriptionIfMatch to be false, got removed=%v err=%v", removed, err)
	}
	if !store.HasMatchingSubscription(rotated) {
		t.Fatal("expected rotated subscription to remain intact")
	}
}

func TestLogoutPropagatesPersistFailureAndRetriesCleanly(t *testing.T) {
	dir := t.TempDir()
	statePath := filepath.Join(dir, "state.json")
	store, _, err := LoadOrCreateStore(statePath, "tok")
	if err != nil {
		t.Fatalf("load store: %v", err)
	}
	defer store.Close()

	sess, err := store.Authenticate(defaultAdminUsername, defaultAdminPassword, "7d", "test")
	if err != nil {
		t.Fatalf("auth: %v", err)
	}

	srv, err := NewServer(store, NewPushSender(store, "push@test.local"))
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	defer srv.sender.Close(context.Background())

	// Force state persistence failure by pointing tmp path to a directory.
	tmpConflict := statePath + ".tmp"
	if err := os.Mkdir(tmpConflict, 0o700); err != nil {
		t.Fatalf("mkdir tmp conflict: %v", err)
	}

	req1 := httptest.NewRequest(http.MethodPost, "/api/auth/logout", nil)
	req1.Header.Set("X-Session-Token", sess.Token)
	rec1 := httptest.NewRecorder()
	srv.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 when logout persistence fails, got %d", rec1.Code)
	}
	if len(rec1.Result().Cookies()) != 0 {
		t.Fatalf("expected session cookie NOT to be cleared on 500 logout failure, got %v", rec1.Result().Cookies())
	}

	// Retry while still broken must STILL return 500 (not false 200!).
	req2 := httptest.NewRequest(http.MethodPost, "/api/auth/logout", nil)
	req2.Header.Set("X-Session-Token", sess.Token)
	rec2 := httptest.NewRecorder()
	srv.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusInternalServerError {
		t.Fatalf("expected retry while disk still failing to return 500, got %d", rec2.Code)
	}

	// Clear fault; retry now persists and succeeds.
	if err := os.Remove(tmpConflict); err != nil {
		t.Fatalf("remove tmp conflict: %v", err)
	}
	req3 := httptest.NewRequest(http.MethodPost, "/api/auth/logout", nil)
	req3.Header.Set("X-Session-Token", sess.Token)
	rec3 := httptest.NewRecorder()
	srv.ServeHTTP(rec3, req3)
	if rec3.Code != http.StatusOK {
		t.Fatalf("expected 200 after persistence recovers, got %d", rec3.Code)
	}
}
