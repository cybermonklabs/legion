package reaper

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/google/uuid"
)

// A client that reconnects after its executor died learns every attempt the reaper still owns,
// so a restarted executor never reports a tool it cannot see as absent.
func TestReconnectingClientRecoversEveryAttempt(t *testing.T) {
	t.Parallel()
	socket := filepath.Join(t.TempDir(), "reap.sock")
	s, err := Listen(socket, 7)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Bind(41, ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	s.TrustReadOnlyUnmapped()
	go s.Serve()

	first, err := Dial(socket, 7)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	running, aborted, finished := uuid.New(), uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{running, aborted, finished} {
		if err := first.Claim(id); err != nil {
			t.Fatal(err)
		}
	}
	child, err := first.Start(running, []string{"/bin/sleep", "300"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(child.PID, syscall.SIGKILL) })
	if err := first.Abort(aborted); err != nil {
		t.Fatal(err)
	}
	done, err := first.Start(finished, []string{"/bin/true"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	_ = first.Close()

	second, err := Dial(socket, 7)
	if err != nil {
		t.Fatalf("a restarted executor could not reach its reaper: %v", err)
	}
	t.Cleanup(func() { _ = second.Close() })
	found, err := second.Attempts()
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 3 {
		t.Fatalf("the reaper reported %d attempts, want the 3 it owns: %+v", len(found), found)
	}
	byID := map[uuid.UUID]Attempt{}
	for _, a := range found {
		byID[a.AttemptID] = a
	}
	if got := byID[running]; got.State != StateStarted || got.Child.PID != child.PID || got.Child.Start != child.Start {
		t.Fatalf("the running attempt recovered as %+v; want started with child %+v", got, child)
	}
	if got := byID[aborted]; got.State != StateAborted {
		t.Fatalf("the aborted attempt recovered as %+v; want aborted", got)
	}
	if got := byID[finished]; got.State != StateStarted || got.Child.PID != done.PID {
		t.Fatalf("the finished attempt recovered as %+v; want started with its child", got)
	}
}

// A recovered attempt keeps its rules: the reconnecting client cannot start an aborted attempt,
// nor start one that already has a child.
func TestRecoveredAttemptsKeepTheirRules(t *testing.T) {
	t.Parallel()
	socket := filepath.Join(t.TempDir(), "reap.sock")
	s, err := Listen(socket, 7)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Bind(41, ""); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	s.TrustReadOnlyUnmapped()
	go s.Serve()
	first, err := Dial(socket, 7)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	aborted, started := uuid.New(), uuid.New()
	for _, id := range []uuid.UUID{aborted, started} {
		if err := first.Claim(id); err != nil {
			t.Fatal(err)
		}
	}
	if err := first.Abort(aborted); err != nil {
		t.Fatal(err)
	}
	child, err := first.Start(started, []string{"/bin/sleep", "300"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(child.PID, syscall.SIGKILL) })
	_ = first.Close()

	second, err := Dial(socket, 7)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.Close() })
	mark := filepath.Join(dir, "ran")
	// Each refusal must be the rule's own, not any failure: a start that failed for another reason
	// (a program it could not open, a broken stream) would pass an err != nil check while the rule
	// it checks was gone.
	if _, err := second.Start(aborted, []string{"/bin/touch", mark}, dir); !errors.Is(err, ErrAborted) {
		t.Fatalf("a reconnecting executor's start of an aborted attempt answered %v; want ErrAborted", err)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("an aborted attempt ran after a reconnect")
	}
	if _, err := second.Start(started, []string{"/bin/true"}, dir); !errors.Is(err, ErrStarted) {
		t.Fatalf("a reconnecting executor's second start of one attempt answered %v; want ErrStarted", err)
	}
}
