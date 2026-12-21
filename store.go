package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
)

const (
	maxStoredMessagesPerChannel = 200
	maxStoredMessagesTotal      = 2000
)

type DeviceSubscription struct {
	Endpoint  string    `json:"endpoint"`
	P256dh    string    `json:"p256dh"`
	Auth      string    `json:"auth"`
	Label     string    `json:"label,omitempty"`
	UserAgent string    `json:"user_agent,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

type InlineButton struct {
	Label   string `json:"label"`
	Kind    string `json:"kind,omitempty"`  // link | copy | callback
	URL     string `json:"url,omitempty"`
	Value   string `json:"value,omitempty"`
	Primary bool   `json:"primary,omitempty"`
}

type ChannelConfig struct {
	DisplayName string `json:"display_name,omitempty"`
	AvatarURL   string `json:"avatar_url,omitempty"`
	GradIndex   *int   `json:"grad_index,omitempty"`
	Pinned      bool   `json:"pinned,omitempty"`
	Folder      string `json:"folder,omitempty"`
}

type ChannelConfigPatch struct {
	DisplayName *string `json:"display_name"`
	AvatarURL   *string `json:"avatar_url"`
	GradIndex   *int    `json:"grad_index"`
	Pinned      *bool   `json:"pinned"`
	Folder      *string `json:"folder"`
}

type PushMessage struct {
	ID         string           `json:"id"`
	Title      string           `json:"title"`
	Body       string           `json:"body"`
	Group      string           `json:"group,omitempty"`
	URL        string           `json:"url,omitempty"`
	Images     []string         `json:"images,omitempty"`
	Avatar     string           `json:"avatar,omitempty"`
	Buttons    [][]InlineButton `json:"buttons,omitempty"`
	KV         [][2]string      `json:"kv,omitempty"`
	Folder     string           `json:"folder,omitempty"`
	Level      string           `json:"level,omitempty"`
	ApprovalID string           `json:"approval_id,omitempty"`
	Approval   *ApprovalRecord  `json:"approval,omitempty"`
	Read       bool             `json:"read,omitempty"`
	CreatedAt  time.Time        `json:"created_at"`
}

type persistedState struct {
	VAPIDPublicKey  string                   `json:"vapid_public_key"`
	VAPIDPrivateKey string                   `json:"vapid_private_key"`
	APIToken        string                   `json:"api_token"`
	Subscriptions   []DeviceSubscription     `json:"subscriptions"`
	Messages        []PushMessage            `json:"messages"`
	Approvals       []ApprovalRecord         `json:"approvals,omitempty"`
	// MutedChannels maps normalized channel name -> unix timestamp until unmuted (0 = permanent).
	MutedChannels map[string]int64         `json:"muted_channels,omitempty"`
	ChannelMeta   map[string]ChannelConfig `json:"channel_meta,omitempty"`
	Folders       []string                 `json:"folders,omitempty"`
	Auth          *AuthAccount             `json:"auth,omitempty"`
	Sessions      []AuthSession            `json:"sessions,omitempty"`
	PushTokens    []PushToken              `json:"push_tokens,omitempty"`
}

type Store struct {
	mu              sync.RWMutex
	path            string
	tokenOverride   string
	state           persistedState
	approvalWaiters map[string][]chan struct{}
	nowFunc         func() time.Time
}

func LoadOrCreateStore(path string, tokenOverride string) (*Store, bool, error) {
	s := &Store{
		path:            path,
		tokenOverride:   strings.TrimSpace(tokenOverride),
		approvalWaiters: make(map[string][]chan struct{}),
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return nil, false, fmt.Errorf("read state file %s: %w", path, err)
		}
		// Fresh initialization.
		priv, pub, err := webpush.GenerateVAPIDKeys()
		if err != nil {
			return nil, false, fmt.Errorf("generate VAPID keys: %w", err)
		}
		tok := s.tokenOverride
		if tok == "" {
			tok, err = randomHex(16)
			if err != nil {
				return nil, false, fmt.Errorf("generate API token: %w", err)
			}
		}
		s.state = persistedState{
			VAPIDPublicKey:  pub,
			VAPIDPrivateKey: priv,
			APIToken:        tok,
			Subscriptions:   []DeviceSubscription{},
			Messages:        []PushMessage{},
			MutedChannels:   map[string]int64{},
			ChannelMeta:     map[string]ChannelConfig{},
		}
		if _, err := s.ensureAuthInitializedLocked(); err != nil {
			return nil, false, err
		}
		if err := s.saveLocked(); err != nil {
			return nil, false, err
		}
		return s, true, nil
	}

	// Never silently overwrite a corrupted state file.
	if err := json.Unmarshal(raw, &s.state); err != nil {
		return nil, false, fmt.Errorf("parse state file %s (refusing to overwrite): %w", path, err)
	}
	if s.state.VAPIDPublicKey == "" || s.state.VAPIDPrivateKey == "" {
		return nil, false, fmt.Errorf("state file %s is missing VAPID keys (refusing to overwrite)", path)
	}
	if s.state.APIToken == "" && s.tokenOverride == "" {
		return nil, false, fmt.Errorf("state file %s is missing api_token (refusing to overwrite)", path)
	}
	if s.state.Subscriptions == nil {
		s.state.Subscriptions = []DeviceSubscription{}
	}
	if s.state.Messages == nil {
		s.state.Messages = []PushMessage{}
	}
	if s.state.MutedChannels == nil {
		s.state.MutedChannels = map[string]int64{}
	}
	if s.state.ChannelMeta == nil {
		s.state.ChannelMeta = map[string]ChannelConfig{}
	}
	if dirty, err := s.ensureAuthInitializedLocked(); err != nil {
		return nil, false, err
	} else if dirty {
		if err := s.saveLocked(); err != nil {
			return nil, false, err
		}
	}
	return s, false, nil
}

func (s *Store) APIToken() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.tokenOverride != "" {
		return s.tokenOverride
	}
	return s.state.APIToken
}

func (s *Store) VAPIDKeys() (publicKey string, privateKey string) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.state.VAPIDPublicKey, s.state.VAPIDPrivateKey
}

func (s *Store) UpsertSubscription(sub DeviceSubscription) (int, error) {
	sub.Endpoint = strings.TrimSpace(sub.Endpoint)
	sub.P256dh = strings.TrimSpace(sub.P256dh)
	sub.Auth = strings.TrimSpace(sub.Auth)
	if sub.Endpoint == "" || sub.P256dh == "" || sub.Auth == "" {
		return 0, errors.New("subscription endpoint and keys are required")
	}
	sub.UpdatedAt = time.Now().UTC()

	s.mu.Lock()
	defer s.mu.Unlock()

	replaced := false
	for i := range s.state.Subscriptions {
		if s.state.Subscriptions[i].Endpoint == sub.Endpoint {
			s.state.Subscriptions[i] = sub
			replaced = true
			break
		}
	}
	if !replaced {
		s.state.Subscriptions = append(s.state.Subscriptions, sub)
	}
	if err := s.saveLocked(); err != nil {
		return 0, err
	}
	return len(s.state.Subscriptions), nil
}

func (s *Store) RemoveSubscription(endpoint string) (bool, error) {
	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" {
		return false, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	filtered := s.state.Subscriptions[:0]
	removed := false
	for _, sub := range s.state.Subscriptions {
		if sub.Endpoint == endpoint {
			removed = true
			continue
		}
		filtered = append(filtered, sub)
	}
	if !removed {
		return false, nil
	}
	s.state.Subscriptions = filtered
	if err := s.saveLocked(); err != nil {
		return true, err
	}
	return true, nil
}

// RemoveSubscriptionsIfMatch 仅清理 endpoint 与公钥/auth 密钥完全一致的订阅
func (s *Store) RemoveSubscriptionsIfMatch(targets []DeviceSubscription) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	prev := append([]DeviceSubscription(nil), s.state.Subscriptions...)
	kept := slices.DeleteFunc(append([]DeviceSubscription(nil), prev...), func(sub DeviceSubscription) bool {
		return slices.ContainsFunc(targets, func(t DeviceSubscription) bool {
			return sub.Endpoint == t.Endpoint && sub.P256dh == t.P256dh && sub.Auth == t.Auth
		})
	})
	if len(kept) == len(prev) {
		return 0, nil
	}
	s.state.Subscriptions = kept
	if err := s.saveLocked(); err != nil {
		s.state.Subscriptions = prev
		return 0, err
	}
	return len(prev) - len(kept), nil
}

func (s *Store) ListSubscriptions() []DeviceSubscription {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]DeviceSubscription, len(s.state.Subscriptions))
	copy(out, s.state.Subscriptions)
	return out
}

type NewMessageInput struct {
	Title    string
	Body     string
	Group    string
	URL      string
	Images   []string
	Avatar   string
	Buttons  [][]InlineButton
	KV       [][2]string
	Folder   string
	Level    string
	Approval *ApprovalRequest
}

func isSafeMediaURL(raw string) bool {
	u := strings.TrimSpace(raw)
	return strings.HasPrefix(u, "https://") ||
		strings.HasPrefix(u, "http://") ||
		strings.HasPrefix(u, "/media/") ||
		strings.HasPrefix(u, "/api/avatar/") ||
		strings.HasPrefix(u, "/icon-")
}

func isSafeLinkURL(raw string) bool {
	u := strings.TrimSpace(raw)
	return strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "/")
}

func sanitizeButtons(rows [][]InlineButton) [][]InlineButton {
	if len(rows) == 0 {
		return nil
	}
	out := make([][]InlineButton, 0, len(rows))
	for _, row := range rows {
		cleanRow := make([]InlineButton, 0, len(row))
		for _, btn := range row {
			label := strings.TrimSpace(btn.Label)
			if label == "" {
				continue
			}
			kind := strings.ToLower(strings.TrimSpace(btn.Kind))
			if kind == "" {
				if strings.TrimSpace(btn.URL) != "" {
					kind = "link"
				} else if strings.TrimSpace(btn.Value) != "" {
					kind = "copy"
				} else {
					kind = "callback"
				}
			}
			clean := InlineButton{
				Label:   label,
				Kind:    kind,
				Value:   strings.TrimSpace(btn.Value),
				Primary: btn.Primary,
			}
			if kind == "link" {
				if !isSafeLinkURL(btn.URL) {
					continue
				}
				clean.URL = strings.TrimSpace(btn.URL)
			}
			cleanRow = append(cleanRow, clean)
		}
		if len(cleanRow) > 0 {
			out = append(out, cleanRow)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func normalizeChannelKey(group string) string {
	g := strings.TrimSpace(group)
	if g == "" {
		return "默认频道"
	}
	return g
}

func (s *Store) AddMessage(in NewMessageInput) (PushMessage, error) {
	id, err := randomHex(8)
	if err != nil {
		return PushMessage{}, err
	}
	cleanImages := make([]string, 0, len(in.Images))
	for _, raw := range in.Images {
		u := strings.TrimSpace(raw)
		if u == "" {
			continue
		}
		if strings.HasPrefix(u, "https://") || strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "/media/") {
			cleanImages = append(cleanImages, u)
		}
	}
	cleanAvatar := strings.TrimSpace(in.Avatar)
	if cleanAvatar != "" && !isSafeMediaURL(cleanAvatar) {
		cleanAvatar = ""
	}
	cleanButtons := sanitizeButtons(in.Buttons)
	var cleanKV [][2]string
	for _, pair := range in.KV {
		k := strings.TrimSpace(pair[0])
		v := strings.TrimSpace(pair[1])
		if k != "" || v != "" {
			cleanKV = append(cleanKV, [2]string{k, v})
		}
	}
	level := strings.ToLower(strings.TrimSpace(in.Level))
	if level != "alert" {
		level = ""
	}
	var (
		hasApproval  bool
		approvalSpec normalizedApprovalSpec
		approvalID   string
	)
	if in.Approval != nil {
		spec, specErr := normalizeApprovalRequest(in.Approval)
		if specErr != nil {
			return PushMessage{}, specErr
		}
		aid, aidErr := randomHex(8)
		if aidErr != nil {
			return PushMessage{}, aidErr
		}
		hasApproval = true
		approvalSpec = spec
		approvalID = "apr_" + aid
	}

	now := s.nowUTC()
	msg := PushMessage{
		ID:         id,
		Title:      strings.TrimSpace(in.Title),
		Body:       strings.TrimSpace(in.Body),
		Group:      strings.TrimSpace(in.Group),
		URL:        strings.TrimSpace(in.URL),
		Images:     cleanImages,
		Avatar:     cleanAvatar,
		Buttons:    cleanButtons,
		KV:         cleanKV,
		Folder:     strings.TrimSpace(in.Folder),
		Level:      level,
		ApprovalID: approvalID,
		CreatedAt:  now,
	}
	if msg.Title == "" {
		if hasApproval {
			msg.Title = "审批请求"
		} else if len(msg.Images) > 0 && msg.Body == "" {
			msg.Title = "图片消息"
		} else {
			msg.Title = "新通知"
		}
	}

	var createdApproval *ApprovalRecord
	if hasApproval {
		rec := ApprovalRecord{
			ID:             approvalID,
			MessageID:      msg.ID,
			Channel:        normalizeChannelKey(msg.Group),
			Status:         ApprovalStatusPending,
			Options:        approvalSpec.Options,
			RequireConfirm: approvalSpec.RequireConfirm,
			ConfirmTitle:   approvalSpec.ConfirmTitle,
			ConfirmBody:    approvalSpec.ConfirmBody,
			RiskLevel:      approvalSpec.RiskLevel,
			Meta:           approvalSpec.Meta,
			CreatedAt:      now,
			ExpiresAt:      now.Add(time.Duration(approvalSpec.TTLSeconds) * time.Second),
		}
		createdApproval = &rec
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	prevMsgs := append([]PushMessage(nil), s.state.Messages...)
	prevApprovals := append([]ApprovalRecord(nil), s.state.Approvals...)

	s.state.Messages = pruneStoredMessages(append([]PushMessage{msg}, s.state.Messages...))
	if createdApproval != nil {
		s.state.Approvals = append([]ApprovalRecord{*createdApproval}, s.state.Approvals...)
		if len(s.state.Approvals) > maxStoredApprovals {
			s.state.Approvals = s.state.Approvals[:maxStoredApprovals]
		}
	}
	if err := s.saveLocked(); err != nil {
		s.state.Messages = prevMsgs
		s.state.Approvals = prevApprovals
		return PushMessage{}, err
	}
	if createdApproval != nil {
		cp := cloneApproval(*createdApproval)
		msg.Approval = &cp
	}
	return msg, nil
}

// pruneStoredMessages enforces a per-channel retention cap so one high-volume
// channel cannot evict low-volume channels, while still bounding total state size.
func pruneStoredMessages(msgs []PushMessage) []PushMessage {
	if len(msgs) <= maxStoredMessagesPerChannel {
		return msgs
	}
	counts := make(map[string]int, 16)
	kept := make([]PushMessage, 0, min(len(msgs), maxStoredMessagesTotal))
	for _, m := range msgs {
		key := normalizeChannelKey(m.Group)
		if counts[key] >= maxStoredMessagesPerChannel {
			continue
		}
		counts[key]++
		kept = append(kept, m)
		if len(kept) >= maxStoredMessagesTotal {
			break
		}
	}
	return kept
}

func (s *Store) SetChannelMute(channel string, durationHours int) (map[string]int64, error) {
	key := normalizeChannelKey(channel)
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.state.MutedChannels == nil {
		s.state.MutedChannels = map[string]int64{}
	}
	if durationHours < 0 {
		delete(s.state.MutedChannels, key)
	} else if durationHours == 0 {
		s.state.MutedChannels[key] = 0
	} else {
		s.state.MutedChannels[key] = time.Now().Add(time.Duration(durationHours) * time.Hour).Unix()
	}
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	return s.activeMutedLocked(), nil
}

func (s *Store) IsChannelMuted(channel string) bool {
	key := normalizeChannelKey(channel)
	s.mu.Lock()
	defer s.mu.Unlock()

	until, ok := s.state.MutedChannels[key]
	if !ok {
		return false
	}
	if until == 0 {
		return true
	}
	if time.Now().Unix() < until {
		return true
	}
	// Expired mute: clean up cleanly.
	delete(s.state.MutedChannels, key)
	_ = s.saveLocked()
	return false
}

func (s *Store) ActiveMutedChannels() map[string]int64 {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.activeMutedLocked()
}

func (s *Store) UnreadCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	muted := s.activeMutedLocked()
	count := 0
	for _, m := range s.state.Messages {
		if m.Read {
			continue
		}
		key := normalizeChannelKey(m.Group)
		if _, isMuted := muted[key]; isMuted {
			continue
		}
		count++
	}
	return count
}

func (s *Store) ResolveChannelDisplayName(channel string) string {
	key := normalizeChannelKey(channel)
	s.mu.RLock()
	defer s.mu.RUnlock()
	if cfg, ok := s.state.ChannelMeta[key]; ok {
		if dn := strings.TrimSpace(cfg.DisplayName); dn != "" {
			return dn
		}
	}
	return key
}

func (s *Store) copyChannelMetaLocked() map[string]ChannelConfig {
	out := make(map[string]ChannelConfig, len(s.state.ChannelMeta))
	for k, v := range s.state.ChannelMeta {
		copied := v
		if v.GradIndex != nil {
			idx := *v.GradIndex
			copied.GradIndex = &idx
		}
		out[k] = copied
	}
	return out
}

func isReservedFolderName(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "全部", "未读", "all", "unread":
		return true
	default:
		return false
	}
}

func (s *Store) ListFolders() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]string, len(s.state.Folders))
	copy(out, s.state.Folders)
	return out
}

func (s *Store) ensureFolderLocked(name string) {
	name = strings.TrimSpace(name)
	if isReservedFolderName(name) {
		return
	}
	for _, f := range s.state.Folders {
		if f == name {
			return
		}
	}
	s.state.Folders = append(s.state.Folders, name)
}

func (s *Store) CreateFolder(name string) ([]string, error) {
	name = strings.TrimSpace(name)
	if isReservedFolderName(name) {
		return nil, errors.New("分组名称无效或与系统内置分类冲突")
	}
	if len([]rune(name)) > 16 {
		return nil, errors.New("分组名称最多 16 个字")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, f := range s.state.Folders {
		if f == name {
			return nil, errors.New("该分组已存在")
		}
	}
	s.state.Folders = append(s.state.Folders, name)
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	out := make([]string, len(s.state.Folders))
	copy(out, s.state.Folders)
	return out, nil
}

func (s *Store) RenameFolder(oldName, newName string) ([]string, map[string]ChannelConfig, error) {
	oldName = strings.TrimSpace(oldName)
	newName = strings.TrimSpace(newName)
	if oldName == "" || isReservedFolderName(newName) {
		return nil, nil, errors.New("分组名称无效或与系统内置分类冲突")
	}
	if len([]rune(newName)) > 16 {
		return nil, nil, errors.New("分组名称最多 16 个字")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	idx := -1
	for i, f := range s.state.Folders {
		if f == oldName {
			idx = i
		} else if f == newName {
			return nil, nil, errors.New("目标分组名已存在")
		}
	}
	if idx < 0 {
		return nil, nil, errors.New("原分组不存在")
	}
	s.state.Folders[idx] = newName
	for chKey, cfg := range s.state.ChannelMeta {
		if cfg.Folder == oldName {
			cfg.Folder = newName
			s.state.ChannelMeta[chKey] = cfg
		}
	}
	if err := s.saveLocked(); err != nil {
		return nil, nil, err
	}
	folders := make([]string, len(s.state.Folders))
	copy(folders, s.state.Folders)
	return folders, s.copyChannelMetaLocked(), nil
}

func (s *Store) DeleteFolder(name string) ([]string, map[string]ChannelConfig, error) {
	name = strings.TrimSpace(name)
	s.mu.Lock()
	defer s.mu.Unlock()
	kept := make([]string, 0, len(s.state.Folders))
	for _, f := range s.state.Folders {
		if f != name {
			kept = append(kept, f)
		}
	}
	s.state.Folders = kept
	for chKey, cfg := range s.state.ChannelMeta {
		if cfg.Folder == name {
			cfg.Folder = ""
			if cfg.DisplayName == "" && cfg.AvatarURL == "" && cfg.GradIndex == nil && !cfg.Pinned {
				delete(s.state.ChannelMeta, chKey)
			} else {
				s.state.ChannelMeta[chKey] = cfg
			}
		}
	}
	if err := s.saveLocked(); err != nil {
		return nil, nil, err
	}
	folders := make([]string, len(s.state.Folders))
	copy(folders, s.state.Folders)
	return folders, s.copyChannelMetaLocked(), nil
}

func (s *Store) GetChannelConfigs() map[string]ChannelConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.copyChannelMetaLocked()
}

func (s *Store) UpdateChannelConfig(channel string, patch ChannelConfigPatch) (map[string]ChannelConfig, error) {
	key := normalizeChannelKey(channel)
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.state.ChannelMeta == nil {
		s.state.ChannelMeta = map[string]ChannelConfig{}
	}
	cur := s.state.ChannelMeta[key]
	if patch.DisplayName != nil {
		dn := strings.TrimSpace(*patch.DisplayName)
		if dn == "" || dn == key {
			cur.DisplayName = ""
		} else {
			runes := []rune(dn)
			if len(runes) > 32 {
				dn = string(runes[:32])
			}
			cur.DisplayName = dn
		}
	}
	if patch.AvatarURL != nil {
		u := strings.TrimSpace(*patch.AvatarURL)
		if u == "" {
			cur.AvatarURL = ""
		} else if isSafeMediaURL(u) {
			cur.AvatarURL = u
		}
	}
	if patch.GradIndex != nil {
		idx := *patch.GradIndex
		if idx < 0 {
			cur.GradIndex = nil
		} else {
			norm := idx % len(avatarGradients)
			cur.GradIndex = &norm
		}
	}
	if patch.Pinned != nil {
		cur.Pinned = *patch.Pinned
	}
	if patch.Folder != nil {
		f := strings.TrimSpace(*patch.Folder)
		if isReservedFolderName(f) {
			cur.Folder = ""
		} else {
			cur.Folder = f
			s.ensureFolderLocked(f)
		}
	}
	if cur.DisplayName == "" && cur.AvatarURL == "" && cur.GradIndex == nil && !cur.Pinned && cur.Folder == "" {
		delete(s.state.ChannelMeta, key)
	} else {
		s.state.ChannelMeta[key] = cur
	}
	if err := s.saveLocked(); err != nil {
		return nil, err
	}
	return s.copyChannelMetaLocked(), nil
}

func (s *Store) ResolveAvatarURL(msg PushMessage) string {
	if msg.Avatar != "" && isSafeMediaURL(msg.Avatar) {
		return msg.Avatar
	}
	key := normalizeChannelKey(msg.Group)
	s.mu.RLock()
	cfg, ok := s.state.ChannelMeta[key]
	s.mu.RUnlock()
	if ok && cfg.AvatarURL != "" && isSafeMediaURL(cfg.AvatarURL) {
		return cfg.AvatarURL
	}
	return "/api/avatar/" + strings.ReplaceAll(key, "/", "_") + ".png"
}

func (s *Store) activeMutedLocked() map[string]int64 {
	now := time.Now().Unix()
	out := make(map[string]int64)
	for k, until := range s.state.MutedChannels {
		if until == 0 || until > now {
			out[k] = until
		}
	}
	return out
}

func (s *Store) MarkChannelRead(channel string) (int, error) {
	target := strings.TrimSpace(channel)
	s.mu.Lock()
	defer s.mu.Unlock()

	changed := 0
	for i := range s.state.Messages {
		if s.state.Messages[i].Read {
			continue
		}
		if target == "" || normalizeChannelKey(s.state.Messages[i].Group) == normalizeChannelKey(target) {
			s.state.Messages[i].Read = true
			changed++
		}
	}
	if changed == 0 {
		return 0, nil
	}
	return changed, s.saveLocked()
}

func (s *Store) MarkMessageRead(id string) (bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	for i := range s.state.Messages {
		if s.state.Messages[i].ID == id {
			if s.state.Messages[i].Read {
				return false, nil
			}
			s.state.Messages[i].Read = true
			return true, s.saveLocked()
		}
	}
	return false, nil
}

func (s *Store) ListMessages() []PushMessage {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.attachApprovalsLocked(s.state.Messages)
}

func (s *Store) DeleteMessage(id string) (bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	filtered := s.state.Messages[:0]
	removed := false
	for _, m := range s.state.Messages {
		if m.ID == id {
			removed = true
			continue
		}
		filtered = append(filtered, m)
	}
	if !removed {
		return false, nil
	}
	s.state.Messages = filtered
	return true, s.saveLocked()
}

func (s *Store) ClearMessages() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state.Messages = []PushMessage{}
	return s.saveLocked()
}

func (s *Store) ClearChannelMessages(channel string) (int, error) {
	key := normalizeChannelKey(channel)
	s.mu.Lock()
	defer s.mu.Unlock()

	filtered := make([]PushMessage, 0, len(s.state.Messages))
	removed := 0
	for _, m := range s.state.Messages {
		if normalizeChannelKey(m.Group) == key {
			removed++
			continue
		}
		filtered = append(filtered, m)
	}
	if removed == 0 {
		return 0, nil
	}
	s.state.Messages = filtered
	return removed, s.saveLocked()
}

func (s *Store) saveLocked() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("create state dir: %w", err)
	}
	encoded, err := json.MarshalIndent(s.state, "", "  ")
	if err != nil {
		return fmt.Errorf("encode state: %w", err)
	}
	encoded = append(encoded, '\n')

	tmpPath := s.path + ".tmp"
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("create temp state file: %w", err)
	}
	if _, err := f.Write(encoded); err != nil {
		f.Close()
		os.Remove(tmpPath)
		return fmt.Errorf("write temp state file: %w", err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmpPath)
		return fmt.Errorf("sync temp state file: %w", err)
	}
	if err := f.Close(); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("close temp state file: %w", err)
	}
	if err := os.Rename(tmpPath, s.path); err != nil {
		os.Remove(tmpPath)
		return fmt.Errorf("replace state file: %w", err)
	}
	return nil
}

func randomHex(nBytes int) (string, error) {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
