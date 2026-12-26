package main

import (
	"crypto/rand"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func earlierRepackRun(t *testing.T) (dir, suffix string) {
	t.Helper()
	random := make([]byte, 6)
	if _, err := rand.Read(random); err != nil {
		t.Fatal(err)
	}
	suffix = "test" + hex.EncodeToString(random)
	dir = filepath.Join(os.TempDir(), repackRunPrefix+suffix)
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o700); err != nil {
		t.Fatalf("make an earlier run's directory: %v", err)
	}
	return dir, suffix
}

// TestAnEarlierRunWhoseServerIsGoneIsDeletedWithItsSocketDirectory: a run directory of this user
// whose server left no pid file and one whose pid file names a process that is gone are deleted,
// each with its socket directory, and a run whose pid file names a live process stays.
func TestAnEarlierRunWhoseServerIsGoneIsDeletedWithItsSocketDirectory(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	noPidFile, noPidSuffix := earlierRepackRun(t)
	exited, exitedSuffix := earlierRepackRun(t)
	live, _ := earlierRepackRun(t)
	gone := exitedPid(t)
	if err := os.WriteFile(filepath.Join(exited, "data", "postmaster.pid"), []byte(strconv.Itoa(gone)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(live, "data", "postmaster.pid"), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var sockets []string
	for _, suffix := range []string{noPidSuffix, exitedSuffix} {
		socket := filepath.Join(repackSocketBase, repackSocketPrefix+suffix)
		if err := os.Mkdir(socket, 0o700); err != nil {
			t.Fatalf("make an earlier run's socket directory: %v", err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(socket) })
		sockets = append(sockets, socket)
	}

	removeDeadRepackRuns(io.Discard, io.Discard, os.Getuid())

	for _, path := range append([]string{noPidFile, exited}, sockets...) {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("%s is still there after the cleanup (%v), want it deleted", path, err)
		}
	}
	if _, err := os.Stat(live); err != nil {
		t.Errorf("the run whose server is live is gone after the cleanup: %v", err)
	}
}

// TestAnEarlierRunWhosePidFileIsNoRegularFileIsLeftAlone: a pid file that is a FIFO, which another
// user of a shared temporary directory can plant, neither holds up the cleanup when no process
// writes it nor marks the run dead when a process writes it the pid of one that is gone.
func TestAnEarlierRunWhosePidFileIsNoRegularFileIsLeftAlone(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	dir, _ := earlierRepackRun(t)
	fifo := filepath.Join(dir, "data", "postmaster.pid")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatalf("make a FIFO: %v", err)
	}
	t.Cleanup(func() {
		if writer, err := os.OpenFile(fifo, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			_ = writer.Close()
		}
	})
	written, _ := earlierRepackRun(t)
	writtenFifo := filepath.Join(written, "data", "postmaster.pid")
	if err := syscall.Mkfifo(writtenFifo, 0o600); err != nil {
		t.Fatalf("make a FIFO: %v", err)
	}
	holder, err := os.OpenFile(writtenFifo, os.O_RDWR, 0)
	if err != nil {
		t.Fatalf("open the FIFO to write it: %v", err)
	}
	t.Cleanup(func() { _ = holder.Close() })
	if _, err := holder.WriteString(strconv.Itoa(exitedPid(t)) + "\n" + strings.Repeat("x", 4096)); err != nil {
		t.Fatalf("write a gone process's pid into the FIFO: %v", err)
	}

	done := make(chan struct{})
	go func() {
		removeDeadRepackRuns(io.Discard, io.Discard, os.Getuid())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("the cleanup did not return within 10s of a run whose pid file is a FIFO")
	}
	if _, err := os.Stat(dir); err != nil {
		t.Errorf("the run whose pid file is a FIFO is gone after the cleanup: %v", err)
	}
	if _, err := os.Stat(written); err != nil {
		t.Errorf("the run whose pid file is a FIFO that holds a gone process's pid is gone after the cleanup: %v", err)
	}
}

// TestAnEarlierRunOfAnotherUserIsLeftAlone: a run directory whose server is gone, and its socket
// directory, stay when they belong to a user other than the one whose runs the cleanup deletes.
func TestAnEarlierRunOfAnotherUserIsLeftAlone(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	dir, suffix := earlierRepackRun(t)
	socket := filepath.Join(repackSocketBase, repackSocketPrefix+suffix)
	if err := os.Mkdir(socket, 0o700); err != nil {
		t.Fatalf("make an earlier run's socket directory: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socket) })

	removeDeadRepackRuns(io.Discard, io.Discard, os.Getuid()+1)

	for _, path := range []string{dir, socket} {
		if _, err := os.Stat(path); err != nil {
			t.Errorf("%s, another user's, is gone after the cleanup: %v", path, err)
		}
	}
}

// TestAnEarlierRunsSocketPathThatIsNoDirectoryOfItsUserIsLeftAlone: the cleanup deletes a dead run
// of this user, but a symlink at its socket directory's path, which another user of the shared
// socket directory can plant, stays, and so does what it names.
func TestAnEarlierRunsSocketPathThatIsNoDirectoryOfItsUserIsLeftAlone(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	dir, suffix := earlierRepackRun(t)
	target := t.TempDir()
	kept := filepath.Join(target, "kept")
	if err := os.WriteFile(kept, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(repackSocketBase, repackSocketPrefix+suffix)
	if err := os.Symlink(target, socket); err != nil {
		t.Fatalf("plant a symlink at an earlier run's socket path: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(socket) })

	removeDeadRepackRuns(io.Discard, io.Discard, os.Getuid())

	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Errorf("the dead run %s is still there after the cleanup (%v), want it deleted", dir, err)
	}
	if info, err := os.Lstat(socket); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the symlink at the run's socket path %s is gone or no longer a symlink after the cleanup (%v), want it left", socket, err)
	}
	if _, err := os.Stat(kept); err != nil {
		t.Errorf("%s, which the symlink names, is gone after the cleanup: %v", kept, err)
	}
}

func exitedPid(t *testing.T) int {
	t.Helper()
	process, err := os.StartProcess("/bin/true", []string{"true"}, &os.ProcAttr{})
	if err != nil {
		t.Fatalf("start /bin/true: %v", err)
	}
	if _, err := process.Wait(); err != nil {
		t.Fatalf("wait for /bin/true: %v", err)
	}
	return process.Pid
}
