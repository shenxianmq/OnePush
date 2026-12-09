package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"

	webpush "github.com/SherClockHolmes/webpush-go"
)

type PushDeliveryResult struct {
	Message      PushMessage `json:"message"`
	Total        int         `json:"total"`
	Sent         int         `json:"sent"`
	Failed       int         `json:"failed"`
	Removed      int         `json:"removed"`
	SkippedMuted bool        `json:"skipped_muted,omitempty"`
	Errors       []string    `json:"errors,omitempty"`
}

type pushWirePayload struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Body        string `json:"body"`
	Group       string `json:"group,omitempty"`
	ChannelID   string `json:"channel_id,omitempty"`
	URL         string `json:"url,omitempty"`
	Image       string `json:"image,omitempty"`
	Icon        string `json:"icon,omitempty"`
	Level       string `json:"level,omitempty"`
	UnreadCount int    `json:"unread_count,omitempty"`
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

const (
	defaultRetryQueueCap  = 256
	defaultRetryWorkers   = 4
	defaultRetryMax       = 3
	defaultRetryBaseDelay = 1 * time.Second
)

type retryJob struct {
	sub     DeviceSubscription
	payload []byte
	attempt int
	nextAt  time.Time
}

type PushSender struct {
	store      *Store
	subject    string
	httpClient webpush.HTTPClient

	retryMu          sync.Mutex
	retryCh          chan retryJob
	retryCtx         context.Context
	retryCancel      context.CancelFunc
	retryWG          sync.WaitGroup
	retryJobsWG      sync.WaitGroup
	retryStarted     bool
	retryAccepting   bool
	retryChClosed    bool
	retryClosed      bool
	retryMax         int
	retryBaseDelay   time.Duration
	retryWorkers     int
	retryQueueCap    int
	droppedOnTimeout atomic.Int64
}

func newPushHTTPTransport() *http.Transport {
	return &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          64,
		MaxIdleConnsPerHost:   32,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}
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
			Timeout:   15 * time.Second,
			Transport: newPushHTTPTransport(),
		},
		retryAccepting: true,
		retryMax:       defaultRetryMax,
		retryBaseDelay: defaultRetryBaseDelay,
		retryWorkers:   defaultRetryWorkers,
		retryQueueCap:  defaultRetryQueueCap,
	}
}

// Close stops accepting new initial retries, waits within ctx for already-accepted jobs
// (including their remaining backoff attempts) to finish, and only cancels on timeout.
func (p *PushSender) Close(ctx context.Context) {
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
	}

	p.retryMu.Lock()
	if p.retryClosed {
		p.retryMu.Unlock()
		return
	}
	p.retryAccepting = false
	p.retryClosed = true
	started := p.retryStarted
	cancel := p.retryCancel
	ch := p.retryCh
	p.retryMu.Unlock()

	if started {
		jobsDone := make(chan struct{})
		go func() {
			p.retryJobsWG.Wait()
			close(jobsDone)
		}()
		select {
		case <-jobsDone:
		case <-ctx.Done():
			cancel()
			<-jobsDone
			if dropped := p.droppedOnTimeout.Load(); dropped > 0 {
				log.Printf("push retry drain timed out with %d dropped job(s)", dropped)
			}
		}
		p.retryMu.Lock()
		if !p.retryChClosed {
			p.retryChClosed = true
			close(ch)
		}
		p.retryMu.Unlock()
		p.retryWG.Wait()
	}
	if hc, ok := p.httpClient.(*http.Client); ok {
		hc.CloseIdleConnections()
	}
}

func shouldRetryStatus(statusCode int) bool {
	return statusCode == http.StatusTooManyRequests || statusCode >= 500
}

func shouldRetryError(err error) bool {
	if err == nil {
		return false
	}
	return !errors.Is(err, context.Canceled)
}

func (p *PushSender) enqueueRetry(job retryJob) bool {
	return p.enqueueRetryInternal(job, true)
}

func (p *PushSender) enqueueFollowupRetry(job retryJob) bool {
	return p.enqueueRetryInternal(job, false)
}

func (p *PushSender) enqueueRetryInternal(job retryJob, isInitial bool) bool {
	if p.retryMax <= 0 {
		return false
	}
	p.retryMu.Lock()
	if p.retryChClosed {
		p.retryMu.Unlock()
		return false
	}
	if isInitial && !p.retryAccepting {
		p.retryMu.Unlock()
		return false
	}
	if !p.retryStarted {
		capSize := p.retryQueueCap
		if capSize <= 0 {
			capSize = defaultRetryQueueCap
		}
		workers := p.retryWorkers
		if workers <= 0 {
			workers = defaultRetryWorkers
		}
		p.retryStarted = true
		p.retryCtx, p.retryCancel = context.WithCancel(context.Background())
		p.retryCh = make(chan retryJob, capSize)
		for i := 0; i < workers; i++ {
			p.retryWG.Add(1)
			go p.retryWorker()
		}
	}
	if !isInitial && p.retryCtx.Err() != nil {
		p.retryMu.Unlock()
		return false
	}
	ch := p.retryCh
	select {
	case ch <- job:
		p.retryJobsWG.Add(1)
		p.retryMu.Unlock()
		return true
	default:
		p.retryMu.Unlock()
		return false
	}
}

func (p *PushSender) retryBackoff(attempt int) time.Duration {
	base := p.retryBaseDelay
	if base <= 0 {
		base = defaultRetryBaseDelay
	}
	if attempt <= 1 {
		return base
	}
	shift := attempt - 1
	if shift > 6 {
		shift = 6
	}
	return base << shift
}

func (p *PushSender) retryWorker() {
	defer p.retryWG.Done()
	for job := range p.retryCh {
		p.processRetryJob(job)
	}
}

func (p *PushSender) processRetryJob(job retryJob) {
	defer p.retryJobsWG.Done()

	if wait := time.Until(job.nextAt); wait > 0 {
		timer := time.NewTimer(wait)
		select {
		case <-p.retryCtx.Done():
			timer.Stop()
			p.droppedOnTimeout.Add(1)
			return
		case <-timer.C:
		}
	} else if p.retryCtx.Err() != nil {
		p.droppedOnTimeout.Add(1)
		return
	}

	// Verify the subscription identity (endpoint + keys) is still active before retrying.
	if !p.store.HasMatchingSubscription(job.sub) {
		return
	}

	pubKey, privKey := p.store.VAPIDKeys()
	wpSub := &webpush.Subscription{
		Endpoint: job.sub.Endpoint,
		Keys: webpush.Keys{
			P256dh: job.sub.P256dh,
			Auth:   job.sub.Auth,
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

	reqCtx, cancel := context.WithTimeout(p.retryCtx, 15*time.Second)
	msgCopy := append([]byte(nil), job.payload...)
	resp, sendErr := webpush.SendNotificationWithContext(reqCtx, msgCopy, wpSub, opts)
	cancel()

	if sendErr != nil {
		if p.retryCtx.Err() != nil {
			p.droppedOnTimeout.Add(1)
			return
		}
		if shouldRetryError(sendErr) && job.attempt < p.retryMax {
			nextAttempt := job.attempt + 1
			p.enqueueFollowupRetry(retryJob{
				sub:     job.sub,
				payload: job.payload,
				attempt: nextAttempt,
				nextAt:  time.Now().Add(p.retryBackoff(nextAttempt)),
			})
		}
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1024))
	resp.Body.Close()

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return
	}
	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone {
		_, _ = p.store.RemoveSubscriptionIfMatch(job.sub)
		return
	}
	if shouldRetryStatus(resp.StatusCode) && job.attempt < p.retryMax {
		nextAttempt := job.attempt + 1
		p.enqueueFollowupRetry(retryJob{
			sub:     job.sub,
			payload: job.payload,
			attempt: nextAttempt,
			nextAt:  time.Now().Add(p.retryBackoff(nextAttempt)),
		})
	}
}

func (p *PushSender) Broadcast(ctx context.Context, msg PushMessage) PushDeliveryResult {
	subs := p.store.ListSubscriptions()
	res := PushDeliveryResult{
		Message: msg,
		Total:   len(subs),
	}
	if len(subs) == 0 {
		return res
	}

	firstImg := ""
	if len(msg.Images) > 0 {
		firstImg = msg.Images[0]
	}
	wireBody := formatLockScreenBody(msg.Body, len(msg.Images))

	payloadBytes, err := json.Marshal(pushWirePayload{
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
		CreatedAt:   msg.CreatedAt.Format(time.RFC3339),
	})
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
				if shouldRetryError(sendErr) {
					p.enqueueRetry(retryJob{
						sub:     sub,
						payload: append([]byte(nil), payloadBytes...),
						attempt: 1,
						nextAt:  time.Now().Add(p.retryBackoff(1)),
					})
				}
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

			if shouldRetryStatus(resp.StatusCode) {
				p.enqueueRetry(retryJob{
					sub:     sub,
					payload: append([]byte(nil), payloadBytes...),
					attempt: 1,
					nextAt:  time.Now().Add(p.retryBackoff(1)),
				})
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

	for _, sub := range expired {
		if removed, _ := p.store.RemoveSubscriptionIfMatch(sub); removed {
			res.Removed++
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
