package paneuser

import (
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A write holds the fork lock only for a program, and only while the program is open for
// writing. Linux refuses to run a file another process holds open for writing, and every fork of
// the daemon holds a copy of each descriptor it has open until the child's own exec, so a write of
// a launcher wrapper or of the reviewer's git shim keeps every fork out of its open-to-close span
// (syscall.ForkLock's read side, which each fork takes for writing). No process runs a secret
// file, a gh file, an MCP configuration or a system prompt, so a write of one keeps no fork
// waiting, not even through the sync of its content to the disk: a fork that takes the lock in
// the middle of that sync goes on at once.
func TestAWriteHoldsTheForkLockOnlyWhileAProgramIsOpen(t *testing.T) {
	// Not parallel: it sets atSync, which every write of this package's other tests would call.
	t.Cleanup(func() { atSync = nil })
	// The pane user's group is this process's own: a process may give a path only to a group it
	// is in, and this pod has one user.
	paneUser := ModesFor(Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"})
	for _, modes := range []struct {
		name  string
		modes Modes
	}{{"no pane user", Modes{}}, {"a pane user", paneUser}} {
		for _, file := range []struct {
			name    string
			mode    fs.FileMode
			program bool
		}{
			{"a file no process runs", modes.modes.File(), false},
			{"a program", modes.modes.Program(), true},
		} {
			t.Run(modes.name+"/"+file.name, func(t *testing.T) {
				path := filepath.Join(t.TempDir(), "written")
				synced, held := false, false
				atSync = func(string) {
					synced = true
					if file.program {
						// TryLock fails while any reader holds the lock, as this write does, so a
						// fork elsewhere in this binary can only make the row read a hold where
						// there is one.
						if held = !syscall.ForkLock.TryLock(); !held {
							syscall.ForkLock.Unlock()
						}
						return
					}
					forked := make(chan struct{})
					go func() {
						syscall.ForkLock.Lock()
						syscall.ForkLock.Unlock()
						close(forked)
					}()
					testwait.Receive(t, "a fork's take of the fork lock during the sync of "+file.name, forked)
				}

				if err := modes.modes.WriteFile(path, file.mode, "#!/bin/sh\nexit 0\n"); err != nil {
					t.Fatalf("WriteFile %s at %04o: %v", path, file.mode, err)
				}

				if !synced {
					t.Fatalf("WriteFile %s synced nothing: a file there after a crash may hold a tail of zeros", path)
				}
				if file.program && !held {
					t.Errorf("WriteFile %s at %04o held no fork lock while the program was open for writing: a fork then may leave it busy for the pane that runs it", path, file.mode)
				}
			})
		}
	}
}
