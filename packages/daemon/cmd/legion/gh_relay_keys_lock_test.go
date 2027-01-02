package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestACallEndingAsTheNextOpensItsLockLeavesTheAttemptHeld(t *testing.T) {
	t.Parallel()
	w := &ghKeyedWrites{dir: filepath.Join(t.TempDir(), "writes"), session: "s2keys-session", uid: os.Getuid(),
		now: time.Now, stderr: io.Discard, opened: func() {}}
	const key = "a key"
	ctx := context.Background()
	a, _, sending, err := w.begin(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	opened, ended := make(chan struct{}), make(chan struct{})
	var first sync.Once
	w.opened = func() {
		first.Do(func() {
			close(opened)
			<-ended
		})
	}
	type begun struct {
		attempt ghKeyedAttempt
		earlier bool
		sending *os.File
		err     error
	}
	result := make(chan begun)
	go func() {
		var b begun
		b.attempt, b.earlier, b.sending, b.err = w.begin(ctx, key)
		result <- b
	}()
	testwait.Receive(t, "B to open A's lock file", opened)
	(&ghKeyedWrite{sending: sending}).done()
	close(ended)
	b := testwait.Receive(t, "B's begin", result)
	if b.err != nil || !b.earlier || b.attempt.ID != a.ID {
		t.Fatalf("B took %+v (earlier %v, %v); want A's attempt %s, taken again", b.attempt, b.earlier, b.err, a.ID)
	}
	defer (&ghKeyedWrite{sending: b.sending}).done()
	w.opened = func() {}
	c, earlier, cSending, err := w.begin(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	defer (&ghKeyedWrite{sending: cSending}).done()
	if earlier || c.ID == b.attempt.ID {
		t.Fatalf("C took %s (earlier %v) while B holds %s; want an id of its own", c.ID, earlier, b.attempt.ID)
	}
}

func TestDoneGivesTheAttemptBackWhileAForkedChildHoldsItsLockFile(t *testing.T) {
	t.Parallel()
	w := &ghKeyedWrites{dir: filepath.Join(t.TempDir(), "writes"), session: "s2keys-session",
		uid: os.Getuid(), now: time.Now, stderr: io.Discard, opened: func() {}}
	const key = "a key"
	ctx := context.Background()
	a, _, sending, err := w.begin(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	child, err := unix.FcntlInt(sending.Fd(), unix.F_DUPFD_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(child)
	(&ghKeyedWrite{sending: sending}).done()
	b, earlier, bSending, err := w.begin(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	defer (&ghKeyedWrite{sending: bSending}).done()
	if !earlier || b.ID != a.ID {
		t.Fatalf("B took %s (earlier %v) after A's done; want A's attempt %s, taken again",
			b.ID, earlier, a.ID)
	}
}

func TestABeginThatFailsGivesTheAttemptBackWhileAForkedChildHoldsItsLockFile(t *testing.T) {
	t.Parallel()
	if _, err := os.Stat("/proc/self/fd"); err != nil {
		t.Skipf("the test finds B's descriptor in /proc/self/fd: %v", err)
	}
	w := &ghKeyedWrites{dir: filepath.Join(t.TempDir(), "writes"), session: "s2keys-session",
		uid: os.Getuid(), now: time.Now, stderr: io.Discard, opened: func() {}}
	const key = "a key"
	ctx := context.Background()
	a, _, sending, err := w.begin(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	(&ghKeyedWrite{sending: sending}).done()
	journal := filepath.Join(w.dir, w.session+".json")
	child := -1
	var first sync.Once
	w.opened = func() {
		first.Do(func() {
			child = copyOpenDescriptor(t, filepath.Join(w.dir, a.ID+".sending"))
			if err := os.Rename(journal, journal+".aside"); err != nil {
				t.Fatal(err)
			}
			blocker := filepath.Join(journal, "in the way")
			if err := os.MkdirAll(blocker, 0o700); err != nil {
				t.Fatal(err)
			}
		})
	}
	_, _, _, err = w.begin(ctx, key)
	if child < 0 {
		t.Fatalf("B never opened the lock file of A's attempt (begin answered %v)", err)
	}
	defer unix.Close(child)
	if err == nil {
		t.Fatal("B's begin wrote its journal where a directory stands; want it to fail")
	}
	w.opened = func() {}
	if err := os.RemoveAll(journal); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(journal+".aside", journal); err != nil {
		t.Fatal(err)
	}
	c, earlier, cSending, err := w.begin(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	defer (&ghKeyedWrite{sending: cSending}).done()
	if !earlier || c.ID != a.ID {
		t.Fatalf("C took %s (earlier %v) after B failed; want A's attempt %s, taken again",
			c.ID, earlier, a.ID)
	}
}

func copyOpenDescriptor(t *testing.T, path string) int {
	t.Helper()
	var want unix.Stat_t
	if err := unix.Stat(path, &want); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		fd, err := strconv.Atoi(entry.Name())
		var got unix.Stat_t
		if err != nil || unix.Fstat(fd, &got) != nil ||
			got.Dev != want.Dev || got.Ino != want.Ino {
			continue
		}
		copied, err := unix.FcntlInt(uintptr(fd), unix.F_DUPFD_CLOEXEC, 0)
		if err != nil {
			t.Fatal(err)
		}
		return copied
	}
	t.Fatalf("this process holds no descriptor open on %s", path)
	return -1
}
