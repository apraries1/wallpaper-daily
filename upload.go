package main

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

const maxUpload = 64 << 20

// Only inspect the signature. Original pixels and metadata are never re-encoded.
func matches(f *os.File, name string) bool {
	var head [512]byte
	n, _ := f.ReadAt(head[:], 0)
	if n < 12 {
		return false
	}
	want := format(name)
	if want == "image/avif" {
		return bytes.Equal(head[4:8], []byte("ftyp")) && bytes.Contains(head[8:min(n, 64)], []byte("avi"))
	}
	return http.DetectContentType(head[:n]) == want
}

func (s *server) upload(w http.ResponseWriter, r *http.Request) {
	name := r.URL.Query().Get("name")
	if name == "" || len(name) > 180 || strings.HasPrefix(name, ".") || strings.ContainsAny(name, "/\\:\r\n\x00") || format(name) == "" {
		fail(w, 400, "文件名或图片格式不支持")
		return
	}
	dir := s.lib.uploads.Name()
	tmp, err := os.CreateTemp(dir, ".upload-*")
	if err != nil {
		unavailable(w, err)
		return
	}
	defer os.Remove(tmp.Name())
	n, err := io.Copy(tmp, io.LimitReader(r.Body, maxUpload+1))
	if err != nil || n > maxUpload || !matches(tmp, name) {
		tmp.Close()
		fail(w, 400, "图片格式与文件名不符或超过 64 MiB")
		return
	}
	if err = tmp.Close(); err != nil {
		unavailable(w, err)
		return
	}
	l := s.lib
	l.mu.Lock()
	defer l.mu.Unlock()
	target := filepath.Join(dir, name)
	// Link only if the name is free. A simultaneous upload cannot overwrite a file.
	if err = os.Link(tmp.Name(), target); err != nil {
		if os.IsExist(err) {
			fail(w, 409, "上传区已有同名文件，请改名后重试")
			return
		}
		unavailable(w, err)
		return
	}
	l.files = nil
	if err = l.syncLocked(true); err != nil {
		unavailable(w, err)
		return
	}
	reply(w, 201, object{"ok": true})
}
