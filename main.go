package main

import (
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

//go:embed web/*
var webAssets embed.FS

type Server struct {
	store              *Store
	sender             *PushSender
	mediaDir           string
	mux                *http.ServeMux
	loginLimiter       *loginRateLimiter
	pbkdf2Sem          chan struct{}
	authAcquireTimeout time.Duration
	trustedProxies     []netip.Prefix
}

func parseTrustedProxies(raw string) []netip.Prefix {
	prefixes := []netip.Prefix{
		netip.MustParsePrefix("127.0.0.0/8"),
		netip.MustParsePrefix("::1/128"),
	}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if p, err := netip.ParsePrefix(part); err == nil {
			prefixes = append(prefixes, p.Masked())
			continue
		}
		if addr, err := netip.ParseAddr(part); err == nil {
			addr = addr.Unmap()
			prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
		}
	}
	return prefixes
}

func NewServer(store *Store, sender *PushSender) (*Server, error) {
	subFS, err := fs.Sub(webAssets, "web")
	if err != nil {
		return nil, err
	}

	mediaDir := filepath.Join(filepath.Dir(store.path), "media")
	s := &Server{
		store:              store,
		sender:             sender,
		mediaDir:           mediaDir,
		mux:                http.NewServeMux(),
		loginLimiter:       newLoginRateLimiter(),
		pbkdf2Sem:          make(chan struct{}, pbkdf2ConcurrencyLimit()),
		authAcquireTimeout: 200 * time.Millisecond,
		trustedProxies:     parseTrustedProxies(os.Getenv("TRUSTED_PROXIES")),
	}

	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true})
	})

	// Account & Session Auth (human login)
	s.mux.HandleFunc("POST /api/auth/login", s.handleAuthLogin)
	s.mux.HandleFunc("POST /api/auth/logout", s.handleAuthLogout)
	s.mux.HandleFunc("GET /api/auth/me", s.withSession(s.handleAuthMe))
	s.mux.HandleFunc("POST /api/auth/credentials", s.withSession(s.handleUpdateCredentials))

	// External Tool Push Tokens (session-only management)
	s.mux.HandleFunc("GET /api/tokens", s.withSession(s.handleListTokens))
	s.mux.HandleFunc("POST /api/tokens", s.withSession(s.handleCreateToken))
	s.mux.HandleFunc("DELETE /api/tokens/{id}", s.withSession(s.handleDeleteToken))

	s.mux.HandleFunc("GET /api/config", s.withAuth(s.handleConfig))
	s.mux.HandleFunc("POST /api/subscribe", s.withAuth(s.handleSubscribe))
	s.mux.HandleFunc("DELETE /api/subscribe", s.withAuth(s.handleUnsubscribe))
	s.mux.HandleFunc("GET /api/messages", s.withAuth(s.handleListMessages))
	s.mux.HandleFunc("DELETE /api/messages", s.withAuth(s.handleClearMessages))
	s.mux.HandleFunc("DELETE /api/messages/{id}", s.withAuth(s.handleDeleteMessage))
	s.mux.HandleFunc("POST /api/messages/{id}/read", s.withAuth(s.handleMarkMessageRead))
	s.mux.HandleFunc("POST /api/channels/mute", s.withAuth(s.handleChannelMute))
	s.mux.HandleFunc("POST /api/channels/read", s.withAuth(s.handleChannelRead))
	s.mux.HandleFunc("POST /api/channels/config", s.withAuth(s.handleChannelConfig))
	s.mux.HandleFunc("POST /api/folders", s.withSession(s.handleCreateFolder))
	s.mux.HandleFunc("PUT /api/folders", s.withSession(s.handleRenameFolder))
	s.mux.HandleFunc("DELETE /api/folders/{name}", s.withSession(s.handleDeleteFolder))
	s.mux.HandleFunc("POST /api/upload", s.withAuth(s.handleUploadMedia))
	s.mux.HandleFunc("POST /api/push", s.withAuth(s.handleJSONPush))
	s.mux.HandleFunc("GET /media/{name}", s.handleServeMedia)
	s.mux.HandleFunc("GET /api/avatar/{name}", s.handleChannelAvatar)
	s.mux.HandleFunc("GET /manifest.json", s.handleManifest)

	// Bark-style quick push routes:
	//   GET/POST /push/<token>/<title>
	//   GET/POST /push/<token>/<title>/<body...>
	s.mux.HandleFunc("/push/", s.handleQuickPush)

	fileServer := http.FileServer(http.FS(subFS))
	indexRaw, _ := fs.ReadFile(subFS, "index.html")
	s.mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" || r.URL.Path == "/index.html" {
			w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			html := string(indexRaw)
			if strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("icon")), "whitepup") {
				html = strings.ReplaceAll(html, "icon-fatpup-180-v3.png", "icon-whitepup-180-v3.png")
				html = strings.ReplaceAll(html, "icon-fatpup-64-v3.png", "icon-whitepup-64-v3.png")
				html = strings.ReplaceAll(html, "/manifest.json", "/manifest.json?icon=whitepup")
			}
			_, _ = io.WriteString(w, html)
			return
		}
		switch r.URL.Path {
		case "/sw.js", "/app.js":
			w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
		}
		fileServer.ServeHTTP(w, r)
	})

	return s, nil
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	if r.Method == http.MethodPost && r.URL.Path == "/api/upload" {
		_ = rc.SetReadDeadline(time.Now().Add(60 * time.Second))
		_ = rc.SetWriteDeadline(time.Now().Add(60 * time.Second))
	} else if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions {
		_ = rc.SetReadDeadline(time.Now().Add(15 * time.Second))
	}
	s.mux.ServeHTTP(w, r)
}

const sessionCookieName = "one_session"

func (s *Server) extractSessionToken(r *http.Request) string {
	if c, err := r.Cookie(sessionCookieName); err == nil && strings.TrimSpace(c.Value) != "" {
		return strings.TrimSpace(c.Value)
	}
	if tok := strings.TrimSpace(r.Header.Get("X-Session-Token")); tok != "" {
		return tok
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	return ""
}

func (s *Server) isValidToken(candidate string) bool {
	if candidate == "" {
		return false
	}
	if _, ok := s.store.ValidateSession(candidate); ok {
		return true
	}
	if s.store.ValidatePushToken(candidate) {
		return true
	}
	expected := s.store.APIToken()
	if expected == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(candidate), []byte(expected)) == 1
}

func (s *Server) extractToken(r *http.Request) string {
	if c, err := r.Cookie(sessionCookieName); err == nil && strings.TrimSpace(c.Value) != "" {
		return strings.TrimSpace(c.Value)
	}
	if tok := strings.TrimSpace(r.Header.Get("X-Session-Token")); tok != "" {
		return tok
	}
	auth := strings.TrimSpace(r.Header.Get("Authorization"))
	if strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		return strings.TrimSpace(auth[7:])
	}
	if tok := strings.TrimSpace(r.Header.Get("X-Push-Token")); tok != "" {
		return tok
	}
	return strings.TrimSpace(r.URL.Query().Get("token"))
}

func (s *Server) withSession(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok := s.extractSessionToken(r)
		if _, ok := s.store.ValidateSession(tok); !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "login required"})
			return
		}
		next(w, r)
	}
}

func (s *Server) withAuth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !s.isValidToken(s.extractToken(r)) {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "unauthorized"})
			return
		}
		next(w, r)
	}
}

func isHTTPSRequest(r *http.Request) bool {
	if r.TLS != nil {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https")
}

func setSessionCookie(w http.ResponseWriter, r *http.Request, sess AuthSession) {
	maxAge := 0
	switch sess.Persist {
	case "permanent":
		maxAge = 10 * 365 * 24 * 3600
	case "30d":
		maxAge = 30 * 24 * 3600
	case "7d":
		maxAge = 7 * 24 * 3600
	case "session":
		maxAge = 0
	}
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    sess.Token,
		Path:     "/",
		HttpOnly: true,
		Secure:   isHTTPSRequest(r),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
	})
}

func clearSessionCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{
		Name:     sessionCookieName,
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   isHTTPSRequest(r),
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
}

func (s *Server) isTrustedProxy(addr netip.Addr) bool {
	addr = addr.Unmap()
	for _, p := range s.trustedProxies {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}

func (s *Server) clientIP(r *http.Request) string {
	host := strings.TrimSpace(r.RemoteAddr)
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	peerAddr, err := netip.ParseAddr(host)
	if err != nil {
		if host == "" {
			return "unknown"
		}
		return host
	}
	peerAddr = peerAddr.Unmap()
	if s.isTrustedProxy(peerAddr) {
		if xffLines := r.Header.Values("X-Forwarded-For"); len(xffLines) > 0 {
			var parts []string
			for _, line := range xffLines {
				for _, seg := range strings.Split(line, ",") {
					if trimmed := strings.TrimSpace(seg); trimmed != "" {
						parts = append(parts, trimmed)
					}
				}
			}
			for i := len(parts) - 1; i >= 0; i-- {
				cand, cerr := netip.ParseAddr(parts[i])
				if cerr != nil {
					break
				}
				cand = cand.Unmap()
				if !s.isTrustedProxy(cand) {
					return cand.String()
				}
			}
		}
	}
	return peerAddr.String()
}

func (s *Server) acquirePBKDF2Slot(w http.ResponseWriter, r *http.Request) (func(), bool) {
	timer := time.NewTimer(s.authAcquireTimeout)
	select {
	case s.pbkdf2Sem <- struct{}{}:
		timer.Stop()
		return func() { <-s.pbkdf2Sem }, true
	case <-r.Context().Done():
		timer.Stop()
		return nil, false
	case <-timer.C:
		w.Header().Set("Retry-After", "1")
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "登录服务繁忙，请稍后再试"})
		return nil, false
	}
}

func (s *Server) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	ip := s.clientIP(r)
	if ok, retryAfter := s.loginLimiter.Allow(ip); !ok {
		secs := int(retryAfter.Seconds())
		if secs < 1 {
			secs = 1
		}
		w.Header().Set("Retry-After", strconv.Itoa(secs))
		writeJSON(w, http.StatusTooManyRequests, map[string]any{"error": "登录尝试过于频繁，请稍后再试"})
		return
	}

	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Persist  string `json:"persist"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8*1024)).Decode(&req); err != nil {
		s.loginLimiter.RecordFailure(ip)
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}

	release, ok := s.acquirePBKDF2Slot(w, r)
	if !ok {
		return
	}
	defer release()

	sess, err := s.store.Authenticate(req.Username, req.Password, req.Persist, r.UserAgent())
	if err != nil {
		s.loginLimiter.RecordFailure(ip)
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": err.Error()})
		return
	}
	s.loginLimiter.Reset(ip)
	setSessionCookie(w, r, sess)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"username":      sess.Username,
		"persist":       sess.Persist,
		"expires_at":    sess.ExpiresAt,
		"session_token": sess.Token,
	})
}

func (s *Server) handleAuthLogout(w http.ResponseWriter, r *http.Request) {
	tok := s.extractSessionToken(r)
	if tok != "" {
		if err := s.store.RevokeSession(tok); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
	}
	clearSessionCookie(w, r)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func (s *Server) handleAuthMe(w http.ResponseWriter, r *http.Request) {
	tok := s.extractSessionToken(r)
	sess, _ := s.store.ValidateSession(tok)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":         true,
		"username":   s.store.AuthUsername(),
		"persist":    sess.Persist,
		"expires_at": sess.ExpiresAt,
	})
}

func (s *Server) handleUpdateCredentials(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CurrentPassword string `json:"current_password"`
		NewUsername     string `json:"new_username"`
		NewPassword     string `json:"new_password"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	curTok := s.extractSessionToken(r)
	release, ok := s.acquirePBKDF2Slot(w, r)
	if !ok {
		return
	}
	defer release()

	uname, err := s.store.UpdateCredentials(req.CurrentPassword, req.NewUsername, req.NewPassword, curTok)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "username": uname})
}

func (s *Server) handleListTokens(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"tokens": s.store.ListPushTokens(),
	})
}

func (s *Server) handleCreateToken(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4*1024)).Decode(&req); err != nil && !errors.Is(err, io.EOF) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	item, err := s.store.CreatePushToken(req.Name)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":     true,
		"token":  item,
		"tokens": s.store.ListPushTokens(),
	})
}

func (s *Server) handleDeleteToken(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	removed, err := s.store.DeletePushToken(id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":      true,
		"removed": removed,
		"tokens":  s.store.ListPushTokens(),
	})
}

func (s *Server) handleConfig(w http.ResponseWriter, r *http.Request) {
	pubKey, _ := s.store.VAPIDKeys()
	subs := s.store.ListSubscriptions()
	writeJSON(w, http.StatusOK, map[string]any{
		"vapid_public_key":    pubKey,
		"subscriptions_count": len(subs),
		"username":            s.store.AuthUsername(),
	})
}

func (s *Server) handleSubscribe(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Endpoint string `json:"endpoint"`
		Keys     struct {
			P256dh string `json:"p256dh"`
			Auth   string `json:"auth"`
		} `json:"keys"`
		Label string `json:"label"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	count, err := s.store.UpsertSubscription(DeviceSubscription{
		Endpoint:  req.Endpoint,
		P256dh:    req.Keys.P256dh,
		Auth:      req.Keys.Auth,
		Label:     strings.TrimSpace(req.Label),
		UserAgent: r.UserAgent(),
	})
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                  true,
		"subscriptions_count": count,
	})
}

func (s *Server) handleUnsubscribe(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Endpoint string `json:"endpoint"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	removed, err := s.store.RemoveSubscription(req.Endpoint)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":                  true,
		"removed":             removed,
		"subscriptions_count": len(s.store.ListSubscriptions()),
	})
}

func (s *Server) handleListMessages(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"messages":       s.store.ListMessages(),
		"muted_channels": s.store.ActiveMutedChannels(),
		"channel_meta":   s.store.GetChannelConfigs(),
		"folders":        s.store.ListFolders(),
	})
}

func (s *Server) handleManifest(w http.ResponseWriter, r *http.Request) {
	iconKey := "fatpup"
	if strings.EqualFold(strings.TrimSpace(r.URL.Query().Get("icon")), "whitepup") {
		iconKey = "whitepup"
	}
	startURL := "/"
	if iconKey == "whitepup" {
		startURL = "/?icon=whitepup"
	}
	w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
	w.Header().Set("Content-Type", "application/manifest+json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"name":             "One",
		"short_name":       "One",
		"description":      "One — 自建分频道极速推送中心",
		"start_url":        startURL,
		"scope":            "/",
		"display":          "standalone",
		"orientation":      "portrait",
		"background_color": "#000000",
		"theme_color":      "#000000",
		"icons": []map[string]string{
			{
				"src":     "/icon-" + iconKey + "-192-v3.png",
				"sizes":   "192x192",
				"type":    "image/png",
				"purpose": "any maskable",
			},
			{
				"src":     "/icon-" + iconKey + "-512-v3.png",
				"sizes":   "512x512",
				"type":    "image/png",
				"purpose": "any maskable",
			},
		},
	})
}

func (s *Server) handleChannelConfig(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Channel     string  `json:"channel"`
		DisplayName *string `json:"display_name"`
		AvatarURL   *string `json:"avatar_url"`
		GradIndex   *int    `json:"grad_index"`
		Pinned      *bool   `json:"pinned"`
		Folder      *string `json:"folder"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	meta, err := s.store.UpdateChannelConfig(req.Channel, ChannelConfigPatch{
		DisplayName: req.DisplayName,
		AvatarURL:   req.AvatarURL,
		GradIndex:   req.GradIndex,
		Pinned:      req.Pinned,
		Folder:      req.Folder,
	})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":           true,
		"channel_meta": meta,
		"folders":      s.store.ListFolders(),
	})
}

func (s *Server) handleCreateFolder(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	folders, err := s.store.CreateFolder(req.Name)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "folders": folders})
}

func (s *Server) handleRenameFolder(w http.ResponseWriter, r *http.Request) {
	var req struct {
		OldName string `json:"old_name"`
		NewName string `json:"new_name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	folders, meta, err := s.store.RenameFolder(req.OldName, req.NewName)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "folders": folders, "channel_meta": meta})
}

func (s *Server) handleDeleteFolder(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PathValue("name"))
	if decoded, err := url.PathUnescape(name); err == nil {
		name = decoded
	}
	folders, meta, err := s.store.DeleteFolder(name)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "folders": folders, "channel_meta": meta})
}

func (s *Server) handleMarkMessageRead(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	changed, err := s.store.MarkMessageRead(id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "changed": changed})
}

func (s *Server) handleChannelMute(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Channel       string `json:"channel"`
		DurationHours int    `json:"duration_hours"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	muted, err := s.store.SetChannelMute(req.Channel, req.DurationHours)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "muted_channels": muted})
}

func (s *Server) handleChannelRead(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Channel string `json:"channel"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	changed, err := s.store.MarkChannelRead(req.Channel)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "changed": changed})
}

func (s *Server) handleUploadMedia(w http.ResponseWriter, r *http.Request) {
	const maxBytes = 8 << 20
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes+4096)

	var raw []byte
	var err error
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.Contains(ct, "multipart/form-data") {
		if err := r.ParseMultipartForm(maxBytes); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid multipart upload"})
			return
		}
		file, _, ferr := r.FormFile("file")
		if ferr != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "missing file field"})
			return
		}
		defer file.Close()
		raw, err = io.ReadAll(io.LimitReader(file, maxBytes+1))
	} else {
		raw, err = io.ReadAll(io.LimitReader(r.Body, maxBytes+1))
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "read image failed"})
		return
	}
	if len(raw) == 0 || len(raw) > maxBytes {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "image must be between 1B and 8MB"})
		return
	}

	mime := http.DetectContentType(raw)
	ext := ""
	switch mime {
	case "image/png":
		ext = ".png"
	case "image/jpeg":
		ext = ".jpg"
	case "image/webp":
		ext = ".webp"
	case "image/gif":
		ext = ".gif"
	default:
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "unsupported image type: " + mime})
		return
	}

	if err := os.MkdirAll(s.mediaDir, 0o700); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "create media dir failed"})
		return
	}
	name, err := randomHex(16)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "generate id failed"})
		return
	}
	filename := name + ext
	dst := filepath.Join(s.mediaDir, filename)
	if err := os.WriteFile(dst, raw, 0o600); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": "save image failed"})
		return
	}
	s.pruneOldMedia(120)

	writeJSON(w, http.StatusOK, map[string]any{
		"ok":   true,
		"url":  "/media/" + filename,
		"mime": mime,
		"size": len(raw),
	})
}

func (s *Server) pruneOldMedia(maxFiles int) {
	entries, err := os.ReadDir(s.mediaDir)
	if err != nil || len(entries) <= maxFiles {
		return
	}
	protected := map[string]struct{}{}
	for _, cfg := range s.store.GetChannelConfigs() {
		if strings.HasPrefix(cfg.AvatarURL, "/media/") {
			protected[filepath.Base(cfg.AvatarURL)] = struct{}{}
		}
	}
	type fileAge struct {
		name string
		mod  time.Time
	}
	items := make([]fileAge, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if strings.HasPrefix(name, "avatar_") {
			continue
		}
		if _, keep := protected[name]; keep {
			continue
		}
		info, ierr := e.Info()
		if ierr != nil {
			continue
		}
		items = append(items, fileAge{name: name, mod: info.ModTime()})
	}
	if len(items) <= maxFiles {
		return
	}
	sort.Slice(items, func(i, j int) bool { return items[i].mod.After(items[j].mod) })
	for _, old := range items[maxFiles:] {
		_ = os.Remove(filepath.Join(s.mediaDir, old.name))
	}
}

func (s *Server) handleServeMedia(w http.ResponseWriter, r *http.Request) {
	name := filepath.Base(strings.TrimSpace(r.PathValue("name")))
	if name == "" || name == "." || name == "/" || strings.Contains(name, "..") {
		http.NotFound(w, r)
		return
	}
	full := filepath.Join(s.mediaDir, name)
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	http.ServeFile(w, r, full)
}

func (s *Server) handleDeleteMessage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	removed, err := s.store.DeleteMessage(id)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": removed})
}

func (s *Server) handleClearMessages(w http.ResponseWriter, r *http.Request) {
	if ch := strings.TrimSpace(r.URL.Query().Get("channel")); ch != "" {
		removed, err := s.store.ClearChannelMessages(ch)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "removed": removed})
		return
	}
	if err := s.store.ClearMessages(); err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}

func collectImages(single string, many []string) []string {
	out := make([]string, 0, len(many)+1)
	seen := make(map[string]struct{})
	add := func(raw string) {
		for _, part := range strings.Split(raw, ",") {
			u := strings.TrimSpace(part)
			if u == "" {
				continue
			}
			if _, ok := seen[u]; ok {
				continue
			}
			seen[u] = struct{}{}
			out = append(out, u)
		}
	}
	if single != "" {
		add(single)
	}
	for _, item := range many {
		u := strings.TrimSpace(item)
		if u == "" {
			continue
		}
		if _, ok := seen[u]; ok {
			continue
		}
		seen[u] = struct{}{}
		out = append(out, u)
	}
	return out
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func (s *Server) handleJSONPush(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Title     string           `json:"title"`
		Body      string           `json:"body"`
		ChannelID string           `json:"channel_id"`
		Channel   string           `json:"channel"`
		Group     string           `json:"group"`
		URL       string           `json:"url"`
		Image     string           `json:"image"`
		Images    []string         `json:"images"`
		Avatar    string           `json:"avatar"`
		Icon      string           `json:"icon"`
		Buttons   [][]InlineButton `json:"buttons"`
		KV        [][2]string      `json:"kv"`
		Folder    string           `json:"folder"`
		Level     string           `json:"level"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}
	imgs := collectImages(req.Image, req.Images)
	if strings.TrimSpace(req.Title) == "" && strings.TrimSpace(req.Body) == "" && len(imgs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "title, body, or image is required"})
		return
	}
	chID := firstNonEmpty(req.ChannelID, req.Channel, req.Group)
	if chID == "" {
		chID = s.store.LookupPushTokenName(s.extractToken(r))
	}
	avatar := strings.TrimSpace(req.Avatar)
	if avatar == "" {
		avatar = strings.TrimSpace(req.Icon)
	}
	s.dispatchPush(w, r, NewMessageInput{
		Title:   req.Title,
		Body:    req.Body,
		Group:   chID,
		URL:     req.URL,
		Images:  imgs,
		Avatar:  avatar,
		Buttons: req.Buttons,
		KV:      req.KV,
		Folder:  req.Folder,
		Level:   req.Level,
	})
}

func (s *Server) handleQuickPush(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	// Path format: /push/<token>[/<title>[/<body...>]]
	rawPath := strings.TrimPrefix(r.URL.EscapedPath(), "/push/")
	parts := strings.SplitN(rawPath, "/", 3)
	if len(parts) == 0 || parts[0] == "" {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "missing token"})
		return
	}
	token, err := url.PathUnescape(parts[0])
	if err != nil || !s.isValidToken(token) {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid token"})
		return
	}

	var title, body string
	if len(parts) >= 2 {
		title, _ = url.PathUnescape(parts[1])
	}
	if len(parts) == 3 {
		body, _ = url.PathUnescape(parts[2])
	}

	q := r.URL.Query()
	if qTitle := q.Get("title"); qTitle != "" {
		title = qTitle
	}
	if qBody := q.Get("body"); qBody != "" {
		body = qBody
	}
	group := firstNonEmpty(q.Get("channel_id"), q.Get("channel"), q.Get("group"))
	targetURL := q.Get("url")
	level := q.Get("level")
	avatar := strings.TrimSpace(q.Get("avatar"))
	if avatar == "" {
		avatar = strings.TrimSpace(q.Get("icon"))
	}
	folder := strings.TrimSpace(q.Get("folder"))
	imgs := collectImages(q.Get("image"), q["images"])
	var buttons [][]InlineButton
	var kv [][2]string

	// Also allow JSON body on POST /push/<token>
	if r.Method == http.MethodPost && strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		var payload struct {
			Title     string           `json:"title"`
			Body      string           `json:"body"`
			ChannelID string           `json:"channel_id"`
			Channel   string           `json:"channel"`
			Group     string           `json:"group"`
			URL       string           `json:"url"`
			Image     string           `json:"image"`
			Images    []string         `json:"images"`
			Avatar    string           `json:"avatar"`
			Icon      string           `json:"icon"`
			Buttons   [][]InlineButton `json:"buttons"`
			KV        [][2]string      `json:"kv"`
			Folder    string           `json:"folder"`
			Level     string           `json:"level"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(&payload); err == nil {
			if payload.Title != "" {
				title = payload.Title
			}
			if payload.Body != "" {
				body = payload.Body
			}
			if ch := firstNonEmpty(payload.ChannelID, payload.Channel, payload.Group); ch != "" {
				group = ch
			}
			if payload.URL != "" {
				targetURL = payload.URL
			}
			if payload.Level != "" {
				level = payload.Level
			}
			if payload.Avatar != "" {
				avatar = payload.Avatar
			} else if payload.Icon != "" {
				avatar = payload.Icon
			}
			if payload.Folder != "" {
				folder = payload.Folder
			}
			if len(payload.Buttons) > 0 {
				buttons = payload.Buttons
			}
			if len(payload.KV) > 0 {
				kv = payload.KV
			}
			if payload.Image != "" || len(payload.Images) > 0 {
				imgs = collectImages(payload.Image, payload.Images)
			}
		}
	}

	if group == "" {
		group = s.store.LookupPushTokenName(token)
	}
	if strings.TrimSpace(title) != "" && strings.TrimSpace(body) == "" && len(imgs) == 0 {
		// /push/<token>/<single-text> treats single segment as body with default title.
		body = title
		title = "One 通知"
	}
	if strings.TrimSpace(title) == "" && strings.TrimSpace(body) == "" && len(imgs) == 0 {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "title, body, or image is required"})
		return
	}

	s.dispatchPush(w, r, NewMessageInput{
		Title:   title,
		Body:    body,
		Group:   group,
		URL:     targetURL,
		Images:  imgs,
		Avatar:  avatar,
		Buttons: buttons,
		KV:      kv,
		Folder:  folder,
		Level:   level,
	})
}

func (s *Server) dispatchPush(w http.ResponseWriter, r *http.Request, in NewMessageInput) {
	msg, err := s.store.AddMessage(in)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if s.store.IsChannelMuted(msg.Group) {
		writeJSON(w, http.StatusOK, PushDeliveryResult{
			Message:      msg,
			SkippedMuted: true,
		})
		return
	}
	res := s.sender.Broadcast(r.Context(), msg)
	writeJSON(w, http.StatusOK, res)
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func newHTTPServer(addr string, handler http.Handler) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
}

func main() {
	addr := envOr("LISTEN_ADDR", ":8787")
	dataDir := envOr("DATA_DIR", "./data")
	statePath := filepath.Join(dataDir, "state.json")
	envToken := os.Getenv("PUSH_TOKEN")
	subject := envOr("PUSH_SUBJECT", "push@simplepush.local")

	store, created, err := LoadOrCreateStore(statePath, envToken)
	if err != nil {
		log.Fatalf("load state failed: %v", err)
	}
	if created {
		log.Printf("initialized new state at %s (VAPID keys & API token generated)", statePath)
	}

	sender := NewPushSender(store, subject)
	srvHandler, err := NewServer(store, sender)
	if err != nil {
		log.Fatalf("init server failed: %v", err)
	}

	httpServer := newHTTPServer(addr, srvHandler)
	baseCtx, baseCancel := context.WithCancel(context.Background())
	defer baseCancel()
	httpServer.BaseContext = func(net.Listener) context.Context { return baseCtx }

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go func() {
		log.Printf("OnePush listening on %s (data: %s)", addr, statePath)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("http server error: %v", err)
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		log.Printf("http server shutdown error: %v", err)
		baseCancel()
		_ = httpServer.Close()
	}
	drainCtx, drainCancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer drainCancel()
	sender.Close(drainCtx)
	if err := store.Close(); err != nil {
		log.Printf("flush state on shutdown failed: %v", err)
	}
}
