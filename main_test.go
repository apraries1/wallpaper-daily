package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type client struct {
	t      *testing.T
	h      http.Handler
	cookie *http.Cookie
}

func testClient(t *testing.T, l *library) *client {
	s := &server{lib: l, password: "test-only-password", key: l.state.Key, sessions: map[string]time.Time{}}
	return &client{t: t, h: s.handler()}
}
func (c *client) send(method, url, body string, status int) *httptest.ResponseRecorder {
	c.t.Helper()
	r := httptest.NewRequest(method, url, strings.NewReader(body))
	if c.cookie != nil {
		r.AddCookie(c.cookie)
	}
	r.Header.Set("X-Wallpaper", "1")
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, r)
	if w.Code != status {
		c.t.Fatalf("%s %s: got %d, want %d: %s", method, strings.Split(url, "?")[0], w.Code, status, w.Body.String())
	}
	return w
}
func (c *client) login() {
	w := c.send("POST", "/api/login", `{"password":"test-only-password"}`, 200)
	c.cookie = w.Result().Cookies()[0]
}

func TestOriginalAccessAndActions(t *testing.T) {
	l, _ := fixture(t, 5)
	c := testClient(t, l)
	c.send("GET", "/api/daily/image", "", 401)
	c.send("GET", "/api/manage", "", 401)
	c.send("GET", "/api/file/"+l.state.Current, "", 401)
	c.send("POST", "/api/daily/next?key="+l.state.Key, "", 401)
	c.send("POST", "/api/login", `{"password":"bad"}`, 401)
	w := httptest.NewRecorder()
	c.h.ServeHTTP(w, httptest.NewRequest("POST", "/api/login", nil))
	if w.Code != 403 {
		t.Fatal("accepted cross-site form")
	}
	first := l.files[l.state.Current]
	original, err := os.ReadFile(filepath.Join(l.originals.Name(), first.Name))
	if err != nil {
		t.Fatal(err)
	}
	for _, url := range []string{"/index.php", "/api/daily/image"} {
		result := c.send("GET", url+"?key="+l.state.Key, "", 200)
		if !bytes.Equal(result.Body.Bytes(), original) || !strings.Contains(result.Header().Get("Cache-Control"), "no-store") {
			t.Fatal("output changed or cacheable")
		}
	}
	c.login()
	rev := l.state.Revision
	next := l.state.Next
	cmd := fmt.Sprintf(`{"revision":%d}`, rev)
	c.send("POST", "/api/daily/next", cmd, 200)
	c.send("POST", "/api/daily/next", cmd, 409)
	if first.ID == l.state.Current || !next.Equal(l.state.Next) || len(l.state.Seen) != 2 {
		t.Fatal("manual change lost schedule or consumed twice")
	}
	target := fmt.Sprintf(`{"id":%q}`, first.ID)
	c.send("POST", "/api/manage/select", target, 409)
	c.send("POST", "/api/manage/trash", target, 403)
	c.send("POST", "/api/manage/exclude", target, 200)
	c.send("POST", "/api/manage/restore", target, 200)
	c.send("POST", "/api/manage/select", target, 409)
	c.send("POST", "/api/manage/schedule", `{"at":"22:61","days":1}`, 400)
	c.send("POST", "/api/manage/schedule", `{"at":"05:15","days":2}`, 200)
	if l.state.Next.Hour() != 5 || l.state.Next.Minute() != 15 {
		t.Fatal("schedule lost")
	}
	c.send("POST", "/api/logout", "", 200)
	c.send("GET", "/api/manage", "", 401)
}

func TestUploadConfinedAndRecoverable(t *testing.T) {
	l, _ := fixture(t, 0)
	c := testClient(t, l)
	c.login()
	c.send("GET", "/api/daily", "", 404)
	data := string(sample(1))
	c.send("POST", "/api/upload?name=..%2Fbad.png", data, 400)
	c.send("POST", "/api/upload?name=bad.jpg", data, 400)
	c.send("POST", "/api/upload?name=a.png", data, 201)
	c.send("POST", "/api/upload?name=a.png", string(sample(2)), 409)
	id := l.state.Current
	if c.send("GET", "/api/daily/image", "", 200).Body.String() != data {
		t.Fatal("original bytes changed")
	}
	cmd := fmt.Sprintf(`{"id":%q}`, id)
	c.send("POST", "/api/manage/exclude", cmd, 200)
	c.send("GET", "/api/daily", "", 404)
	c.send("POST", "/api/manage/restore", cmd, 200)
	c.send("POST", "/api/manage/trash", cmd, 200)
	c.send("GET", "/api/daily", "", 404)
	items, err := os.ReadDir(filepath.Join(l.data, "trash"))
	if err != nil || len(items) != 1 {
		t.Fatal("missing recoverable original")
	}
}

func TestSymlinksAndMissingCurrent(t *testing.T) {
	l, _ := fixture(t, 3)
	c := testClient(t, l)
	c.login()
	file := filepath.Join(l.originals.Name(), l.files[l.state.Current].Name)
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	c.send("GET", "/api/daily/image", "", 200)
	if len(l.state.Seen) != 2 {
		t.Fatal("did not replace removed image")
	}
	external := filepath.Join(l.data, "secret.png")
	write(t, external, sample(99))
	if err := os.Symlink(external, file); err != nil {
		t.Skip("symlink unavailable")
	}
	c.send("GET", "/api/manage?refresh=1", "", 200)
	if len(l.files) != 2 {
		t.Fatal("symlink included")
	}
}
