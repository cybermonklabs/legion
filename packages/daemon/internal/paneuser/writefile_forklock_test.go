package paneuser

import (
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

//nolint:paralleltest // it sets atSync, which every write of this package's other tests would call.
func TestAWriteHoldsTheForkLockOnlyWhileAProgramIsOpen(t *testing.T) {
	t.Cleanup(func() { atSync = nil })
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
