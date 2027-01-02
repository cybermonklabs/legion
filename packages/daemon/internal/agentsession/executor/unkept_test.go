//go:build linux

package executor

import (
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reaper"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A Run whose attempt cannot be kept after the log granted its right never asks the reaper to
// clone for it. The claim the reaper holds proves nothing, so the call ends not_started only on
// the reaper's own abort and its proof that nothing was cloned, and that close frees the right.
// Control: before the refusal the reaper holds the attempt claimed and proves nothing, and the
// log holds the right consumed, so a right closed afterwards was closed by the refusal.
func TestAnUnkeptAttemptEndsOnTheReapersProof(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	const call = "unkept"
	run := r.command(call, shellArgs{Command: "touch " + r.file("ran")})
	gen := r.generation()
	attempt, launcher, err := r.e.admitLaunch(ctx, r.sid, r.epoch, call, gen)
	if err != nil {
		t.Fatalf("admit the call: %v", err)
	}
	incarnation, err := uuid.Parse(r.e.incarnation)
	if err != nil {
		t.Fatal(err)
	}
	if state := openTicketState(t, r, incarnation, attempt); state != "consumed" {
		t.Fatalf("the log holds the call's right %s as %q; want it consumed", attempt, state)
	}
	if at, err := attemptIn(gen.launcher, attempt); err != nil || at.State != reaper.StateClaimed || at.Cloned {
		t.Fatalf("the reaper holds the attempt as %+v, %v; want it claimed and never cloned", at, err)
	}
	if proved, err := gen.launcher.NoFork(attempt); err != nil || proved {
		t.Fatalf("the reaper answered %v, %v before anything aborted the attempt; want no proof yet", proved, err)
	}

	keepErr := errors.New("test: the attempt could not be kept")
	err = r.e.refuseUnkept(ctx, run, outputPath(r.e.cfg.OutputDir, r.sid, call), gen, attempt, launcher, keepErr)
	if !errors.Is(err, command.ErrNotStarted) || !errors.Is(err, ErrNoFork) {
		t.Fatalf("the refusal answered %v; want ErrNotStarted for a refusal that cloned nothing", err)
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
	r.requireNotStarted(call)
}
