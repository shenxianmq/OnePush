package main

import (
	"bytes"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

type mockHTTPClient struct {
	handler func(req *http.Request) (*http.Response, error)
}

func (m *mockHTTPClient) Do(req *http.Request) (*http.Response, error) {
	return m.handler(req)
}

func generateTestSubKeys(t *testing.T) (p256dh string, auth string) {
	t.Helper()
	priv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("generate p256 key: %v", err)
	}
	authBytes := make([]byte, 16)
	if _, err := rand.Read(authBytes); err != nil {
		t.Fatalf("generate auth secret: %v", err)
	}
	return base64.RawURLEncoding.EncodeToString(priv.PublicKey().Bytes()),
		base64.RawURLEncoding.EncodeToString(authBytes)
}

func TestStoreRefusesOverwriteCorruptedState(t *testing.T) {
	tmpDir := t.TempDir()
	statePath := filepath.Join(tmpDir, "state.json")
	corrupt := "{broken json"
	if err := os.WriteFile(statePath, []byte(corrupt), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, _, err := LoadOrCreateStore(statePath, ""); err == nil {
		t.Fatalf("expected error loading corrupted state file, got nil")
	}

	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != corrupt {
		t.Fatalf("corrupted state file was overwritten: got %q", string(raw))
	}
}

func TestServerEndToEndPushAndAutoCleanup(t *testing.T) {
	tmpDir := t.TempDir()
	store, created, err := LoadOrCreateStore(filepath.Join(tmpDir, "state.json"), "secret-token-123")
	if err != nil {
		t.Fatalf("load store: %v", err)
	}
	if !created {
		t.Fatalf("expected freshly created store")
	}

	sender := NewPushSender(store, "mailto:test@example.com")
	if sender.subject != "test@example.com" {
		t.Fatalf("expected mailto prefix stripped to avoid double mailto, got %q", sender.subject)
	}

	var (
		epMu              sync.Mutex
		receivedEndpoints []string
	)
	sender.httpClient = &mockHTTPClient{
		handler: func(req *http.Request) (*http.Response, error) {
			epMu.Lock()
			receivedEndpoints = append(receivedEndpoints, req.URL.String())
			epMu.Unlock()
			if req.Header.Get("Urgency") != "high" {
				t.Errorf("expected Urgency=high, got %q", req.Header.Get("Urgency"))
			}
			if !strings.HasPrefix(req.Header.Get("Authorization"), "vapid ") {
				t.Errorf("expected vapid Authorization header, got %q", req.Header.Get("Authorization"))
			}
			status := http.StatusCreated
			if strings.Contains(req.URL.String(), "expired") {
				status = http.StatusGone
			}
			return &http.Response{
				StatusCode: status,
				Body:       io.NopCloser(strings.NewReader("")),
				Header:     make(http.Header),
			}, nil
		},
	}

	srv, err := NewServer(store, sender)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	// 1. Unauthorized check
	req := httptest.NewRequest(http.MethodGet, "/api/config", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", rec.Code)
	}

	// 2. Register two subscriptions (one active, one will return 410 Gone)
	p1, a1 := generateTestSubKeys(t)
	p2, a2 := generateTestSubKeys(t)
	for _, item := range []struct {
		ep, p, a string
	}{
		{"https://web.push.apple.com/active-device", p1, a1},
		{"https://web.push.apple.com/expired-device", p2, a2},
	} {
		body, _ := json.Marshal(map[string]any{
			"endpoint": item.ep,
			"keys":     map[string]string{"p256dh": item.p, "auth": item.a},
		})
		r := httptest.NewRequest(http.MethodPost, "/api/subscribe", bytes.NewReader(body))
		r.Header.Set("Authorization", "Bearer secret-token-123")
		w := httptest.NewRecorder()
		srv.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("subscribe failed: %d %s", w.Code, w.Body.String())
		}
	}

	// 3. Send via Bark-style GET /push/<token>/<title>/<body>
	r := httptest.NewRequest(http.MethodGet, "/push/secret-token-123/%E6%B5%8B%E8%AF%95%E6%A0%87%E9%A2%98/%E4%BD%A0%E5%A5%BD%E4%B8%96%E7%95%8C?group=NAS", nil)
	w := httptest.NewRecorder()
	srv.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("quick push failed: %d %s", w.Code, w.Body.String())
	}

	var result PushDeliveryResult
	if err := json.Unmarshal(w.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if result.Total != 2 || result.Sent != 1 || result.Failed != 1 || result.Removed != 1 {
		t.Fatalf("unexpected delivery stats: %+v", result)
	}
	if result.Message.Title != "测试标题" || result.Message.Body != "你好世界" || result.Message.Group != "NAS" {
		t.Fatalf("unexpected message fields: %+v", result.Message)
	}
	if len(receivedEndpoints) != 2 {
		t.Fatalf("expected 2 outbound push calls, got %d", len(receivedEndpoints))
	}

	// 4. Verify expired subscription was pruned automatically
	if got := len(store.ListSubscriptions()); got != 1 {
		t.Fatalf("expected 1 active subscription remaining, got %d", got)
	}

	// 5. Verify SW headers have no-cache
	swReq := httptest.NewRequest(http.MethodGet, "/sw.js", nil)
	swRec := httptest.NewRecorder()
	srv.ServeHTTP(swRec, swReq)
	if swRec.Code != http.StatusOK || !strings.Contains(swRec.Header().Get("Cache-Control"), "no-cache") {
		t.Fatalf("expected /sw.js 200 with no-cache, got %d %q", swRec.Code, swRec.Header().Get("Cache-Control"))
	}

	// 6. Verify Telegram-style images, XSS filtering, channel mute & read endpoints
	imgPayload, _ := json.Marshal(map[string]any{
		"title":  "图文快报",
		"body":   "带多张图片",
		"group":  "监控",
		"images": []string{"https://example.com/a.jpg", "javascript:alert(1)", "/media/test.png"},
		"level":  "alert",
	})
	imgReq := httptest.NewRequest(http.MethodPost, "/api/push", bytes.NewReader(imgPayload))
	imgReq.Header.Set("Authorization", "Bearer secret-token-123")
	imgRec := httptest.NewRecorder()
	srv.ServeHTTP(imgRec, imgReq)
	if imgRec.Code != http.StatusOK {
		t.Fatalf("image push failed: %d %s", imgRec.Code, imgRec.Body.String())
	}
	var imgRes PushDeliveryResult
	if err := json.Unmarshal(imgRec.Body.Bytes(), &imgRes); err != nil {
		t.Fatalf("decode image push result: %v", err)
	}
	if len(imgRes.Message.Images) != 2 || imgRes.Message.Level != "alert" {
		t.Fatalf("unexpected images/level: %+v", imgRes.Message)
	}

	// Mute channel "监控" and verify push is stored but Web Push skipped
	muteReq := httptest.NewRequest(http.MethodPost, "/api/channels/mute", strings.NewReader(`{"channel":"监控","duration_hours":8}`))
	muteReq.Header.Set("Authorization", "Bearer secret-token-123")
	muteRec := httptest.NewRecorder()
	srv.ServeHTTP(muteRec, muteReq)
	if muteRec.Code != http.StatusOK {
		t.Fatalf("mute channel failed: %d %s", muteRec.Code, muteRec.Body.String())
	}

	mutedPushReq := httptest.NewRequest(http.MethodPost, "/api/push", strings.NewReader(`{"title":"静默测试","body":"不弹窗","group":"监控"}`))
	mutedPushReq.Header.Set("Authorization", "Bearer secret-token-123")
	mutedPushRec := httptest.NewRecorder()
	srv.ServeHTTP(mutedPushRec, mutedPushReq)
	var mutedRes PushDeliveryResult
	if err := json.Unmarshal(mutedPushRec.Body.Bytes(), &mutedRes); err != nil {
		t.Fatalf("decode muted result: %v", err)
	}
	if !mutedRes.SkippedMuted || mutedRes.Sent != 0 {
		t.Fatalf("expected skipped_muted=true and sent=0, got %+v", mutedRes)
	}

	// Mark channel read
	readReq := httptest.NewRequest(http.MethodPost, "/api/channels/read", strings.NewReader(`{"channel":"监控"}`))
	readReq.Header.Set("Authorization", "Bearer secret-token-123")
	readRec := httptest.NewRecorder()
	srv.ServeHTTP(readRec, readReq)
	if readRec.Code != http.StatusOK {
		t.Fatalf("mark channel read failed: %d %s", readRec.Code, readRec.Body.String())
	}

	// Upload valid minimal PNG and serve via /media/
	minimalPNG := []byte{
		0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A,
		0x00, 0x00, 0x00, 0x0D, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1F, 0x15, 0xC4,
		0x89, 0x00, 0x00, 0x00, 0x0A, 0x49, 0x44, 0x41,
		0x54, 0x78, 0x9C, 0x63, 0x00, 0x01, 0x00, 0x00,
		0x05, 0x00, 0x01, 0x0D, 0x0A, 0x2D, 0xB4, 0x00,
		0x00, 0x00, 0x00, 0x49, 0x45, 0x4E, 0x44, 0xAE,
		0x42, 0x60, 0x82,
	}
	upReq := httptest.NewRequest(http.MethodPost, "/api/upload", bytes.NewReader(minimalPNG))
	upReq.Header.Set("Authorization", "Bearer secret-token-123")
	upRec := httptest.NewRecorder()
	srv.ServeHTTP(upRec, upReq)
	if upRec.Code != http.StatusOK {
		t.Fatalf("upload failed: %d %s", upRec.Code, upRec.Body.String())
	}
	var upRes struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(upRec.Body.Bytes(), &upRes); err != nil || !strings.HasPrefix(upRes.URL, "/media/") {
		t.Fatalf("unexpected upload response: %s", upRec.Body.String())
	}
	getMediaReq := httptest.NewRequest(http.MethodGet, upRes.URL, nil)
	getMediaRec := httptest.NewRecorder()
	srv.ServeHTTP(getMediaRec, getMediaReq)
	if getMediaRec.Code != http.StatusOK || getMediaRec.Body.Len() != len(minimalPNG) {
		t.Fatalf("serve uploaded media failed: code=%d len=%d", getMediaRec.Code, getMediaRec.Body.Len())
	}

	// 7. Verify One v3 features: channel_meta partial patch, buttons/avatar XSS filter, /api/avatar PNG & dynamic manifest
	pinReq := httptest.NewRequest(http.MethodPost, "/api/channels/config", strings.NewReader(`{"channel":"MediaBot","pinned":true,"grad_index":2,"avatar_url":"/media/mediabot.png"}`))
	pinReq.Header.Set("Authorization", "Bearer secret-token-123")
	pinRec := httptest.NewRecorder()
	srv.ServeHTTP(pinRec, pinReq)
	if pinRec.Code != http.StatusOK {
		t.Fatalf("channel config failed: %d %s", pinRec.Code, pinRec.Body.String())
	}
	// Partial update of folder must preserve pinned & avatar_url
	folderReq := httptest.NewRequest(http.MethodPost, "/api/channels/config", strings.NewReader(`{"channel":"MediaBot","folder":"影音"}`))
	folderReq.Header.Set("Authorization", "Bearer secret-token-123")
	folderRec := httptest.NewRecorder()
	srv.ServeHTTP(folderRec, folderReq)
	if folderRec.Code != http.StatusOK {
		t.Fatalf("partial channel config failed: %d %s", folderRec.Code, folderRec.Body.String())
	}
	cfgs := store.GetChannelConfigs()
	if !cfgs["MediaBot"].Pinned || cfgs["MediaBot"].AvatarURL != "/media/mediabot.png" || cfgs["MediaBot"].Folder != "影音" {
		t.Fatalf("partial patch lost existing fields: %+v", cfgs["MediaBot"])
	}

	// Rich push with inline buttons & unsafe URL filtering
	richPayload, _ := json.Marshal(map[string]any{
		"title":  "沙丘 2 已入库",
		"body":   "4K REMUX 完成",
		"group":  "MediaBot",
		"avatar": "javascript:alert(1)",
		"buttons": [][]InlineButton{
			{
				{Label: "立即播放", Kind: "link", URL: "https://emby.example.com/item/1", Primary: true},
				{Label: "恶意链接", Kind: "link", URL: "javascript:evil()"},
				{Label: "复制路径", Kind: "copy", Value: "/media/dune2.mkv"},
			},
		},
	})
	richReq := httptest.NewRequest(http.MethodPost, "/api/push", bytes.NewReader(richPayload))
	richReq.Header.Set("Authorization", "Bearer secret-token-123")
	richRec := httptest.NewRecorder()
	srv.ServeHTTP(richRec, richReq)
	if richRec.Code != http.StatusOK {
		t.Fatalf("rich push failed: %d %s", richRec.Code, richRec.Body.String())
	}
	var richRes PushDeliveryResult
	if err := json.Unmarshal(richRec.Body.Bytes(), &richRes); err != nil {
		t.Fatalf("decode rich push: %v", err)
	}
	if richRes.Message.Avatar != "" {
		t.Fatalf("expected unsafe avatar stripped, got %q", richRes.Message.Avatar)
	}
	if len(richRes.Message.Buttons) != 1 || len(richRes.Message.Buttons[0]) != 2 {
		t.Fatalf("expected 2 safe buttons remaining, got %+v", richRes.Message.Buttons)
	}

	// Generated avatar PNG endpoint
	avReq := httptest.NewRequest(http.MethodGet, "/api/avatar/MediaBot.png", nil)
	avRec := httptest.NewRecorder()
	srv.ServeHTTP(avRec, avReq)
	if avRec.Code != http.StatusOK || avRec.Header().Get("Content-Type") != "image/png" || avRec.Body.Len() < 100 {
		t.Fatalf("avatar endpoint failed: code=%d ct=%q len=%d", avRec.Code, avRec.Header().Get("Content-Type"), avRec.Body.Len())
	}

	// Dynamic dual-icon manifest endpoint
	manReq := httptest.NewRequest(http.MethodGet, "/manifest.json?icon=whitepup", nil)
	manRec := httptest.NewRecorder()
	srv.ServeHTTP(manRec, manReq)
	if manRec.Code != http.StatusOK || !strings.Contains(manRec.Body.String(), "icon-whitepup-192-v3.png") || !strings.Contains(manRec.Body.String(), `"short_name":"One"`) {
		t.Fatalf("dynamic manifest failed: code=%d body=%s", manRec.Code, manRec.Body.String())
	}

	// 8. Verify Account Auth (default admin/password, permanent session, credential update, external push token lifecycle)
	// Push token alone must NOT access session-only /api/tokens
	unauthTokReq := httptest.NewRequest(http.MethodGet, "/api/tokens", nil)
	unauthTokReq.Header.Set("Authorization", "Bearer secret-token-123")
	unauthTokRec := httptest.NewRecorder()
	srv.ServeHTTP(unauthTokRec, unauthTokReq)
	if unauthTokRec.Code != http.StatusUnauthorized {
		t.Fatalf("push token should not access /api/tokens, got %d", unauthTokRec.Code)
	}

	// Login with default admin/password + permanent persist
	loginReq := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"username":"admin","password":"password","persist":"permanent"}`))
	loginRec := httptest.NewRecorder()
	srv.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("default login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	var loginRes struct {
		SessionToken string `json:"session_token"`
		Persist      string `json:"persist"`
		ExpiresAt    int64  `json:"expires_at"`
	}
	if err := json.Unmarshal(loginRec.Body.Bytes(), &loginRes); err != nil || loginRes.SessionToken == "" || loginRes.Persist != "permanent" || loginRes.ExpiresAt != 0 {
		t.Fatalf("unexpected login response: %s", loginRec.Body.String())
	}

	// Create external push token using session
	mkTokReq := httptest.NewRequest(http.MethodPost, "/api/tokens", strings.NewReader(`{"name":"MediaBot"}`))
	mkTokReq.Header.Set("X-Session-Token", loginRes.SessionToken)
	mkTokRec := httptest.NewRecorder()
	srv.ServeHTTP(mkTokRec, mkTokReq)
	if mkTokRec.Code != http.StatusOK {
		t.Fatalf("create token failed: %d %s", mkTokRec.Code, mkTokRec.Body.String())
	}
	var mkTokRes struct {
		Token PushToken `json:"token"`
	}
	if err := json.Unmarshal(mkTokRec.Body.Bytes(), &mkTokRes); err != nil || !strings.HasPrefix(mkTokRes.Token.Token, "one_") {
		t.Fatalf("unexpected created token: %s", mkTokRec.Body.String())
	}

	// Verify newly generated token works for external quick push
	extPushReq := httptest.NewRequest(http.MethodGet, "/push/"+mkTokRes.Token.Token+"/测试/外部令牌", nil)
	extPushRec := httptest.NewRecorder()
	srv.ServeHTTP(extPushRec, extPushReq)
	if extPushRec.Code != http.StatusOK {
		t.Fatalf("external push with generated token failed: %d %s", extPushRec.Code, extPushRec.Body.String())
	}

	// Revoke token and confirm push is rejected
	delTokReq := httptest.NewRequest(http.MethodDelete, "/api/tokens/"+mkTokRes.Token.ID, nil)
	delTokReq.Header.Set("X-Session-Token", loginRes.SessionToken)
	delTokRec := httptest.NewRecorder()
	srv.ServeHTTP(delTokRec, delTokReq)
	if delTokRec.Code != http.StatusOK {
		t.Fatalf("delete token failed: %d %s", delTokRec.Code, delTokRec.Body.String())
	}
	revokedReq := httptest.NewRequest(http.MethodGet, "/push/"+mkTokRes.Token.Token+"/测试/应失败", nil)
	revokedRec := httptest.NewRecorder()
	srv.ServeHTTP(revokedRec, revokedReq)
	if revokedRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 after token revoke, got %d", revokedRec.Code)
	}

	// Change username & password, ensure current session stays alive and new creds work
	chgReq := httptest.NewRequest(http.MethodPost, "/api/auth/credentials", strings.NewReader(`{"current_password":"password","new_username":"alice","new_password":"newpass99"}`))
	chgReq.Header.Set("X-Session-Token", loginRes.SessionToken)
	chgRec := httptest.NewRecorder()
	srv.ServeHTTP(chgRec, chgReq)
	if chgRec.Code != http.StatusOK {
		t.Fatalf("update credentials failed: %d %s", chgRec.Code, chgRec.Body.String())
	}
	meReq := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	meReq.Header.Set("X-Session-Token", loginRes.SessionToken)
	meRec := httptest.NewRecorder()
	srv.ServeHTTP(meRec, meReq)
	if meRec.Code != http.StatusOK || !strings.Contains(meRec.Body.String(), `"username":"alice"`) {
		t.Fatalf("current session should remain valid with updated username: %d %s", meRec.Code, meRec.Body.String())
	}
	reLoginReq := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"username":"alice","password":"newpass99","persist":"7d"}`))
	reLoginRec := httptest.NewRecorder()
	srv.ServeHTTP(reLoginRec, reLoginReq)
	if reLoginRec.Code != http.StatusOK {
		t.Fatalf("relogin with new credentials failed: %d %s", reLoginRec.Code, reLoginRec.Body.String())
	}
}

func TestLockScreenFormattingAndUnreadCount(t *testing.T) {
	// 1. Spoiler must never leak; Markdown symbols & tables must collapse to clean 2-line width
	raw := "全部核心服务在线：\n\n| 服务 | 状态 | 延迟 |\n| --- | --- | --- |\n| Gateway | **正常** | `4.1ms` |\n密钥：||SECRET-9981||\n```bash\necho hi\n```"
	out := formatLockScreenBody(raw, 2)
	if strings.Contains(out, "SECRET-9981") || strings.Contains(out, "||") || strings.Contains(out, "**") || strings.Contains(out, "`") || strings.Contains(out, "| ---") {
		t.Fatalf("raw markdown or spoiler leaked into lock screen body: %q", out)
	}
	if !strings.HasPrefix(out, "[2图] ") {
		t.Fatalf("expected [2图] prefix, got: %q", out)
	}
	cols := 0
	for _, r := range out {
		cols += displayWidth(r)
	}
	if cols > 74 {
		t.Fatalf("expected display width <= 74 cols for uniform 2-line card, got %d: %q", cols, out)
	}

	// 2. Spoiler-only privacy check
	otpOut := formatLockScreenBody("您的验证码为 `582941`\nIP：||198.51.100.10||", 0)
	if !strings.Contains(otpOut, "582941") || strings.Contains(otpOut, "198.51.100") || !strings.Contains(otpOut, "••••") {
		t.Fatalf("unexpected OTP lock screen body: %q", otpOut)
	}

	// 3. UnreadCount excludes muted channels & read messages
	tmp := t.TempDir()
	st, _, err := LoadOrCreateStore(filepath.Join(tmp, "state.json"), "tok")
	if err != nil {
		t.Fatalf("store init: %v", err)
	}
	_, _ = st.AddMessage(NewMessageInput{Group: "A", Title: "m1"})
	_, _ = st.AddMessage(NewMessageInput{Group: "A", Title: "m2"})
	_, _ = st.AddMessage(NewMessageInput{Group: "B", Title: "m3"})
	if got := st.UnreadCount(); got != 3 {
		t.Fatalf("expected 3 unread, got %d", got)
	}
	_, _ = st.SetChannelMute("B", 0)
	if got := st.UnreadCount(); got != 2 {
		t.Fatalf("expected 2 unread after muting B, got %d", got)
	}
}

func TestChannelIdentityAliasFoldersAndTokenFallback(t *testing.T) {
	tmp := t.TempDir()
	st, _, err := LoadOrCreateStore(filepath.Join(tmp, "state.json"), "legacy-tok")
	if err != nil {
		t.Fatalf("load store: %v", err)
	}
	srv, err := NewServer(st, NewPushSender(st, "test@example.com"))
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	// Login to get session token
	loginReq := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"username":"admin","password":"password"}`))
	loginRec := httptest.NewRecorder()
	srv.ServeHTTP(loginRec, loginReq)
	var loginRes struct {
		SessionToken string `json:"session_token"`
	}
	_ = json.Unmarshal(loginRec.Body.Bytes(), &loginRes)
	sess := loginRes.SessionToken

	// 1. Create named push token "MediaBot" and push WITHOUT channel_id -> falls back to token name "MediaBot"
	mkReq := httptest.NewRequest(http.MethodPost, "/api/tokens", strings.NewReader(`{"name":"MediaBot"}`))
	mkReq.Header.Set("X-Session-Token", sess)
	mkRec := httptest.NewRecorder()
	srv.ServeHTTP(mkRec, mkReq)
	var mkRes struct {
		Token PushToken `json:"token"`
	}
	_ = json.Unmarshal(mkRec.Body.Bytes(), &mkRes)

	p1 := httptest.NewRequest(http.MethodPost, "/api/push", strings.NewReader(`{"title":"刮削完成","body":"新增 3 部"}`))
	p1.Header.Set("Authorization", "Bearer "+mkRes.Token.Token)
	p1Rec := httptest.NewRecorder()
	srv.ServeHTTP(p1Rec, p1)
	if p1Rec.Code != http.StatusOK || !strings.Contains(p1Rec.Body.String(), `"group":"MediaBot"`) {
		t.Fatalf("expected token name fallback to MediaBot, got %d %s", p1Rec.Code, p1Rec.Body.String())
	}

	// 2. Push with explicit sender-defined channel_id, then rename display_name without changing channel_id
	p2 := httptest.NewRequest(http.MethodPost, "/api/push", strings.NewReader(`{"channel_id":"nas_cron_01","title":"备份完成"}`))
	p2.Header.Set("Authorization", "Bearer "+mkRes.Token.Token)
	p2Rec := httptest.NewRecorder()
	srv.ServeHTTP(p2Rec, p2)
	if p2Rec.Code != http.StatusOK || !strings.Contains(p2Rec.Body.String(), `"group":"nas_cron_01"`) {
		t.Fatalf("expected channel_id nas_cron_01, got %d %s", p2Rec.Code, p2Rec.Body.String())
	}
	renCh := httptest.NewRequest(http.MethodPost, "/api/channels/config", strings.NewReader(`{"channel":"nas_cron_01","display_name":"定时备份"}`))
	renCh.Header.Set("X-Session-Token", sess)
	renChRec := httptest.NewRecorder()
	srv.ServeHTTP(renChRec, renCh)
	if renChRec.Code != http.StatusOK || st.ResolveChannelDisplayName("nas_cron_01") != "定时备份" {
		t.Fatalf("channel rename failed: %d %s", renChRec.Code, renChRec.Body.String())
	}

	// 3. Create custom folder, assign channel, rename folder, delete folder
	cfReq := httptest.NewRequest(http.MethodPost, "/api/folders", strings.NewReader(`{"name":"运维"}`))
	cfReq.Header.Set("X-Session-Token", sess)
	cfRec := httptest.NewRecorder()
	srv.ServeHTTP(cfRec, cfReq)
	if cfRec.Code != http.StatusOK {
		t.Fatalf("create folder failed: %d %s", cfRec.Code, cfRec.Body.String())
	}
	assignReq := httptest.NewRequest(http.MethodPost, "/api/channels/config", strings.NewReader(`{"channel":"nas_cron_01","folder":"运维"}`))
	assignReq.Header.Set("X-Session-Token", sess)
	assignRec := httptest.NewRecorder()
	srv.ServeHTTP(assignRec, assignReq)
	if assignRec.Code != http.StatusOK {
		t.Fatalf("assign folder failed: %d %s", assignRec.Code, assignRec.Body.String())
	}
	rfReq := httptest.NewRequest(http.MethodPut, "/api/folders", strings.NewReader(`{"old_name":"运维","new_name":"服务器"}`))
	rfReq.Header.Set("X-Session-Token", sess)
	rfRec := httptest.NewRecorder()
	srv.ServeHTTP(rfRec, rfReq)
	if rfRec.Code != http.StatusOK || st.GetChannelConfigs()["nas_cron_01"].Folder != "服务器" {
		t.Fatalf("rename folder did not migrate channel: %d %s", rfRec.Code, rfRec.Body.String())
	}
	dfReq := httptest.NewRequest(http.MethodDelete, "/api/folders/"+url.PathEscape("服务器"), nil)
	dfReq.Header.Set("X-Session-Token", sess)
	dfRec := httptest.NewRecorder()
	srv.ServeHTTP(dfRec, dfReq)
	if dfRec.Code != http.StatusOK || st.GetChannelConfigs()["nas_cron_01"].Folder != "" || st.ResolveChannelDisplayName("nas_cron_01") != "定时备份" {
		t.Fatalf("delete folder should clear folder but keep display_name: %d %s", dfRec.Code, dfRec.Body.String())
	}

	// 4. Clear single channel messages leaves other channels intact
	clrReq := httptest.NewRequest(http.MethodDelete, "/api/messages?channel="+url.QueryEscape("nas_cron_01"), nil)
	clrReq.Header.Set("X-Session-Token", sess)
	clrRec := httptest.NewRecorder()
	srv.ServeHTTP(clrRec, clrReq)
	if clrRec.Code != http.StatusOK || len(st.ListMessages()) != 1 || st.ListMessages()[0].Group != "MediaBot" {
		t.Fatalf("expected only MediaBot message remaining after channel clear: %d %s msgs=%+v", clrRec.Code, clrRec.Body.String(), st.ListMessages())
	}
}
