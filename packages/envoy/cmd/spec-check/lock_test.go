//go:build unix

package main

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestReleaseEndsTheLockWhileACopyOfItsDescriptorIsOpen(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		copy string
	}{
		{"the control: no copy", ""},
		{"a copy of the descriptor of the directory", "dir"},
		{"a copy of the descriptor of the new directory", "new"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			dir, built := filepath.Join(root, "spec"), filepath.Join(root, "new")
			if err := os.Mkdir(built, 0o755); err != nil {
				t.Fatal(err)
			}
			lock, err := lockSpecDir(osFileSystem{}, dir, 0)
			if err != nil {
				t.Fatal(err)
			}
			f, err := os.Open(built)
			if err != nil {
				t.Fatal(err)
			}
			lock.hold(f)
			if err := tryLock(f); err != nil {
				t.Fatal(err)
			}
			held := map[string]*os.File{"dir": lock.dir, "new": f}
			if c, ok := held[row.copy]; ok {
				copied, err := unix.Dup(int(c.Fd()))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = unix.Close(copied) })
			}
			lock.release(true)
			for _, next := range []string{dir, built} {
				again, err := lockSpecDir(osFileSystem{}, next, 0)
				if err != nil {
					t.Fatalf("the next run on %s, after the release: %v", next, err)
				}
				again.release(true)
			}
		})
	}
}
