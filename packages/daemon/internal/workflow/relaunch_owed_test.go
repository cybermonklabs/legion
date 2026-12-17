package workflow

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A relaunch on another role profile (splitAtProfile) starts the same step again under the same
// claim and entry (startAgainAt), at the launch's ClaimLaunched fact: the process started, so the
// task the core owed it has not reached it yet (the delivery comes at the claim's ready). That
// start is the one the core owes, and it must stay owed: its step obligation open until its
// delivery or its run's report. LEGION-208's implementer start of step 2 is handed to the core and
// owed at once (a free agent), its run opened with the owed entry and its start queued with the
// owed effect; then the split starts that run again, as splitAtProfile does at a switched launch.
//
// The fault it catches: the split's own settle (startStep → settleStart) ends the run through the
// core as a run of the place starting again, and the core's run end withdraws, as run end, the
// owed task of that run's entry (core/workflow settle.go endOverRuns): the start is still queued
// and still sent, but the core no longer owes it, so nothing watches it reach its claim, and a
// later hand-off of the same start is not "already owed".
func TestARelaunchOnAnotherProfileKeepsTheOwedStartOfTheRunItStartsAgain(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	withCoreEvents(pool, engine)
	root := stepRoot(t, pool, phase.Implementing)
	seedAt(t, pool, root, phase.Implementing)
	bootBefore(t, pool, engine)
	factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, root.Key)
		if err != nil {
			return err
		}
		s, err := engine.scopeOf(ctx, tx, *issue, "default")
		if err != nil {
			return err
		}
		return engine.start(ctx, tx, s, claim.RoleImplementer, record.WaitedStart{}, taskPull{})
	})
	var owed int64
	for _, start := range superviseRowsOf(t, pool, root.Key, "start") {
		if start.Role == claim.RoleImplementer && start.OwedEffect != 0 {
			owed = start.OwedEffect
		}
	}
	if owed == 0 {
		t.Fatalf("no implementer start of %s carries the core's owed effect: the hand-off was not owed at once", root.Key)
	}
	// The control: before the split, the core owes the start (its step obligation is open).
	if kinds := obligationsOf(t, pool, root.Key, "default"); !slices.Equal(kinds, []string{"step"}) {
		t.Fatalf("the open obligations of %s's task before the split = %v, want the owed start's step obligation", root.Key, kinds)
	}
	factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, root.Key)
		if err != nil {
			return err
		}
		runs, err := engine.store.OpenRuns(ctx, tx, []string{root.Key})
		if err != nil {
			return err
		}
		for _, run := range runs {
			if run.Ref.Kind() == record.PlaceStep && run.Ref.Position() == 2 {
				if run.Entry.Entry == 0 {
					t.Errorf("the open run of step 2 keeps no entry: it is not the owed start's run")
				}
				_, err := engine.startAgainAt(ctx, tx, *issue, run, StepEnd{Result: ResultStopped})
				return err
			}
		}
		t.Errorf("no open run of step 2 to start again: %+v", runs)
		return nil
	})
	if kinds := obligationsOf(t, pool, root.Key, "default"); !slices.Equal(kinds, []string{"step"}) {
		t.Fatalf("the open obligations of %s's task after the split = %v, want the owed start's step obligation still open: "+
			"the split withdrew the start the core owed (effect %d) before it reached its claim", root.Key, kinds, owed)
	}
}
