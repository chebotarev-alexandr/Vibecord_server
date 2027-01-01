package main

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

func (s *Server) guildSounds(guildID string) []*Sound {
	out := make([]*Sound, 0, len(builtinSounds)+8)
	out = append(out, builtinSounds...)
	rows, err := s.db.Query(`SELECT id, guild_id, name, url, uploader_id, created_at FROM soundboard WHERE guild_id=$1 ORDER BY created_at`, guildID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		x := &Sound{}
		if err := rows.Scan(&x.ID, &x.GuildID, &x.Name, &x.URL, &x.Uploader, &x.CreatedAt); err == nil {
			out = append(out, x)
		}
	}
	return out
}

func (s *Server) handleSoundList(w http.ResponseWriter, r *http.Request, u *User) {
	gid := r.PathValue("id")
	if !s.isMember(gid, u.ID) {
		writeErr(w, 403, "not a member")
		return
	}
	writeJSON(w, 200, map[string]any{"sounds": s.guildSounds(gid)})
}

func (s *Server) handleSoundUpload(w http.ResponseWriter, r *http.Request, u *User) {
	gid := r.PathValue("id")
	if !s.isMember(gid, u.ID) {
		writeErr(w, 403, "not a member")
		return
	}
	if s.effectiveBasePerms(gid, u.ID)&PermUseSoundboard == 0 {
		writeErr(w, 403, "нет права на саундпад")
		return
	}
	if err := r.ParseMultipartForm(8 << 20); err != nil {
		writeErr(w, 400, "bad form")
		return
	}
	file, hdr, err := r.FormFile("file")
	if err != nil {
		writeErr(w, 400, "no file")
		return
	}
	defer file.Close()
	if hdr.Size > 2<<20 {
		writeErr(w, 413, "звук слишком большой (макс 2 МБ)")
		return
	}
	ext := strings.ToLower(filepath.Ext(hdr.Filename))
	switch ext {
	case ".mp3", ".ogg", ".wav", ".m4a", ".webm", ".flac":
	default:
		writeErr(w, 400, "только аудио (mp3/ogg/wav/m4a/webm/flac)")
		return
	}
	name := "sound_" + randHex(8) + ext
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

	title := strings.TrimSpace(r.FormValue("name"))
	if title == "" {
		title = strings.TrimSuffix(filepath.Base(hdr.Filename), ext)
	}
	if len(title) > 40 {
		title = title[:40]
	}
	id := newID()
	if _, err := s.db.Exec(`INSERT INTO soundboard (id, guild_id, name, url, uploader_id, created_at) VALUES ($1,$2,$3,$4,$5,$6)`,
		id, gid, title, "/files/"+name, u.ID, nowMilli()); err != nil {
		writeErr(w, 500, "db error")
		return
	}
	snd := &Sound{ID: id, GuildID: gid, Name: title, URL: "/files/" + name, Uploader: u.ID}
	writeJSON(w, 200, snd)
	s.broadcastGuild(gid, map[string]any{"type": "soundboard_update", "guildId": gid, "sounds": s.guildSounds(gid)})
}

func (s *Server) handleSoundDelete(w http.ResponseWriter, r *http.Request, u *User) {
	id := r.PathValue("id")
	if strings.HasPrefix(id, "builtin:") {
		writeErr(w, 400, "встроенный звук удалить нельзя")
		return
	}
	var gid, uploader, url string
	if err := s.db.QueryRow(`SELECT guild_id, uploader_id, url FROM soundboard WHERE id=$1`, id).Scan(&gid, &uploader, &url); err != nil {
		writeErr(w, 404, "not found")
		return
	}
	canDelete := uploader == u.ID || s.effectiveBasePerms(gid, u.ID)&(PermManageGuild|PermAdministrator) != 0
	if !canDelete {
		writeErr(w, 403, "нельзя удалить этот звук")
		return
	}
	_, _ = s.db.Exec(`DELETE FROM soundboard WHERE id=$1`, id)
	if base := filepath.Base(url); strings.HasPrefix(url, "/files/") && base != "" {
		_ = os.Remove(filepath.Join(s.mediaDir, base))
	}
	writeJSON(w, 200, map[string]any{"ok": true})
	s.broadcastGuild(gid, map[string]any{"type": "soundboard_update", "guildId": gid, "sounds": s.guildSounds(gid)})
}

// handleSoundPlay — воспроизвести звук в голосовом канале (из WS).
func (s *Server) handleSoundPlay(c *Client, soundID, channelID string) {
	var gid, name, url string
	if b := builtinSoundByID(soundID); b != nil {
		ch0 := s.channelByID(channelID)
		if ch0 == nil {
			return
		}
		gid, name, url = ch0.GuildID, b.Name, b.URL
	} else if err := s.db.QueryRow(`SELECT guild_id, name, url FROM soundboard WHERE id=$1`, soundID).Scan(&gid, &name, &url); err != nil {
		c.sendJSON(map[string]any{"type": "error", "message": "звук не найден"})
		return
	}
	ch := s.channelByID(channelID)
	if ch == nil || ch.GuildID != gid {
		return
	}
	if s.channelPerms(gid, c.user.ID, ch)&PermUseSoundboard == 0 {
		c.sendJSON(map[string]any{"type": "error", "message": "саундпад запрещён вашей роли"})
		return
	}
	// звук можно запускать только из канала, в котором пользователь сидит
	s.voiceMu.Lock()
	st := s.voice[c.user.ID]
	ok := st != nil && st.ChannelID == channelID
	s.voiceMu.Unlock()
	if !ok {
		c.sendJSON(map[string]any{"type": "error", "message": "сначала подключись к голосовому каналу"})
		return
	}
	s.broadcastGuild(gid, map[string]any{
		"type":      "sound_play",
		"guildId":   gid,
		"channelId": channelID,
		"sound":     map[string]any{"id": soundID, "name": name, "url": url},
		"userId":    c.user.ID,
		"username":  c.user.Username,
	})
}
