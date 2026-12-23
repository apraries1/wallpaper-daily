package main

import (
	"crypto/subtle"
	"embed"
	"encoding/json"
	"io"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

//go:embed web
var web embed.FS

type server struct {
	lib           *library
	password, key string
	auth          sync.Mutex
	sessions      map[string]time.Time
	failures      int
	retry         time.Time
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}
func main() {
	password := os.Getenv("ADMIN_PASSWORD")
	key := os.Getenv("API_KEY")
	if len(strings.TrimSpace(password)) < 12 || password == "replace-with-a-random-password" {
		log.Fatal("ADMIN_PASSWORD must be a new password of at least 12 bytes")
	}
	if key != "" && (len(strings.TrimSpace(key)) < 16 || key == password) {
		log.Fatal("API_KEY must be distinct and at least 16 bytes")
	}
	l, err := openLibrary(env("IMAGE_DIR", "images"), env("DATA_DIR", "data"), env("TZ", "Asia/Shanghai"))
	if err != nil {
		log.Fatal(err)
	}
	defer l.close()
	s := &server{lib: l, password: password, key: env("API_KEY", l.state.Key), sessions: map[string]time.Time{}}
	go l.run(nil)
	h := &http.Server{Addr: env("LISTEN", ":8080"), Handler: s.handler(), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 3 * time.Minute, WriteTimeout: 5 * time.Minute, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 32768}
	log.Printf("wallpaper-daily listening on %s (%s)", h.Addr, l.tz)
	log.Fatal(h.ListenAndServe())
}

type object map[string]any

func reply(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(data)
}
func fail(w http.ResponseWriter, status int, message string) {
	reply(w, status, object{"error": message})
}
func unavailable(w http.ResponseWriter, err error) {
	log.Print(err)
	fail(w, 503, "请检查原图目录的读取权限和数据卷的写入权限，详见容器日志")
}
func same(a, b string) bool { return a != "" && subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1 }
func (s *server) admin(r *http.Request) bool {
	cookie, err := r.Cookie("wd_session")
	if err != nil {
		return false
	}
	s.auth.Lock()
	defer s.auth.Unlock()
	return time.Now().Before(s.sessions[cookie.Value])
}
func (s *server) login(w http.ResponseWriter, r *http.Request) {
	var input struct{ Password string }
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&input) != nil {
		fail(w, 400, "请输入管理密码")
		return
	}
	s.auth.Lock()
	defer s.auth.Unlock()
	now := time.Now()
	if now.Before(s.retry) {
		fail(w, 429, "尝试次数过多，请在一分钟后重试")
		return
	}
	if !same(input.Password, s.password) {
		s.failures++
		if s.failures >= 8 {
			s.retry = now.Add(time.Minute)
			s.failures = 0
		}
		fail(w, 401, "管理密码不正确")
		return
	}
	s.failures = 0
	for k, expires := range s.sessions {
		if now.After(expires) {
			delete(s.sessions, k)
		}
	}
	if len(s.sessions) >= 64 {
		clear(s.sessions)
	}
	id := token()
	s.sessions[id] = now.Add(24 * time.Hour)
	http.SetCookie(w, &http.Cookie{Name: "wd_session", Value: id, Path: "/", HttpOnly: true, Secure: r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https", SameSite: http.SameSiteStrictMode, MaxAge: 86400})
	reply(w, 200, object{"ok": true})
}
func (s *server) logout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie("wd_session"); err == nil {
		s.auth.Lock()
		delete(s.sessions, c.Value)
		s.auth.Unlock()
	}
	http.SetCookie(w, &http.Cookie{Name: "wd_session", Path: "/", HttpOnly: true, MaxAge: -1})
	reply(w, 200, object{"ok": true})
}

func (s *server) handler() http.Handler {
	mux := http.NewServeMux()
	assets, _ := fs.Sub(web, "web")
	static := http.FileServerFS(assets)
	for _, route := range []string{"GET /{$}", "GET /app.js", "GET /style.css"} {
		mux.Handle(route, static)
	}
	mux.HandleFunc("GET /icon.svg", func(w http.ResponseWriter, r *http.Request) {
		// Some hosts associate .svg with image/svg, which browsers cannot render.
		w.Header().Set("Content-Type", "image/svg+xml")
		static.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) { reply(w, 200, object{"ok": true}) })
	mux.HandleFunc("POST /api/login", s.login)
	mux.HandleFunc("POST /api/logout", s.logout)
	mux.HandleFunc("GET /api/session", func(w http.ResponseWriter, r *http.Request) { reply(w, 200, object{"admin": s.admin(r)}) })
	for _, p := range []string{"/api/daily/image", "/index.php", "/api/daily"} {
		mux.HandleFunc("GET "+p, func(w http.ResponseWriter, r *http.Request) {
			bearer, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			if !s.admin(r) && !same(r.URL.Query().Get("key"), s.key) && !same(bearer, s.key) {
				fail(w, 401, "需要有效的取图密钥")
				return
			}
			s.daily(w, r)
		})
	}
	private := func(pattern string, h http.HandlerFunc) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			if !s.admin(r) {
				fail(w, 401, "请先登录")
				return
			}
			h(w, r)
		})
	}
	private("GET /api/manage", s.manage)
	private("GET /api/file/{id}", s.file)
	private("POST /api/daily/next", s.change)
	private("POST /api/manage/{action}", s.change)
	private("POST /api/upload", s.upload)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "private, no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; object-src 'none'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		if r.Method == "POST" && r.Header.Get("X-Wallpaper") != "1" {
			fail(w, 403, "缺少操作标记")
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func serve(w http.ResponseWriter, r *http.Request, p picture, f *os.File) {
	defer f.Close()
	w.Header().Set("Content-Type", format(p.Name))
	if r.URL.Query().Get("download") == "1" {
		w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(p.Name)}))
	}
	// A stable URL can refer to a different, older file after midnight.
	http.ServeContent(w, r, p.Name, time.Time{}, f)
}

func (s *server) daily(w http.ResponseWriter, r *http.Request) {
	l := s.lib
	l.mu.Lock()
	// Refresh once if the current file disappeared between directory listings.
	for attempt := 0; attempt < 2; attempt++ {
		if err := l.syncLocked(attempt > 0); err != nil {
			l.mu.Unlock()
			unavailable(w, err)
			return
		}
		p := l.files[l.state.Current]
		if p.ID == "" {
			l.mu.Unlock()
			fail(w, 404, "暂无可用原图")
			return
		}
		f, err := l.open(p)
		if err != nil {
			if attempt == 0 {
				continue
			}
			l.mu.Unlock()
			unavailable(w, err)
			return
		}
		next := l.state.Next
		l.mu.Unlock()
		if r.URL.Path == "/api/daily" {
			f.Close()
			reply(w, 200, object{"id": p.ID, "name": path.Base(p.Name), "next": next, "url": "/api/daily/image"})
		} else {
			serve(w, r, p, f)
		}
		return
	}
}

func (s *server) file(w http.ResponseWriter, r *http.Request) {
	l := s.lib
	l.mu.Lock()
	p := l.files[r.PathValue("id")]
	f, err := l.open(p)
	l.mu.Unlock()
	if err != nil {
		fail(w, 404, "原图不存在或无法读取")
		return
	}
	serve(w, r, p, f)
}

func (s *server) manage(w http.ResponseWriter, r *http.Request) {
	l := s.lib
	l.mu.Lock()
	if err := l.syncLocked(r.URL.Query().Get("refresh") == "1"); err != nil {
		l.mu.Unlock()
		unavailable(w, err)
		return
	}
	st := l.state
	st.Key = ""
	// Published state and file slices are immutable after unlocking.
	data := object{"files": l.ordered, "state": st, "key": s.key, "zone": l.tz.String(), "now": l.now().In(l.tz)}
	l.mu.Unlock()
	reply(w, 200, data)
}

func (s *server) change(w http.ResponseWriter, r *http.Request) {
	var cmd struct {
		ID, At   string
		Days     int
		Revision int64
	}
	err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&cmd)
	action := r.PathValue("action")
	if err != nil && !(err == io.EOF && action == "") {
		fail(w, 400, "请求格式错误")
		return
	}
	l := s.lib
	l.mu.Lock()
	defer l.mu.Unlock()
	if err = l.syncLocked(true); err != nil {
		unavailable(w, err)
		return
	}
	if cmd.Revision != 0 && cmd.Revision != l.state.Revision {
		fail(w, 409, "轮播已更新，请重新操作")
		return
	}
	st := l.state.clone()
	now := l.now().In(l.tz)
	p, ok := l.files[cmd.ID]
	switch action {
	case "":
		if st.Current == "" {
			fail(w, 404, "暂无可用原图")
			return
		}
		err = l.draw(&st, now, "手动切换")
	case "schedule":
		if !validSchedule(cmd.At, cmd.Days) {
			fail(w, 400, "请填写有效的时间和 1 至 365 天的间隔")
			return
		}
		st.At, st.Days = cmd.At, cmd.Days
		st.schedule(now)
	case "reset":
		st.Seen = map[string]bool{}
		if st.Current != "" {
			st.Seen[st.Current] = true
		}
		st.Round++
	case "select":
		if !ok {
			fail(w, 409, "原图已不在图库中，请重新选择")
			return
		}
		if st.Excluded[p.ID] {
			fail(w, 409, "这张图已移除，请先在图库中恢复")
			return
		}
		if st.Current == p.ID {
			fail(w, 409, "这张图已经是今日壁纸")
			return
		}
		f, e := l.open(p)
		if e != nil {
			unavailable(w, e)
			return
		}
		f.Close()
		// Manual replays keep the current round, its seen set and its deadline.
		reason := "手动指定"
		if st.Seen[p.ID] {
			reason = "再次选用"
		}
		st.selectImage(now, p, reason)
	case "exclude", "restore", "trash":
		if !ok {
			fail(w, 404, "文件不存在")
			return
		}
		if action == "trash" && !p.Uploaded {
			fail(w, 403, "挂载的原图只允许排除")
			return
		}
		if action == "restore" {
			delete(st.Excluded, p.ID)
		} else {
			st.Excluded[p.ID] = true
		}
		if st.Current == p.ID || st.Current == "" {
			err = l.draw(&st, now, "图库调整")
		}
		if err == nil && action == "trash" {
			// A recoverable move within the writable volume. Never touch the external library.
			dir := filepath.Join(l.data, "trash")
			if err = os.MkdirAll(dir, 0700); err == nil {
				err = os.Rename(filepath.Join(l.uploads.Name(), filepath.FromSlash(p.Name)), filepath.Join(dir, token()[:10]+"-"+path.Base(p.Name)))
			}
			if err == nil {
				delete(st.Excluded, p.ID)
				l.files = nil
			}
		}
	default:
		fail(w, 404, "未知操作")
		return
	}
	if err == nil {
		err = l.save(st)
	}
	if err != nil {
		unavailable(w, err)
		return
	}
	reply(w, 200, object{"current": st.Current, "revision": st.Revision})
}
