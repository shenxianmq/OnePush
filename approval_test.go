package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func setupApprovalTestServer(t *testing.T) (*Store, *Server, string, string) {
	t.Helper()
	tmpDir := t.TempDir()
	store, _, err := LoadOrCreateStore(filepath.Join(tmpDir, "state.json"), "api-token-root-123")
	if err != nil {
		t.Fatalf("load store: %v", err)
	}
	pushTok, err := store.CreatePushToken("PadBridge")
	if err != nil {
		t.Fatalf("create push token: %v", err)
	}
	sess, err := store.Authenticate(defaultAdminUsername, defaultAdminPassword, "session", "test-ua")
	if err != nil {
		t.Fatalf("authenticate human session: %v", err)
	}
	sender := NewPushSender(store, "test@example.com")
	srv, err := NewServer(store, sender)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	return store, srv, pushTok.Token, sess.Token
}

func TestApprovalAuthSeparationAndStateMachine(t *testing.T) {
	store, srv, pushToken, sessionToken := setupApprovalTestServer(t)

	// 1. Tool creates high-risk approval via PushToken
	pushPayload := map[string]any{
		"channel_id": "shenfu",
		"title":      "授权付款审批",
		"body":       "京东自营 · 可口可乐 12 罐",
		"kv":         [][2]string{{"金额", "¥29.90"}, {"渠道", "支付宝"}},
		"level":      "alert",
		"approval": map[string]any{
			"ttl_seconds":     180,
			"risk_level":      "high",
			"require_confirm": true,
			"confirm_title":   "确认支付 ¥29.90",
			"confirm_body":    "批准后将执行一次支付宝免密付款",
			"options": []map[string]any{
				{"id": "approve", "label": "批准付款", "style": "primary"},
				{"id": "reject", "label": "拒绝", "style": "danger"},
			},
			"meta": map[string]any{"max_amount_yuan": 29.9, "expected_summary": "可口可乐 12 罐"},
		},
	}
	raw, _ := json.Marshal(pushPayload)
	req := httptest.NewRequest(http.MethodPost, "/api/push", bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+pushToken)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("create approval push failed: %d %s", rec.Code, rec.Body.String())
	}

	var pushResp PushDeliveryResult
	if err := json.Unmarshal(rec.Body.Bytes(), &pushResp); err != nil {
		t.Fatalf("decode push resp: %v", err)
	}
	if pushResp.Approval == nil || pushResp.Message.Approval == nil {
		t.Fatalf("expected approval in push response")
	}
	aid := pushResp.Approval.ID
	if pushResp.Approval.Status != ApprovalStatusPending {
		t.Fatalf("expected pending, got %q", pushResp.Approval.Status)
	}
	if !pushResp.Approval.Options[0].Confirm || pushResp.Approval.Options[1].Confirm {
		t.Fatalf("expected primary high-risk option confirm=true and reject confirm=false, got %+v", pushResp.Approval.Options)
	}

	// 2. PushToken & root APIToken MUST NEVER be allowed to decide (even in Cookie or X-Session-Token)
	for _, attempt := range []struct {
		name  string
		setup func(*http.Request)
	}{
		{"push_token_bearer", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+pushToken) }},
		{"push_token_session_header", func(r *http.Request) { r.Header.Set("X-Session-Token", pushToken) }},
		{"push_token_cookie", func(r *http.Request) { r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: pushToken}) }},
		{"api_token_bearer", func(r *http.Request) { r.Header.Set("Authorization", "Bearer api-token-root-123") }},
		{"unauthenticated", func(r *http.Request) {}},
	} {
		t.Run(attempt.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/api/approvals/"+aid+"/decide", bytes.NewReader([]byte(`{"decision":"approve"}`)))
			attempt.setup(r)
			w := httptest.NewRecorder()
			srv.ServeHTTP(w, r)
			if w.Code != http.StatusUnauthorized {
				t.Fatalf("%s: expected 401 on decide, got %d (%s)", attempt.name, w.Code, w.Body.String())
			}
		})
	}

	// 3. Cannot consume while still pending
	{
		r := httptest.NewRequest(http.MethodPost, "/api/approvals/"+aid+"/consume", nil)
		r.Header.Set("Authorization", "Bearer "+pushToken)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		if w.Code != http.StatusConflict {
			t.Fatalf("expected 409 consume pending, got %d %s", w.Code, w.Body.String())
		}
	}

	// 4. Short long-poll wakes immediately when human session decides
	pollDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		r := httptest.NewRequest(http.MethodGet, "/api/approvals/"+aid+"?wait=20", nil)
		r.Header.Set("Authorization", "Bearer "+pushToken)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		pollDone <- w
	}()

	time.Sleep(60 * time.Millisecond)

	// Invalid decision returns 400
	{
		r := httptest.NewRequest(http.MethodPost, "/api/approvals/"+aid+"/decide", bytes.NewReader([]byte(`{"decision":"nonexistent"}`)))
		r.Header.Set("X-Session-Token", sessionToken)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("expected 400 for invalid decision, got %d %s", w.Code, w.Body.String())
		}
	}

	// Valid human decision succeeds
	startDecide := time.Now()
	{
		r := httptest.NewRequest(http.MethodPost, "/api/approvals/"+aid+"/decide", bytes.NewReader([]byte(`{"decision":"approve"}`)))
		r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sessionToken})
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("human decide failed: %d %s", w.Code, w.Body.String())
		}
	}

	select {
	case w := <-pollDone:
		if time.Since(startDecide) > 2*time.Second {
			t.Fatalf("long poll took too long to wake: %v", time.Since(startDecide))
		}
		if w.Code != http.StatusOK {
			t.Fatalf("long poll failed: %d %s", w.Code, w.Body.String())
		}
		var body struct {
			OK       bool           `json:"ok"`
			Approval ApprovalRecord `json:"approval"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("decode poll resp: %v", err)
		}
		if body.Approval.Status != ApprovalStatusDecided || body.Approval.Decision != "approve" || body.Approval.DecidedBy != "admin" {
			t.Fatalf("unexpected polled approval: %+v", body.Approval)
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("long poll did not wake after decide")
	}

	// 5. One-way terminal state: second decide returns 409 and does NOT change decision
	{
		r := httptest.NewRequest(http.MethodPost, "/api/approvals/"+aid+"/decide", bytes.NewReader([]byte(`{"decision":"reject"}`)))
		r.Header.Set("X-Session-Token", sessionToken)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		if w.Code != http.StatusConflict {
			t.Fatalf("expected 409 on second decide, got %d %s", w.Code, w.Body.String())
		}
	}

	// 6. Concurrent consume: strictly ONCE wins (anti-replay)
	var successCount atomic.Int32
	var conflictCount atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := httptest.NewRequest(http.MethodPost, "/api/approvals/"+aid+"/consume", nil)
			r.Header.Set("Authorization", "Bearer "+pushToken)
			w := httptest.NewRecorder()
			srv.ServeHTTP(w, r)
			if w.Code == http.StatusOK {
				successCount.Add(1)
			} else if w.Code == http.StatusConflict {
				conflictCount.Add(1)
			}
		}()
	}
	wg.Wait()
	if successCount.Load() != 1 || conflictCount.Load() != 9 {
		t.Fatalf("expected strictly 1 consume win and 9 conflicts, got wins=%d conflicts=%d", successCount.Load(), conflictCount.Load())
	}

	// 7. Persistence across store reload
	reloaded, created, err := LoadOrCreateStore(store.path, "api-token-root-123")
	if err != nil || created {
		t.Fatalf("reload store failed: created=%v err=%v", created, err)
	}
	recAfter, ok, err := reloaded.GetApproval(aid)
	if err != nil || !ok {
		t.Fatalf("get reloaded approval failed: ok=%v err=%v", ok, err)
	}
	if recAfter.Status != ApprovalStatusDecided || recAfter.Decision != "approve" || !recAfter.Consumed {
		t.Fatalf("reloaded approval mismatch: %+v", recAfter)
	}
	msgs := reloaded.ListMessages()
	if len(msgs) != 1 || msgs[0].Approval == nil || !msgs[0].Approval.Consumed || msgs[0].Approval.Decision != "approve" {
		t.Fatalf("reloaded message approval view mismatch: %+v", msgs)
	}
}

func TestApprovalExpirationAndWaiterCleanup(t *testing.T) {
	store, srv, pushToken, sessionToken := setupApprovalTestServer(t)

	var clockMu sync.Mutex
	curTime := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	store.nowFunc = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}

	// Default options & TTL=180
	raw, _ := json.Marshal(map[string]any{
		"title":    "普通操作审批",
		"body":     "是否清理缓存",
		"approval": map[string]any{},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/push", bytes.NewReader(raw))
	req.Header.Set("Authorization", "Bearer "+pushToken)
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("push default approval failed: %d %s", w.Code, w.Body.String())
	}
	var pushResp PushDeliveryResult
	_ = json.Unmarshal(w.Body.Bytes(), &pushResp)
	aid := pushResp.Approval.ID
	if len(pushResp.Approval.Options) != 2 || pushResp.Approval.Options[0].ID != "approve" || pushResp.Approval.Options[0].Confirm {
		t.Fatalf("unexpected default normal approval options: %+v", pushResp.Approval.Options)
	}

	// Verify canceled long-poll cleans up waiter map
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(40 * time.Millisecond)
		cancel()
	}()
	_, _, waitErr := store.WaitApproval(ctx, aid, 20)
	if waitErr == nil {
		t.Fatalf("expected context canceled error")
	}
	store.mu.RLock()
	leftWaiters := len(store.approvalWaiters[aid])
	store.mu.RUnlock()
	if leftWaiters != 0 {
		t.Fatalf("expected waiter map cleaned up, left=%d", leftWaiters)
	}

	// Advance clock past 180s TTL
	clockMu.Lock()
	curTime = curTime.Add(181 * time.Second)
	clockMu.Unlock()

	// ListMessages immediately reflects expired status
	msgs := store.ListMessages()
	if len(msgs) != 1 || msgs[0].Approval == nil || msgs[0].Approval.Status != ApprovalStatusExpired {
		t.Fatalf("expected ListMessages to show expired approval, got %+v", msgs)
	}

	// Decide after expiration MUST fail with 409 expired
	rDecide := httptest.NewRequest(http.MethodPost, "/api/approvals/"+aid+"/decide", bytes.NewReader([]byte(`{"decision":"approve"}`)))
	rDecide.Header.Set("X-Session-Token", sessionToken)
	wDecide := httptest.NewRecorder()
	srv.ServeHTTP(wDecide, rDecide)
	if wDecide.Code != http.StatusConflict {
		t.Fatalf("expected 409 deciding expired approval, got %d %s", wDecide.Code, wDecide.Body.String())
	}

	// Consume after expiration MUST fail with 409 expired
	rConsume := httptest.NewRequest(http.MethodPost, "/api/approvals/"+aid+"/consume", nil)
	rConsume.Header.Set("Authorization", "Bearer "+pushToken)
	wConsume := httptest.NewRecorder()
	srv.ServeHTTP(wConsume, rConsume)
	if wConsume.Code != http.StatusConflict {
		t.Fatalf("expected 409 consuming expired approval, got %d %s", wConsume.Code, wConsume.Body.String())
	}
}

func TestApprovalValidationRejectsBadInput(t *testing.T) {
	_, srv, pushToken, _ := setupApprovalTestServer(t)

	badCases := []map[string]any{
		{"title": "t", "approval": map[string]any{"ttl_seconds": 5}},
		{"title": "t", "approval": map[string]any{"ttl_seconds": 9999}},
		{"title": "t", "approval": map[string]any{"risk_level": "extreme"}},
		{"title": "t", "approval": map[string]any{"options": []map[string]any{{"id": "dup", "label": "A"}, {"id": "dup", "label": "B"}}}},
		{"title": "t", "approval": map[string]any{"options": []map[string]any{{"id": "", "label": "A"}}}},
	}
	for i, payload := range badCases {
		raw, _ := json.Marshal(payload)
		r := httptest.NewRequest(http.MethodPost, "/api/push", bytes.NewReader(raw))
		r.Header.Set("Authorization", "Bearer "+pushToken)
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		if w.Code != http.StatusBadRequest {
			t.Fatalf("case %d: expected 400, got %d %s", i, w.Code, w.Body.String())
		}
	}
}
