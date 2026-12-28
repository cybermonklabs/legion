package main

import (
	"crypto/rand"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"slices"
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
	if err := os.WriteFile(filepath.Join(dir, "data", "PG_VERSION"), []byte("18\n"), 0o600); err != nil {
		t.Fatalf("make an earlier run's cluster: %v", err)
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

// TestTheCleanupLeavesWhatNoRunMade: a directory of this user under a run's name stays, with all it
// holds, when it holds a file that no run makes, or a run's file names beside no PostgreSQL cluster,
// and so does a dead run's socket directory that holds more than a socket. A run that was killed
// before it made its cluster is deleted, and an empty directory, which a run that is starting has not
// locked yet, stays. The cleanup names each directory it leaves for a file in it, and no other.
func TestTheCleanupLeavesWhatNoRunMade(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	write := func(path string) string {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("kept\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	var kept, named []string
	for name, files := range map[string][]string{
		"results":  {"notes.md"},
		"log":      {"postgres.log"},
		"table":    {"data/table.csv"},
		"notes":    {"data/PG_VERSION", "postgres.log", "notes.md"},
		"socketed": {"data/PG_VERSION", "socket/notes.md"},
	} {
		named = append(named, filepath.Join(os.TempDir(), repackRunPrefix+name))
		for _, file := range files {
			kept = append(kept, write(filepath.Join(os.TempDir(), repackRunPrefix+name, file)))
		}
	}
	dead, suffix := earlierRepackRun(t)
	socket := filepath.Join(repackSocketBase, repackSocketPrefix+suffix)
	t.Cleanup(func() { _ = os.RemoveAll(socket) })
	kept, named = append(kept, write(filepath.Join(socket, repackSocketName)), write(filepath.Join(socket, "notes.md"))), append(named, socket)
	starting := filepath.Join(os.TempDir(), repackRunPrefix+"starting")
	if err := os.Mkdir(starting, 0o700); err != nil {
		t.Fatal(err)
	}
	kept = append(kept, starting)
	killedEarly := filepath.Join(os.TempDir(), repackRunPrefix+"early")
	for _, empty := range []string{"data", "socket"} {
		if err := os.MkdirAll(filepath.Join(killedEarly, empty), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	var said strings.Builder
	removeDeadRepackRuns(io.Discard, &said, os.Getuid())

	lines, wanted := strings.Split(strings.TrimSuffix(said.String(), "\n"), "\n"), make([]string, 0, len(named))
	for _, path := range named {
		wanted = append(wanted, "versions-repack-check: left "+path+", which holds a file that no run makes")
	}
	slices.Sort(lines)
	slices.Sort(wanted)
	if !slices.Equal(lines, wanted) {
		t.Errorf("the cleanup said %q, want %q", lines, wanted)
	}
	for _, path := range kept {
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("%s, which no run made or which stands beside such a file, is gone after the cleanup: %v", path, err)
		}
	}
	for _, path := range []string{dead, killedEarly} {
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("%s, a dead run's, is still there after the cleanup (%v), want it deleted", path, err)
		}
	}
}

// TestTheSocketDirectoryIsOneThatPostgresReadsAsOne: PostgreSQL splits unix_socket_directories at
// commas and reads a double quote as a quoting mark, so a run whose own directory's path holds
// either, or is too long for a socket, puts its socket under the short base.
func TestTheSocketDirectoryIsOneThatPostgresReadsAsOne(t *testing.T) {
	t.Parallel()
	short := filepath.Join(repackSocketBase, repackSocketPrefix+"0123")
	for temporary, want := range map[string]string{
		"/scratch":                               "/scratch/" + repackRunPrefix + "0123/socket",
		"/scratch/a,b":                           short,
		`/scratch/a"b`:                           short,
		"/scratch/" + strings.Repeat("long", 30): short,
	} {
		if got := repackSocketDirectory(filepath.Join(temporary, repackRunPrefix+"0123")); got != want {
			t.Errorf("under %s the socket's directory is %s, want %s", temporary, got, want)
		}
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
