package main

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/crypto/bcrypt"
)

func (s *Server) issueToken(userID, device string) string {
	tok := randHex(24)
	_, _ = s.db.Exec(`INSERT INTO tokens (token, user_id, created_at, device) VALUES ($1,$2,$3,$4)`,
		tok, userID, nowMilli(), device)
	return tok
}

func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Device   string `json:"device"`
	}
	if err := readJSON(r, &req); err != nil {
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
	if s.qBool(`SELECT 1 FROM users WHERE lower(username) = lower($1) LIMIT 1`, req.Username) {
		writeErr(w, 409, "username taken")
		return
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(req.Password), bcrypt.DefaultCost)
	if err != nil {
		writeErr(w, 500, "hash error")
		return
	}
	id := newID()
	accent := accentFor(req.Username)
	if _, err := s.db.Exec(`INSERT INTO users (id, username, password_hash, created_at, accent) VALUES ($1,$2,$3,$4,$5)`,
		id, req.Username, string(hash), nowMilli(), accent); err != nil {
		writeErr(w, 500, "db error: "+err.Error())
		return
	}
	tok := s.issueToken(id, req.Device)
	writeJSON(w, 200, map[string]any{"token": tok, "user": s.getUser(id)})
}

var accentPalette = []string{"#7c5cff", "#22d3ee", "#34d399", "#f472b6", "#f59e0b", "#60a5fa", "#f87171", "#a78bfa"}

func accentFor(name string) string {
	h := 0
	for _, ch := range name {
		h = (h*31 + int(ch)) % 100000
	}
	if h < 0 {
		h = -h
	}
	return accentPalette[h%len(accentPalette)]
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Device   string `json:"device"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, 400, "bad request")
		return
	}
	var id, hash string
	err := s.db.QueryRow(`SELECT id, password_hash FROM users WHERE lower(username) = lower($1) LIMIT 1`, strings.TrimSpace(req.Username)).Scan(&id, &hash)
	if err != nil || bcrypt.CompareHashAndPassword([]byte(hash), []byte(req.Password)) != nil {
		writeErr(w, 401, "wrong username or password")
		return
	}
	// новый токен для этого устройства; старые токены живут — сессии на других устройствах не рвём
	tok := s.issueToken(id, req.Device)
	writeJSON(w, 200, map[string]any{"token": tok, "user": s.getUser(id)})
}

func (s *Server) handleMe(w http.ResponseWriter, r *http.Request, u *User) {
	guilds := s.guildsFor(u)
	dms := s.dmList(u)
	writeJSON(w, 200, map[string]any{"user": u, "guilds": guilds, "dms": dms, "unread": s.unreadCounts(u)})
}

// unreadCounts — сколько непрочитанных сообщений в каждом текстовом канале.
func (s *Server) unreadCounts(u *User) map[string]int {
	out := map[string]int{}
	rows, err := s.db.Query(`SELECT c.id,
		(SELECT COUNT(*) FROM messages m WHERE m.channel_id = c.id AND m.user_id <> $1
		   AND m.created_at > COALESCE((SELECT last_read FROM reads WHERE user_id=$1 AND scope='channel:'||c.id), 0))
		FROM channels c JOIN members m ON m.guild_id = c.guild_id AND m.user_id = $1
		WHERE c.type = 'text'`, u.ID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var n int
		if err := rows.Scan(&id, &n); err == nil && n > 0 {
			out[id] = n
		}
	}
	return out
}

func (s *Server) handleProfile(w http.ResponseWriter, r *http.Request, u *User) {
	var req struct {
		Avatar *string `json:"avatar"`
		Accent *string `json:"accent"`
		Banner *string `json:"banner"`
		Bio    *string `json:"bio"`
	}
	if err := readJSON(r, &req); err != nil {
		writeErr(w, 400, "bad request")
		return
	}
	if req.Avatar != nil {
		u.Avatar = truncate(*req.Avatar, 512)
	}
	if req.Accent != nil {
		u.Accent = truncate(*req.Accent, 32)
	}
	if req.Banner != nil {
		u.Banner = truncate(*req.Banner, 64)
	}
	if req.Bio != nil {
		u.Bio = truncate(*req.Bio, 300)
	}
	_, err := s.db.Exec(`UPDATE users SET avatar=$1, accent=$2, banner=$3, bio=$4 WHERE id=$5`,
		u.Avatar, u.Accent, u.Banner, u.Bio, u.ID)
	if err != nil {
		writeErr(w, 500, "db error")
		return
	}
	writeJSON(w, 200, s.getUser(u.ID))
}

func truncate(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// handleAvatar — загрузка файла аватарки (multipart, поле file).
func (s *Server) handleAvatar(w http.ResponseWriter, r *http.Request, u *User) {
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
	ext := strings.ToLower(filepath.Ext(hdr.Filename))
	switch ext {
	case ".png", ".jpg", ".jpeg", ".webp", ".gif":
	default:
		writeErr(w, 400, "only images allowed")
		return
	}
	name := "avatar_" + u.ID + "_" + randHex(4) + ext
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
	url := "/files/" + name
	if _, err := s.db.Exec(`UPDATE users SET avatar=$1 WHERE id=$2`, url, u.ID); err != nil {
		writeErr(w, 500, "db error")
		return
	}
	writeJSON(w, 200, map[string]any{"avatar": url})
}

func (s *Server) handleUser(w http.ResponseWriter, r *http.Request, u *User) {
	id := r.PathValue("id")
	other := s.getUser(id)
	if other == nil {
		writeErr(w, 404, "not found")
		return
	}
	writeJSON(w, 200, other)
}

var _ = time.Now
