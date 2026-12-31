package testgolden

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func Check(t testing.TB, path string, value any, update bool, rewrite string) {
	t.Helper()
	CheckText(t, path, Encode(t, path, value), update, rewrite)
}

func CheckText(t testing.TB, path string, text []byte, update bool, rewrite string) {
	t.Helper()
	if update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("create the directory of %s: %v", path, err)
		}
		if err := os.WriteFile(path, text, 0o644); err != nil {
			t.Fatalf("write %s: %v", path, err)
		}
		return
	}
	held, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s (run `%s`): %v", path, rewrite, err)
	}
	if !bytes.Equal(text, held) {
		line, file, written := FirstDifference(held, text)
		t.Fatalf("%s is stale (run `%s`): line %d of the file holds %q, and Go writes %q", path, rewrite, line, file, written)
	}
}

func Capture(t testing.TB, name string, data []byte) {
	t.Helper()
	dir := os.Getenv("LEGION_GO_JOB_ARTIFACTS")
	if dir == "" {
		return
	}
	if !filepath.IsLocal(name) {
		t.Fatalf("capture fixture %q: name must be relative to the artifact directory", name)
	}
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("create fixture artifact directory: %v", err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("capture fixture %s: %v", name, err)
	}
}

func Encode(t testing.TB, name string, value any) []byte {
	t.Helper()
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatalf("marshal %s: %v", name, err)
	}
	return append(encoded, '\n')
}

func FirstDifference(held, written []byte) (int, string, string) {
	heldLines, writtenLines := bytes.Split(held, []byte("\n")), bytes.Split(written, []byte("\n"))
	for i := 0; ; i++ {
		var h, w []byte
		if i < len(heldLines) {
			h = heldLines[i]
		}
		if i < len(writtenLines) {
			w = writtenLines[i]
		}
		if !bytes.Equal(h, w) || i >= len(heldLines) || i >= len(writtenLines) {
			return i + 1, string(h), string(w)
		}
	}
}
