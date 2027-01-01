package main

import (
	"database/sql"

	_ "github.com/jackc/pgx/v5/stdlib"
)

const schema = `
CREATE TABLE IF NOT EXISTS users (
  id TEXT PRIMARY KEY,
  username TEXT NOT NULL,
  password_hash TEXT NOT NULL,
  created_at BIGINT NOT NULL,
  avatar TEXT NOT NULL DEFAULT '',
  accent TEXT NOT NULL DEFAULT '',
  banner TEXT NOT NULL DEFAULT '',
  bio TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_users_username ON users (lower(username));

CREATE TABLE IF NOT EXISTS tokens (
  token TEXT PRIMARY KEY,
  user_id TEXT NOT NULL,
  created_at BIGINT NOT NULL,
  device TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_tokens_user ON tokens(user_id);

CREATE TABLE IF NOT EXISTS guilds (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  owner_id TEXT NOT NULL,
  invite_code TEXT NOT NULL UNIQUE,
  icon TEXT NOT NULL DEFAULT '',
  created_at BIGINT NOT NULL
);

CREATE TABLE IF NOT EXISTS members (
  guild_id TEXT NOT NULL,
  user_id TEXT NOT NULL,
  joined_at BIGINT NOT NULL,
  PRIMARY KEY (guild_id, user_id)
);

CREATE TABLE IF NOT EXISTS roles (
  id TEXT PRIMARY KEY,
  guild_id TEXT NOT NULL,
  name TEXT NOT NULL,
  color TEXT NOT NULL DEFAULT '',
  position INTEGER NOT NULL DEFAULT 0,
  permissions BIGINT NOT NULL DEFAULT 0,
  is_everyone BOOLEAN NOT NULL DEFAULT FALSE
);
CREATE INDEX IF NOT EXISTS idx_roles_guild ON roles(guild_id);

CREATE TABLE IF NOT EXISTS member_roles (
  guild_id TEXT NOT NULL,
  user_id TEXT NOT NULL,
  role_id TEXT NOT NULL,
  PRIMARY KEY (guild_id, user_id, role_id)
);

CREATE TABLE IF NOT EXISTS channels (
  id TEXT PRIMARY KEY,
  guild_id TEXT NOT NULL,
  name TEXT NOT NULL,
  type TEXT NOT NULL,
  position INTEGER NOT NULL DEFAULT 0,
  overwrites TEXT NOT NULL DEFAULT '{}',
  created_at BIGINT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_channels_guild ON channels(guild_id);

CREATE TABLE IF NOT EXISTS messages (
  id TEXT PRIMARY KEY,
  channel_id TEXT NOT NULL,
  user_id TEXT NOT NULL,
  content TEXT NOT NULL DEFAULT '',
  created_at BIGINT NOT NULL,
  edited_at BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_messages_channel ON messages(channel_id, created_at);

CREATE TABLE IF NOT EXISTS attachments (
  id TEXT PRIMARY KEY,
  message_id TEXT NOT NULL DEFAULT '',
  url TEXT NOT NULL,
  name TEXT NOT NULL,
  mime TEXT NOT NULL,
  size BIGINT NOT NULL,
  width INTEGER NOT NULL DEFAULT 0,
  height INTEGER NOT NULL DEFAULT 0,
  owner_id TEXT NOT NULL DEFAULT '',
  created_at BIGINT NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_attachments_message ON attachments(message_id);

CREATE TABLE IF NOT EXISTS dm_channels (
  id TEXT PRIMARY KEY,
  a TEXT NOT NULL,
  b TEXT NOT NULL,
  created_at BIGINT NOT NULL,
  UNIQUE (a, b)
);

CREATE TABLE IF NOT EXISTS dm_messages (
  id TEXT PRIMARY KEY,
  dm_id TEXT NOT NULL,
  user_id TEXT NOT NULL,
  content TEXT NOT NULL DEFAULT '',
  created_at BIGINT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_dm_messages ON dm_messages(dm_id, created_at);

CREATE TABLE IF NOT EXISTS reads (
  user_id TEXT NOT NULL,
  scope TEXT NOT NULL,
  last_read BIGINT NOT NULL,
  PRIMARY KEY (user_id, scope)
);

CREATE TABLE IF NOT EXISTS soundboard (
  id TEXT PRIMARY KEY,
  guild_id TEXT NOT NULL,
  name TEXT NOT NULL,
  url TEXT NOT NULL,
  uploader_id TEXT NOT NULL DEFAULT '',
  created_at BIGINT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_soundboard_guild ON soundboard(guild_id);
`

func openDB(dsn string) (*sql.DB, error) {
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		return nil, err
	}
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

/* ---------- маленькие помощники ---------- */

func (s *Server) qBool(query string, args ...any) bool {
	var one int
	if err := s.db.QueryRow(query, args...).Scan(&one); err != nil {
		return false
	}
	return one > 0
}

func (s *Server) getUser(id string) *User {
	u := &User{}
	err := s.db.QueryRow(`SELECT id, username, avatar, accent, banner, bio, created_at FROM users WHERE id = $1`, id).
		Scan(&u.ID, &u.Username, &u.Avatar, &u.Accent, &u.Banner, &u.Bio, &u.CreatedAt)
	if err != nil {
		return nil
	}
	return u
}

func (s *Server) userByToken(token string) *User {
	if token == "" {
		return nil
	}
	var uid string
	if err := s.db.QueryRow(`SELECT user_id FROM tokens WHERE token = $1`, token).Scan(&uid); err != nil {
		return nil
	}
	return s.getUser(uid)
}

func (s *Server) isMember(guildID, userID string) bool {
	return s.qBool(`SELECT 1 FROM members WHERE guild_id = $1 AND user_id = $2 LIMIT 1`, guildID, userID)
}

/* ---------- роли / права ---------- */

func (s *Server) guildRoles(guildID string) []*Role {
	rows, err := s.db.Query(`SELECT id, guild_id, name, color, position, permissions, is_everyone FROM roles WHERE guild_id = $1 ORDER BY position ASC, name ASC`, guildID)
	if err != nil {
		return []*Role{}
	}
	defer rows.Close()
	out := []*Role{}
	for rows.Next() {
		r := &Role{}
		if err := rows.Scan(&r.ID, &r.GuildID, &r.Name, &r.Color, &r.Position, &r.Permissions, &r.Everyone); err != nil {
			continue
		}
		out = append(out, r)
	}
	return out
}

func (s *Server) everyoneRole(guildID string) *Role {
	r := &Role{}
	err := s.db.QueryRow(`SELECT id, guild_id, name, color, position, permissions, is_everyone FROM roles WHERE guild_id = $1 AND is_everyone = TRUE LIMIT 1`, guildID).
		Scan(&r.ID, &r.GuildID, &r.Name, &r.Color, &r.Position, &r.Permissions, &r.Everyone)
	if err != nil {
		return nil
	}
	return r
}

func (s *Server) memberRoleIDs(guildID, userID string) []string {
	rows, err := s.db.Query(`SELECT role_id FROM member_roles WHERE guild_id = $1 AND user_id = $2`, guildID, userID)
	if err != nil {
		return []string{}
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err == nil {
			ids = append(ids, id)
		}
	}
	return ids
}

// basePerms — права участника в гильдии без учёта конкретного канала.
func (s *Server) basePerms(guildID, userID string) int64 {
	var perms int64
	if ev := s.everyoneRole(guildID); ev != nil {
		perms |= ev.Permissions
	}
	rows, err := s.db.Query(`SELECT r.permissions FROM roles r JOIN member_roles mr ON mr.role_id = r.id
		WHERE mr.guild_id = $1 AND mr.user_id = $2`, guildID, userID)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var p int64
			if err := rows.Scan(&p); err == nil {
				perms |= p
			}
		}
	}
	if perms&PermAdministrator != 0 {
		return permsAll
	}
	return perms
}

// channelPerms — итоговые права в канале: база → исключения @everyone → роли → личные.
func (s *Server) channelPerms(guildID, userID string, ch *Channel) int64 {
	perms := s.effectiveBasePerms(guildID, userID)
	if perms == permsAll {
		return perms
	}
	ov := ch.Overwrt
	if ev := s.everyoneRole(guildID); ev != nil {
		if o, ok := ov.Roles[ev.ID]; ok {
			perms &^= o.Deny
			perms |= o.Allow
		}
	}
	for _, rid := range s.memberRoleIDs(guildID, userID) {
		if o, ok := ov.Roles[rid]; ok {
			perms &^= o.Deny
			perms |= o.Allow
		}
	}
	if o, ok := ov.Members[userID]; ok {
		perms &^= o.Deny
		perms |= o.Allow
	}
	return perms
}
