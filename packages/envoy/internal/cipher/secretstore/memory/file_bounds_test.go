package memory_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// TestTheMemoryFileIsReadOnlyAsARegularFileOfBoundedSize: the file the broker's settings name is
// read only where it is a regular file of at most 16 MiB, so a directory, a symbolic link or a
// file grown past that is refused by name, not read. Control: a regular file within the bound
// opens.
func TestTheMemoryFileIsReadOnlyAsARegularFileOfBoundedSize(t *testing.T) {
	open := func(path string) error {
		_, err := memory.Backend{}.OpenWriter(context.Background(), secretstore.Settings{
			Store: memory.Name, Prefix: "test/", Fields: map[string]string{"memory_secrets_file": path},
			Words: func(s string) string { return s },
		}, secretstore.WriterOptions{})
		return err
	}
	dir := t.TempDir()
	regular := filepath.Join(dir, "secrets.json")
	if err := os.WriteFile(regular, []byte(`{"secrets": []}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := open(regular); err != nil {
		t.Fatalf("control: a regular file within the bound: %v", err)
	}
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(regular, link); err != nil {
		t.Fatal(err)
	}
	huge := filepath.Join(dir, "huge.json")
	f, err := os.Create(huge)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Truncate(16<<20 + 1); err != nil {
		t.Fatal(err)
	}
	f.Close()
	for _, row := range []struct{ name, path, want string }{
		{"a directory", dir, "not a regular file"},
		{"a symbolic link", link, "not a regular file"},
		{"a file past 16 MiB", huge, "larger than 16 MiB"},
	} {
		if err := open(row.path); err == nil || !strings.Contains(err.Error(), row.want) {
			t.Errorf("%s: OpenWriter = %v, want a refusal naming %q", row.name, err, row.want)
		}
	}
}

// TestAWriteRemovesTheCopiesAKilledWriteLeft: a temporary copy of the file that a write killed
// before its rename left (".<name>.<random>") is a whole plaintext copy, and the next write removes
// it under the lock. Control: a file of another name beside it stays.
func TestAWriteRemovesTheCopiesAKilledWriteLeft(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "secrets.json")
	if err := os.WriteFile(path, []byte(`{"secrets": [{"name": "test/held", "value": "v1"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(dir, ".secrets.json.123456")
	other := filepath.Join(dir, "other.json")
	for _, p := range []string{stale, other} {
		if err := os.WriteFile(p, []byte(`{"secrets": [{"name": "test/held", "value": "old"}]}`), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	w, err := memory.Backend{}.OpenWriter(context.Background(), secretstore.Settings{
		Store: memory.Name, Prefix: "test/", Fields: map[string]string{"memory_secrets_file": path},
	}, secretstore.WriterOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.Set(context.Background(), "test/held", "v2"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("the stale copy %s is still there after a write (stat: %v)", filepath.Base(stale), err)
	}
	if _, err := os.Stat(other); err != nil {
		t.Errorf("control: the file of another name was removed: %v", err)
	}
}
