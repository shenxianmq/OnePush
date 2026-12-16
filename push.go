package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	webpush "github.com/SherClockHolmes/webpush-go"
)

type PushDeliveryResult struct {
	Message      PushMessage     `json:"message"`
	Approval     *ApprovalRecord `json:"approval,omitempty"`
	Total        int             `json:"total"`
	Sent         int             `json:"sent"`
	Failed       int             `json:"failed"`
	Removed      int             `json:"removed"`
	SkippedMuted bool            `json:"skipped_muted,omitempty"`
	Errors       []string        `json:"errors,omitempty"`
}

type pushWirePayload struct {
	Muted       bool   `json:"muted"`
	ID          string `json:"id"`
	Title       string `json:"title"`
	Body        string `json:"body"`
	Group       string `json:"group"`
	ChannelID   string `json:"channel_id"`
	URL         string `json:"url,omitempty"`
	Image       string `json:"image"`
	Icon        string `json:"icon"`
	Level       string `json:"level,omitempty"`
	UnreadCount int    `json:"unread_count"`
	CreatedAt   string `json:"created_at"`
}

var (
	reSpoiler    = regexp.MustCompile(`\|\|[^|]+\|\|`)
	reMdLink     = regexp.MustCompile(`\[([^\]]+)\]\((https?://[^\s)]+)\)`)
	reMdBold     = regexp.MustCompile(`\*\*([^*]+)\*\*`)
	reMdItalic   = regexp.MustCompile(`\*([^*]+)\*`)
	reMdCode     = regexp.MustCompile("`([^`]+)`")
	reTableSep   = regexp.MustCompile(`^\|[\s:-]+\|[\s|:-]*$`)
	reOrderedPfx = regexp.MustCompile(`^\d+\.\s+`)
)

func cleanInlineMarkdownForLockScreen(s string) string {
	s = reSpoiler.ReplaceAllString(s, "••••")
	s = reMdLink.ReplaceAllString(s, "$1")
	s = reMdCode.ReplaceAllString(s, "$1")
	s = reMdBold.ReplaceAllString(s, "$1")
	s = reMdItalic.ReplaceAllString(s, "$1")
	return strings.TrimSpace(s)
}

func displayWidth(r rune) int {
	if r >= 0x1100 && (unicode.In(r, unicode.Han, unicode.Hangul, unicode.Hiragana, unicode.Katakana) ||
		(r >= 0xFF00 && r <= 0xFF60) || (r >= 0x3000 && r <= 0x303F) || (r >= 0xFFE0 && r <= 0xFFE6)) {
		return 2
	}
	return 1
}

// truncateDisplayWidth caps text to maxCols half-width columns (~2 crisp lines on iOS Lock Screen
// so card height aligns neatly with the left app icon).
func truncateDisplayWidth(s string, maxCols int) string {
	total := 0
	for _, r := range s {
		total += displayWidth(r)
	}
	if total <= maxCols {
		return s
	}
	var b strings.Builder
	cur := 0
	limit := maxCols - 2
	for _, r := range s {
		w := displayWidth(r)
		if cur+w > limit {
			break
		}
		b.WriteRune(r)
		cur += w
	}
	return strings.TrimRight(b.String(), " ·,，。：:;；") + "…"
}

func formatLockScreenBody(rawBody string, imageCount int) string {
	lines := strings.Split(strings.ReplaceAll(rawBody, "\r\n", "\n"), "\n")
	segments := make([]string, 0, 8)
	inCode := false
	tableRowIdx := 0

	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "```") {
			if !inCode {
				inCode = true
				segments = append(segments, "[代码]")
			} else {
				inCode = false
			}
			continue
		}
		if inCode || line == "" {
			continue
		}
		if strings.HasPrefix(line, "|") && strings.HasSuffix(line, "|") {
			if reTableSep.MatchString(line) {
				continue
			}
			cellsRaw := strings.Split(strings.Trim(line, "|"), "|")
			cells := make([]string, 0, len(cellsRaw))
			for _, c := range cellsRaw {
				ct := cleanInlineMarkdownForLockScreen(c)
				if ct != "" {
					cells = append(cells, ct)
				}
			}
			tableRowIdx++
			// Skip header row (first table row) if it's purely labels; keep compact data rows.
			if tableRowIdx == 1 {
				continue
			}
			if len(cells) > 0 {
				segments = append(segments, strings.Join(cells, " "))
			}
			continue
		}
		tableRowIdx = 0

		for _, pfx := range []string{"### ", "## ", "# ", "> ", "- ", "* "} {
			if strings.HasPrefix(line, pfx) {
				line = strings.TrimSpace(strings.TrimPrefix(line, pfx))
				break
			}
		}
		line = reOrderedPfx.ReplaceAllString(line, "")
		line = cleanInlineMarkdownForLockScreen(line)
		if line != "" {
			segments = append(segments, line)
		}
	}

	out := strings.Join(segments, " · ")
	if out == "" {
		if imageCount == 1 {
			return "[图片]"
		}
		if imageCount > 1 {
			return fmt.Sprintf("[%d 张图片]", imageCount)
		}
		return "收到一条新消息"
	}
	if imageCount == 1 {
		out = "[图] " + out
	} else if imageCount > 1 {
		out = fmt.Sprintf("[%d图] %s", imageCount, out)
	}
	return truncateDisplayWidth(out, 74)
}

type PushSender struct {
	store      *Store
	subject    string
	httpClient webpush.HTTPClient
}

func NewPushSender(store *Store, subject string) *PushSender {
	// webpush-go automatically prepends "mailto:" unless subject starts with "https:".
	sub := strings.TrimSpace(subject)
	sub = strings.TrimPrefix(sub, "mailto:")
	if sub == "" {
		sub = "push@simplepush.local"
	}
	return &PushSender{
		store:   store,
		subject: sub,
		httpClient: &http.Client{
			Timeout: 15 * time.Second,
		},
	}
}

func (p *PushSender) payload(msg PushMessage) pushWirePayload {
	firstImg := ""
	if len(msg.Images) > 0 {
		firstImg = msg.Images[0]
	}
	wireBody := formatLockScreenBody(msg.Body, len(msg.Images))
	if msg.Approval != nil && strings.TrimSpace(msg.Body) == "" && len(msg.KV) > 0 {
		kvParts := make([]string, 0, len(msg.KV))
		for _, pair := range msg.KV {
			if pair[0] != "" && pair[1] != "" {
				kvParts = append(kvParts, pair[0]+": "+pair[1])
			} else if pair[1] != "" {
				kvParts = append(kvParts, pair[1])
			}
		}
		if len(kvParts) > 0 {
			wireBody = formatLockScreenBody("[待审批] "+strings.Join(kvParts, " · "), len(msg.Images))
		}
	}

	return pushWirePayload{
		Muted:       p.store.IsChannelMuted(msg.Group),
		ID:          msg.ID,
		Title:       msg.Title,
		Body:        wireBody,
		Group:       p.store.ResolveChannelDisplayName(msg.Group),
		ChannelID:   normalizeChannelKey(msg.Group),
		URL:         msg.URL,
		Image:       firstImg,
		Icon:        p.store.ResolveAvatarURL(msg),
		Level:       msg.Level,
		UnreadCount: p.store.UnreadCount(),
		CreatedAt:   msg.CreatedAt.Format(time.RFC3339Nano),
	}
}

func (p *PushSender) Broadcast(ctx context.Context, msg PushMessage, payload pushWirePayload) PushDeliveryResult {
	subs := p.store.ListSubscriptions()
	res := PushDeliveryResult{
		Message:  msg,
		Approval: msg.Approval,
		Total:    len(subs),
	}
	if len(subs) == 0 {
		return res
	}

	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		res.Failed = len(subs)
		res.Errors = []string{fmt.Sprintf("marshal payload: %v", err)}
		return res
	}

	pubKey, privKey := p.store.VAPIDKeys()

	var (
		mu      sync.Mutex
		wg      sync.WaitGroup
		sem     = make(chan struct{}, 8)
		expired []DeviceSubscription
	)

	for _, sub := range subs {
		sub := sub
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()

			wpSub := &webpush.Subscription{
				Endpoint: sub.Endpoint,
				Keys: webpush.Keys{
					P256dh: sub.P256dh,
					Auth:   sub.Auth,
				},
			}
			opts := &webpush.Options{
				HTTPClient:      p.httpClient,
				Subscriber:      p.subject,
				VAPIDPublicKey:  pubKey,
				VAPIDPrivateKey: privKey,
				TTL:             86400,
				Urgency:         webpush.UrgencyHigh,
			}

			msgCopy := append([]byte(nil), payloadBytes...)
			resp, sendErr := webpush.SendNotificationWithContext(ctx, msgCopy, wpSub, opts)
			if sendErr != nil {
				mu.Lock()
				res.Failed++
				res.Errors = append(res.Errors, fmt.Sprintf("%s: %v", shortEndpoint(sub.Endpoint), sendErr))
				mu.Unlock()
				return
			}
			bodyBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
			resp.Body.Close()

			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				mu.Lock()
				res.Sent++
				mu.Unlock()
				return
			}

			mu.Lock()
			res.Failed++
			if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone {
				expired = append(expired, sub)
			}
			detail := strings.TrimSpace(string(bodyBytes))
			if detail != "" {
				res.Errors = append(res.Errors, fmt.Sprintf("%s: HTTP %d (%s)", shortEndpoint(sub.Endpoint), resp.StatusCode, detail))
			} else {
				res.Errors = append(res.Errors, fmt.Sprintf("%s: HTTP %d", shortEndpoint(sub.Endpoint), resp.StatusCode))
			}
			mu.Unlock()
		}()
	}
	wg.Wait()

	if len(expired) > 0 {
		if removed, _ := p.store.RemoveSubscriptionsIfMatch(expired); removed > 0 {
			res.Removed = removed
		}
	}
	return res
}

func shortEndpoint(ep string) string {
	const maxLen = 48
	if len(ep) <= maxLen {
		return ep
	}
	return ep[:maxLen] + "..."
}
