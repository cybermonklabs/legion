package genbytealg

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPrivateGOROOTExposesOverlaySourcesToTools(t *testing.T) {
	t.Parallel()
	root, private := filepath.Join(t.TempDir(), "sdk"), filepath.Join(t.TempDir(), "goroot")
	original := map[string]string{
		"bin/go":                              "go command",
		"src/bytes/buffer.go":                 "original buffer",
		"src/bytes/reader.go":                 "original reader",
		"src/internal/coverage/cfile/emit.go": "original cfile",
		"src/internal/bytealg/index_amd64.s":  "native search",
		"src/strings/strings.go":              "original strings",
	}
	for path, data := range original {
		file := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(data), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	changed := map[string][]byte{
		"src/bytes/buffer.go":                          []byte("counted buffer"),
		"src/bytes/pmdoc_counted.go":                   []byte("buffer allocation entry"),
		"src/internal/coverage/cfile/pmdoc_counted.go": []byte("statement reader"),
		"src/internal/bytealg/index_amd64.s":           nil,
	}
	if err := writeGOROOT(root, private, changed); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		"bin/go":                                       "go command",
		"src/bytes/buffer.go":                          "counted buffer",
		"src/bytes/reader.go":                          "original reader",
		"src/bytes/pmdoc_counted.go":                   "buffer allocation entry",
		"src/internal/coverage/cfile/emit.go":          "original cfile",
		"src/internal/coverage/cfile/pmdoc_counted.go": "statement reader",
		"src/strings/strings.go":                       "original strings",
	} {
		got, err := os.ReadFile(filepath.Join(private, path))
		if err != nil || string(got) != want {
			t.Errorf("private SDK %s: got %q, %v; want %q", path, got, err, want)
		}
	}
	if _, err := os.Stat(filepath.Join(private, "src/internal/bytealg/index_amd64.s")); !os.IsNotExist(err) {
		t.Errorf("the private SDK retained a removed assembly source: %v", err)
	}
	for path, want := range original {
		got, err := os.ReadFile(filepath.Join(root, path))
		if err != nil || string(got) != want {
			t.Errorf("original SDK %s changed: got %q, %v; want %q", path, got, err, want)
		}
	}
	for _, path := range []string{"src/bytes/pmdoc_counted.go", "src/internal/coverage/cfile/pmdoc_counted.go"} {
		if _, err := os.Stat(filepath.Join(root, path)); !os.IsNotExist(err) {
			t.Errorf("the original SDK gained generated source %s: %v", path, err)
		}
	}
	for path, data := range changed {
		if data == nil {
			continue
		}
		info, err := os.Lstat(filepath.Join(private, path))
		if err != nil || !info.Mode().IsRegular() {
			t.Errorf("changed SDK source %s is not a real regular file: %v", path, err)
		}
	}
	for _, path := range []string{"bin", "src/strings", "src/bytes/reader.go"} {
		if _, err := os.Readlink(filepath.Join(private, path)); err != nil {
			t.Errorf("unchanged SDK path %s is not shared by symlink: %v", path, err)
		}
	}
}
