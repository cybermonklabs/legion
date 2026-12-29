package main

import (
	"crypto/rand"
	"encoding/hex"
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

func repackRunLeft(dir string) string {
	return "versions-repack-check: an earlier run left " + dir + ", which can hold document text; delete it"
}

// TestEachDirectoryAKilledRunLeftIsNamedAndStays: a run killed while it held its copy, one killed
// while it deleted that copy, whose PG_VERSION is gone, and one killed before it made its cluster
// are each named, and so is the socket directory a run had under the short base. Every file in them
// stays, a person's in a run's data directory too.
func TestEachDirectoryAKilledRunLeftIsNamedAndStays(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	kept := map[string]string{}
	write := func(text string, path ...string) {
		t.Helper()
		file := filepath.Join(path...)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		kept[file] = text
	}
	holding, suffix := earlierRepackRun(t)
	kept[filepath.Join(holding, "data", "PG_VERSION")] = "18\n"
	write(strconv.Itoa(exitedPid(t))+"\n", holding, "data", "postmaster.pid")
	write("a document's text\n", holding, "data", "base", "5", "16384")
	write("a person's notes\n", holding, "data", "notes.md")
	socket := filepath.Join(repackSocketBase, repackSocketPrefix+suffix)
	t.Cleanup(func() { _ = os.RemoveAll(socket) })
	write("", socket, repackSocketName)
	deleting, _ := earlierRepackRun(t)
	write("a document's text\n", deleting, "data", "base", "5", "16384")
	if err := os.Remove(filepath.Join(deleting, "data", "PG_VERSION")); err != nil {
		t.Fatal(err)
	}
	early := filepath.Join(os.TempDir(), repackRunPrefix+"early")
	if err := os.MkdirAll(filepath.Join(early, "socket"), 0o700); err != nil {
		t.Fatal(err)
	}

	var said strings.Builder
	nameEarlierRepackRuns(&said, os.Getuid())

	lines := strings.Split(strings.TrimSuffix(said.String(), "\n"), "\n")
	wanted := []string{
		repackRunLeft(holding),
		"versions-repack-check: an earlier run left its socket's directory " + socket + "; delete it",
		repackRunLeft(deleting),
		repackRunLeft(early),
	}
	slices.Sort(lines)
	slices.Sort(wanted)
	if !slices.Equal(lines, wanted) {
		t.Errorf("the command said %q of the directories killed runs left, want %q", lines, wanted)
	}
	for file, text := range kept {
		if got, err := os.ReadFile(file); err != nil || string(got) != text {
			t.Errorf("%s, which a killed run left, holds %q (%v) after the start, want %q", file, got, err, text)
		}
	}
	if _, err := os.Stat(filepath.Join(early, "socket")); err != nil {
		t.Errorf("the directory of the run killed before it made its cluster is gone after the start: %v", err)
	}
}

// TestARunThatIsStillAliveIsNotNamed: a run whose pid file names a live process, one whose directory
// is locked, and an empty directory, which a run that is starting has not locked yet, are not named
// as left over.
func TestARunThatIsStillAliveIsNotNamed(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	serving, _ := earlierRepackRun(t)
	if err := os.WriteFile(filepath.Join(serving, "data", "postmaster.pid"), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	locked, _ := earlierRepackRun(t)
	lock, err := os.Open(locked)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = lock.Close() })
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("lock a run's directory: %v", err)
	}
	if err := os.Mkdir(filepath.Join(os.TempDir(), repackRunPrefix+"starting"), 0o700); err != nil {
		t.Fatal(err)
	}

	var said strings.Builder
	nameEarlierRepackRuns(&said, os.Getuid())

	if said.Len() != 0 {
		t.Errorf("the command named a run that is still alive as left over:\n%s", said.String())
	}
}

// TestTheSocketDirectoryIsOneThatPostgresReadsAsOne: PostgreSQL splits unix_socket_directories at
// commas, reads a double quote at a path's start as a quoting mark and an @ there as the abstract
// namespace, which has no file permissions, and takes a relative path from its data directory. So a
// run whose own directory's path is relative, holds a comma or a double quote, or is too long for a
// socket, puts its socket under the short base.
func TestTheSocketDirectoryIsOneThatPostgresReadsAsOne(t *testing.T) {
	t.Parallel()
	short := filepath.Join(repackSocketBase, repackSocketPrefix+"0123")
	for temporary, want := range map[string]string{
		"/scratch":                               "/scratch/" + repackRunPrefix + "0123/socket",
		"/scratch/a,b":                           short,
		`/scratch/a"b`:                           short,
		"/scratch/" + strings.Repeat("long", 30): short,
		"scratch":                                short,
		"@scratch":                               short,
	} {
		if got := repackSocketDirectory(filepath.Join(temporary, repackRunPrefix+"0123")); got != want {
			t.Errorf("under %s the socket's directory is %s, want %s", temporary, got, want)
		}
	}
}

// TestAnEarlierRunWhosePidFileIsNoRegularFileIsNotNamed: a pid file that is a FIFO neither holds up
// the start when no process writes it nor marks the run dead when a process writes it the pid of one
// that is gone.
func TestAnEarlierRunWhosePidFileIsNoRegularFileIsNotNamed(t *testing.T) {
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

	var said strings.Builder
	done := make(chan struct{})
	go func() {
		nameEarlierRepackRuns(&said, os.Getuid())
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("the start did not get past a run whose pid file is a FIFO within 10s")
	}
	if said.Len() != 0 {
		t.Errorf("the command named a run whose pid file is a FIFO as left over:\n%s", said.String())
	}
}

// TestAnEarlierRunOfAnotherUserIsNotNamed: a run directory whose server is gone is not named to a
// user other than its owner.
func TestAnEarlierRunOfAnotherUserIsNotNamed(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	earlierRepackRun(t)

	var said strings.Builder
	nameEarlierRepackRuns(&said, os.Getuid()+1)

	if said.Len() != 0 {
		t.Errorf("the command named another user's run:\n%s", said.String())
	}
}

// TestAnEarlierRunsSocketPathThatIsNoDirectoryOfItsUserIsNotNamed: a symlink at a dead run's socket
// directory's path, which another user of the shared socket directory can plant, is not named beside
// the run.
func TestAnEarlierRunsSocketPathThatIsNoDirectoryOfItsUserIsNotNamed(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	dir, suffix := earlierRepackRun(t)
	socket := filepath.Join(repackSocketBase, repackSocketPrefix+suffix)
	if err := os.Symlink(t.TempDir(), socket); err != nil {
		t.Fatalf("plant a symlink at an earlier run's socket path: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(socket) })

	var said strings.Builder
	nameEarlierRepackRuns(&said, os.Getuid())

	if want := repackRunLeft(dir) + "\n"; said.String() != want {
		t.Errorf("the command said %q of a dead run with a symlink at its socket path, want %q", said.String(), want)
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
