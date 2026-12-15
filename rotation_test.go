package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func sample(i int) []byte {
	var b bytes.Buffer
	p := image.NewNRGBA(image.Rect(0, 0, 1, 1))
	binary.BigEndian.PutUint32(p.Pix, uint32(i)<<8|255)
	if err := png.Encode(&b, p); err != nil {
		panic(err)
	}
	return b.Bytes()
}

func write(t *testing.T, name string, b []byte) {
	t.Helper()
	if err := os.WriteFile(name, b, 0644); err != nil {
		t.Fatal(err)
	}
}
func fixture(t *testing.T, count int) (*library, *time.Time) {
	t.Helper()
	base := t.TempDir()
	images := filepath.Join(base, "图库")
	dir := filepath.Join(images, "壁纸原图")
	if err := os.MkdirAll(dir, 0755); err != nil {
		t.Fatal(err)
	}
	for i := range count {
		write(t, filepath.Join(dir, fmt.Sprintf("壁纸_%04d.PNG", i)), sample(i))
	}
	write(t, filepath.Join(images, ".hidden.png"), sample(999))
	write(t, filepath.Join(images, "note.txt"), []byte("ignore"))
	l, err := openLibrary(images, filepath.Join(base, "data"), "Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(l.close)
	now := time.Date(2026, 12, 30, 23, 59, 59, 0, l.tz)
	l.now = func() time.Time { return now }
	syncNow(t, l)
	if len(l.files) != count {
		t.Fatalf("got %d images, wanted %d", len(l.files), count)
	}
	return l, &now
}

func syncNow(t *testing.T, l *library) {
	t.Helper()
	if err := l.syncLocked(false); err != nil {
		t.Fatal(err)
	}
}

func TestFullRound762(t *testing.T) {
	l, clock := fixture(t, 762)
	seen := map[string]bool{}
	for i := 0; i < 762; i++ {
		cur := l.state.Current
		if seen[cur] || cur == "" || l.state.Round != 1 {
			t.Fatalf("repeated or invalid selection %d", i+1)
		}
		seen[cur] = true
		syncNow(t, l)
		if cur != l.state.Current {
			t.Fatal("changed on refresh")
		}
		if i%2 == 0 {
			*clock = l.state.Next
			syncNow(t, l)
		} else {
			if err := l.draw(&l.state, *clock, "手动切换"); err != nil {
				t.Fatal(err)
			}
		}
		if cur == l.state.Current {
			t.Fatal("repeated across boundary")
		}
	}
	if l.state.Round != 2 || len(l.state.Seen) != 1 {
		t.Fatal("round did not restart")
	}
	t.Log("762 distinct selections including midnight and manual advances")
}

func TestMidnightAndRestart(t *testing.T) {
	l, clock := fixture(t, 5)
	first := l.state.Current
	if l.state.Next.Sub(*clock) != time.Second {
		t.Fatal("not Shanghai midnight")
	}
	reopened, err := openLibrary(l.originals.Name(), l.data, l.tz.String())
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.close()
	reopened.now = l.now
	syncNow(t, reopened)
	if first != reopened.state.Current || l.state.Key != reopened.state.Key {
		t.Fatal("restart changed daily image or key")
	}
	*clock = clock.Add(time.Second)
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			reopened.mu.Lock()
			defer reopened.mu.Unlock()
			if err := reopened.syncLocked(false); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if first == reopened.state.Current || len(reopened.state.Seen) != 2 {
		t.Fatal("wrong number of midnight draws")
	}
	*clock = clock.AddDate(0, 0, 5)
	syncNow(t, reopened)
	if len(reopened.state.Seen) != 3 {
		t.Fatal("downtime should only advance once")
	}
}

func TestTimerWithoutRequest(t *testing.T) {
	l, _ := fixture(t, 3)
	l.now = time.Now
	s := l.state
	s.Next = time.Now().Add(100 * time.Millisecond)
	if err := l.save(s); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { defer close(done); l.run(stop) }()
	defer func() { close(stop); <-done }()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
		l.mu.Lock()
		changed := l.state.Current != s.Current
		l.mu.Unlock()
		if changed {
			return
		}
	}
	t.Fatal("timer never advanced")
}

func TestEmptyAddRemoveAndCorruptState(t *testing.T) {
	l, _ := fixture(t, 0)
	if l.state.Current != "" {
		t.Fatal("unexpected original")
	}
	p := filepath.Join(l.originals.Name(), "first.png")
	write(t, p, sample(1))
	if err := l.syncLocked(true); err != nil {
		t.Fatal(err)
	}
	prev := l.state.Current
	if prev == "" {
		t.Fatal("missed new file")
	}
	write(t, filepath.Join(l.originals.Name(), "second.png"), sample(2))
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := l.syncLocked(true); err != nil || prev == l.state.Current {
		t.Fatal("missing file did not trigger replacement")
	}
	write(t, filepath.Join(l.data, "state.json"), []byte("{"))
	if broken, err := openLibrary(l.originals.Name(), l.data, l.tz.String()); err == nil {
		broken.close()
		t.Fatal("silently reset damaged state")
	}
}

func TestSchedule(t *testing.T) {
	l, clock := fixture(t, 2)
	s := l.state
	s.At = "06:30"
	s.Days = 3
	s.schedule(*clock)
	if got := s.Next.Format(time.RFC3339); got != "2027-01-02T06:30:00+08:00" {
		t.Fatal(got)
	}
	if validSchedule("24:00", 1) || validSchedule("00:00", 0) {
		t.Fatal("invalid schedule accepted")
	}
}
