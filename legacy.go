package main

import (
	"encoding/json"
	"log"
	"os"
)

type legacyUser struct {
	ID           string `json:"id"`
	Username     string `json:"username"`
	PasswordHash string `json:"passwordHash"`
	Token        string `json:"token"`
	CreatedAt    int64  `json:"createdAt"`
}

type legacyPerms struct {
	Connect string `json:"connect"`
	Speak   string `json:"speak"`
	Stream  string `json:"stream"`
}

type legacyChannel struct {
	ID          string      `json:"id"`
	GuildID     string      `json:"guildId"`
	Name        string      `json:"name"`
	Type        string      `json:"type"`
	Permissions legacyPerms `json:"permissions"`
	Position    int         `json:"position"`
	CreatedAt   int64       `json:"createdAt"`
}

type legacyGuild struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	OwnerID    string `json:"ownerId"`
	InviteCode string `json:"inviteCode"`
	CreatedAt  int64  `json:"createdAt"`
}

type legacyMember struct {
	GuildID  string `json:"guildId"`
	UserID   string `json:"userId"`
	Role     string `json:"role"`
	JoinedAt int64  `json:"joinedAt"`
}

type legacyMessage struct {
	ID        string `json:"id"`
	ChannelID string `json:"channelId"`
	UserID    string `json:"userId"`
	Username  string `json:"username"`
	Content   string `json:"content"`
	CreatedAt int64  `json:"createdAt"`
}

type legacyData struct {
	Users    map[string]*legacyUser      `json:"users"`
	Guilds   map[string]*legacyGuild     `json:"guilds"`
	Channels map[string]*legacyChannel   `json:"channels"`
	Members  map[string]*legacyMember    `json:"members"`
	Messages map[string][]*legacyMessage `json:"messages"`
}

// importLegacy переносит старую JSON-базу в postgres (однократно).
func (s *Server) importLegacy(path string) error {
	if s.qBool(`SELECT 1 FROM users LIMIT 1`) {
		log.Println("import legacy: база не пуста — пропускаю")
		return nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var data legacyData
	if err := json.Unmarshal(b, &data); err != nil {
		return err
	}

	for _, u := range data.Users {
		if _, err := s.db.Exec(`INSERT INTO users (id, username, password_hash, created_at, accent)
			VALUES ($1,$2,$3,$4,$5) ON CONFLICT DO NOTHING`,
			u.ID, u.Username, u.PasswordHash, u.CreatedAt, accentFor(u.Username)); err != nil {
			log.Println("import user:", err)
		}
		if u.Token != "" {
			_, _ = s.db.Exec(`INSERT INTO tokens (token, user_id, created_at, device) VALUES ($1,$2,$3,'legacy') ON CONFLICT DO NOTHING`,
				u.Token, u.ID, u.CreatedAt)
		}
	}

	adminRoleByGuild := map[string]string{}
	for _, g := range data.Guilds {
		if _, err := s.db.Exec(`INSERT INTO guilds (id, name, owner_id, invite_code, created_at)
			VALUES ($1,$2,$3,$4,$5) ON CONFLICT DO NOTHING`, g.ID, g.Name, g.OwnerID, g.InviteCode, g.CreatedAt); err != nil {
			log.Println("import guild:", err)
			continue
		}
		evID := newID()
		_, _ = s.db.Exec(`INSERT INTO roles (id, guild_id, name, color, position, permissions, is_everyone) VALUES ($1,$2,'@everyone','',0,$3,TRUE)`,
			evID, g.ID, permsEveryone)
		adminID := newID()
		_, _ = s.db.Exec(`INSERT INTO roles (id, guild_id, name, color, position, permissions, is_everyone) VALUES ($1,$2,'Админ','',10,$3,FALSE)`,
			adminID, g.ID, permsAll)
		adminRoleByGuild[g.ID] = adminID
	}

	for _, m := range data.Members {
		_, _ = s.db.Exec(`INSERT INTO members (guild_id, user_id, joined_at) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`,
			m.GuildID, m.UserID, m.JoinedAt)
		if m.Role == "owner" || m.Role == "admin" {
			if rid := adminRoleByGuild[m.GuildID]; rid != "" {
				_, _ = s.db.Exec(`INSERT INTO member_roles (guild_id, user_id, role_id) VALUES ($1,$2,$3) ON CONFLICT DO NOTHING`,
					m.GuildID, m.UserID, rid)
			}
		}
	}

	for _, ch := range data.Channels {
		ov := Overwrites{Roles: map[string]Overwrite{}, Members: map[string]Overwrite{}}
		// старые «только админы/никто» → запреты на @everyone
		var evID string
		_ = s.db.QueryRow(`SELECT id FROM roles WHERE guild_id=$1 AND is_everyone=TRUE LIMIT 1`, ch.GuildID).Scan(&evID)
		var deny int64
		if ch.Permissions.Connect == "admin" || ch.Permissions.Connect == "none" {
			deny |= PermConnect
		}
		if ch.Permissions.Speak == "admin" || ch.Permissions.Speak == "none" {
			deny |= PermSpeak
		}
		if ch.Permissions.Stream == "admin" || ch.Permissions.Stream == "none" {
			deny |= PermStream
		}
		if evID != "" && deny != 0 {
			ov.Roles[evID] = Overwrite{Deny: deny}
		}
		ovJSON, _ := json.Marshal(ov)
		if _, err := s.db.Exec(`INSERT INTO channels (id, guild_id, name, type, position, overwrites, created_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7) ON CONFLICT DO NOTHING`,
			ch.ID, ch.GuildID, ch.Name, ch.Type, ch.Position, string(ovJSON), ch.CreatedAt); err != nil {
			log.Println("import channel:", err)
		}
	}

	for chID, msgs := range data.Messages {
		for _, m := range msgs {
			_, _ = s.db.Exec(`INSERT INTO messages (id, channel_id, user_id, content, created_at)
				VALUES ($1,$2,$3,$4,$5) ON CONFLICT DO NOTHING`, m.ID, m.ChannelID, m.UserID, m.Content, m.CreatedAt)
		}
		_ = chID
	}
	log.Printf("import legacy: users=%d guilds=%d channels=%d", len(data.Users), len(data.Guilds), len(data.Channels))
	return nil
}
