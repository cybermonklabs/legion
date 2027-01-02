package reaper

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestFailedLeafRemovalKeepsTheDescriptorReadable(t *testing.T) {
	// A regular directory lets us force ENOTEMPTY after observing populated 0.
	path := t.TempDir()
	if err := os.WriteFile(filepath.Join(path, "cgroup.events"), []byte("populated 0\n"), 0600); err != nil {
		t.Fatal(err)
	}
	dir, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	leaf := &Instance{dir: dir, path: path}
	retired, err := retireCallLeaf(leaf)
	if retired || !errors.Is(err, syscall.ENOTEMPTY) {
		t.Fatalf("retired=%v err=%v, want retained after ENOTEMPTY", retired, err)
	}
	if empty, err := leaf.Empty(); err != nil || !empty {
		t.Fatalf("retained leaf: empty=%v err=%v", empty, err)
	}
}
