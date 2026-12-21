package testnats

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// A link another user plants at the lock path, to a file of the victim's, neither opens nor
// changes that file: a symbolic link is not followed, and a second hard link is refused.
func TestALinkAtTheLockPathLeavesItsTargetAlone(t *testing.T) {
	for _, c := range []struct {
		name string
		link func(target, path string) error
		want error
	}{
		{"a symbolic link", os.Symlink, syscall.ELOOP},
		{"a hard link", os.Link, errNoPlainLockFile},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			target, path := filepath.Join(dir, "netrc"), filepath.Join(dir, "server.lock")
			if err := os.WriteFile(target, []byte("private\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := c.link(target, path); err != nil {
				t.Fatal(err)
			}
			release, _, err := tryFlock(path)
			if release != nil {
				release()
			}
			if !errors.Is(err, c.want) {
				t.Errorf("the try of a lock path that is %s answered %v, want %v", c.name, err, c.want)
			}
			requireMode(t, target, 0o600)
		})
	}
}

// requireMode fails t unless the file at path has the permission bits mode.
func requireMode(t *testing.T, path string, mode fs.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != mode {
		t.Fatalf("%s has mode %v, want %v", path, got, mode)
	}
}
