//go:build linux

package executor

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reaper"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A Run whose attempt cannot be kept after the log granted its right never asks the reaper to
// clone for it. The claim the reaper holds proves nothing, so the call ends not_started only on
// the reaper's own abort and its proof that nothing was cloned, and that close frees the right.
//
// The failure is made inside Run: once the log has granted the right, a directory takes the
// place of the call's attempt file, so the rename that keeps the attempt is refused. Control,
// read at that moment: the log holds the right consumed and the reaper holds the attempt claimed
// and unaborted. A Run that ended the call on its own word, as it did before, leaves the reaper's
// claim unaborted, and this fails.
func TestAnUnkeptAttemptEndsOnTheReapersProof(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	const call = "unkept"
	gen := r.generation()
	if gen == nil || gen.launcher == nil {
		t.Fatalf("the session's generation is %+v; this case needs its reaper", gen)
	}
	incarnation, err := uuid.Parse(r.e.incarnation)
	if err != nil {
		t.Fatal(err)
	}
	path := attemptPath(r.e.cfg.Dir, r.sid, call)
	t.Cleanup(func() { _ = os.RemoveAll(path) })
	var attempt uuid.UUID
	var consumedAs string
	var claimedAs reaper.Attempt
	var claimErr error
	r.log.setAfterConsume(func(granted uuid.UUID) {
		attempt = granted
		consumedAs = openTicketState(t, r, incarnation, granted)
		claimedAs, claimErr = attemptIn(gen.launcher, granted)
		_ = os.Remove(path)
		if err := os.MkdirAll(filepath.Join(path, "blocker"), 0o700); err != nil {
			t.Errorf("put a directory in place of the attempt file: %v", err)
		}
	})
	err = r.e.Run(ctx, r.command(call, shellArgs{Command: "touch " + r.file("ran")}))
	r.log.setAfterConsume(nil)
	if attempt == uuid.Nil {
		t.Fatalf("the log never granted the call's right; Run answered %v", err)
	}
	if consumedAs != "consumed" {
		t.Fatalf("the log held the call's right %s as %q past its consume; want consumed", attempt, consumedAs)
	}
	if claimErr != nil || claimedAs.State != reaper.StateClaimed || claimedAs.Cloned {
		t.Fatalf("the reaper held the attempt as %+v, %v past its consume; want it claimed and never cloned", claimedAs, claimErr)
	}

	if !errors.Is(err, command.ErrNotStarted) || !errors.Is(err, ErrNoFork) {
		t.Fatalf("Run answered %v; want ErrNotStarted for a refusal that cloned nothing", err)
	}
	if at, err := attemptIn(gen.launcher, attempt); err != nil || at.State != reaper.StateAborted || at.Cloned {
		t.Fatalf("the reaper holds the attempt as %+v, %v; want it aborted and never cloned", at, err)
	}
	if proved, err := gen.launcher.NoFork(attempt); err != nil || !proved {
		t.Fatalf("the reaper answered %v, %v after the refusal; want its proof that nothing was cloned", proved, err)
	}
	if state := openTicketState(t, r, incarnation, attempt); state != "" {
		t.Fatalf("the log still holds the call's right %s as %q after the refusal; want it closed", attempt, state)
	}
	// The call ends not_started on that proof, once, and its tool never ran.
	if res := r.result(call); res.Status != event.StatusNotStarted || !res.Result.IsError {
		t.Fatalf("the call ended as %+v; want an error result with status not_started", res)
	}
	if _, n, _ := r.log.result(t, r.sid, call); n != 1 {
		t.Fatalf("the log holds %d results for %s; want 1", n, call)
	}
	if fileExists(r.file("ran")) {
		t.Fatal("the tool of an unkept attempt ran")
	}
}
