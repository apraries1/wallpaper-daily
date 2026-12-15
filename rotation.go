package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"maps"
	shuffle "math/rand/v2"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"
)

type picture struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Uploaded bool   `json:"uploaded"`
}

type entry struct {
	Picture picture   `json:"picture"`
	When    time.Time `json:"when"`
	Reason  string    `json:"reason"`
}

type state struct {
	Key      string          `json:"key"`
	Current  string          `json:"current"`
	Round    int             `json:"round"`
	Seen     map[string]bool `json:"seen"`
	Excluded map[string]bool `json:"excluded"`
	At       string          `json:"at"`
	Days     int             `json:"days"`
	Next     time.Time       `json:"next"`
	History  []entry         `json:"history"`
	Revision int64           `json:"revision"`
}

type library struct {
	mu                 sync.Mutex
	originals, uploads *os.Root
	data               string
	tz                 *time.Location
	now                func() time.Time
	state              state
	files              map[string]picture
	ordered            []picture
	refreshed          time.Time
	wake               chan struct{}
}

func token() string {
	b := make([]byte, 24)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func validSchedule(at string, days int) bool {
	_, err := time.Parse("15:04", at)
	return err == nil && len(at) == 5 && days >= 1 && days <= 365
}

func openLibrary(images, data, zone string) (*library, error) {
	tz, err := time.LoadLocation(zone)
	if err != nil {
		return nil, err
	}
	original, err := os.OpenRoot(images)
	if err != nil {
		return nil, err
	}
	l := &library{originals: original, data: data, tz: tz, now: time.Now, wake: make(chan struct{}, 1)}
	success := false
	defer func() {
		if !success {
			l.close()
		}
	}()
	uploads := filepath.Join(data, "uploads")
	if err = os.MkdirAll(uploads, 0700); err != nil {
		return nil, err
	}
	if l.uploads, err = os.OpenRoot(uploads); err != nil {
		return nil, err
	}
	b, err := os.ReadFile(filepath.Join(data, "state.json"))
	if errors.Is(err, os.ErrNotExist) {
		s := state{Key: token(), Round: 1, Seen: map[string]bool{}, Excluded: map[string]bool{}, At: "00:00", Days: 1}
		if err = l.save(s); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	} else {
		s := &l.state
		if err = json.Unmarshal(b, s); err != nil {
			return nil, fmt.Errorf("state.json: %w", err)
		}
		if !validSchedule(s.At, s.Days) || s.Round < 1 || s.Key == "" || s.Seen == nil || s.Excluded == nil || (s.Current != "" && (!s.Seen[s.Current] || s.Next.IsZero())) {
			return nil, errors.New("invalid state.json; restore a backup")
		}
	}
	success = true
	return l, nil
}

func (l *library) close() {
	l.originals.Close()
	if l.uploads != nil {
		l.uploads.Close()
	}
}

// Publish an update in memory only after the replacement file is durable.
func (l *library) save(s state) error {
	s.Revision++
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(l.data, ".state-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	// On Windows a reader may briefly have the destination open without delete sharing.
	target := filepath.Join(l.data, "state.json")
	for attempt := 0; ; attempt++ {
		err = os.Rename(f.Name(), target)
		if err == nil || runtime.GOOS != "windows" || attempt >= 5 {
			break
		}
		time.Sleep((10 * time.Millisecond) << attempt)
	}
	if err != nil {
		return err
	}
	l.state = s
	select {
	case l.wake <- struct{}{}:
	default:
	}
	return nil
}

var formats = map[string]string{
	".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".png": "image/png", ".webp": "image/webp",
	".gif": "image/gif", ".avif": "image/avif", ".bmp": "image/bmp",
}

func format(name string) string { return formats[strings.ToLower(path.Ext(name))] }

// Only filenames are listed. No file contents or previews are stored.
func (l *library) list(now time.Time) error {
	files := map[string]picture{}
	var ordered []picture
	for i, root := range []*os.Root{l.originals, l.uploads} {
		err := fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if name == "." {
				return nil
			}
			if strings.HasPrefix(d.Name(), ".") {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() || format(name) == "" {
				return nil
			}
			hash := sha256.Sum256([]byte(fmt.Sprint(i, "/", name)))
			p := picture{hex.EncodeToString(hash[:16]), name, i == 1}
			files[p.ID] = p
			ordered = append(ordered, p)
			return nil
		})
		if err != nil {
			return fmt.Errorf("list %s: %w", root.Name(), err)
		}
	}
	l.files, l.ordered, l.refreshed = files, ordered, now
	return nil
}

func (l *library) open(p picture) (*os.File, error) {
	root := l.originals
	if p.Uploaded {
		root = l.uploads
	}
	if p.ID == "" {
		return nil, fs.ErrNotExist
	}
	name := filepath.FromSlash(p.Name)
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return nil, fs.ErrInvalid
	}
	f, err := root.Open(name)
	if err == nil && !matches(f, p.Name) {
		f.Close()
		return nil, fs.ErrInvalid
	}
	return f, err
}

func (s state) clone() state {
	s.Seen = maps.Clone(s.Seen)
	s.Excluded = maps.Clone(s.Excluded)
	return s
}

func (s *state) schedule(now time.Time) {
	clock, _ := time.Parse("15:04", s.At)
	next := time.Date(now.Year(), now.Month(), now.Day(), clock.Hour(), clock.Minute(), 0, 0, now.Location())
	if !next.After(now) {
		next = next.AddDate(0, 0, 1)
	}
	s.Next = next.AddDate(0, 0, s.Days-1)
}

func (s *state) selectImage(now time.Time, p picture, reason string) {
	s.Current = p.ID
	s.Seen[p.ID] = true
	s.History = append([]entry{{p, now, reason}}, s.History[:min(49, len(s.History))]...)
}

// A skipped file stays consumed. A new round cannot immediately repeat the last file.
func (l *library) draw(s *state, now time.Time, reason string) error {
	var fresh, used []picture
	for _, p := range l.ordered {
		if s.Excluded[p.ID] {
			continue
		}
		if s.Seen[p.ID] {
			used = append(used, p)
		} else {
			fresh = append(fresh, p)
		}
	}
	if len(fresh)+len(used) == 0 {
		s.Current = ""
		return nil
	}
	var lastErr error
	for pass, pool := range [][]picture{fresh, used} {
		shuffle.Shuffle(len(pool), func(i, j int) { pool[i], pool[j] = pool[j], pool[i] })
		if pass == 1 {
			if i := slices.IndexFunc(pool, func(p picture) bool { return p.ID == s.Current }); i >= 0 {
				pool[i], pool[len(pool)-1] = pool[len(pool)-1], pool[i]
			}
		}
		for _, p := range pool {
			f, err := l.open(p)
			if err != nil {
				lastErr = err
				continue
			}
			f.Close()
			if pass == 1 {
				s.Seen = map[string]bool{}
				s.Round++
			}
			s.selectImage(now, p, reason)
			return nil
		}
	}
	return fmt.Errorf("no readable images: %w", lastErr)
}

// Call with mu held. The timer and all requests use this same transition.
func (l *library) syncLocked(force bool) error {
	now := l.now().In(l.tz)
	s := l.state
	due := !s.Next.IsZero() && !now.Before(s.Next)
	if force || due || l.files == nil || now.Sub(l.refreshed) >= 30*time.Second {
		if err := l.list(now); err != nil {
			return err
		}
	}
	if !due && l.files[s.Current].ID != "" {
		return nil
	}
	if s.Current == "" {
		if !s.Next.IsZero() && !due && !slices.ContainsFunc(l.ordered, func(p picture) bool { return !s.Excluded[p.ID] }) {
			return nil
		}
	}
	s = s.clone()
	reason := "首次选择"
	if due || s.Next.IsZero() {
		if due {
			reason = "定时切换"
		}
		s.schedule(now)
	} else if s.Current != "" {
		reason = "原图已移走"
	}
	if err := l.draw(&s, now, reason); err != nil {
		return err
	}
	return l.save(s)
}

func (l *library) run(stop <-chan struct{}) {
	for {
		l.mu.Lock()
		err := l.syncLocked(false)
		wait := min(time.Minute, time.Until(l.state.Next))
		l.mu.Unlock()
		if err != nil {
			log.Print(err)
			wait = 30 * time.Second
		}
		select {
		case <-stop:
			return
		case <-l.wake:
		case <-time.After(max(time.Millisecond, wait)):
		}
	}
}
