package main

import (
	"encoding/json"
)

type inMsg struct {
	Type          string          `json:"type"`
	ChannelID     string          `json:"channelId"`
	DMID          string          `json:"dmId"`
	Content       string          `json:"content"`
	To            string          `json:"to"`
	Data          json.RawMessage `json:"data"`
	Mic           bool            `json:"mic"`
	Cam           bool            `json:"cam"`
	Screen        bool            `json:"screen"`
	AttachmentIDs []string        `json:"attachmentIds"`
	SoundID       string          `json:"soundId"`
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
			s.handleSendText(c, m.ChannelID, m.Content, m.AttachmentIDs)
		case "dm":
			s.handleSendDM(c, m.DMID, m.Content, m.AttachmentIDs)
		case "voice_join":
			s.handleVoiceJoin(c, m.ChannelID)
		case "voice_state":
			s.handleVoiceState(c, m.ChannelID, m.Mic, m.Cam, m.Screen)
		case "voice_leave":
			s.removeVoice(c.user.ID)
		case "signal":
			s.handleSignal(c, m.To, m.Data)
		case "sound_play":
			s.handleSoundPlay(c, m.SoundID, m.ChannelID)
		}
	}
}

func (s *Server) handleSignal(c *Client, to string, data json.RawMessage) {
	if to == "" || len(data) == 0 {
		return
	}
	s.sendToUser(to, map[string]any{"type": "signal", "from": c.user.ID, "data": data})
}

/* ---------------- voice ---------------- */

func (s *Server) participantsOf(channelID string) []*VoiceState {
	s.voiceMu.Lock()
	defer s.voiceMu.Unlock()
	out := make([]*VoiceState, 0)
	for _, st := range s.voice {
		if st.ChannelID == channelID {
			out = append(out, st)
		}
	}
	return out
}

func (s *Server) broadcastVoice(channelID string) {
	ch := s.channelByID(channelID)
	if ch == nil {
		return
	}
	s.broadcastGuild(ch.GuildID, map[string]any{
		"type":         "voice_update",
		"channelId":    channelID,
		"participants": s.participantsOf(channelID),
	})
}

func (s *Server) sendVoiceSnapshot(c *Client) {
	rows, err := s.db.Query(`SELECT c.id FROM channels c JOIN members m ON m.guild_id = c.guild_id
		WHERE m.user_id = $1 AND c.type = 'voice'`, c.user.ID)
	if err != nil {
		return
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	for _, id := range ids {
		parts := s.participantsOf(id)
		if len(parts) == 0 {
			continue
		}
		c.sendJSON(map[string]any{"type": "voice_update", "channelId": id, "participants": parts})
	}
}

func (s *Server) handleVoiceJoin(c *Client, channelID string) {
	ch := s.channelByID(channelID)
	if ch == nil || ch.Type != "voice" {
		return
	}
	if !s.isMember(ch.GuildID, c.user.ID) {
		c.sendJSON(map[string]any{"type": "error", "message": "нет доступа к каналу"})
		return
	}
	if s.channelPerms(ch.GuildID, c.user.ID, ch)&PermConnect == 0 {
		c.sendJSON(map[string]any{"type": "error", "message": "нет доступа к голосовому каналу"})
		return
	}
	prev := ""
	vs := &VoiceState{
		UserID:    c.user.ID,
		Username:  c.user.Username,
		ChannelID: channelID,
		Mic:       true,
	}
	if u := s.getUser(c.user.ID); u != nil {
		vs.Username = u.Username
		vs.Avatar = u.Avatar
		vs.Accent = u.Accent
		vs.Bio = u.Bio
	}
	s.voiceMu.Lock()
	if old := s.voice[c.user.ID]; old != nil && old.ChannelID != channelID {
		prev = old.ChannelID
	}
	s.voice[c.user.ID] = vs
	s.voiceMu.Unlock()

	// остальные устройства этого же пользователя отпускают голос и сбрасывают медиа
	s.sendToUserExcept(c.user.ID, c, map[string]any{"type": "voice_taken", "channelId": channelID})

	if prev != "" {
		s.broadcastVoice(prev)
	}
	s.broadcastVoice(channelID)
}

func (s *Server) handleVoiceState(c *Client, channelID string, mic, cam, screen bool) {
	s.voiceMu.Lock()
	st := s.voice[c.user.ID]
	s.voiceMu.Unlock()
	if st == nil || st.ChannelID != channelID {
		return
	}
	ch := s.channelByID(channelID)
	if ch == nil {
		return
	}
	perms := s.channelPerms(ch.GuildID, c.user.ID, ch)
	if perms&PermSpeak == 0 {
		mic = false
	}
	if perms&PermStream == 0 {
		cam = false
		screen = false
	}
	s.voiceMu.Lock()
	if cur := s.voice[c.user.ID]; cur != nil && cur.ChannelID == channelID {
		cur.Mic = mic
		cur.Cam = cam
		cur.Screen = screen
	}
	s.voiceMu.Unlock()
	s.broadcastVoice(channelID)
}

func (s *Server) removeVoice(userID string) {
	s.voiceMu.Lock()
	st := s.voice[userID]
	delete(s.voice, userID)
	s.voiceMu.Unlock()
	if st != nil {
		s.broadcastVoice(st.ChannelID)
	}
}
