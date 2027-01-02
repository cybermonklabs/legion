package toolwrap

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenToolDirectoryRejectsSwappedSymlinks(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(root, "parent")
	clean := filepath.Join(parent, "child")
	if err := os.MkdirAll(clean, 0o700); err != nil {
		t.Fatal(err)
	}
	fd, err := openToolDirectory(clean)
	if err != nil {
		t.Fatal(err)
	}
	pinned := os.NewFile(uintptr(fd), clean)
	defer pinned.Close()
	want, err := os.Stat(clean)
	if err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(root, "moved")
	if err := os.Rename(parent, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(old, parent); err != nil {
		t.Fatal(err)
	}
	if got, err := pinned.Stat(); err != nil || !os.SameFile(got, want) {
		t.Fatalf("already-open descriptor lost the original directory after the swap: %v, %v", got, err)
	}
	leaf := filepath.Join(root, "leaf")
	if err := os.Symlink(filepath.Join(old, "child"), leaf); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ dir, want string }{
		{clean, "parent is a symbolic link"},
		{leaf, "leaf is a symbolic link"},
		{"relative", "not an absolute, clean path"},
		{root + "/moved/../moved", "not an absolute, clean path"},
	} {
		fd, err := openToolDirectory(tc.dir)
		if err == nil {
			_ = os.NewFile(uintptr(fd), tc.dir).Close()
			t.Errorf("openToolDirectory(%q) opened a symlink or noncanonical path", tc.dir)
		} else if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("openToolDirectory(%q) = %v; want an error saying %q", tc.dir, err, tc.want)
		}
	}
}
