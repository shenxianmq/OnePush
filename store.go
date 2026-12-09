package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"
)

const (
	maxStoredMessages    = 200
	defaultFlushInterval = 200 * time.Millisecond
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
	ID        string           `json:"id"`
	Title     string           `json:"title"`
	Body      string           `json:"body"`
	Group     string           `json:"group,omitempty"`
	URL       string           `json:"url,omitempty"`
	Images    []string         `json:"images,omitempty"`
	Avatar    string           `json:"avatar,omitempty"`
	Buttons   [][]InlineButton `json:"buttons,omitempty"`
	KV        [][2]string      `json:"kv,omitempty"`
	Folder    string           `json:"folder,omitempty"`
	Level     string           `json:"level,omitempty"`
	Read      bool             `json:"read,omitempty"`
	CreatedAt time.Time        `json:"created_at"`
}

type persistedState struct {
	VAPIDPublicKey  string                   `json:"vapid_public_key"`
	VAPIDPrivateKey string                   `json:"vapid_private_key"`
	APIToken        string                   `json:"api_token"`
	Subscriptions   []DeviceSubscription     `json:"subscriptions"`
	Messages        []PushMessage            `json:"messages"`
	// MutedChannels maps normalized channel name -> unix timestamp until unmuted (0 = permanent).
	MutedChannels map[string]int64         `json:"muted_channels,omitempty"`
	ChannelMeta   map[string]ChannelConfig `json:"channel_meta,omitempty"`
	Folders       []string                 `json:"folders,omitempty"`
	Auth          *AuthAccount             `json:"auth,omitempty"`
	Sessions      []AuthSession            `json:"sessions,omitempty"`
	PushTokens    []PushToken              `json:"push_tokens,omitempty"`
}

type Store struct {
	mu                    sync.RWMutex
	path                  string
	tokenOverride         string
	state                 persistedState
	afterAuthSnapshotHook func() // test-only hook invoked after snapshotting auth credentials

	lastUsedMu sync.Mutex
	lastUsed   map[string]int64 // PushToken.ID -> unix nano

	persistMu      sync.Mutex
	flushMu        sync.Mutex
	flushInterval  time.Duration
	flushTimer     *time.Timer
	flushScheduled bool
	flushRunning   bool
	dirtyGen       uint64
	flushedGen     uint64
	closed         bool
	flushWG        sync.WaitGroup
}

func LoadOrCreateStore(path string, tokenOverride string) (*Store, bool, error) {
	s := &Store{
		path:          path,
		tokenOverride: strings.TrimSpace(tokenOverride),
		lastUsed:      make(map[string]int64),
		flushInterval: defaultFlushInterval,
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
		if err := s.SaveNow(); err != nil {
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
		if err := s.SaveNow(); err != nil {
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
	count := len(s.state.Subscriptions)
	s.mu.Unlock()

	if err := s.SaveNow(); err != nil {
		return 0, err
	}
	return count, nil
}

func (s *Store) RemoveSubscription(endpoint string) (bool, error) {
	endpoint = strings.TrimSpace(endpoint)
	if endpoint == "" {
		return false, nil
	}

	s.mu.Lock()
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
		s.mu.Unlock()
		return false, nil
	}
	s.state.Subscriptions = filtered
	s.mu.Unlock()

	if err := s.SaveNow(); err != nil {
		return true, err
	}
	return true, nil
}

func (s *Store) HasMatchingSubscription(target DeviceSubscription) bool {
	ep := strings.TrimSpace(target.Endpoint)
	p256 := strings.TrimSpace(target.P256dh)
	auth := strings.TrimSpace(target.Auth)
	if ep == "" {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, sub := range s.state.Subscriptions {
		if sub.Endpoint == ep && sub.P256dh == p256 && sub.Auth == auth {
			return true
		}
	}
	return false
}

func (s *Store) RemoveSubscriptionIfMatch(target DeviceSubscription) (bool, error) {
	ep := strings.TrimSpace(target.Endpoint)
	p256 := strings.TrimSpace(target.P256dh)
	auth := strings.TrimSpace(target.Auth)
	if ep == "" {
		return false, nil
	}

	s.mu.Lock()
	filtered := s.state.Subscriptions[:0]
	removed := false
	for _, sub := range s.state.Subscriptions {
		if sub.Endpoint == ep && sub.P256dh == p256 && sub.Auth == auth {
			removed = true
			continue
		}
		filtered = append(filtered, sub)
	}
	if !removed {
		s.mu.Unlock()
		return false, nil
	}
	s.state.Subscriptions = filtered
	s.mu.Unlock()

	if err := s.SaveNow(); err != nil {
		return true, err
	}
	return true, nil
}

func (s *Store) ListSubscriptions() []DeviceSubscription {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]DeviceSubscription, len(s.state.Subscriptions))
	copy(out, s.state.Subscriptions)
	return out
}

type NewMessageInput struct {
	Title   string
	Body    string
	Group   string
	URL     string
	Images  []string
	Avatar  string
	Buttons [][]InlineButton
	KV      [][2]string
	Folder  string
	Level   string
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
	msg := PushMessage{
		ID:        id,
		Title:     strings.TrimSpace(in.Title),
		Body:      strings.TrimSpace(in.Body),
		Group:     strings.TrimSpace(in.Group),
		URL:       strings.TrimSpace(in.URL),
		Images:    cleanImages,
		Avatar:    cleanAvatar,
		Buttons:   cleanButtons,
		KV:        cleanKV,
		Folder:    strings.TrimSpace(in.Folder),
		Level:     level,
		CreatedAt: time.Now().UTC(),
	}
	if msg.Title == "" {
		if len(msg.Images) > 0 && msg.Body == "" {
			msg.Title = "图片消息"
		} else {
			msg.Title = "新通知"
		}
	}

	s.mu.Lock()
	s.state.Messages = append([]PushMessage{msg}, s.state.Messages...)
	if len(s.state.Messages) > maxStoredMessages {
		s.state.Messages = s.state.Messages[:maxStoredMessages]
	}
	s.mu.Unlock()

	s.markDirty()
	return msg, nil
}

func (s *Store) SetChannelMute(channel string, durationHours int) (map[string]int64, error) {
	key := normalizeChannelKey(channel)
	s.mu.Lock()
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
	active := s.activeMutedLocked()
	s.mu.Unlock()

	if err := s.SaveNow(); err != nil {
		return nil, err
	}
	return active, nil
}

func (s *Store) IsChannelMuted(channel string) bool {
	key := normalizeChannelKey(channel)
	now := time.Now().Unix()

	s.mu.RLock()
	until, ok := s.state.MutedChannels[key]
	s.mu.RUnlock()
	if !ok {
		return false
	}
	if until == 0 || now < until {
		return true
	}

	// Expired mute: upgrade to write lock, re-check, and clean up lazily.
	s.mu.Lock()
	until, ok = s.state.MutedChannels[key]
	if !ok {
		s.mu.Unlock()
		return false
	}
	if until == 0 || now < until {
		s.mu.Unlock()
		return true
	}
	delete(s.state.MutedChannels, key)
	s.mu.Unlock()

	s.markDirty()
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
	for _, f := range s.state.Folders {
		if f == name {
			s.mu.Unlock()
			return nil, errors.New("该分组已存在")
		}
	}
	s.state.Folders = append(s.state.Folders, name)
	out := make([]string, len(s.state.Folders))
	copy(out, s.state.Folders)
	s.mu.Unlock()

	if err := s.SaveNow(); err != nil {
		return nil, err
	}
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
	idx := -1
	for i, f := range s.state.Folders {
		if f == oldName {
			idx = i
		} else if f == newName {
			s.mu.Unlock()
			return nil, nil, errors.New("目标分组名已存在")
		}
	}
	if idx < 0 {
		s.mu.Unlock()
		return nil, nil, errors.New("原分组不存在")
	}
	s.state.Folders[idx] = newName
	for chKey, cfg := range s.state.ChannelMeta {
		if cfg.Folder == oldName {
			cfg.Folder = newName
			s.state.ChannelMeta[chKey] = cfg
		}
	}
	folders := make([]string, len(s.state.Folders))
	copy(folders, s.state.Folders)
	meta := s.copyChannelMetaLocked()
	s.mu.Unlock()

	if err := s.SaveNow(); err != nil {
		return nil, nil, err
	}
	return folders, meta, nil
}

func (s *Store) DeleteFolder(name string) ([]string, map[string]ChannelConfig, error) {
	name = strings.TrimSpace(name)
	s.mu.Lock()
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
	folders := make([]string, len(s.state.Folders))
	copy(folders, s.state.Folders)
	meta := s.copyChannelMetaLocked()
	s.mu.Unlock()

	if err := s.SaveNow(); err != nil {
		return nil, nil, err
	}
	return folders, meta, nil
}

func (s *Store) GetChannelConfigs() map[string]ChannelConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.copyChannelMetaLocked()
}

func (s *Store) UpdateChannelConfig(channel string, patch ChannelConfigPatch) (map[string]ChannelConfig, error) {
	key := normalizeChannelKey(channel)
	s.mu.Lock()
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
	meta := s.copyChannelMetaLocked()
	s.mu.Unlock()

	if err := s.SaveNow(); err != nil {
		return nil, err
	}
	return meta, nil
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
	s.mu.Unlock()
	if changed == 0 {
		return 0, nil
	}
	return changed, s.SaveNow()
}

func (s *Store) MarkMessageRead(id string) (bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return false, nil
	}
	s.mu.Lock()
	changed := false
	for i := range s.state.Messages {
		if s.state.Messages[i].ID == id {
			if s.state.Messages[i].Read {
				s.mu.Unlock()
				return false, nil
			}
			s.state.Messages[i].Read = true
			changed = true
			break
		}
	}
	s.mu.Unlock()
	if !changed {
		return false, nil
	}
	return true, s.SaveNow()
}

func (s *Store) ListMessages() []PushMessage {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]PushMessage, len(s.state.Messages))
	copy(out, s.state.Messages)
	return out
}

func (s *Store) DeleteMessage(id string) (bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return false, nil
	}
	s.mu.Lock()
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
		s.mu.Unlock()
		return false, nil
	}
	s.state.Messages = filtered
	s.mu.Unlock()
	return true, s.SaveNow()
}

func (s *Store) ClearMessages() error {
	s.mu.Lock()
	s.state.Messages = []PushMessage{}
	s.mu.Unlock()
	return s.SaveNow()
}

func (s *Store) ClearChannelMessages(channel string) (int, error) {
	key := normalizeChannelKey(channel)
	s.mu.Lock()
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
		s.mu.Unlock()
		return 0, nil
	}
	s.state.Messages = filtered
	s.mu.Unlock()
	return removed, s.SaveNow()
}

func (s *Store) scheduleFlushLocked() {
	if s.closed || s.flushScheduled || s.flushRunning {
		return
	}
	interval := s.flushInterval
	if interval <= 0 {
		interval = defaultFlushInterval
	}
	s.flushScheduled = true
	s.flushWG.Add(1)
	s.flushTimer = time.AfterFunc(interval, func() {
		defer s.flushWG.Done()
		_ = s.flushDirty()
	})
}

func (s *Store) markDirty() {
	s.flushMu.Lock()
	s.dirtyGen++
	s.scheduleFlushLocked()
	s.flushMu.Unlock()
}

func (s *Store) flushDirty() error {
	s.flushMu.Lock()
	s.flushTimer = nil
	s.flushScheduled = false
	if s.dirtyGen <= s.flushedGen || s.flushRunning {
		s.flushMu.Unlock()
		return nil
	}
	s.flushRunning = true
	s.flushMu.Unlock()

	err := s.persistSnapshot()

	s.flushMu.Lock()
	s.flushRunning = false
	if err != nil {
		log.Printf("async state flush failed: %v", err)
	}
	if !s.closed && s.dirtyGen > s.flushedGen {
		s.scheduleFlushLocked()
	}
	s.flushMu.Unlock()
	return err
}

// SaveNow synchronously persists the current state snapshot to disk.
// Used for low-frequency security-critical writes (auth, sessions, push token management).
func (s *Store) SaveNow() error {
	s.flushMu.Lock()
	s.dirtyGen++
	s.flushMu.Unlock()
	return s.persistSnapshot()
}

// Flush cancels any pending coalesced timer, waits for in-flight background flushes,
// and synchronously writes any remaining dirty state to disk.
func (s *Store) Flush() error {
	s.flushMu.Lock()
	if s.flushTimer != nil {
		if s.flushTimer.Stop() {
			s.flushScheduled = false
			s.flushWG.Done()
		}
		s.flushTimer = nil
	}
	s.flushMu.Unlock()

	s.flushWG.Wait()

	s.flushMu.Lock()
	needsFlush := s.dirtyGen > s.flushedGen
	s.flushMu.Unlock()
	if !needsFlush {
		return nil
	}
	return s.persistSnapshot()
}

// Close marks the store closed (preventing new background flush timers) and flushes all dirty state.
func (s *Store) Close() error {
	s.flushMu.Lock()
	s.closed = true
	if s.flushTimer != nil {
		if s.flushTimer.Stop() {
			s.flushScheduled = false
			s.flushWG.Done()
		}
		s.flushTimer = nil
	}
	s.flushMu.Unlock()

	s.flushWG.Wait()

	s.flushMu.Lock()
	needsFlush := s.dirtyGen > s.flushedGen
	s.flushMu.Unlock()
	if !needsFlush {
		return nil
	}
	return s.persistSnapshot()
}

func (s *Store) encodeSnapshot() ([]byte, uint64, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	s.flushMu.Lock()
	gen := s.dirtyGen
	s.flushMu.Unlock()

	snapshot := s.state
	if len(s.state.PushTokens) > 0 {
		tokens := make([]PushToken, len(s.state.PushTokens))
		copy(tokens, s.state.PushTokens)
		s.lastUsedMu.Lock()
		for i := range tokens {
			if ts, ok := s.lastUsed[tokens[i].ID]; ok && ts > 0 {
				if tokens[i].LastUsedAt == nil || ts > tokens[i].LastUsedAt.UnixNano() {
					t := time.Unix(0, ts).UTC()
					tokens[i].LastUsedAt = &t
				}
			}
		}
		s.lastUsedMu.Unlock()
		snapshot.PushTokens = tokens
	}

	encoded, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		return nil, 0, fmt.Errorf("encode state: %w", err)
	}
	encoded = append(encoded, '\n')
	return encoded, gen, nil
}

func (s *Store) persistSnapshot() error {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()

	s.flushMu.Lock()
	if s.flushedGen >= s.dirtyGen {
		s.flushMu.Unlock()
		return nil
	}
	s.flushMu.Unlock()

	encoded, gen, err := s.encodeSnapshot()
	if err != nil {
		return err
	}
	if err := s.writeStateFile(encoded); err != nil {
		return err
	}

	s.flushMu.Lock()
	if gen > s.flushedGen {
		s.flushedGen = gen
	}
	s.flushMu.Unlock()
	return nil
}

func (s *Store) writeStateFile(encoded []byte) error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("create state dir: %w", err)
	}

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
