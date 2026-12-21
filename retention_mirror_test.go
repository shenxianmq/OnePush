package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestPerChannelRetentionCapPreservesOtherChannels(t *testing.T) {
	tmpDir := t.TempDir()
	store, _, err := LoadOrCreateStore(filepath.Join(tmpDir, "state.json"), "tok-cap")
	if err != nil {
		t.Fatalf("load store: %v", err)
	}

	for i := 0; i < 3; i++ {
		if _, err := store.AddMessage(NewMessageInput{
			Title: fmt.Sprintf("shenfu-%d", i),
			Body:  "important",
			Group: "shenfu",
		}); err != nil {
			t.Fatalf("add shenfu msg: %v", err)
		}
	}
	for i := 0; i < maxStoredMessagesPerChannel+50; i++ {
		if _, err := store.AddMessage(NewMessageInput{
			Title: fmt.Sprintf("symedia-%d", i),
			Body:  "spam",
			Group: "symedia",
		}); err != nil {
			t.Fatalf("add symedia msg: %v", err)
		}
	}

	msgs := store.ListMessages()
	shenfuCount := 0
	symediaCount := 0
	for _, m := range msgs {
		switch normalizeChannelKey(m.Group) {
		case "shenfu":
			shenfuCount++
		case "symedia":
			symediaCount++
		}
	}
	if shenfuCount != 3 {
		t.Fatalf("expected 3 shenfu messages preserved, got %d", shenfuCount)
	}
	if symediaCount != maxStoredMessagesPerChannel {
		t.Fatalf("expected %d symedia messages retained, got %d", maxStoredMessagesPerChannel, symediaCount)
	}
}

func TestMirrorHTTPImageOnPushAndFailOpen(t *testing.T) {
	// Minimal valid 1x1 PNG.
	pngBytes, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==")
	if err != nil {
		t.Fatalf("decode png: %v", err)
	}

	imgSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/ok.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write(pngBytes)
		default:
			http.NotFound(w, r)
		}
	}))
	defer imgSrv.Close()

	tmpDir := t.TempDir()
	store, _, err := LoadOrCreateStore(filepath.Join(tmpDir, "state.json"), "tok-mirror")
	if err != nil {
		t.Fatalf("load store: %v", err)
	}
	sender := NewPushSender(store, "test@example.com")
	srv, err := NewServer(store, sender)
	if err != nil {
		t.Fatalf("new server: %v", err)
	}

	// 1) Valid http:// image should be mirrored into /media/*.png.
	body, _ := json.Marshal(map[string]any{
		"channel_id": "symedia",
		"title":      "poster",
		"image":      imgSrv.URL + "/ok.png?api_key=secret",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/push", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer tok-mirror")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	msgs := store.ListMessages()
	if len(msgs) != 1 || len(msgs[0].Images) != 1 {
		t.Fatalf("unexpected stored messages: %+v", msgs)
	}
	storedURL := msgs[0].Images[0]
	if !strings.HasPrefix(storedURL, "/media/") || !strings.HasSuffix(storedURL, ".png") {
		t.Fatalf("expected mirrored /media/*.png URL, got %q", storedURL)
	}
	if strings.Contains(storedURL, "secret") {
		t.Fatalf("api_key leaked into stored URL: %q", storedURL)
	}

	// Serve mirrored media must return 200.
	mReq := httptest.NewRequest(http.MethodGet, storedURL, nil)
	mRec := httptest.NewRecorder()
	srv.ServeHTTP(mRec, mReq)
	if mRec.Code != http.StatusOK {
		t.Fatalf("expected mirrored media 200, got %d", mRec.Code)
	}

	// 2) Broken http:// image must fail-open and not block push delivery.
	badURL := imgSrv.URL + "/missing.png"
	body2, _ := json.Marshal(map[string]any{
		"channel_id": "symedia",
		"title":      "broken poster",
		"image":      badURL,
	})
	req2 := httptest.NewRequest(http.MethodPost, "/api/push", bytes.NewReader(body2))
	req2.Header.Set("Authorization", "Bearer tok-mirror")
	req2.Header.Set("Content-Type", "application/json")
	rec2 := httptest.NewRecorder()
	srv.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("expected fail-open 200, got %d", rec2.Code)
	}
	if got := store.ListMessages()[0].Images[0]; got != badURL {
		t.Fatalf("expected fallback to original URL %q, got %q", badURL, got)
	}
}
