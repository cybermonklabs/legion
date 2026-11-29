//go:build unix

package memory_test

import (
	"context"
	"errors"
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
// on it) or a file grown past that is refused by name, not read. Control: a regular file within
// the bound opens. A symbolic link is TestASymlinkedMemoryFileIsReadButNotWritten's.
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
	for _, row := range []struct{ name, path, want string }{
		{"a directory", dir, "not a regular file"},
		{"a FIFO", fifo, "not a regular file"},
		{"a file past 16 MiB", huge, "larger than 16 MiB"},
	} {
		if err := open(row.path); err == nil || !strings.Contains(err.Error(), row.want) {
			t.Errorf("%s: OpenWriter = %v, want a refusal naming %q", row.name, err, row.want)
		}
	}
}

// TestASymlinkedMemoryFileIsReadButNotWritten: a memory secrets file the broker's settings name
// through a symbolic link is read through it: the broker's store (Open) and a writer's list and
// show (List, Describe) see the linked file's secrets. A write (Set) refuses it, naming the link,
// because its rename would replace the link with a file of its own, and touches nothing: the
// linked file and the link are as they were, and no lock file is made beside the link. Control: the same write over the linked
// file's own path is written.
func TestASymlinkedMemoryFileIsReadButNotWritten(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	target := filepath.Join(dir, "secrets.json")
	content := []byte(`{"secrets": [{"name": "test/held", "value": "v1", "tags": {"owner": "ada@example.com", "tier": "agent"}}]}`)
	if err := os.WriteFile(target, content, 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	open := func(path string) secretstore.Writer {
		t.Helper()
		w, err := memory.Backend{}.OpenWriter(context.Background(), secretstore.Settings{
			Store: memory.Name, Prefix: "test/", Fields: map[string]string{"memory_secrets_file": path},
			Words: func(s string) string { return s },
		}, secretstore.WriterOptions{})
		if err != nil {
			t.Fatalf("OpenWriter over %s: %v; want it opened, since list and show only read", filepath.Base(path), err)
		}
		return w
	}
	if _, err := memory.Open(link); err != nil {
		t.Errorf("the broker's store over the link: Open = %v, want the linked file read", err)
	}
	ctx := context.Background()
	w := open(link)
	listings, err := w.List(ctx, "test/", secretstore.ReadOptions{})
	if err != nil || len(listings) != 1 || listings[0].ID != "test/held" {
		t.Errorf("list through the link = %v, %v; want the linked file's one secret, test/held", listings, err)
	}
	if d, err := w.Describe(ctx, "test/held", secretstore.ReadOptions{}); err != nil || d.Tags["owner"] != "ada@example.com" {
		t.Errorf("show through the link = %+v, %v; want test/held with its owner", d, err)
	}
	err = w.Set(ctx, "test/held", "v2")
	if err == nil || !strings.Contains(err.Error(), "symbolic link") || !strings.Contains(err.Error(), "nothing was written") {
		t.Errorf("a write through the link: Set = %v; want a refusal naming the symbolic link and saying nothing was written", err)
	}
	if got, _ := os.ReadFile(target); string(got) != string(content) {
		t.Errorf("the linked file after the refused write = %s; want it unchanged", got)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the link after the refused write: %v, %v; want it still a symbolic link", info, err)
	}
	if _, err := os.Lstat(link + ".lock"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the refused write left %s.lock beside the link (%v); want no file made", filepath.Base(link), err)
	}
	if err := open(target).Set(ctx, "test/held", "v2"); err != nil {
		t.Errorf("control: the same write over the linked file's own path: %v", err)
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
