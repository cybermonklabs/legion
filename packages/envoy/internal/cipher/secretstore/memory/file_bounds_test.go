//go:build unix

package memory_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// TestTheMemoryFileIsReadOnlyAsARegularFileOfBoundedSize: the file the broker's settings name is
// read only where it is a regular file of at most 16 MiB, so a directory, a FIFO (without waiting
// on it) or a file grown past that is refused by name, not read. A symbolic link to a regular file
// is read, as main read it, but no writer opens over one, since a write's rename would replace the
// link. Control: a regular file within the bound opens.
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
	fifo := filepath.Join(dir, "fifo.json")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := memory.Open(link); err != nil {
		t.Errorf("a symbolic link to a regular file: Open = %v, want it read as main read it", err)
	}
	for _, row := range []struct{ name, path, want string }{
		{"a directory", dir, "not a regular file"},
		{"a FIFO", fifo, "not a regular file"},
		{"a file past 16 MiB", huge, "larger than 16 MiB"},
		{"a writer over a symbolic link", link, "is a symbolic link"},
	} {
		if err := open(row.path); err == nil || !strings.Contains(err.Error(), row.want) {
			t.Errorf("%s: OpenWriter = %v, want a refusal naming %q", row.name, err, row.want)
		}
	}
}

// TestAWriteRemovesTheCopiesAKilledWriteLeft: a temporary copy of the file that a write killed
// before its rename left (".<name>.agent-secrets-tmp-<random>") is a whole plaintext copy, and the
// next write removes it under the lock. Controls: the files a person or an editor keeps beside it,
// vim's swap file ".<name>.swp", a hand backup ".<name>.bak" and a file of another name, stay.
func TestAWriteRemovesTheCopiesAKilledWriteLeft(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "secrets.json")
	if err := os.WriteFile(path, []byte(`{"secrets": [{"name": "test/held", "value": "v1"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(dir, ".secrets.json.agent-secrets-tmp-123456")
	kept := []string{filepath.Join(dir, ".secrets.json.swp"), filepath.Join(dir, ".secrets.json.bak"), filepath.Join(dir, "other.json")}
	for _, p := range append([]string{stale}, kept...) {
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
	for _, p := range kept {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("control: %s, which no write made, was removed: %v", filepath.Base(p), err)
		}
	}
}
