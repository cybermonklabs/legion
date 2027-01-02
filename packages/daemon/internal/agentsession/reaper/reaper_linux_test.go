package reaper

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
)

func dial(t *testing.T) (*Supervisor, *Client) {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "reap.sock")
	s, err := Listen(socket, 7)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	s.TrustReadOnlyUnmapped()
	if err := s.Bind(41, ""); err != nil {
		t.Fatal(err)
	}
	go s.Serve()
	c, err := Dial(socket, 7)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return s, c
}

// listenTest starts a supervisor on a socket in dir, bound to a cgroup instance, so a test can
// restart one on the same socket and see what the first left behind. A test of the fork gate
// itself uses listenUnbound.
func listenTest(t *testing.T, dir string, generation int64) *Supervisor {
	t.Helper()
	s := listenUnbound(t, dir, generation)
	if err := s.Bind(41, ""); err != nil {
		t.Fatal(err)
	}
	return s
}

// listenUnbound starts a supervisor that has not named its cgroup instance.
//
// The fixtures that launch real programs (this one, dial, and the two recover tests) take the
// sandbox's opt-in, as the executor's, driver's and sim's test executors do: under a sandbox that
// hides root, /usr/bin shows the overflow uid, and without the opt-in no real program could be
// launched. Where root is mapped the opt-in changes nothing. The refusals it must not relax are
// tested on trustedComponent and trustedPath directly, with and without it
// (trustedpath_linux_test.go, noprogram_linux_test.go).
func listenUnbound(t *testing.T, dir string, generation int64) *Supervisor {
	t.Helper()
	s, err := Listen(filepath.Join(dir, "reap.sock"), generation)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	s.TrustReadOnlyUnmapped()
	go s.Serve()
	return s
}

// A generation's socket answers only for the generation it was captured for: a client that asks
// for another generation is refused, so a stale executor cannot drive a later reaper.
func TestSocketAnswersOnlyItsCapturedGeneration(t *testing.T) {
	t.Parallel()
	socket := filepath.Join(t.TempDir(), "reap.sock")
	s, err := Listen(socket, 7)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	go s.Serve()
	if _, err := Dial(socket, 8); !errors.Is(err, ErrGeneration) {
		t.Fatalf("a client of generation 8 reached a reaper of generation 7: %v", err)
	}
}

// A fork right is consumed exactly once. The second claim of the same attempt is refused, so a
// retry or a replacement launcher can never fork a second child.
func TestClaimGrantsTheForkRightOnce(t *testing.T) {
	t.Parallel()
	_, c := dial(t)
	attempt := uuid.New()
	if err := c.Claim(attempt); err != nil {
		t.Fatal(err)
	}
	if err := c.Claim(attempt); !errors.Is(err, ErrClaimed) {
		t.Fatalf("the same attempt was claimed twice: %v", err)
	}
}

// An abort is irreversible: after it, the attempt can never start a process, so a delayed launch
// cannot follow a settled report.
func TestAbortIsIrreversible(t *testing.T) {
	t.Parallel()
	_, c := dial(t)
	dir := t.TempDir()
	mark := filepath.Join(dir, "ran")
	attempt := uuid.New()
	if err := c.Claim(attempt); err != nil {
		t.Fatal(err)
	}
	if err := c.Abort(attempt); err != nil {
		t.Fatal(err)
	}
	if err := c.Abort(attempt); err != nil {
		t.Fatalf("a repeated abort was refused: %v", err)
	}
	_, err := c.Start(attempt, []string{"/bin/sh", "-c", "touch " + mark}, dir)
	if !errors.Is(err, ErrAborted) {
		t.Fatalf("an aborted attempt started a process: %v", err)
	}
	if _, err := os.Stat(mark); err == nil {
		t.Fatal("an aborted attempt ran its program")
	}
}

// Start hands the executor a tracked child: a real process whose pid and start time the reaper
// records, and which the reaper reports live until it exits.
func TestStartTracksARealChildUntilItExits(t *testing.T) {
	t.Parallel()
	_, c := dial(t)
	dir := t.TempDir()
	gate := filepath.Join(dir, "go")
	attempt := uuid.New()
	if err := c.Claim(attempt); err != nil {
		t.Fatal(err)
	}
	child, err := c.Start(attempt, []string{"/bin/sh", "-c", "while [ ! -e go ]; do sleep 0.02; done"}, dir)
	if err != nil {
		t.Fatal(err)
	}
	if child.PID <= 0 || child.Start == 0 {
		t.Fatalf("the reaper answered child %+v; want a pid and a start time", child)
	}
	t.Cleanup(func() { _ = syscall.Kill(child.PID, syscall.SIGKILL) })
	live, err := c.Live()
	if err != nil || !live {
		t.Fatalf("the reaper reported live=%v, %v while its child ran", live, err)
	}
	if _, err := c.Start(attempt, []string{"/bin/true"}, dir); !errors.Is(err, ErrStarted) {
		t.Fatalf("a handed-off attempt started a second process: %v", err)
	}
	if err := os.WriteFile(gate, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		live, err := c.Live()
		if err != nil {
			t.Fatal(err)
		}
		if !live {
			return
		}
		if !time.Now().Before(deadline) {
			t.Fatal("the reaper still reported a live child after it exited")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// An unclaimed attempt cannot start a process: the fork right comes from the claim alone.
func TestStartNeedsAClaim(t *testing.T) {
	t.Parallel()
	_, c := dial(t)
	if _, err := c.Start(uuid.New(), []string{"/bin/true"}, t.TempDir()); !errors.Is(err, ErrNoClaim) {
		t.Fatalf("an unclaimed attempt started a process: %v", err)
	}
}
