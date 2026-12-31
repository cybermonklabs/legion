package main

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
)

func heldLock(t *testing.T, process string) *processLock {
	t.Helper()
	lock, err := takeProcessLock(t.TempDir(), process)
	if err != nil {
		t.Fatal(err)
	}
	return lock
}

// exits does to lock what the kernel does at its process's exit: it closes the last descriptor of
// the file.
func exits(t *testing.T, lock *processLock) {
	t.Helper()
	if err := syscall.Close(lock.fd); err != nil {
		t.Fatal(err)
	}
}

func requireFree(t *testing.T, lock *processLock, want bool, when string) {
	t.Helper()
	if free, err := lockIsFree(lock.path, lock.file); err != nil || free != want {
		t.Fatalf("%s: the lock is free = %t, %v; want %t", when, free, err, want)
	}
}

func TestAProcessLockIsHeldUntilItsLastDescriptorCloses(t *testing.T) {
	lock := heldLock(t, "a-1")
	requireFree(t, lock, false, "while the process holds it")
	// A second look finds the same: the first one's close of its own descriptor freed nothing.
	requireFree(t, lock, false, "after another process has looked")
	for range 2 {
		runtime.GC()
	}
	requireFree(t, lock, false, "after a garbage collection")
	if lock.lost() {
		t.Fatal("a held lock is reported lost")
	}
	exits(t, lock)
	requireFree(t, lock, true, "once the process has exited")
	if !lock.lost() {
		t.Fatal("a lock that is free is not reported lost")
	}
}

func TestAChildOfTheProcessDoesNotKeepItsLock(t *testing.T) {
	lock := heldLock(t, "a-1")
	child := exec.CommandContext(t.Context(), "sleep", "600")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Wait() })
	exits(t, lock)
	requireFree(t, lock, true, "once the process has exited and its child still runs")
}

func TestAnotherFileInTheLocksPlaceProvesNothing(t *testing.T) {
	for _, row := range []struct {
		name string
		put  func(path string) error
		want error
	}{
		{"none", func(string) error { return nil }, fs.ErrNotExist},
		{"a new file", func(path string) error { return os.WriteFile(path, nil, 0o600) }, errOtherFile},
		{"a directory", func(path string) error { return os.Mkdir(path, 0o700) }, errOtherFile},
		{"a link to the file itself", func(path string) error { return os.Symlink(path+".moved", path) }, syscall.ELOOP},
	} {
		t.Run(row.name, func(t *testing.T) {
			lock := heldLock(t, "a-1")
			// Moved and not removed, so that the process's own file is still there to be linked to.
			if err := os.Rename(lock.path, lock.path+".moved"); err != nil {
				t.Fatal(err)
			}
			if err := row.put(lock.path); err != nil {
				t.Fatal(err)
			}
			for _, when := range []string{"while the process runs", "once it has exited"} {
				if free, err := lockIsFree(lock.path, lock.file); free || !errors.Is(err, row.want) {
					t.Fatalf("%s: the lock is free = %t, %v; want it unknown, by %v", when, free, err, row.want)
				}
				if when == "while the process runs" {
					exits(t, lock)
				}
			}
		})
	}
}

func TestAProcessTakesNoLockItCannotHoldAlone(t *testing.T) {
	dir := t.TempDir()
	lock, err := takeProcessLock(dir, "a-1")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { exits(t, lock) })
	if second, err := takeProcessLock(dir, "a-1"); second != nil || !errors.Is(err, fs.ErrExist) {
		t.Errorf("a second lock of one process = %+v, %v; want it refused, since its file exists", second, err)
	}
	if _, err := takeProcessLock(filepath.Join(dir, "absent"), "a-1"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a lock in a directory that does not exist = %v; want it refused", err)
	}
}
