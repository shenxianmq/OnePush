package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	ApprovalStatusPending = "pending"
	ApprovalStatusDecided = "decided"
	ApprovalStatusExpired = "expired"

	DefaultApprovalTTLSec = 180
	MinApprovalTTLSec     = 15
	MaxApprovalTTLSec     = 3600
	MaxApprovalOptions    = 6
	MaxApprovalWaitSec    = 25 // Strictly below http.Server WriteTimeout (30s)
	maxStoredApprovals    = 200
)

var (
	ErrApprovalNotFound        = errors.New("approval not found")
	ErrApprovalExpired         = errors.New("approval has expired")
	ErrApprovalAlreadyFinal    = errors.New("approval is already finalized")
	ErrInvalidDecision         = errors.New("invalid approval decision")
	ErrApprovalNotDecided      = errors.New("approval has not been decided")
	ErrApprovalAlreadyConsumed = errors.New("approval has already been consumed")
	ErrInvalidApprovalRequest  = errors.New("invalid approval request")
)

type ApprovalOption struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Style   string `json:"style,omitempty"`   // "primary" | "danger" | "default"
	Confirm bool   `json:"confirm,omitempty"` // Enable centered maskless double-confirm dialog
}

type ApprovalRequest struct {
	TTLSeconds     int              `json:"ttl_seconds,omitempty"`
	Options        []ApprovalOption `json:"options,omitempty"`
	RequireConfirm bool             `json:"require_confirm,omitempty"`
	ConfirmTitle   string           `json:"confirm_title,omitempty"`
	ConfirmBody    string           `json:"confirm_body,omitempty"`
	RiskLevel      string           `json:"risk_level,omitempty"` // "normal" | "high"
	Meta           map[string]any   `json:"meta,omitempty"`
}

type ApprovalRecord struct {
	ID             string           `json:"id"`
	MessageID      string           `json:"message_id"`
	Channel        string           `json:"channel,omitempty"`
	Status         string           `json:"status"` // "pending" | "decided" | "expired"
	Options        []ApprovalOption `json:"options"`
	RequireConfirm bool             `json:"require_confirm,omitempty"`
	ConfirmTitle   string           `json:"confirm_title,omitempty"`
	ConfirmBody    string           `json:"confirm_body,omitempty"`
	RiskLevel      string           `json:"risk_level,omitempty"`
	Meta           map[string]any   `json:"meta,omitempty"`
	CreatedAt      time.Time        `json:"created_at"`
	ExpiresAt      time.Time        `json:"expires_at"`
	Decision       string           `json:"decision,omitempty"`
	DecisionLabel  string           `json:"decision_label,omitempty"`
	DecidedBy      string           `json:"decided_by,omitempty"`
	DecidedAt      *time.Time       `json:"decided_at,omitempty"`
	Note           string           `json:"note,omitempty"`
	Consumed       bool             `json:"consumed,omitempty"`
	ConsumedAt     *time.Time       `json:"consumed_at,omitempty"`
}

type normalizedApprovalSpec struct {
	TTLSeconds     int
	Options        []ApprovalOption
	RequireConfirm bool
	ConfirmTitle   string
	ConfirmBody    string
	RiskLevel      string
	Meta           map[string]any
}

func isRejectLikeOption(opt ApprovalOption) bool {
	id := strings.ToLower(strings.TrimSpace(opt.ID))
	return id == "reject" || id == "deny" || id == "cancel" || id == "decline"
}

func cloneMetaMap(src map[string]any) map[string]any {
	if len(src) == 0 {
		return nil
	}
	raw, err := json.Marshal(src)
	if err != nil {
		out := make(map[string]any, len(src))
		for k, v := range src {
			out[k] = v
		}
		return out
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil
	}
	return out
}

func cloneApproval(rec ApprovalRecord) ApprovalRecord {
	cp := rec
	if len(rec.Options) > 0 {
		cp.Options = make([]ApprovalOption, len(rec.Options))
		copy(cp.Options, rec.Options)
	}
	cp.Meta = cloneMetaMap(rec.Meta)
	if rec.DecidedAt != nil {
		t := *rec.DecidedAt
		cp.DecidedAt = &t
	}
	if rec.ConsumedAt != nil {
		t := *rec.ConsumedAt
		cp.ConsumedAt = &t
	}
	return cp
}

func normalizeApprovalRequest(req *ApprovalRequest) (normalizedApprovalSpec, error) {
	if req == nil {
		return normalizedApprovalSpec{}, ErrInvalidApprovalRequest
	}
	ttl := req.TTLSeconds
	if ttl == 0 {
		ttl = DefaultApprovalTTLSec
	}
	if ttl < MinApprovalTTLSec || ttl > MaxApprovalTTLSec {
		return normalizedApprovalSpec{}, fmt.Errorf("%w: ttl_seconds must be between %d and %d", ErrInvalidApprovalRequest, MinApprovalTTLSec, MaxApprovalTTLSec)
	}

	risk := strings.ToLower(strings.TrimSpace(req.RiskLevel))
	if risk == "" {
		if req.RequireConfirm {
			risk = "high"
		} else {
			risk = "normal"
		}
	} else if risk != "normal" && risk != "high" {
		return normalizedApprovalSpec{}, fmt.Errorf("%w: risk_level must be normal or high", ErrInvalidApprovalRequest)
	}
	reqConfirm := req.RequireConfirm || risk == "high"

	var opts []ApprovalOption
	if len(req.Options) == 0 {
		opts = []ApprovalOption{
			{ID: "approve", Label: "批准", Style: "primary", Confirm: reqConfirm},
			{ID: "reject", Label: "拒绝", Style: "danger", Confirm: false},
		}
	} else {
		if len(req.Options) > MaxApprovalOptions {
			return normalizedApprovalSpec{}, fmt.Errorf("%w: too many options (max %d)", ErrInvalidApprovalRequest, MaxApprovalOptions)
		}
		seen := make(map[string]struct{}, len(req.Options))
		opts = make([]ApprovalOption, 0, len(req.Options))
		for _, raw := range req.Options {
			id := strings.TrimSpace(raw.ID)
			label := strings.TrimSpace(raw.Label)
			if id == "" || label == "" {
				return normalizedApprovalSpec{}, fmt.Errorf("%w: each option requires non-empty id and label", ErrInvalidApprovalRequest)
			}
			if len(id) > 64 || len(label) > 48 {
				return normalizedApprovalSpec{}, fmt.Errorf("%w: option id or label too long", ErrInvalidApprovalRequest)
			}
			if _, dup := seen[id]; dup {
				return normalizedApprovalSpec{}, fmt.Errorf("%w: duplicate option id %q", ErrInvalidApprovalRequest, id)
			}
			seen[id] = struct{}{}

			style := strings.ToLower(strings.TrimSpace(raw.Style))
			switch style {
			case "", "default":
				style = "default"
			case "primary", "danger":
			default:
				style = "default"
			}
			confirm := raw.Confirm
			if reqConfirm && !isRejectLikeOption(ApprovalOption{ID: id}) && style == "primary" {
				confirm = true
			}
			opts = append(opts, ApprovalOption{
				ID:      id,
				Label:   label,
				Style:   style,
				Confirm: confirm,
			})
		}
	}

	return normalizedApprovalSpec{
		TTLSeconds:     ttl,
		Options:        opts,
		RequireConfirm: reqConfirm,
		ConfirmTitle:   strings.TrimSpace(req.ConfirmTitle),
		ConfirmBody:    strings.TrimSpace(req.ConfirmBody),
		RiskLevel:      risk,
		Meta:           cloneMetaMap(req.Meta),
	}, nil
}

func (s *Store) nowUTC() time.Time {
	if s.nowFunc != nil {
		return s.nowFunc().UTC()
	}
	return time.Now().UTC()
}

func (s *Store) effectiveApprovalView(rec ApprovalRecord, now time.Time) ApprovalRecord {
	cp := cloneApproval(rec)
	if cp.Status == ApprovalStatusPending && !now.Before(cp.ExpiresAt) {
		cp.Status = ApprovalStatusExpired
	}
	return cp
}

func (s *Store) findApprovalIndexLocked(id string) int {
	for i := range s.state.Approvals {
		if s.state.Approvals[i].ID == id {
			return i
		}
	}
	return -1
}

func (s *Store) notifyApprovalLocked(id string) {
	waiters := s.approvalWaiters[id]
	if len(waiters) == 0 {
		return
	}
	delete(s.approvalWaiters, id)
	for _, ch := range waiters {
		close(ch)
	}
}

func (s *Store) removeApprovalWaiter(id string, target chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	waiters := s.approvalWaiters[id]
	if len(waiters) == 0 {
		return
	}
	kept := waiters[:0]
	for _, ch := range waiters {
		if ch != target {
			kept = append(kept, ch)
		}
	}
	if len(kept) == 0 {
		delete(s.approvalWaiters, id)
	} else {
		s.approvalWaiters[id] = kept
	}
}

func (s *Store) attachApprovalsLocked(msgs []PushMessage) []PushMessage {
	if len(msgs) == 0 {
		return msgs
	}
	now := s.nowUTC()
	byID := make(map[string]ApprovalRecord, len(s.state.Approvals))
	for _, rec := range s.state.Approvals {
		byID[rec.ID] = rec
	}
	out := make([]PushMessage, len(msgs))
	for i, m := range msgs {
		out[i] = m
		aid := m.ApprovalID
		if aid == "" && m.Approval != nil {
			aid = m.Approval.ID
		}
		if aid != "" {
			if rec, ok := byID[aid]; ok {
				view := s.effectiveApprovalView(rec, now)
				out[i].ApprovalID = aid
				out[i].Approval = &view
				continue
			}
		}
		if m.Approval != nil {
			view := s.effectiveApprovalView(*m.Approval, now)
			out[i].Approval = &view
		}
	}
	return out
}

// GetApproval returns the latest approval state, persisting transition to expired if TTL elapsed.
func (s *Store) GetApproval(id string) (ApprovalRecord, bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return ApprovalRecord{}, false, nil
	}
	now := s.nowUTC()

	s.mu.Lock()
	defer s.mu.Unlock()

	idx := s.findApprovalIndexLocked(id)
	if idx < 0 {
		return ApprovalRecord{}, false, nil
	}
	rec := &s.state.Approvals[idx]
	if rec.Status == ApprovalStatusPending && !now.Before(rec.ExpiresAt) {
		prev := cloneApproval(*rec)
		rec.Status = ApprovalStatusExpired
		if err := s.saveLocked(); err != nil {
			s.state.Approvals[idx] = prev
			return ApprovalRecord{}, true, err
		}
		s.notifyApprovalLocked(id)
	}
	return cloneApproval(*rec), true, nil
}

// WaitApproval performs short long-polling (capped at MaxApprovalWaitSec) until the approval
// transitions out of pending, waitSec elapses, or ctx is canceled.
func (s *Store) WaitApproval(ctx context.Context, id string, waitSec int) (ApprovalRecord, bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return ApprovalRecord{}, false, nil
	}
	if waitSec < 0 {
		waitSec = 0
	}
	if waitSec > MaxApprovalWaitSec {
		waitSec = MaxApprovalWaitSec
	}

	s.mu.Lock()
	idx := s.findApprovalIndexLocked(id)
	if idx < 0 {
		s.mu.Unlock()
		return ApprovalRecord{}, false, nil
	}
	now := s.nowUTC()
	rec := &s.state.Approvals[idx]
	if rec.Status == ApprovalStatusPending && !now.Before(rec.ExpiresAt) {
		prev := cloneApproval(*rec)
		rec.Status = ApprovalStatusExpired
		if err := s.saveLocked(); err != nil {
			s.state.Approvals[idx] = prev
			s.mu.Unlock()
			return ApprovalRecord{}, true, err
		}
		s.notifyApprovalLocked(id)
		snap := cloneApproval(*rec)
		s.mu.Unlock()
		return snap, true, nil
	}
	if rec.Status != ApprovalStatusPending || waitSec == 0 {
		snap := cloneApproval(*rec)
		s.mu.Unlock()
		return snap, true, nil
	}

	waitDur := time.Duration(waitSec) * time.Second
	if rem := rec.ExpiresAt.Sub(now); rem < waitDur {
		waitDur = rem
	}
	if waitDur <= 0 {
		snap := cloneApproval(*rec)
		s.mu.Unlock()
		return snap, true, nil
	}

	ch := make(chan struct{})
	if s.approvalWaiters == nil {
		s.approvalWaiters = make(map[string][]chan struct{})
	}
	s.approvalWaiters[id] = append(s.approvalWaiters[id], ch)
	s.mu.Unlock()

	timer := time.NewTimer(waitDur)
	defer timer.Stop()

	select {
	case <-ch:
		return s.GetApproval(id)
	case <-timer.C:
		s.removeApprovalWaiter(id, ch)
		return s.GetApproval(id)
	case <-ctx.Done():
		s.removeApprovalWaiter(id, ch)
		return ApprovalRecord{}, false, ctx.Err()
	}
}

// DecideApproval atomically transitions a pending approval to decided (one-way terminal state).
func (s *Store) DecideApproval(id, decision, decidedBy, note string) (ApprovalRecord, error) {
	id = strings.TrimSpace(id)
	decision = strings.TrimSpace(decision)
	decidedBy = strings.TrimSpace(decidedBy)
	note = strings.TrimSpace(note)
	if len(note) > 240 {
		note = note[:240]
	}

	now := s.nowUTC()

	s.mu.Lock()
	defer s.mu.Unlock()

	idx := s.findApprovalIndexLocked(id)
	if idx < 0 {
		return ApprovalRecord{}, ErrApprovalNotFound
	}
	rec := &s.state.Approvals[idx]
	if rec.Status == ApprovalStatusPending && !now.Before(rec.ExpiresAt) {
		prev := cloneApproval(*rec)
		rec.Status = ApprovalStatusExpired
		if err := s.saveLocked(); err != nil {
			s.state.Approvals[idx] = prev
			return ApprovalRecord{}, err
		}
		s.notifyApprovalLocked(id)
		return cloneApproval(*rec), ErrApprovalExpired
	}
	if rec.Status == ApprovalStatusExpired {
		return cloneApproval(*rec), ErrApprovalExpired
	}
	if rec.Status != ApprovalStatusPending {
		return cloneApproval(*rec), ErrApprovalAlreadyFinal
	}

	var matched *ApprovalOption
	for i := range rec.Options {
		if rec.Options[i].ID == decision {
			matched = &rec.Options[i]
			break
		}
	}
	if matched == nil {
		return cloneApproval(*rec), ErrInvalidDecision
	}

	prev := cloneApproval(*rec)
	rec.Status = ApprovalStatusDecided
	rec.Decision = matched.ID
	rec.DecisionLabel = matched.Label
	rec.DecidedBy = decidedBy
	decidedAt := now
	rec.DecidedAt = &decidedAt
	rec.Note = note

	if err := s.saveLocked(); err != nil {
		s.state.Approvals[idx] = prev
		return ApprovalRecord{}, err
	}
	s.notifyApprovalLocked(id)
	return cloneApproval(*rec), nil
}

// ConsumeApproval atomically marks a decided approval as consumed once (anti-replay).
func (s *Store) ConsumeApproval(id string) (ApprovalRecord, error) {
	id = strings.TrimSpace(id)
	now := s.nowUTC()

	s.mu.Lock()
	defer s.mu.Unlock()

	idx := s.findApprovalIndexLocked(id)
	if idx < 0 {
		return ApprovalRecord{}, ErrApprovalNotFound
	}
	rec := &s.state.Approvals[idx]
	if rec.Status == ApprovalStatusPending && !now.Before(rec.ExpiresAt) {
		prev := cloneApproval(*rec)
		rec.Status = ApprovalStatusExpired
		if err := s.saveLocked(); err != nil {
			s.state.Approvals[idx] = prev
			return ApprovalRecord{}, err
		}
		s.notifyApprovalLocked(id)
		return cloneApproval(*rec), ErrApprovalExpired
	}
	if rec.Status == ApprovalStatusExpired {
		return cloneApproval(*rec), ErrApprovalExpired
	}
	if rec.Status != ApprovalStatusDecided {
		return cloneApproval(*rec), ErrApprovalNotDecided
	}
	if rec.Consumed {
		return cloneApproval(*rec), ErrApprovalAlreadyConsumed
	}

	prev := cloneApproval(*rec)
	rec.Consumed = true
	consumedAt := now
	rec.ConsumedAt = &consumedAt

	if err := s.saveLocked(); err != nil {
		s.state.Approvals[idx] = prev
		return ApprovalRecord{}, err
	}
	return cloneApproval(*rec), nil
}

func (s *Server) handleGetApproval(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	waitSec := 0
	if raw := strings.TrimSpace(r.URL.Query().Get("wait")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid wait parameter"})
			return
		}
		if v > MaxApprovalWaitSec {
			v = MaxApprovalWaitSec
		}
		waitSec = v
	}

	rec, ok, err := s.store.WaitApproval(r.Context(), id, waitSec)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		return
	}
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]any{"error": "approval not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"approval": rec,
	})
}

func (s *Server) handleDecideApproval(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	var req struct {
		Decision string `json:"decision"`
		Note     string `json:"note"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8*1024)).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid json"})
		return
	}

	decidedBy := s.store.AuthUsername()
	rec, err := s.store.DecideApproval(id, req.Decision, decidedBy, req.Note)
	if err != nil {
		switch {
		case errors.Is(err, ErrApprovalNotFound):
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "approval not found", "code": "not_found"})
		case errors.Is(err, ErrInvalidDecision):
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": "invalid decision", "code": "invalid_decision", "approval": rec})
		case errors.Is(err, ErrApprovalExpired):
			writeJSON(w, http.StatusConflict, map[string]any{"error": "approval expired", "code": "expired", "approval": rec})
		case errors.Is(err, ErrApprovalAlreadyFinal):
			writeJSON(w, http.StatusConflict, map[string]any{"error": "approval already decided", "code": "already_decided", "approval": rec})
		default:
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"approval": rec,
	})
}

func (s *Server) handleConsumeApproval(w http.ResponseWriter, r *http.Request) {
	id := strings.TrimSpace(r.PathValue("id"))
	rec, err := s.store.ConsumeApproval(id)
	if err != nil {
		switch {
		case errors.Is(err, ErrApprovalNotFound):
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "approval not found", "code": "not_found"})
		case errors.Is(err, ErrApprovalExpired):
			writeJSON(w, http.StatusConflict, map[string]any{"error": "approval expired", "code": "expired", "approval": rec})
		case errors.Is(err, ErrApprovalNotDecided):
			writeJSON(w, http.StatusConflict, map[string]any{"error": "approval not decided yet", "code": "not_decided", "approval": rec})
		case errors.Is(err, ErrApprovalAlreadyConsumed):
			writeJSON(w, http.StatusConflict, map[string]any{"error": "approval already consumed", "code": "already_consumed", "approval": rec})
		default:
			writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"approval": rec,
	})
}
