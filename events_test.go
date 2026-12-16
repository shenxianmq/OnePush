package main

import (
	"bufio"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEvents(t *testing.T) {
	store, _, err := LoadOrCreateStore(filepath.Join(t.TempDir(), "state.json"), "test-token")
	if err != nil {
		t.Fatal(err)
	}
	session, err := store.Authenticate(defaultAdminUsername, defaultAdminPassword, "permanent", "test")
	if err != nil {
		t.Fatal(err)
	}
	srv, err := NewServer(store, NewPushSender(store, "test@example.com"))
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	defer ts.Close()
	client := ts.Client()
	client.Timeout = 5 * time.Second
	url := ts.URL + "/api/events"
	unauth, err := client.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	unauth.Body.Close()
	if unauth.StatusCode != 401 {
		t.Fatalf("unauthenticated: %s", unauth.Status)
	}

	for _, muted := range []bool{false, true} {
		req, _ := http.NewRequest("GET", url, nil)
		if muted {
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: session.Token})
			if _, err := store.SetChannelMute("news", 0); err != nil {
				t.Fatal(err)
			}
		} else {
			req.Header.Set("Authorization", "Bearer test-token")
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "text/event-stream" {
			t.Fatalf("stream: %s %v", resp.Status, resp.Header)
		}
		reader := bufio.NewReader(resp.Body)
		line := func() string {
			text, err := reader.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			return text
		}
		if line() != ": connected\n" || line() != "\n" {
			t.Fatal("missing handshake")
		}
		push, err := client.Post(ts.URL+"/api/push?token=test-token", "application/json", strings.NewReader(`{"group":"news","title":"One","body":"**hello**"}`))
		if err != nil {
			t.Fatal(err)
		}
		push.Body.Close()
		if push.StatusCode != 200 || line() != "event: message\n" {
			t.Fatalf("push: %s", push.Status)
		}
		var data map[string]any
		if err := json.Unmarshal([]byte(strings.TrimPrefix(line(), "data: ")), &data); err != nil {
			t.Fatal(err)
		}
		msg := store.ListMessages()[0]
		if line() != "\n" || data["id"] != msg.ID || data["muted"] != muted || data["channel_id"] != "news" || data["body"] != "hello" || data["image"] != "" || data["created_at"] != msg.CreatedAt.Format(time.RFC3339Nano) {
			t.Fatalf("event: %v", data)
		}
		resp.Body.Close()
		deadline := time.Now().Add(time.Second)
		for {
			srv.events.mu.Lock()
			n := len(srv.events.clients)
			srv.events.mu.Unlock()
			if n == 0 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("%d subscribers left", n)
			}
			time.Sleep(time.Millisecond)
		}
	}
}
