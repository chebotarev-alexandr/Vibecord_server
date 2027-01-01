package main

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

/* ---------------- messages ---------------- */

func (s *Server) attachmentsByMessage(msgID string) []*Attachment {
	rows, err := s.db.Query(`SELECT id, message_id, url, name, mime, size, width, height FROM attachments WHERE message_id=$1 ORDER BY created_at`, msgID)
	if err != nil {
		return []*Attachment{}
	}
	defer rows.Close()
	out := []*Attachment{}
	for rows.Next() {
		a := &Attachment{}
		if err := rows.Scan(&a.ID, &a.MessageID, &a.URL, &a.Name, &a.Mime, &a.Size, &a.Width, &a.Height); err == nil {
			out = append(out, a)
		}
	}
	return out
}

func (s *Server) loadMessage(id string) *Message {
	m := &Message{}
	err := s.db.QueryRow(`SELECT m.id, m.channel_id, m.user_id, u.username, u.avatar, u.accent, m.content, m.created_at
		FROM messages m JOIN users u ON u.id = m.user_id WHERE m.id=$1`, id).
		Scan(&m.ID, &m.ChannelID, &m.UserID, &m.Username, &m.Avatar, &m.Accent, &m.Content, &m.CreatedAt)
	if err != nil {
		return nil
	}
	m.Attachments = s.attachmentsByMessage(m.ID)
	return m
}

func (s *Server) handleMessages(w http.ResponseWriter, r *http.Request, u *User) {
	id := r.PathValue("id")
	ch := s.channelByID(id)
	if ch == nil {
		writeErr(w, 404, "not found")
		return
	}
	if !s.isMember(ch.GuildID, u.ID) || s.channelPerms(ch.GuildID, u.ID, ch)&PermReadHistory == 0 {
		writeErr(w, 403, "no access")
		return
	}
	before := int64(0)
	if b := r.URL.Query().Get("before"); b != "" {
		if v, err := parseInt64(b); err == nil {
			before = v
		}
	}
	query := `SELECT m.id, m.channel_id, m.user_id, u.username, u.avatar, u.accent, m.content, m.created_at
		FROM messages m JOIN users u ON u.id = m.user_id WHERE m.channel_id=$1`
	args := []any{id}
	if before > 0 {
		query += ` AND m.created_at < $2`
		args = append(args, before)
	}
	query += ` ORDER BY m.created_at DESC LIMIT 100`

	rows, err := s.db.Query(query, args...)
	if err != nil {
		writeErr(w, 500, "db error")
		return
	}
	var list []*Message
	for rows.Next() {
		m := &Message{}
		if err := rows.Scan(&m.ID, &m.ChannelID, &m.UserID, &m.Username, &m.Avatar, &m.Accent, &m.Content, &m.CreatedAt); err == nil {
			list = append(list, m)
		}
	}
	rows.Close()
	// разворачиваем и подгружаем вложения
	msgs := make([]*Message, 0, len(list))
	for i := len(list) - 1; i >= 0; i-- {
		list[i].Attachments = s.attachmentsByMessage(list[i].ID)
		msgs = append(msgs, list[i])
	}
	writeJSON(w, 200, map[string]any{"messages": msgs})
}

func (s *Server) handleRead(w http.ResponseWriter, r *http.Request, u *User) {
	id := r.PathValue("id")
	scope := "channel:" + id
	_, _ = s.db.Exec(`INSERT INTO reads (user_id, scope, last_read) VALUES ($1,$2,$3)
		ON CONFLICT (user_id, scope) DO UPDATE SET last_read = GREATEST(reads.last_read, EXCLUDED.last_read)`,
		u.ID, scope, nowMilli())
	writeJSON(w, 200, map[string]any{"ok": true})
}

// handleSendText — отправка сообщения в канал (из WS).
func (s *Server) handleSendText(c *Client, channelID, content string, attachmentIDs []string) {
	content = strings.TrimSpace(content)
	if len(content) > 4000 {
		content = content[:4000]
	}
	if content == "" && len(attachmentIDs) == 0 {
		return
	}
	ch := s.channelByID(channelID)
	if ch == nil || ch.Type != "text" {
		return
	}
	if !s.isMember(ch.GuildID, c.user.ID) {
		return
	}
	perms := s.channelPerms(ch.GuildID, c.user.ID, ch)
	if perms&PermSendMessages == 0 {
		c.sendJSON(map[string]any{"type": "error", "message": "нет права писать в этот канал"})
		return
	}
	if len(attachmentIDs) > 0 && perms&PermAttachFiles == 0 {
		c.sendJSON(map[string]any{"type": "error", "message": "нет права прикреплять файлы"})
		return
	}
	id := newID()
	ts := nowMilli()
	if _, err := s.db.Exec(`INSERT INTO messages (id, channel_id, user_id, content, created_at) VALUES ($1,$2,$3,$4,$5)`,
		id, channelID, c.user.ID, content, ts); err != nil {
		return
	}
	s.bindAttachments(id, c.user.ID, attachmentIDs)
	msg := s.loadMessage(id)
	if msg == nil {
		return
	}
	// отправителю тоже выставляем «прочитано», чтобы не считать своё сообщение непрочитанным
	_, _ = s.db.Exec(`INSERT INTO reads (user_id, scope, last_read) VALUES ($1,$2,$3)
		ON CONFLICT (user_id, scope) DO UPDATE SET last_read = GREATEST(reads.last_read, EXCLUDED.last_read)`,
		c.user.ID, "channel:"+channelID, ts)

	s.broadcastGuild(ch.GuildID, map[string]any{"type": "message", "channelId": channelID, "message": msg})
}

// bindAttachments — привязать ранее загруженные файлы к сообщению.
func (s *Server) bindAttachments(messageID, ownerID string, ids []string) {
	for _, aid := range ids {
		_, _ = s.db.Exec(`UPDATE attachments SET message_id=$1 WHERE id=$2 AND owner_id=$3 AND message_id=''`, messageID, aid, ownerID)
	}
}

/* ---------------- uploads ---------------- */

func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request, u *User) {
	if err := r.ParseMultipartForm(40 << 20); err != nil {
		writeErr(w, 400, "bad form")
		return
	}
	file, hdr, err := r.FormFile("file")
	if err != nil {
		writeErr(w, 400, "no file")
		return
	}
	defer file.Close()
	if hdr.Size > 25<<20 {
		writeErr(w, 413, "file too large (max 25 MB)")
		return
	}
	ext := strings.ToLower(filepath.Ext(hdr.Filename))
	if ext == "" {
		ext = ".bin"
	}
	name := randHex(12) + ext
	dst := filepath.Join(s.mediaDir, name)
	out, err := os.Create(dst)
	if err != nil {
		writeErr(w, 500, "write error")
		return
	}
	if _, err := io.Copy(out, file); err != nil {
		out.Close()
		writeErr(w, 500, "write error")
		return
	}
	out.Close()

	mime := hdr.Header.Get("Content-Type")
	if mime == "" {
		mime = "application/octet-stream"
	}
	att := &Attachment{
		ID:   newID(),
		URL:  "/files/" + name,
		Name: hdr.Filename,
		Mime: mime,
		Size: hdr.Size,
	}
	if _, err := s.db.Exec(`INSERT INTO attachments (id, message_id, url, name, mime, size, owner_id, created_at)
		VALUES ($1,'',$2,$3,$4,$5,$6,$7)`, att.ID, att.URL, att.Name, att.Mime, att.Size, u.ID, nowMilli()); err != nil {
		writeErr(w, 500, "db error")
		return
	}
	writeJSON(w, 200, att)
}

/* ---------------- direct messages ---------------- */

func dmKey(a, b string) (string, string) {
	if a < b {
		return a, b
	}
	return b, a
}

func (s *Server) dmList(u *User) []*DMChannel {
	rows, err := s.db.Query(`SELECT id, a, b FROM dm_channels WHERE a=$1 OR b=$1 ORDER BY created_at DESC`, u.ID)
	if err != nil {
		return []*DMChannel{}
	}
	type dmRow struct{ id, a, b string }
	var list []dmRow
	for rows.Next() {
		var d dmRow
		if err := rows.Scan(&d.id, &d.a, &d.b); err == nil {
			list = append(list, d)
		}
	}
	rows.Close()

	out := []*DMChannel{}
	for _, d := range list {
		otherID := d.a
		if otherID == u.ID {
			otherID = d.b
		}
		other := s.getUser(otherID)
		if other == nil {
			continue
		}
		dc := &DMChannel{ID: d.id, UserID: other.ID, Username: other.Username, Avatar: other.Avatar, Accent: other.Accent}
		_ = s.db.QueryRow(`SELECT content, created_at FROM dm_messages WHERE dm_id=$1 ORDER BY created_at DESC LIMIT 1`, d.id).Scan(&dc.LastMsg, &dc.LastAt)
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM dm_messages m WHERE m.dm_id=$1 AND m.user_id <> $2
			AND m.created_at > COALESCE((SELECT last_read FROM reads WHERE user_id=$2 AND scope='dm:'||$1), 0)`, d.id, u.ID).Scan(&dc.Unread)
		out = append(out, dc)
	}
	return out
}

func (s *Server) handleDMs(w http.ResponseWriter, r *http.Request, u *User) {
	writeJSON(w, 200, map[string]any{"dms": s.dmList(u)})
}

func (s *Server) handleOpenDM(w http.ResponseWriter, r *http.Request, u *User) {
	otherID := r.PathValue("userId")
	if otherID == u.ID {
		writeErr(w, 400, "cannot DM yourself")
		return
	}
	if s.getUser(otherID) == nil {
		writeErr(w, 404, "user not found")
		return
	}
	a, b := dmKey(u.ID, otherID)
	var id string
	err := s.db.QueryRow(`SELECT id FROM dm_channels WHERE a=$1 AND b=$2`, a, b).Scan(&id)
	if err != nil {
		id = newID()
		_, _ = s.db.Exec(`INSERT INTO dm_channels (id, a, b, created_at) VALUES ($1,$2,$3,$4)`, id, a, b, nowMilli())
	}
	writeJSON(w, 200, map[string]any{"id": id})
}

func (s *Server) dmMembers(dmID string) (string, string, bool) {
	var a, b string
	if err := s.db.QueryRow(`SELECT a, b FROM dm_channels WHERE id=$1`, dmID).Scan(&a, &b); err != nil {
		return "", "", false
	}
	return a, b, true
}

func (s *Server) handleDMMessages(w http.ResponseWriter, r *http.Request, u *User) {
	id := r.PathValue("id")
	a, b, ok := s.dmMembers(id)
	if !ok || (a != u.ID && b != u.ID) {
		writeErr(w, 403, "no access")
		return
	}
	rows, err := s.db.Query(`SELECT m.id, m.dm_id, m.user_id, us.username, us.avatar, us.accent, m.content, m.created_at
		FROM dm_messages m JOIN users us ON us.id = m.user_id WHERE m.dm_id=$1 ORDER BY m.created_at DESC LIMIT 100`, id)
	if err != nil {
		writeErr(w, 500, "db error")
		return
	}
	var list []*Message
	for rows.Next() {
		m := &Message{}
		if err := rows.Scan(&m.ID, &m.ChannelID, &m.UserID, &m.Username, &m.Avatar, &m.Accent, &m.Content, &m.CreatedAt); err == nil {
			list = append(list, m)
		}
	}
	rows.Close()
	msgs := make([]*Message, 0, len(list))
	for i := len(list) - 1; i >= 0; i-- {
		list[i].Attachments = s.attachmentsByMessage(list[i].ID)
		msgs = append(msgs, list[i])
	}
	writeJSON(w, 200, map[string]any{"messages": msgs})
}

func (s *Server) handleDMRead(w http.ResponseWriter, r *http.Request, u *User) {
	id := r.PathValue("id")
	_, _ = s.db.Exec(`INSERT INTO reads (user_id, scope, last_read) VALUES ($1,$2,$3)
		ON CONFLICT (user_id, scope) DO UPDATE SET last_read = GREATEST(reads.last_read, EXCLUDED.last_read)`,
		u.ID, "dm:"+id, nowMilli())
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) handleSendDM(c *Client, dmID, content string, attachmentIDs []string) {
	content = strings.TrimSpace(content)
	if len(content) > 4000 {
		content = content[:4000]
	}
	if content == "" && len(attachmentIDs) == 0 {
		return
	}
	a, b, ok := s.dmMembers(dmID)
	if !ok || (a != c.user.ID && b != c.user.ID) {
		return
	}
	id := newID()
	ts := nowMilli()
	if _, err := s.db.Exec(`INSERT INTO dm_messages (id, dm_id, user_id, content, created_at) VALUES ($1,$2,$3,$4,$5)`,
		id, dmID, c.user.ID, content, ts); err != nil {
		return
	}
	s.bindAttachments(id, c.user.ID, attachmentIDs)
	m := &Message{ID: id, ChannelID: dmID, UserID: c.user.ID, Username: c.user.Username, Avatar: c.user.Avatar,
		Accent: c.user.Accent, Content: content, CreatedAt: ts}
	m.Attachments = s.attachmentsByMessage(id)

	other := a
	if other == c.user.ID {
		other = b
	}
	payload := map[string]any{"type": "dm_message", "dmId": dmID, "message": m}
	s.sendToUser(c.user.ID, payload)
	s.sendToUser(other, payload)
	// сбрасываем «непрочитано» у отправителя
	_, _ = s.db.Exec(`INSERT INTO reads (user_id, scope, last_read) VALUES ($1,$2,$3)
		ON CONFLICT (user_id, scope) DO UPDATE SET last_read = GREATEST(reads.last_read, EXCLUDED.last_read)`,
		c.user.ID, "dm:"+dmID, ts)
}

func parseInt64(s string) (int64, error) {
	var v int64
	for _, ch := range s {
		if ch < '0' || ch > '9' {
			return 0, nil
		}
		v = v*10 + int64(ch-'0')
	}
	return v, nil
}
