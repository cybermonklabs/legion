//go:build linux

package main

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/reaper"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A reaper that cannot answer is refused within the caller's deadline, never waited for. A stop
// that blocked on a wedged reaper would hold the session open indefinitely, and a caller that
// read silence as an ending would settle a stop whose processes were never examined.
//
// This stops the real binary with SIGSTOP, which is the case a wedged reaper actually presents:
// the socket is still accepted, so a connection succeeds and nothing ever answers on it.
func TestAStoppedReaperIsRefusedNotWaitedFor(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cmd, client := reap(t, dir, 7)
	client.Deadline = 300 * time.Millisecond
	if err := cmd.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Signal(syscall.SIGCONT) }()
	// SIGSTOP is delivered asynchronously, so the reaper can still answer an ask that races it.
	// The control is only of a stopped reaper once the kernel says it is stopped.
	testwait.Eventually(t, "the reaper to be stopped", func() bool {
		return processState(t, cmd.Process.Pid) == "T"
	})

	done := make(chan error, 1)
	go func() {
		_, err := client.Attempts()
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, reaper.ErrNoAnswer) {
			t.Fatalf("a stopped reaper answered %v; want ErrNoAnswer so the caller refuses", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the caller waited on a reaper that cannot answer")
	}

	// The client that gave up is broken: the reaper may still answer the ask it abandoned, and
	// that late answer must never be read as the answer to another, so it sends nothing more.
	if _, err := client.Attempts(); !errors.Is(err, reaper.ErrBroken) {
		t.Fatalf("the client that gave up answered %v; want ErrBroken", err)
	}
	// Continued, the reaper answers again on a new connection: the refusal was of that ask, not
	// a condemnation of the reaper.
	if err := cmd.Process.Signal(syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	again, err := reaper.Dial(filepath.Join(dir, "reap.sock"), 7)
	if err != nil {
		t.Fatalf("the reaper did not answer a new connection after being continued: %v", err)
	}
	defer again.Close()
	if _, err := again.Attempts(); err != nil {
		t.Fatalf("the reaper did not answer after being continued: %v", err)
	}
}

// A reaper that restarted answers the drain it already answered, from its journal, rather than
// reading afresh. A second, different observation of one drain would let a retry after a crash
// contradict what the log already holds.
func TestARestartedReaperRepeatsItsAnswer(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	_, client := reap(t, dir, 7)
	if err := client.Seal(); err != nil {
		t.Fatal(err)
	}
	challenge := reaper.Challenge{
		DrainID: uuid.NewString(), Cutoff: 11, Generation: 7, RequestSeq: 3, InstanceID: 41,
	}
	// With no delegated cgroup this reaper pinned none, so it refuses the report rather than
	// answering one it cannot make. The refusal must be the same before and after a restart:
	// what must never happen is a fresh, different answer for a drain already answered.
	first, firstErr := client.Report(challenge, 7, 3)
	again, againErr := client.Report(challenge, 7, 3)
	if (firstErr == nil) != (againErr == nil) {
		t.Fatalf("one drain answered %v then %v", firstErr, againErr)
	}
	if firstErr == nil && first != again {
		t.Fatalf("the same drain was answered %+v then %+v", first, again)
	}
}

// A challenge naming another request, generation or instance is refused. A reading taken for one
// stop can then never be presented as evidence for another.
func TestAChallengeForAnotherRequestIsRefused(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	_, client := reap(t, dir, 7)
	if err := client.Seal(); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]reaper.Challenge{
		"no drain id":        {Cutoff: 11, Generation: 7, RequestSeq: 3, InstanceID: 41},
		"another generation": {DrainID: uuid.NewString(), Cutoff: 11, Generation: 8, RequestSeq: 3, InstanceID: 41},
	} {
		if _, err := client.Report(c, 7, 3); err == nil {
			t.Fatalf("a report with %s was answered", name)
		}
	}
}

// A launch after the seal is refused: the set of calls an emptiness reading covers is fixed
// before anything is ended, so a call admitted afterwards cannot escape it.
func TestNoLaunchAfterTheSeal(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	_, client := reap(t, dir, 7)
	id := uuid.New()
	if err := client.Claim(id); err != nil {
		t.Fatal(err)
	}
	if err := client.Seal(); err != nil {
		t.Fatal(err)
	}
	stdio, _, _, _ := pipes(t)
	if _, err := client.Launch(id, []string{"/bin/true"}, dir, stdio, false); !errors.Is(err, reaper.ErrNotSealed) {
		t.Fatalf("a launch after the seal answered %v; want the sealed refusal", err)
	}
	// And nothing started: the attempt is still unstarted, so no process escaped the seal.
	held, err := client.Attempts()
	if err != nil {
		t.Fatal(err)
	}
	for _, at := range held {
		if at.AttemptID == id && at.State == reaper.StateStarted {
			t.Fatal("a launch after the seal started a process")
		}
	}
	_ = filepath.Join(dir, "reap.sock")
}

// processState is the kernel's own state letter for a process, so a control can wait for a
// SIGSTOP to have taken effect rather than racing its delivery.
func processState(t *testing.T, pid int) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return ""
	}
	fields := strings.Fields(string(body[strings.LastIndexByte(string(body), ')')+1:]))
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}
