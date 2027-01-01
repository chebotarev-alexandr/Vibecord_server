package main

import (
	"encoding/json"
	"time"
)

/* ---------- permissions (Discord-like bitfield) ---------- */

const (
	PermViewChannel int64 = 1 << iota
	PermReadHistory
	PermSendMessages
	PermAttachFiles
	PermManageMessages
	PermConnect
	PermSpeak
	PermStream
	PermUseSoundboard
	PermManageChannels
	PermManageRoles
	PermManageGuild
	PermAdministrator
)

// permsAll — все права (администратор)
const permsAll int64 = PermViewChannel | PermReadHistory | PermSendMessages | PermAttachFiles |
	PermManageMessages | PermConnect | PermSpeak | PermStream | PermUseSoundboard |
	PermManageChannels | PermManageRoles | PermManageGuild | PermAdministrator

// permsEveryone — права @everyone по умолчанию
const permsEveryone int64 = PermViewChannel | PermReadHistory | PermSendMessages | PermAttachFiles |
	PermConnect | PermSpeak | PermStream | PermUseSoundboard

type Overwrite struct {
	Allow int64 `json:"allow"`
	Deny  int64 `json:"deny"`
}

// Overwrites — права-исключения канала: по ролям и по пользователям.
type Overwrites struct {
	Roles   map[string]Overwrite `json:"roles,omitempty"`
	Members map[string]Overwrite `json:"members,omitempty"`
}

func parseOverwrites(raw string) Overwrites {
	ov := Overwrites{Roles: map[string]Overwrite{}, Members: map[string]Overwrite{}}
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), &ov)
	}
	if ov.Roles == nil {
		ov.Roles = map[string]Overwrite{}
	}
	if ov.Members == nil {
		ov.Members = map[string]Overwrite{}
	}
	return ov
}

/* ---------- models ---------- */

type User struct {
	ID        string `json:"id"`
	Username  string `json:"username"`
	Avatar    string `json:"avatar"`
	Accent    string `json:"accent"`
	Banner    string `json:"banner"`
	Bio       string `json:"bio"`
	CreatedAt int64  `json:"createdAt"`
}

type Role struct {
	ID          string `json:"id"`
	GuildID     string `json:"guildId"`
	Name        string `json:"name"`
	Color       string `json:"color"`
	Position    int    `json:"position"`
	Permissions int64  `json:"permissions"`
	Everyone    bool   `json:"everyone"`
}

type Member struct {
	UserID   string   `json:"userId"`
	Username string   `json:"username"`
	Avatar   string   `json:"avatar"`
	Accent   string   `json:"accent"`
	RoleIDs  []string `json:"roleIds"`
	JoinedAt int64    `json:"joinedAt"`
}

type Channel struct {
	ID       string     `json:"id"`
	GuildID  string     `json:"guildId"`
	Name     string     `json:"name"`
	Type     string     `json:"type"`
	Position int        `json:"position"`
	Overwrt  Overwrites `json:"overwrites"`
	MyPerms  int64      `json:"myPerms"`
}

type Guild struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	OwnerID    string     `json:"ownerId"`
	InviteCode string     `json:"inviteCode"`
	Icon       string     `json:"icon"`
	Channels   []*Channel `json:"channels"`
	Members    []*Member  `json:"members"`
	Roles      []*Role    `json:"roles"`
	MyPerms    int64      `json:"myPerms"`
	Owner      bool       `json:"owner"`
}

type Attachment struct {
	ID        string `json:"id"`
	MessageID string `json:"messageId,omitempty"`
	URL       string `json:"url"`
	Name      string `json:"name"`
	Mime      string `json:"mime"`
	Size      int64  `json:"size"`
	Width     int    `json:"width,omitempty"`
	Height    int    `json:"height,omitempty"`
}

type Message struct {
	ID          string        `json:"id"`
	ChannelID   string        `json:"channelId"`
	UserID      string        `json:"userId"`
	Username    string        `json:"username"`
	Avatar      string        `json:"avatar"`
	Accent      string        `json:"accent"`
	Content     string        `json:"content"`
	CreatedAt   int64         `json:"createdAt"`
	Attachments []*Attachment `json:"attachments"`
}

type DMChannel struct {
	ID       string `json:"id"`
	UserID   string `json:"userId"`
	Username string `json:"username"`
	Avatar   string `json:"avatar"`
	Accent   string `json:"accent"`
	LastMsg  string `json:"lastMessage"`
	LastAt   int64  `json:"lastAt"`
	Unread   int    `json:"unread"`
}

type Sound struct {
	ID        string `json:"id"`
	GuildID   string `json:"guildId"`
	Name      string `json:"name"`
	Emoji     string `json:"emoji,omitempty"`
	URL       string `json:"url"`
	Uploader  string `json:"uploaderId"`
	CreatedAt int64  `json:"createdAt"`
	Builtin   bool   `json:"builtin,omitempty"`
}

type VoiceState struct {
	UserID    string `json:"userId"`
	Username  string `json:"username"`
	Avatar    string `json:"avatar,omitempty"`
	Accent    string `json:"accent,omitempty"`
	Bio       string `json:"bio,omitempty"`
	ChannelID string `json:"channelId"`
	Mic       bool   `json:"mic"`
	Cam       bool   `json:"cam"`
	Screen    bool   `json:"screen"`
	SoundPAD  bool   `json:"soundboard"`
}

func nowMilli() int64 { return time.Now().UnixMilli() }
