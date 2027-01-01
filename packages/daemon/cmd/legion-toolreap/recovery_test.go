//go:build linux

package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/reaper"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// An executor that dies between a child's exit and its collection reads the result from the
// reaper's journal when it comes back. The child was the reaper's, so only the reaper could wait
// for it; a restarted executor that tried to wait would be waiting on a process that was never
// its own.
func TestAnExitSurvivesTheExecutorThatAskedForIt(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	_, first := reap(t, dir, 7)
	id := uuid.New()
	if err := first.Claim(id); err != nil {
		t.Fatal(err)
	}
	stdio, _, out, _ := pipes(t)
	child, err := first.Launch(id, []string{"/bin/sh", "-c", "exit 7"}, dir, stdio, false)
	if err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the child to exit", func() bool { return !procAlive(child.PID) })
	// The executor goes away before it collects anything.
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	_ = out

	second, err := reaper.Dial(filepath.Join(dir, "reap.sock"), 7)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	var exit reaper.Exit
	testwait.Eventually(t, "the reconnected executor to read the exit from the reaper", func() bool {
		got, found, err := second.Exit(id)
		if err != nil || !found {
			return false
		}
		exit = got
		return true
	})
	if exit.Code != 7 || exit.Unknown {
		t.Fatalf("the reaper reported %+v; want the child's own exit code 7", exit)
	}

	// The result belongs to that attempt and no other: an attempt this reaper never started has
	// no exit, which is not the same as an exit of zero.
	if _, found, err := second.Exit(uuid.New()); err != nil || found {
		t.Fatalf("an attempt this reaper never started was given an exit: found=%v, %v", found, err)
	}
}

// A reconnecting executor that does not know whether its launch was acknowledged must not fork a
// second time. The attempt's fork right is one-shot, so the reaper refuses the second launch and
// the executor can read the first child's identity instead of starting another.
func TestALostAcknowledgementDoesNotForkTwice(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	_, first := reap(t, dir, 7)
	id := uuid.New()
	if err := first.Claim(id); err != nil {
		t.Fatal(err)
	}
	stdio, _, _, _ := pipes(t)
	child, err := first.Launch(id, []string{"/bin/sleep", "300"}, dir, stdio, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(child.PID, syscall.SIGKILL) })
	// The executor dies without recording the answer it got.
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}

	second, err := reaper.Dial(filepath.Join(dir, "reap.sock"), 7)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	again, _, _, _ := pipes(t)
	if _, err := second.Launch(id, []string{"/bin/sleep", "300"}, dir, again, false); err == nil {
		t.Fatal("a reconnecting executor launched the same attempt a second time")
	}
	// What it gets instead is the child the first launch made, by attempt, so it adopts rather
	// than relaunches.
	held, err := second.Attempts()
	if err != nil {
		t.Fatal(err)
	}
	var found bool
	for _, at := range held {
		if at.AttemptID != id {
			continue
		}
		found = true
		if at.Child.PID != child.PID {
			t.Fatalf("the reaper names child %d for the attempt; the launch made %d", at.Child.PID, child.PID)
		}
		if !at.Live {
			t.Fatal("the attempt's child is reported as gone while it is still running")
		}
	}
	if !found {
		t.Fatalf("the reconnected executor was told nothing about attempt %s", id)
	}
}

// pipes makes the three stdio pipes a launch hands over, and closes every end afterwards.
func pipes(t *testing.T) ([3]*os.File, *os.File, *os.File, *os.File) {
	t.Helper()
	var handed, kept [3]*os.File
	for i := range handed {
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		handed[i], kept[i] = r, w
		t.Cleanup(func() { _ = r.Close(); _ = w.Close() })
	}
	return handed, kept[0], kept[1], kept[2]
}

// procAlive asks the kernel whether a pid is still a process, which is how this test tells a
// child that has ended from one that has not.
func procAlive(pid int) bool { return syscall.Kill(pid, 0) == nil }
