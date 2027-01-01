package main

import (
	"encoding/json"
	"net/http"
	"strings"
)

// effectiveBasePerms — права в гильдии с учётом владельца.
func (s *Server) effectiveBasePerms(guildID, userID string) int64 {
	var owner string
	if err := s.db.QueryRow(`SELECT owner_id FROM guilds WHERE id=$1`, guildID).Scan(&owner); err == nil && owner == userID {
		return permsAll
	}
	return s.basePerms(guildID, userID)
}

/* ---------------- guild view ---------------- */

func (s *Server) guildView(u *User, guildID string) *Guild {
	g := &Guild{ID: guildID, Channels: []*Channel{}, Members: []*Member{}, Roles: s.guildRoles(guildID)}
	err := s.db.QueryRow(`SELECT name, owner_id, invite_code, icon FROM guilds WHERE id=$1`, guildID).
		Scan(&g.Name, &g.OwnerID, &g.InviteCode, &g.Icon)
	if err != nil {
		return nil
	}
	g.Owner = g.OwnerID == u.ID
	g.MyPerms = s.effectiveBasePerms(guildID, u.ID)

	// каналы
	rows, err := s.db.Query(`SELECT id, guild_id, name, type, position, overwrites FROM channels WHERE guild_id=$1 ORDER BY position, name`, guildID)
	if err == nil {
		for rows.Next() {
			ch := &Channel{}
			var ov string
			if err := rows.Scan(&ch.ID, &ch.GuildID, &ch.Name, &ch.Type, &ch.Position, &ov); err != nil {
				continue
			}
			ch.Overwrt = parseOverwrites(ov)
			ch.MyPerms = s.channelPerms(guildID, u.ID, ch)
			g.Channels = append(g.Channels, ch)
		}
		rows.Close()
	}

	// участники
	mrows, err := s.db.Query(`SELECT m.user_id, u.username, u.avatar, u.accent, m.joined_at
		FROM members m JOIN users u ON u.id = m.user_id WHERE m.guild_id=$1 ORDER BY u.username`, guildID)
	if err == nil {
		for mrows.Next() {
			m := &Member{}
			if err := mrows.Scan(&m.UserID, &m.Username, &m.Avatar, &m.Accent, &m.JoinedAt); err != nil {
				continue
			}
			m.RoleIDs = s.memberRoleIDs(guildID, m.UserID)
			g.Members = append(g.Members, m)
		}
		mrows.Close()
	}
	return g
}

func (s *Server) guildsFor(u *User) []*Guild {
	rows, err := s.db.Query(`SELECT guild_id FROM members WHERE user_id=$1`, u.ID)
	if err != nil {
		return []*Guild{}
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	rows.Close()
	out := []*Guild{}
	for _, id := range ids {
		if g := s.guildView(u, id); g != nil {
			out = append(out, g)
		}
	}
	return out
}

// broadcastGuildView — каждому участнику отправляем его собственную проекцию гильдии
// (myPerms/owner зависят от пользователя).
func (s *Server) broadcastGuildView(guildID string) {
	rows, err := s.db.Query(`SELECT user_id FROM members WHERE guild_id = $1`, guildID)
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
	for _, uid := range ids {
		usr := s.getUser(uid)
		if usr == nil {
			continue
		}
		if gv := s.guildView(usr, guildID); gv != nil {
			s.sendToUser(uid, map[string]any{"type": "guild_update", "guild": gv})
		}
	}
}

// broadcastChannelView — channel_update с персональными myPerms для каждого участника.
func (s *Server) broadcastChannelView(guildID, channelID string) {
	base := s.channelByID(channelID)
	if base == nil {
		return
	}
	rows, err := s.db.Query(`SELECT user_id FROM members WHERE guild_id = $1`, guildID)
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
	for _, uid := range ids {
		ch := *base
		ch.MyPerms = s.channelPerms(guildID, uid, base)
		s.sendToUser(uid, map[string]any{"type": "channel_update", "channel": &ch})
	}
}

/* ---------------- permission checks ---------------- */

func (s *Server) canManageGuild(guildID, userID string) bool {
	return s.effectiveBasePerms(guildID, userID)&(PermManageGuild|PermAdministrator) != 0
}

func (s *Server) channelByID(id string) *Channel {
	ch := &Channel{}
	var ov string
	err := s.db.QueryRow(`SELECT id, guild_id, name, type, position, overwrites FROM channels WHERE id=$1`, id).
		Scan(&ch.ID, &ch.GuildID, &ch.Name, &ch.Type, &ch.Position, &ov)
	if err != nil {
		return nil
	}
	ch.Overwrt = parseOverwrites(ov)
	return ch
}

/* ---------------- guild handlers ---------------- */

func (s *Server) handleCreateGuild(w http.ResponseWriter, r *http.Request, u *User) {
	var req struct {
		Name string `json:"name"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, 400, "bad request")
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "My server"
	}
	id := newID()
	invite := randHex(4)
	now := nowMilli()
	if _, err := s.db.Exec(`INSERT INTO guilds (id, name, owner_id, invite_code, created_at) VALUES ($1,$2,$3,$4,$5)`,
		id, name, u.ID, invite, now); err != nil {
		writeErr(w, 500, "db error")
		return
	}
	// @everyone + Adming
	_, _ = s.db.Exec(`INSERT INTO roles (id, guild_id, name, color, position, permissions, is_everyone) VALUES ($1,$2,$3,'',0,$4,TRUE)`,
		newID(), id, "@everyone", permsEveryone)
	adminRoleID := newID()
	_, _ = s.db.Exec(`INSERT INTO roles (id, guild_id, name, color, position, permissions, is_everyone) VALUES ($1,$2,'Админ','',10,$3,FALSE)`,
		adminRoleID, id, permsAll)
	_, _ = s.db.Exec(`INSERT INTO members (guild_id, user_id, joined_at) VALUES ($1,$2,$3)`, id, u.ID, now)
	_, _ = s.db.Exec(`INSERT INTO member_roles (guild_id, user_id, role_id) VALUES ($1,$2,$3)`, id, u.ID, adminRoleID)
	// дефолтные каналы
	_, _ = s.db.Exec(`INSERT INTO channels (id, guild_id, name, type, position, created_at) VALUES ($1,$2,'general','text',0,$3)`, newID(), id, now)
	_, _ = s.db.Exec(`INSERT INTO channels (id, guild_id, name, type, position, created_at) VALUES ($1,$2,'General','voice',1,$3)`, newID(), id, now)

	view := s.guildView(u, id)
	writeJSON(w, 200, view)
	s.broadcastGuildView(id)
}

func (s *Server) handleJoinGuild(w http.ResponseWriter, r *http.Request, u *User) {
	var req struct {
		Code string `json:"code"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, 400, "bad request")
		return
	}
	code := strings.ToLower(strings.TrimSpace(req.Code))
	var gid string
	if err := s.db.QueryRow(`SELECT id FROM guilds WHERE lower(invite_code) = $1`, code).Scan(&gid); err != nil {
		writeErr(w, 404, "invite not found")
		return
	}
	_, _ = s.db.Exec(`INSERT INTO members (guild_id, user_id, joined_at) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, gid, u.ID, nowMilli())
	view := s.guildView(u, gid)
	writeJSON(w, 200, view)
	s.broadcastGuildView(gid)
}

func (s *Server) handleGetGuild(w http.ResponseWriter, r *http.Request, u *User) {
	gid := r.PathValue("id")
	if !s.isMember(gid, u.ID) {
		writeErr(w, 404, "not found")
		return
	}
	writeJSON(w, 200, s.guildView(u, gid))
}

func (s *Server) handleRegenInvite(w http.ResponseWriter, r *http.Request, u *User) {
	gid := r.PathValue("id")
	if !s.canManageGuild(gid, u.ID) {
		writeErr(w, 403, "manage guild required")
		return
	}
	code := randHex(4)
	if _, err := s.db.Exec(`UPDATE guilds SET invite_code=$1 WHERE id=$2`, code, gid); err != nil {
		writeErr(w, 500, "db error")
		return
	}
	writeJSON(w, 200, map[string]any{"inviteCode": code})
	s.broadcastGuildView(gid)
}

/* ---------------- channels ---------------- */

func (s *Server) handleCreateChannel(w http.ResponseWriter, r *http.Request, u *User) {
	gid := r.PathValue("id")
	if s.effectiveBasePerms(gid, u.ID)&(PermManageChannels|PermAdministrator) == 0 {
		writeErr(w, 403, "manage channels required")
		return
	}
	var req struct {
		Name     string `json:"name"`
		Type     string `json:"type"`
		Position *int   `json:"position"`
	}
	if err := readJSON(r, &req); err != nil {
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
	pos := 0
	if req.Position != nil {
		pos = *req.Position
	} else {
		_ = s.db.QueryRow(`SELECT COUNT(*) FROM channels WHERE guild_id=$1 AND type=$2`, gid, req.Type).Scan(&pos)
	}
	id := newID()
	if _, err := s.db.Exec(`INSERT INTO channels (id, guild_id, name, type, position, created_at) VALUES ($1,$2,$3,$4,$5,$6)`,
		id, gid, name, req.Type, pos, nowMilli()); err != nil {
		writeErr(w, 500, "db error")
		return
	}
	ch := s.channelByID(id)
	ch.MyPerms = s.channelPerms(gid, u.ID, ch)
	writeJSON(w, 200, ch)
	s.broadcastChannelView(gid, ch.ID)
}

func (s *Server) handlePatchChannel(w http.ResponseWriter, r *http.Request, u *User) {
	id := r.PathValue("id")
	ch := s.channelByID(id)
	if ch == nil {
		writeErr(w, 404, "not found")
		return
	}
	if s.channelPerms(ch.GuildID, u.ID, ch)&(PermManageChannels|PermAdministrator) == 0 {
		writeErr(w, 403, "manage channels required")
		return
	}
	var req struct {
		Name       *string     `json:"name"`
		Position   *int        `json:"position"`
		Overwrites *Overwrites `json:"overwrites"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, 400, "bad request")
		return
	}
	if req.Name != nil {
		if n := strings.TrimSpace(*req.Name); n != "" {
			ch.Name = n
		}
	}
	if req.Position != nil {
		ch.Position = *req.Position
	}
	if req.Overwrites != nil {
		ch.Overwrt = *req.Overwrites
		if ch.Overwrt.Roles == nil {
			ch.Overwrt.Roles = map[string]Overwrite{}
		}
		if ch.Overwrt.Members == nil {
			ch.Overwrt.Members = map[string]Overwrite{}
		}
	}
	ovJSON, _ := json.Marshal(ch.Overwrt)
	if _, err := s.db.Exec(`UPDATE channels SET name=$1, position=$2, overwrites=$3 WHERE id=$4`,
		ch.Name, ch.Position, string(ovJSON), id); err != nil {
		writeErr(w, 500, "db error")
		return
	}
	writeJSON(w, 200, ch)
	s.broadcastChannelView(ch.GuildID, ch.ID)
}

func (s *Server) handleDeleteChannel(w http.ResponseWriter, r *http.Request, u *User) {
	id := r.PathValue("id")
	ch := s.channelByID(id)
	if ch == nil {
		writeErr(w, 404, "not found")
		return
	}
	if s.channelPerms(ch.GuildID, u.ID, ch)&(PermManageChannels|PermAdministrator) == 0 {
		writeErr(w, 403, "manage channels required")
		return
	}
	_, _ = s.db.Exec(`DELETE FROM channels WHERE id=$1`, id)
	writeJSON(w, 200, map[string]any{"ok": true})
	s.broadcastGuild(ch.GuildID, map[string]any{"type": "channel_delete", "channelId": id})
}

/* ---------------- roles ---------------- */

func (s *Server) handleCreateRole(w http.ResponseWriter, r *http.Request, u *User) {
	gid := r.PathValue("id")
	if s.effectiveBasePerms(gid, u.ID)&(PermManageRoles|PermAdministrator) == 0 {
		writeErr(w, 403, "manage roles required")
		return
	}
	var req struct {
		Name        string `json:"name"`
		Color       string `json:"color"`
		Permissions int64  `json:"permissions"`
		Position    int    `json:"position"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, 400, "bad request")
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeErr(w, 400, "name required")
		return
	}
	id := newID()
	if _, err := s.db.Exec(`INSERT INTO roles (id, guild_id, name, color, position, permissions, is_everyone) VALUES ($1,$2,$3,$4,$5,$6,FALSE)`,
		id, gid, name, req.Color, req.Position, req.Permissions); err != nil {
		writeErr(w, 500, "db error")
		return
	}
	gv := s.guildView(u, gid)
	writeJSON(w, 200, gv)
	s.broadcastGuildView(gid)
}

func (s *Server) handlePatchRole(w http.ResponseWriter, r *http.Request, u *User) {
	id := r.PathValue("id")
	var gid string
	var isEveryone bool
	if err := s.db.QueryRow(`SELECT guild_id, is_everyone FROM roles WHERE id=$1`, id).Scan(&gid, &isEveryone); err != nil {
		writeErr(w, 404, "not found")
		return
	}
	if s.effectiveBasePerms(gid, u.ID)&(PermManageRoles|PermAdministrator) == 0 {
		writeErr(w, 403, "manage roles required")
		return
	}
	var req struct {
		Name        *string `json:"name"`
		Color       *string `json:"color"`
		Permissions *int64  `json:"permissions"`
		Position    *int    `json:"position"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, 400, "bad request")
		return
	}
	if req.Name != nil && !isEveryone {
		if n := strings.TrimSpace(*req.Name); n != "" {
			_, _ = s.db.Exec(`UPDATE roles SET name=$1 WHERE id=$2`, n, id)
		}
	}
	if req.Color != nil {
		_, _ = s.db.Exec(`UPDATE roles SET color=$1 WHERE id=$2`, *req.Color, id)
	}
	if req.Permissions != nil {
		p := *req.Permissions &^ PermAdministrator
		if isEveryone {
			p = *req.Permissions
		}
		_, _ = s.db.Exec(`UPDATE roles SET permissions=$1 WHERE id=$2`, p, id)
	}
	if req.Position != nil && !isEveryone {
		_, _ = s.db.Exec(`UPDATE roles SET position=$1 WHERE id=$2`, *req.Position, id)
	}
	gv := s.guildView(u, gid)
	writeJSON(w, 200, gv)
	s.broadcastGuildView(gid)
}

func (s *Server) handleDeleteRole(w http.ResponseWriter, r *http.Request, u *User) {
	id := r.PathValue("id")
	var gid string
	var isEveryone bool
	if err := s.db.QueryRow(`SELECT guild_id, is_everyone FROM roles WHERE id=$1`, id).Scan(&gid, &isEveryone); err != nil {
		writeErr(w, 404, "not found")
		return
	}
	if isEveryone {
		writeErr(w, 400, "cannot delete @everyone")
		return
	}
	if s.effectiveBasePerms(gid, u.ID)&(PermManageRoles|PermAdministrator) == 0 {
		writeErr(w, 403, "manage roles required")
		return
	}
	_, _ = s.db.Exec(`DELETE FROM member_roles WHERE role_id=$1`, id)
	_, _ = s.db.Exec(`DELETE FROM roles WHERE id=$1`, id)
	gv := s.guildView(u, gid)
	writeJSON(w, 200, gv)
	s.broadcastGuildView(gid)
}

// handlePatchMember — назначение ролей участнику.
func (s *Server) handlePatchMember(w http.ResponseWriter, r *http.Request, u *User) {
	gid := r.PathValue("id")
	uid := r.PathValue("userId")
	if s.effectiveBasePerms(gid, u.ID)&(PermManageRoles|PermAdministrator) == 0 {
		writeErr(w, 403, "manage roles required")
		return
	}
	if !s.isMember(gid, uid) {
		writeErr(w, 404, "not a member")
		return
	}
	var req struct {
		RoleIDs []string `json:"roleIds"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, 400, "bad request")
		return
	}
	_, _ = s.db.Exec(`DELETE FROM member_roles WHERE guild_id=$1 AND user_id=$2`, gid, uid)
	for _, rid := range req.RoleIDs {
		var ok int
		if err := s.db.QueryRow(`SELECT 1 FROM roles WHERE id=$1 AND guild_id=$2 AND is_everyone=FALSE`, rid, gid).Scan(&ok); err == nil && ok == 1 {
			_, _ = s.db.Exec(`INSERT INTO member_roles (guild_id, user_id, role_id) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`, gid, uid, rid)
		}
	}
	gv := s.guildView(u, gid)
	writeJSON(w, 200, gv)
	s.broadcastGuildView(gid)
}
