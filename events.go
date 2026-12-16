package main

import (
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"time"
)

type eventHub struct {
	mu      sync.Mutex
	clients map[chan string]struct{}
}

func (h *eventHub) subscribe() chan string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.clients) >= 128 {
		return nil
	}
	ch := make(chan string, 32)
	h.clients[ch] = struct{}{}
	return ch
}

func (h *eventHub) unsubscribe(ch chan string) {
	h.mu.Lock()
	delete(h.clients, ch)
	h.mu.Unlock()
}

func (h *eventHub) publish(payload pushWirePayload) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.clients) == 0 {
		return
	}
	data, _ := json.Marshal(payload)
	frame := "event: message\ndata: " + string(data) + "\n\n"
	for ch := range h.clients {
		select {
		case ch <- frame:
		default:
		}
	}
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	ch := s.events.subscribe()
	if ch == nil {
		http.Error(w, "too many subscribers", http.StatusServiceUnavailable)
		return
	}
	defer s.events.unsubscribe(ch)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	rc := http.NewResponseController(w)
	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()
	frame := ": connected\n\n"
	for {
		// Renew the server's absolute write deadline for each frame.
		_ = rc.SetWriteDeadline(time.Now().Add(30 * time.Second))
		if _, err := io.WriteString(w, frame); err != nil || rc.Flush() != nil {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-ping.C:
			if !s.isValidToken(s.extractToken(r)) {
				return
			}
			frame = ": ping\n\n"
		case frame = <-ch:
		}
	}
}
