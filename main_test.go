package main

import (
	"bytes"
	"encoding/json"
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
	c.send("POST", "/api/manage/trash", target, 403)
	c.send("POST", "/api/manage/exclude", target, 200)
	c.send("POST", "/api/manage/select", target, 409)
	c.send("POST", "/api/manage/restore", target, 200)
	c.send("POST", "/api/manage/select", target, 200)
	c.send("POST", "/api/manage/schedule", `{"at":"22:61","days":1}`, 400)
	c.send("POST", "/api/manage/schedule", `{"at":"05:15","days":2}`, 200)
	if l.state.Next.Hour() != 5 || l.state.Next.Minute() != 15 {
		t.Fatal("schedule lost")
	}
	c.send("POST", "/api/logout", "", 200)
	c.send("GET", "/api/manage", "", 401)
}

func TestReplayPreviousWallpaper(t *testing.T) {
	l, clock := fixture(t, 4)
	first := l.state.Current
	c := testClient(t, l)
	c.login()
	guest := testClient(t, l)
	url := "/api/daily/image?key=" + l.state.Key
	original := guest.send("GET", url, "", 200).Body.Bytes()
	c.send("POST", "/api/daily/next", "", 200)
	second, next := l.state.Current, l.state.Next
	cmd := fmt.Sprintf(`{"id":%q,"revision":%d}`, first, l.state.Revision)
	guest.send("POST", "/api/manage/select?key="+l.state.Key, cmd, 401)
	c.send("POST", "/api/manage/select", cmd, 200)
	if l.state.Current != first || l.state.Round != 1 || !l.state.Next.Equal(next) ||
		len(l.state.Seen) != 2 || !l.state.Seen[first] || !l.state.Seen[second] {
		t.Fatal("replay changed progress or the next scheduled switch")
	}
	if len(l.state.History) != 3 || l.state.History[0].Reason != "再次选用" ||
		l.state.History[0].Picture.ID != first || l.state.History[1].Picture.ID != second {
		t.Fatal("incorrect replay history")
	}
	if !bytes.Equal(original, guest.send("GET", url, "", 200).Body.Bytes()) {
		t.Fatal("fixed image URL did not return the selected original")
	}
	c.send("POST", "/api/manage/select", cmd, 409)
	c.send("POST", "/api/manage/select", fmt.Sprintf(`{"id":%q}`, first), 409)
	if len(l.state.History) != 3 {
		t.Fatal("duplicate request added a history entry")
	}

	reopened, err := openLibrary(l.originals.Name(), l.data, l.tz.String())
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.close()
	reopened.now = l.now
	syncNow(t, reopened)
	if reopened.state.Current != first || !reopened.state.Next.Equal(next) {
		t.Fatal("restart lost the replay")
	}
	*clock = next
	syncNow(t, reopened)
	third := reopened.state.Current
	if third == first || third == second || len(reopened.state.Seen) != 3 {
		t.Fatal("midnight repeated a seen image")
	}
	c = testClient(t, reopened)
	c.login()
	c.send("POST", "/api/daily/next", "", 200)
	last := reopened.state.Current
	if last == first || last == second || last == third || reopened.state.Round != 1 {
		t.Fatal("manual advance skipped the last unseen file")
	}
	c.send("POST", "/api/manage/select", fmt.Sprintf(`{"id":%q}`, second), 200)
	if reopened.state.Round != 1 || len(reopened.state.Seen) != 4 {
		t.Fatal("replaying a completed round reset it early")
	}
	*clock = reopened.state.Next
	syncNow(t, reopened)
	if reopened.state.Round != 2 || reopened.state.Current == second {
		t.Fatal("next round did not start correctly after replay")
	}
}

func TestReplayBeyondHistoryAndStaleSelection(t *testing.T) {
	l, clock := fixture(t, 52)
	c := testClient(t, l)
	c.login()
	first := l.state.Current
	for range 50 {
		if err := l.draw(&l.state, *clock, "手动切换"); err != nil {
			t.Fatal(err)
		}
	}
	for _, entry := range l.state.History {
		if entry.Picture.ID == first {
			t.Fatal("test needs a file outside the history window")
		}
	}
	c.send("POST", "/api/manage/select", fmt.Sprintf(`{"id":%q}`, first), 200)
	if l.state.Current != first || len(l.state.Seen) != 51 {
		t.Fatal("replay incorrectly depended on recent history")
	}
	stale := fmt.Sprintf(`{"id":%q,"revision":%d}`, l.state.History[1].Picture.ID, l.state.Revision)
	*clock = l.state.Next
	c.send("POST", "/api/manage/select", stale, 409)
	if l.state.History[0].Reason != "定时切换" || len(l.state.Seen) != 52 {
		t.Fatal("stale selection replaced the next day's image")
	}
	cur := l.state.Current
	if err := os.Remove(filepath.Join(l.originals.Name(), l.files[first].Name)); err != nil {
		t.Fatal(err)
	}
	c.send("POST", "/api/manage/select", fmt.Sprintf(`{"id":%q}`, first), 409)
	if l.state.Current != cur {
		t.Fatal("selection of a missing image changed the current wallpaper")
	}
}

func TestRemovePreviousAndRestore(t *testing.T) {
	l, clock := fixture(t, 4)
	c := testClient(t, l)
	c.login()
	previous := l.files[l.state.Current]
	file := filepath.Join(l.originals.Name(), previous.Name)
	original, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	c.send("POST", "/api/daily/next", "", 200)
	var view struct{ State state }
	if err := json.Unmarshal(c.send("GET", "/api/manage", "", 200).Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	s := view.State
	if len(s.History) != 2 || s.History[1].Picture.ID != previous.ID || s.Current == previous.ID {
		t.Fatal("wrong previous image in the dashboard")
	}
	cmd := fmt.Sprintf(`{"id":%q,"revision":%d}`, previous.ID, s.Revision)
	guest := testClient(t, l)
	url := "/api/daily/image?key=" + l.state.Key
	before := guest.send("GET", url, "", 200).Body.Bytes()
	guest.send("POST", "/api/manage/exclude?key="+l.state.Key, cmd, 401)
	c.send("POST", "/api/manage/exclude", cmd, 200)
	if !l.state.Excluded[previous.ID] || l.state.Current != s.Current || !l.state.Next.Equal(s.Next) ||
		len(l.state.History) != len(s.History) || !bytes.Equal(before, guest.send("GET", url, "", 200).Body.Bytes()) {
		t.Fatal("removing the previous image changed the current wallpaper or its schedule")
	}
	if disk, err := os.ReadFile(file); err != nil || !bytes.Equal(original, disk) {
		t.Fatal("original was modified or deleted")
	}

	// Reload from disk, rebuild the directory list and advance across multiple rounds.
	reopened, err := openLibrary(l.originals.Name(), l.data, l.tz.String())
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.close()
	reopened.now = l.now
	c = testClient(t, reopened)
	c.login()
	c.send("GET", "/api/manage?refresh=1", "", 200)
	c.send("POST", "/api/manage/reset", "{}", 200)
	id := fmt.Sprintf(`{"id":%q}`, previous.ID)
	c.send("POST", "/api/manage/select", id, 409)
	for i := range 9 {
		if i%2 == 0 {
			*clock = reopened.state.Next
			c.send("GET", "/api/daily", "", 200)
		} else {
			c.send("POST", "/api/daily/next", "", 200)
		}
		if reopened.state.Current == previous.ID || !reopened.state.Excluded[previous.ID] {
			t.Fatal("removed wallpaper reappeared")
		}
	}
	if reopened.state.Round < 4 {
		t.Fatal("did not exercise later rounds")
	}
	c.send("POST", "/api/manage/restore", id, 200)
	c.send("POST", "/api/manage/select", id, 200)
	if reopened.state.Current != previous.ID {
		t.Fatal("restored wallpaper was not selectable")
	}
}

func TestStaleRemovalAcrossMidnight(t *testing.T) {
	l, clock := fixture(t, 2)
	c := testClient(t, l)
	c.login()
	first := l.state.Current
	c.send("POST", "/api/daily/next", "", 200)
	cmd := fmt.Sprintf(`{"id":%q,"revision":%d}`, first, l.state.Revision)
	*clock = l.state.Next // With only two files, the previous one is now current again.
	c.send("POST", "/api/manage/exclude", cmd, 409)
	if l.state.Current != first || len(l.state.Excluded) != 0 || len(l.state.History) != 3 {
		t.Fatal("stale confirmation affected the new day")
	}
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
