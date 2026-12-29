package workflow

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestARelaunchOnAnotherProfileKeepsTheOwedStartOfTheRunItStartsAgain(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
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
