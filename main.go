// Vibecord server: Discord-like backend.
// PostgreSQL storage, REST + WebSocket signaling for WebRTC mesh voice.
package main

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gorilla/websocket"
)

type Server struct {
	db       *sql.DB
	secret   string
	mediaDir string

	mu    sync.Mutex
	conns map[string]map[*Client]struct{} // userID -> все устройства

	voiceMu sync.Mutex
	voice   map[string]*VoiceState // userID -> голосовое состояние (владелец — последнее устройство)

	ice        []map[string]any
	turnHost   string
	turnSecret string
	webDir     string
}

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func newID() string { return randHex(12) }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]any{"error": msg})
}

func readJSON(r *http.Request, v any) error {
	defer r.Body.Close()
	return json.NewDecoder(r.Body).Decode(v)
}

func (s *Server) authHeader(r *http.Request) string {
	h := r.Header.Get("Authorization")
	if strings.HasPrefix(strings.ToLower(h), "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	return r.URL.Query().Get("token")
}

func (s *Server) authUser(r *http.Request) *User {
	return s.userByToken(s.authHeader(r))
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

func main() {
	addr := flag.String("addr", ":8080", "listen address")
	dbDSN := flag.String("db", os.Getenv("DL_DB"), "postgres DSN")
	secret := flag.String("secret", os.Getenv("DL_SECRET"), "shared secret required from clients (empty = disabled)")
	media := flag.String("media", os.Getenv("DL_MEDIA"), "media storage dir")
	legacy := flag.String("import-legacy", "", "path to old data.json to migrate into postgres")
	web := flag.String("web", os.Getenv("DL_WEB"), "directory with web client (served at /)")
	flag.Parse()

	if *dbDSN == "" {
		log.Fatal("-db / DL_DB (postgres DSN) обязателен")
	}
	db, err := openDB(*dbDSN)
	if err != nil {
		log.Fatalf("db: %v", err)
	}
	if *media == "" {
		*media = "./media"
	}
	if err := os.MkdirAll(*media, 0o755); err != nil {
		log.Fatalf("media dir: %v", err)
	}

	s := &Server{
		db:         db,
		secret:     *secret,
		mediaDir:   *media,
		conns:      map[string]map[*Client]struct{}{},
		voice:      map[string]*VoiceState{},
		turnHost:   os.Getenv("DL_TURN_HOST"),
		turnSecret: os.Getenv("DL_TURN_SECRET"),
		ice: []map[string]any{
			{"urls": "stun:stun.sipnet.ru:3478"},
			{"urls": "stun:stun.l.google.com:19302"},
			{"urls": "stun:stun.cloudflare.com:3478"},
		},
	}
	if s.turnHost != "" {
		s.ice = append([]map[string]any{{"urls": "stun:" + s.turnHost}}, s.ice...)
	}
	if turn := os.Getenv("TURN_URL"); turn != "" {
		s.ice = append(s.ice, map[string]any{
			"urls":       turn,
			"username":   os.Getenv("TURN_USER"),
			"credential": os.Getenv("TURN_PASS"),
		})
	}
	if *legacy != "" {
		if err := s.importLegacy(*legacy); err != nil {
			log.Fatalf("import legacy: %v", err)
		}
	}

	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/auth/register", s.handleRegister)
	mux.HandleFunc("POST /api/auth/login", s.handleLogin)
	mux.HandleFunc("GET /api/me", s.auth(s.handleMe))
	mux.HandleFunc("PATCH /api/me/profile", s.auth(s.handleProfile))
	mux.HandleFunc("POST /api/me/avatar", s.auth(s.handleAvatar))
	mux.HandleFunc("GET /api/users/{id}", s.auth(s.handleUser))

	mux.HandleFunc("POST /api/guilds", s.auth(s.handleCreateGuild))
	mux.HandleFunc("POST /api/guilds/join", s.auth(s.handleJoinGuild))
	mux.HandleFunc("GET /api/guilds/{id}", s.auth(s.handleGetGuild))
	mux.HandleFunc("POST /api/guilds/{id}/invite", s.auth(s.handleRegenInvite))
	mux.HandleFunc("POST /api/guilds/{id}/channels", s.auth(s.handleCreateChannel))
	mux.HandleFunc("POST /api/guilds/{id}/roles", s.auth(s.handleCreateRole))
	mux.HandleFunc("PATCH /api/guilds/{id}/members/{userId}", s.auth(s.handlePatchMember))
	mux.HandleFunc("PATCH /api/roles/{id}", s.auth(s.handlePatchRole))
	mux.HandleFunc("DELETE /api/roles/{id}", s.auth(s.handleDeleteRole))
	mux.HandleFunc("PATCH /api/channels/{id}", s.auth(s.handlePatchChannel))
	mux.HandleFunc("DELETE /api/channels/{id}", s.auth(s.handleDeleteChannel))
	mux.HandleFunc("GET /api/channels/{id}/messages", s.auth(s.handleMessages))
	mux.HandleFunc("POST /api/channels/{id}/read", s.auth(s.handleRead))

	mux.HandleFunc("POST /api/upload", s.auth(s.handleUpload))
	mux.HandleFunc("GET /api/dms", s.auth(s.handleDMs))
	mux.HandleFunc("POST /api/dms/{userId}", s.auth(s.handleOpenDM))
	mux.HandleFunc("GET /api/dms/{id}/messages", s.auth(s.handleDMMessages))
	mux.HandleFunc("POST /api/dms/{id}/read", s.auth(s.handleDMRead))

	mux.HandleFunc("GET /api/guilds/{id}/soundboard", s.auth(s.handleSoundList))
	mux.HandleFunc("POST /api/guilds/{id}/soundboard", s.auth(s.handleSoundUpload))
	mux.HandleFunc("DELETE /api/soundboard/{id}", s.auth(s.handleSoundDelete))

	mux.HandleFunc("GET /api/ice", s.handleICE)
	mux.HandleFunc("/ws", s.handleWS)
	mux.Handle("/files/builtin/", http.StripPrefix("/files/builtin/", http.FileServer(http.FS(builtinSoundFiles()))))
	mux.Handle("/files/", http.StripPrefix("/files/", http.FileServer(http.Dir(s.mediaDir))))

	if *web != "" {
		if st, err := os.Stat(*web); err == nil && st.IsDir() {
			s.webDir = *web
			log.Printf("web client served from %s", *web)
		} else {
			log.Printf("web dir %q not found — web client disabled", *web)
		}
	}

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "authorization, content-type, x-dl-secret")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PATCH, DELETE, OPTIONS")
		if r.Method == "OPTIONS" {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		// веб-клиент (PWA) отдаётся без секрета — API остаётся закрытым
		if s.webDir != "" && isWebPath(r.URL.Path) {
			s.serveWeb(w, r)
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
	log.Printf("vibecord server listening on %s, media=%s", *addr, *media)
	log.Fatal(http.ListenAndServe(*addr, handler))
}

// isWebPath — пути статики веб-клиента (всё, кроме API, сокета и файлов).
func isWebPath(p string) bool {
	if p == "/" {
		return true
	}
	for _, pre := range []string{"/api/", "/ws", "/files/"} {
		if strings.HasPrefix(p, pre) {
			return false
		}
	}
	return true
}

func (s *Server) serveWeb(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	clean := path.Clean("/" + r.URL.Path)
	full := filepath.Join(s.webDir, filepath.FromSlash(clean))
	if st, err := os.Stat(full); err != nil || st.IsDir() {
		// SPA-fallback: неизвестные пути отдают index.html
		full = filepath.Join(s.webDir, "index.html")
	}
	if strings.HasSuffix(full, ".html") || strings.HasSuffix(full, ".webmanifest") {
		w.Header().Set("Cache-Control", "no-cache")
	}
	http.ServeFile(w, r, full)
}

func (s *Server) handleICE(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"iceServers": s.iceServers()})
}

// iceServers — публичные STUN + TURN со временными кредами (coturn, use-auth-secret).
func (s *Server) iceServers() []map[string]any {
	out := append([]map[string]any{}, s.ice...)
	if s.turnHost != "" && s.turnSecret != "" {
		user := fmt.Sprintf("%d:vibecord", time.Now().Add(12*time.Hour).Unix())
		mac := hmac.New(sha1.New, []byte(s.turnSecret))
		mac.Write([]byte(user))
		pass := base64.StdEncoding.EncodeToString(mac.Sum(nil))
		for _, tr := range []string{"udp", "tcp"} {
			out = append(out, map[string]any{
				"urls":       "turn:" + s.turnHost + "?transport=" + tr,
				"username":   user,
				"credential": pass,
			})
		}
	}
	return out
}

/* ---------------- websocket ---------------- */

var upgrader = websocket.Upgrader{
	ReadBufferSize:  4096,
	WriteBufferSize: 4096,
	CheckOrigin:     func(r *http.Request) bool { return true },
}

type Client struct {
	conn *websocket.Conn
	user *User
	send chan []byte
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

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	u := s.authUser(r)
	if u == nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	c := &Client{conn: conn, user: u, send: make(chan []byte, 256)}

	s.mu.Lock()
	if s.conns[u.ID] == nil {
		s.conns[u.ID] = map[*Client]struct{}{}
	}
	s.conns[u.ID][c] = struct{}{}
	s.mu.Unlock()

	go c.writePump()
	s.sendVoiceSnapshot(c)
	c.readPump(s)

	s.mu.Lock()
	if set := s.conns[u.ID]; set != nil {
		delete(set, c)
		if len(set) == 0 {
			delete(s.conns, u.ID)
		}
	}
	hasOther := len(s.conns[u.ID]) > 0
	s.mu.Unlock()

	if !hasOther {
		s.removeVoice(u.ID)
	}
	_ = conn.Close()
}

func (c *Client) writePump() {
	for msg := range c.send {
		_ = c.conn.SetWriteDeadline(time.Now().Add(20 * time.Second))
		if err := c.conn.WriteMessage(websocket.TextMessage, msg); err != nil {
			return
		}
	}
}

func (s *Server) sendToUser(userID string, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	s.mu.Lock()
	var list []*Client
	for c := range s.conns[userID] {
		list = append(list, c)
	}
	s.mu.Unlock()
	for _, c := range list {
		select {
		case c.send <- b:
		default:
		}
	}
}

func (s *Server) sendToUserExcept(userID string, except *Client, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	s.mu.Lock()
	var list []*Client
	for c := range s.conns[userID] {
		if c != except {
			list = append(list, c)
		}
	}
	s.mu.Unlock()
	for _, c := range list {
		select {
		case c.send <- b:
		default:
		}
	}
}

func (s *Server) broadcastGuild(guildID string, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	rows, err := s.db.Query(`SELECT user_id FROM members WHERE guild_id = $1`, guildID)
	if err != nil {
		return
	}
	var users []string
	for rows.Next() {
		var uid string
		if err := rows.Scan(&uid); err == nil {
			users = append(users, uid)
		}
	}
	rows.Close()

	s.mu.Lock()
	var list []*Client
	for _, uid := range users {
		for c := range s.conns[uid] {
			list = append(list, c)
		}
	}
	s.mu.Unlock()
	for _, c := range list {
		select {
		case c.send <- b:
		default:
		}
	}
}
