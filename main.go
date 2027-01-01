// discord-lite server: lightweight Discord-like backend.
// Single binary, JSON file storage, REST + WebSocket signaling for WebRTC mesh voice.
package main

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"flag"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
	"golang.org/x/crypto/bcrypt"
)

// ---------------- data model ----------------

type User struct {
	ID           string `json:"id"`
	Username     string `json:"username"`
	PasswordHash string `json:"passwordHash"`
	Token        string `json:"token"`
	CreatedAt    int64  `json:"createdAt"`
}

type PermissionSet struct {
	Connect string `json:"connect"` // all | admin | none
	Speak   string `json:"speak"`   // all | admin | none
	Stream  string `json:"stream"`  // all | admin | none
}

func defaultPerms() PermissionSet {
	return PermissionSet{Connect: "all", Speak: "all", Stream: "all"}
}

type Channel struct {
	ID          string        `json:"id"`
	GuildID     string        `json:"guildId"`
	Name        string        `json:"name"`
	Type        string        `json:"type"` // text | voice
	Permissions PermissionSet `json:"permissions"`
	Position    int           `json:"position"`
	CreatedAt   int64         `json:"createdAt"`
}

type Guild struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	OwnerID    string `json:"ownerId"`
	InviteCode string `json:"inviteCode"`
	CreatedAt  int64  `json:"createdAt"`
}

type Member struct {
	GuildID  string `json:"guildId"`
	UserID   string `json:"userId"`
	Role     string `json:"role"` // owner | admin | member
	JoinedAt int64  `json:"joinedAt"`
}

type Message struct {
	ID        string `json:"id"`
	ChannelID string `json:"channelId"`
	UserID    string `json:"userId"`
	Username  string `json:"username"`
	Content   string `json:"content"`
	CreatedAt int64  `json:"createdAt"`
}

type VoiceState struct {
	UserID    string `json:"userId"`
	Username  string `json:"username"`
	ChannelID string `json:"channelId"`
	Mic       bool   `json:"mic"`
	Cam       bool   `json:"cam"`
	Screen    bool   `json:"screen"`
}

type Data struct {
	Users    map[string]*User      `json:"users"`
	Guilds   map[string]*Guild     `json:"guilds"`
	Channels map[string]*Channel   `json:"channels"`
	Members  map[string]*Member    `json:"members"`
	Messages map[string][]*Message `json:"messages"`
}

func newData() *Data {
	return &Data{
		Users:    map[string]*User{},
		Guilds:   map[string]*Guild{},
		Channels: map[string]*Channel{},
		Members:  map[string]*Member{},
		Messages: map[string][]*Message{},
	}
}

// ---------------- helpers ----------------

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func newID() string { return randHex(12) }

func memberKey(guildID, userID string) string { return guildID + ":" + userID }

func isAdmin(role string) bool { return role == "owner" || role == "admin" }

func permAllowed(perm, role string) bool {
	switch perm {
	case "all":
		return true
	case "admin":
		return isAdmin(role)
	case "none", "":
		return false
	}
	return false
}

// ---------------- server ----------------

type Client struct {
	userID string
	conn   *websocket.Conn
	send   chan []byte
	once   sync.Once
}

func (c *Client) sendJSON(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	select {
	case c.send <- b:
	default:
	}
}

func (c *Client) closeSend() {
	c.once.Do(func() { close(c.send) })
}

type Server struct {
	mu       sync.Mutex
	data     *Data
	dataPath string

	// shared secret: if non-empty, every /api/* and /ws request must present it
	// (header X-DL-Secret or ?secret=).
	secret string

	clientsMu sync.Mutex
	clients   map[string]*Client // userID -> client

	voiceMu sync.Mutex
	voice   map[string]map[string]*VoiceState // channelID -> userID -> state

	upgrader websocket.Upgrader

	iceServers []map[string]any
}

func (s *Server) saveLocked() {
	b, err := json.MarshalIndent(s.data, "", "  ")
	if err != nil {
		log.Println("marshal data:", err)
		return
	}
	tmp := s.dataPath + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		log.Println("write data:", err)
		return
	}
	if err := os.Rename(tmp, s.dataPath); err != nil {
		log.Println("rename data:", err)
	}
}

func (s *Server) loadData() {
	s.data = newData()
	b, err := os.ReadFile(s.dataPath)
	if err != nil {
		if !os.IsNotExist(err) {
			log.Println("read data:", err)
		}
		return
	}
	if len(b) == 0 {
		return
	}
	if err := json.Unmarshal(b, s.data); err != nil {
		log.Println("parse data:", err)
		return
	}
	if s.data.Users == nil {
		s.data.Users = map[string]*User{}
	}
	if s.data.Guilds == nil {
		s.data.Guilds = map[string]*Guild{}
	}
	if s.data.Channels == nil {
		s.data.Channels = map[string]*Channel{}
	}
	if s.data.Members == nil {
		s.data.Members = map[string]*Member{}
	}
	if s.data.Messages == nil {
		s.data.Messages = map[string][]*Message{}
	}
	// rebuild password hashes are stored; nothing else needed.
}

// ---------------- http helpers ----------------

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}

func (s *Server) authUser(r *http.Request) *User {
	token := ""
	if h := r.Header.Get("Authorization"); strings.HasPrefix(h, "Bearer ") {
		token = strings.TrimPrefix(h, "Bearer ")
	}
	if token == "" {
		token = r.URL.Query().Get("token")
	}
	if token == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, u := range s.data.Users {
		if u.Token == token && token != "" {
			return u
		}
	}
	return nil
}

func (s *Server) secretOK(r *http.Request) bool {
	if s.secret == "" {
		return true
	}
	got := r.Header.Get("X-DL-Secret")
	if got == "" {
		got = r.URL.Query().Get("secret")
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(s.secret)) == 1
}

func (s *Server) auth(next func(w http.ResponseWriter, r *http.Request, u *User)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u := s.authUser(r)
		if u == nil {
			writeErr(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		next(w, r, u)
	}
}

func (s *Server) roleInGuild(u *User, guildID string) string {
	m := s.data.Members[memberKey(guildID, u.ID)]
	if m == nil {
		return ""
	}
	return m.Role
}

// ---------------- guild view ----------------

type MemberView struct {
	UserID   string `json:"userId"`
	Username string `json:"username"`
	Role     string `json:"role"`
}

type GuildView struct {
	ID         string        `json:"id"`
	Name       string        `json:"name"`
	OwnerID    string        `json:"ownerId"`
	InviteCode string        `json:"inviteCode"`
	Role       string        `json:"role"`
	Channels   []*Channel    `json:"channels"`
	Members    []*MemberView `json:"members"`
	CreatedAt  int64         `json:"createdAt"`
}

func (s *Server) guildView(u *User, g *Guild) *GuildView {
	gv := &GuildView{
		ID:         g.ID,
		Name:       g.Name,
		OwnerID:    g.OwnerID,
		InviteCode: g.InviteCode,
		Role:       s.roleInGuild(u, g.ID),
		CreatedAt:  g.CreatedAt,
	}
	for _, ch := range s.data.Channels {
		if ch.GuildID == g.ID {
			gv.Channels = append(gv.Channels, ch)
		}
	}
	for _, m := range s.data.Members {
		if m.GuildID == g.ID {
			name := ""
			if usr := s.data.Users[m.UserID]; usr != nil {
				name = usr.Username
			}
			gv.Members = append(gv.Members, &MemberView{UserID: m.UserID, Username: name, Role: m.Role})
		}
	}
	// stable order: text channels first, then voice, by position then name
	// (kept simple; client sorts too)
	return gv
}

func (s *Server) userGuildsLocked(u *User) []*Guild {
	var out []*Guild
	for _, g := range s.data.Guilds {
		if s.data.Members[memberKey(g.ID, u.ID)] != nil {
			out = append(out, g)
		}
	}
	return out
}

// ---------------- HTTP handlers: auth ----------------

func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad request")
		return
	}
	req.Username = strings.TrimSpace(req.Username)
	if len(req.Username) < 2 || len(req.Username) > 32 {
		writeErr(w, 400, "username must be 2-32 chars")
		return
	}
	if len(req.Password) < 4 {
		writeErr(w, 400, "password too short (min 4)")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, u := range s.data.Users {
		if strings.EqualFold(u.Username, req.Username) {
			writeErr(w, 409, "username taken")
			return
		}
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		writeErr(w, 500, "hash error")
		return
	}
	u := &User{
		ID:           newID(),
		Username:     req.Username,
		PasswordHash: string(hash),
		Token:        randHex(24),
		CreatedAt:    time.Now().UnixMilli(),
	}
	s.data.Users[u.ID] = u
	s.saveLocked()
	writeJSON(w, 200, map[string]any{"token": u.Token, "user": map[string]any{"id": u.ID, "username": u.Username}})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad request")
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var found *User
	for _, u := range s.data.Users {
		if strings.EqualFold(u.Username, strings.TrimSpace(req.Username)) {
			found = u
			break
		}
	}
	if found == nil || bcrypt.CompareHashAndPassword([]byte(found.PasswordHash), []byte(req.Password)) != nil {
		writeErr(w, 401, "wrong username or password")
		return
	}
	// refresh token
	found.Token = randHex(24)
	s.saveLocked()
	writeJSON(w, 200, map[string]any{"token": found.Token, "user": map[string]any{"id": found.ID, "username": found.Username}})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request, u *User) {
	s.mu.Lock()
	defer s.mu.Unlock()
	guilds := s.userGuildsLocked(u)
	views := make([]*GuildView, 0, len(guilds))
	for _, g := range guilds {
		views = append(views, s.guildView(u, g))
	}
	writeJSON(w, 200, map[string]any{
		"user":   map[string]any{"id": u.ID, "username": u.Username},
		"guilds": views,
	})
}

// ---------------- HTTP handlers: guilds ----------------

func (s *Server) handleCreateGuild(w http.ResponseWriter, r *http.Request, u *User) {
	var req struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad request")
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "My server"
	}
	s.mu.Lock()
	g := &Guild{
		ID:         newID(),
		Name:       name,
		OwnerID:    u.ID,
		InviteCode: randHex(4),
		CreatedAt:  time.Now().UnixMilli(),
	}
	s.data.Guilds[g.ID] = g
	s.data.Members[memberKey(g.ID, u.ID)] = &Member{GuildID: g.ID, UserID: u.ID, Role: "owner", JoinedAt: time.Now().UnixMilli()}

	// default channels
	text := &Channel{ID: newID(), GuildID: g.ID, Name: "general", Type: "text", Permissions: defaultPerms(), Position: 0, CreatedAt: time.Now().UnixMilli()}
	voice := &Channel{ID: newID(), GuildID: g.ID, Name: "General", Type: "voice", Permissions: defaultPerms(), Position: 1, CreatedAt: time.Now().UnixMilli()}
	s.data.Channels[text.ID] = text
	s.data.Channels[voice.ID] = voice

	s.saveLocked()
	view := s.guildView(u, g)
	s.mu.Unlock()
	writeJSON(w, 200, view)
	s.broadcastGuild(g.ID, map[string]any{"type": "guild_update", "guild": view})
}

func (s *Server) handleJoinGuild(w http.ResponseWriter, r *http.Request, u *User) {
	var req struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad request")
		return
	}
	code := strings.TrimSpace(strings.ToLower(req.Code))
	s.mu.Lock()
	defer s.mu.Unlock()
	var g *Guild
	for _, gg := range s.data.Guilds {
		if strings.ToLower(gg.InviteCode) == code {
			g = gg
			break
		}
	}
	if g == nil {
		writeErr(w, 404, "invite not found")
		return
	}
	key := memberKey(g.ID, u.ID)
	if s.data.Members[key] == nil {
		s.data.Members[key] = &Member{GuildID: g.ID, UserID: u.ID, Role: "member", JoinedAt: time.Now().UnixMilli()}
		s.saveLocked()
	}
	writeJSON(w, 200, s.guildView(u, g))
}

func (s *Server) handleGetGuild(w http.ResponseWriter, r *http.Request, u *User) {
	id := r.PathValue("id")
	s.mu.Lock()
	defer s.mu.Unlock()
	g := s.data.Guilds[id]
	if g == nil || s.roleInGuild(u, id) == "" {
		writeErr(w, 404, "not found")
		return
	}
	writeJSON(w, 200, s.guildView(u, g))
}

func (s *Server) handleCreateChannel(w http.ResponseWriter, r *http.Request, u *User) {
	guildID := r.PathValue("id")
	var req struct {
		Name        string         `json:"name"`
		Type        string         `json:"type"`
		Permissions *PermissionSet `json:"permissions"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad request")
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeErr(w, 400, "name required")
		return
	}
	if req.Type != "text" && req.Type != "voice" {
		req.Type = "text"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !isAdmin(s.roleInGuild(u, guildID)) {
		writeErr(w, 403, "admin only")
		return
	}
	perms := defaultPerms()
	if req.Permissions != nil {
		if req.Permissions.Connect != "" {
			perms.Connect = req.Permissions.Connect
		}
		if req.Permissions.Speak != "" {
			perms.Speak = req.Permissions.Speak
		}
		if req.Permissions.Stream != "" {
			perms.Stream = req.Permissions.Stream
		}
	}
	pos := 0
	for _, ch := range s.data.Channels {
		if ch.GuildID == guildID {
			pos++
		}
	}
	ch := &Channel{ID: newID(), GuildID: guildID, Name: name, Type: req.Type, Permissions: perms, Position: pos, CreatedAt: time.Now().UnixMilli()}
	s.data.Channels[ch.ID] = ch
	s.saveLocked()
	writeJSON(w, 200, ch)
}

func (s *Server) handlePatchChannel(w http.ResponseWriter, r *http.Request, u *User) {
	id := r.PathValue("id")
	var req struct {
		Name        string         `json:"name"`
		Permissions *PermissionSet `json:"permissions"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeErr(w, 400, "bad request")
		return
	}
	s.mu.Lock()
	ch := s.data.Channels[id]
	if ch == nil {
		s.mu.Unlock()
		writeErr(w, 404, "not found")
		return
	}
	if !isAdmin(s.roleInGuild(u, ch.GuildID)) {
		s.mu.Unlock()
		writeErr(w, 403, "admin only")
		return
	}
	if n := strings.TrimSpace(req.Name); n != "" {
		ch.Name = n
	}
	if req.Permissions != nil {
		if req.Permissions.Connect != "" {
			ch.Permissions.Connect = req.Permissions.Connect
		}
		if req.Permissions.Speak != "" {
			ch.Permissions.Speak = req.Permissions.Speak
		}
		if req.Permissions.Stream != "" {
			ch.Permissions.Stream = req.Permissions.Stream
		}
	}
	s.saveLocked()
	guildID := ch.GuildID
	s.mu.Unlock()
	writeJSON(w, 200, ch)
	s.broadcastGuild(guildID, map[string]any{"type": "channel_update", "channel": ch})
}

func (s *Server) handleDeleteChannel(w http.ResponseWriter, r *http.Request, u *User) {
	id := r.PathValue("id")
	s.mu.Lock()
	ch := s.data.Channels[id]
	if ch == nil {
		s.mu.Unlock()
		writeErr(w, 404, "not found")
		return
	}
	if !isAdmin(s.roleInGuild(u, ch.GuildID)) {
		s.mu.Unlock()
		writeErr(w, 403, "admin only")
		return
	}
	delete(s.data.Channels, id)
	guildID := ch.GuildID
	s.saveLocked()
	s.mu.Unlock()
	writeJSON(w, 200, map[string]any{"ok": true})
	s.broadcastGuild(guildID, map[string]any{"type": "channel_delete", "channelId": id})
}

func (s *Server) handleRegenInvite(w http.ResponseWriter, r *http.Request, u *User) {
	guildID := r.PathValue("id")
	s.mu.Lock()
	defer s.mu.Unlock()
	g := s.data.Guilds[guildID]
	if g == nil {
		writeErr(w, 404, "not found")
		return
	}
	if !isAdmin(s.roleInGuild(u, guildID)) {
		writeErr(w, 403, "admin only")
		return
	}
	g.InviteCode = randHex(4)
	s.saveLocked()
	writeJSON(w, 200, map[string]any{"inviteCode": g.InviteCode})
}

func (s *Server) handleChannelMessages(w http.ResponseWriter, r *http.Request, u *User) {
	id := r.PathValue("id")
	s.mu.Lock()
	defer s.mu.Unlock()
	ch := s.data.Channels[id]
	if ch == nil {
		writeErr(w, 404, "not found")
		return
	}
	if s.roleInGuild(u, ch.GuildID) == "" {
		writeErr(w, 403, "not a member")
		return
	}
	msgs := s.data.Messages[id]
	if len(msgs) > 100 {
		msgs = msgs[len(msgs)-100:]
	}
	if msgs == nil {
		msgs = []*Message{}
	}
	writeJSON(w, 200, map[string]any{"messages": msgs})
}

func (s *Server) handleICE(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"iceServers": s.iceServers})
}

// ---------------- broadcast ----------------

func (s *Server) broadcastGuild(guildID string, payload any) {
	b, err := json.Marshal(payload)
	if err != nil {
		return
	}
	s.mu.Lock()
	members := map[string]bool{}
	for _, m := range s.data.Members {
		if m.GuildID == guildID {
			members[m.UserID] = true
		}
	}
	s.mu.Unlock()

	s.clientsMu.Lock()
	clients := make([]*Client, 0, len(members))
	for uid := range members {
		if c := s.clients[uid]; c != nil {
			clients = append(clients, c)
		}
	}
	s.clientsMu.Unlock()

	for _, c := range clients {
		select {
		case c.send <- b:
		default:
		}
	}
}

// sendVoiceSnapshot отправляет клиенту текущие голосовые комнаты гильдий,
// в которых он состоит — чтобы сайдбар сразу показал участников.
func (s *Server) sendVoiceSnapshot(c *Client, userID string) {
	s.mu.Lock()
	guilds := map[string]bool{}
	for _, m := range s.data.Members {
		if m.UserID == userID {
			guilds[m.GuildID] = true
		}
	}
	var channelIDs []string
	for id, ch := range s.data.Channels {
		if ch.Type == "voice" && guilds[ch.GuildID] {
			channelIDs = append(channelIDs, id)
		}
	}
	s.mu.Unlock()

	for _, id := range channelIDs {
		s.voiceMu.Lock()
		parts := make([]*VoiceState, 0, len(s.voice[id]))
		for _, st := range s.voice[id] {
			parts = append(parts, st)
		}
		s.voiceMu.Unlock()
		if len(parts) == 0 {
			continue
		}
		c.sendJSON(map[string]any{"type": "voice_update", "channelId": id, "participants": parts})
	}
}

func (s *Server) broadcastVoice(channelID string) {
	s.mu.Lock()
	ch := s.data.Channels[channelID]
	guildID := ""
	if ch != nil {
		guildID = ch.GuildID
	}
	s.mu.Unlock()
	if guildID == "" {
		return
	}
	s.voiceMu.Lock()
	parts := make([]*VoiceState, 0)
	for _, st := range s.voice[channelID] {
		parts = append(parts, st)
	}
	s.voiceMu.Unlock()
	s.broadcastGuild(guildID, map[string]any{"type": "voice_update", "channelId": channelID, "participants": parts})
}

// ---------------- websocket ----------------

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	u := s.authUser(r)
	if u == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	conn, err := s.upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	c := &Client{userID: u.ID, conn: conn, send: make(chan []byte, 256)}

	s.clientsMu.Lock()
	if old := s.clients[u.ID]; old != nil {
		old.closeSend()
	}
	s.clients[u.ID] = c
	s.clientsMu.Unlock()

	go c.writePump()
	s.sendVoiceSnapshot(c, u.ID)
	c.readPump(s)

	s.clientsMu.Lock()
	if s.clients[u.ID] == c {
		delete(s.clients, u.ID)
	}
	s.clientsMu.Unlock()
	s.removeVoice(u.ID)
	c.closeSend()
	_ = conn.Close()
}

func (c *Client) writePump() {
	for msg := range c.send {
		_ = c.conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if err := c.conn.WriteMessage(websocket.TextMessage, msg); err != nil {
			return
		}
	}
}

type inMsg struct {
	Type      string          `json:"type"`
	ChannelID string          `json:"channelId"`
	GuildID   string          `json:"guildId"`
	Content   string          `json:"content"`
	To        string          `json:"to"`
	Data      json.RawMessage `json:"data"`
	Mic       bool            `json:"mic"`
	Cam       bool            `json:"cam"`
	Screen    bool            `json:"screen"`
}

func (c *Client) readPump(s *Server) {
	for {
		_, raw, err := c.conn.ReadMessage()
		if err != nil {
			return
		}
		var m inMsg
		if err := json.Unmarshal(raw, &m); err != nil {
			continue
		}
		switch m.Type {
		case "ping":
			c.sendJSON(map[string]any{"type": "pong"})
		case "text":
			s.handleText(c, m.ChannelID, m.Content)
		case "voice_join":
			s.handleVoiceJoin(c, m.ChannelID)
		case "voice_leave":
			s.removeVoice(c.userID)
		case "voice_state":
			s.handleVoiceState(c, m.ChannelID, m.Mic, m.Cam, m.Screen)
		case "signal":
			s.handleSignal(c, m.To, m.Data)
		}
	}
}

func (s *Server) handleText(c *Client, channelID, content string) {
	content = strings.TrimSpace(content)
	if content == "" {
		return
	}
	if len(content) > 4000 {
		content = content[:4000]
	}
	s.mu.Lock()
	ch := s.data.Channels[channelID]
	if ch == nil || ch.Type != "text" {
		s.mu.Unlock()
		return
	}
	usr := s.data.Users[c.userID]
	if usr == nil || s.roleInGuild(usr, ch.GuildID) == "" {
		s.mu.Unlock()
		return
	}
	msg := &Message{
		ID:        newID(),
		ChannelID: channelID,
		UserID:    c.userID,
		Username:  usr.Username,
		Content:   content,
		CreatedAt: time.Now().UnixMilli(),
	}
	s.data.Messages[channelID] = append(s.data.Messages[channelID], msg)
	if len(s.data.Messages[channelID]) > 500 {
		s.data.Messages[channelID] = s.data.Messages[channelID][len(s.data.Messages[channelID])-500:]
	}
	guildID := ch.GuildID
	s.saveLocked()
	s.mu.Unlock()
	s.broadcastGuild(guildID, map[string]any{"type": "message", "channelId": channelID, "message": msg})
}

func (s *Server) removeVoice(userID string) {
	s.voiceMu.Lock()
	var rooms []string
	for chID, users := range s.voice {
		if _, ok := users[userID]; ok {
			delete(users, userID)
			rooms = append(rooms, chID)
		}
	}
	s.voiceMu.Unlock()
	for _, chID := range rooms {
		s.broadcastVoice(chID)
	}
}

func (s *Server) handleVoiceJoin(c *Client, channelID string) {
	s.mu.Lock()
	ch := s.data.Channels[channelID]
	usr := s.data.Users[c.userID]
	if ch == nil || ch.Type != "voice" || usr == nil {
		s.mu.Unlock()
		return
	}
	role := s.roleInGuild(usr, ch.GuildID)
	if role == "" || !permAllowed(ch.Permissions.Connect, role) {
		s.mu.Unlock()
		c.sendJSON(map[string]any{"type": "error", "message": "нет доступа к голосовому каналу"})
		return
	}
	username := usr.Username
	s.mu.Unlock()

	// абориген: убрать из прежнего канала
	s.voiceMu.Lock()
	var oldRooms []string
	for chID, users := range s.voice {
		if chID != channelID {
			if _, ok := users[c.userID]; ok {
				delete(users, c.userID)
				oldRooms = append(oldRooms, chID)
			}
		}
	}
	if s.voice[channelID] == nil {
		s.voice[channelID] = map[string]*VoiceState{}
	}
	s.voice[channelID][c.userID] = &VoiceState{
		UserID: c.userID, Username: username, ChannelID: channelID, Mic: true,
	}
	s.voiceMu.Unlock()

	for _, r := range oldRooms {
		s.broadcastVoice(r)
	}
	s.broadcastVoice(channelID)
}

func (s *Server) handleVoiceState(c *Client, channelID string, mic, cam, screen bool) {
	s.voiceMu.Lock()
	users := s.voice[channelID]
	if users == nil {
		s.voiceMu.Unlock()
		return
	}
	st := users[c.userID]
	s.voiceMu.Unlock()
	if st == nil {
		return
	}
	// enforce permissions
	s.mu.Lock()
	ch := s.data.Channels[channelID]
	role := ""
	if ch != nil {
		if usr := s.data.Users[c.userID]; usr != nil {
			role = s.roleInGuild(usr, ch.GuildID)
		}
	}
	s.mu.Unlock()
	if ch == nil {
		return
	}
	if !permAllowed(ch.Permissions.Speak, role) {
		mic = false
	}
	if !permAllowed(ch.Permissions.Stream, role) {
		cam = false
		screen = false
	}
	s.voiceMu.Lock()
	if st2 := s.voice[channelID][c.userID]; st2 != nil {
		st2.Mic = mic
		st2.Cam = cam
		st2.Screen = screen
	}
	s.voiceMu.Unlock()
	s.broadcastVoice(channelID)
}

func (s *Server) handleSignal(c *Client, to string, data json.RawMessage) {
	if to == "" || len(data) == 0 {
		return
	}
	s.clientsMu.Lock()
	target := s.clients[to]
	s.clientsMu.Unlock()
	if target == nil {
		return
	}
	target.sendJSON(map[string]any{"type": "signal", "from": c.userID, "data": data})
}

// ---------------- main ----------------

func main() {
	addr := flag.String("addr", ":8080", "listen address")
	dataPath := flag.String("data", "./data.json", "path to data file")
	secret := flag.String("secret", os.Getenv("DL_SECRET"), "shared secret required from clients (empty = disabled)")
	flag.Parse()

	s := &Server{
		dataPath: *dataPath,
		secret:   *secret,
		clients:  map[string]*Client{},
		voice:    map[string]map[string]*VoiceState{},
		upgrader: websocket.Upgrader{
			ReadBufferSize:  4096,
			WriteBufferSize: 4096,
			CheckOrigin:     func(r *http.Request) bool { return true },
		},
		iceServers: []map[string]any{
			{"urls": "stun:stun.l.google.com:19302"},
			{"urls": "stun:stun1.l.google.com:19302"},
			{"urls": "stun:global.stun.twilio.com:3478"},
		},
	}
	// optional TURN via env: TURN_URL, TURN_USER, TURN_PASS
	if turn := os.Getenv("TURN_URL"); turn != "" {
		s.iceServers = append(s.iceServers, map[string]any{
			"urls":       turn,
			"username":   os.Getenv("TURN_USER"),
			"credential": os.Getenv("TURN_PASS"),
		})
	}
	s.loadData()

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/auth/register", s.handleRegister)
	mux.HandleFunc("POST /api/auth/login", s.handleLogin)
	mux.HandleFunc("GET /api/me", s.auth(s.handleMe))
	mux.HandleFunc("POST /api/guilds", s.auth(s.handleCreateGuild))
	mux.HandleFunc("POST /api/guilds/join", s.auth(s.handleJoinGuild))
	mux.HandleFunc("GET /api/guilds/{id}", s.auth(s.handleGetGuild))
	mux.HandleFunc("POST /api/guilds/{id}/channels", s.auth(s.handleCreateChannel))
	mux.HandleFunc("PATCH /api/channels/{id}", s.auth(s.handlePatchChannel))
	mux.HandleFunc("DELETE /api/channels/{id}", s.auth(s.handleDeleteChannel))
	mux.HandleFunc("POST /api/guilds/{id}/invite", s.auth(s.handleRegenInvite))
	mux.HandleFunc("GET /api/channels/{id}/messages", s.auth(s.handleChannelMessages))
	mux.HandleFunc("GET /api/ice", s.handleICE)
	mux.HandleFunc("GET /ws", s.handleWS)

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "authorization, content-type, x-dl-secret")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE, OPTIONS")
		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if !s.secretOK(r) {
			writeErr(w, http.StatusUnauthorized, "bad secret")
			return
		}
		mux.ServeHTTP(w, r)
	})

	if *secret != "" {
		log.Println("shared secret: ENABLED")
	} else {
		log.Println("shared secret: disabled (set -secret or DL_SECRET to enable)")
	}

	log.Printf("discord-lite server listening on %s, data=%s", *addr, *dataPath)
	if err := http.ListenAndServe(*addr, handler); err != nil {
		log.Fatal(err)
	}
}
