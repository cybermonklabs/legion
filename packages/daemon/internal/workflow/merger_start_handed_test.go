package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// M merges and waits at its merge's gate for X; X's report moves M into its merge and its merger's
// start is queued. A second start of M's merger is then made the way the engine's own starts are
// (Engine.start, which startMove, StartPromotedWorker and a return from children reach), while
// the first is still live: queued, or taken by the outbox, which leaves its run open. The merger
// keeps at most one live start: at most one open run of the merger and at most one start of it
// queued.
//
// It is guarantee 2 of #10082's Lean (at most one live start per agent,
// Cores/Workflow/StartAgentWhole.lean), whose statement leaves out a merger's start handed to the
// workflow core (EventAwaitAgent with phase merging), which the engine's starts of a merger reach
// in production (startWith's handOff, then giveStarts and the core's Start).
func TestAMergerStartedAgainWhileItsStartIsLiveKeepsOneLiveStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		delivered bool
	}{
		{name: "the first start queued"},
		{name: "the first start taken, its run open", delivered: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := mergerAtItsMerge(t)
			if tc.delivered {
				deliverStart(t, f.pool, f.issue.Key, "m", claim.RoleMerger)
			}
			t.Logf("before the second start: merger runs open %v; merger starts queued %d", openMergerRuns(t, f.pool, f.issue.Key),
				len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "m")))
			onTask(t, f.pool, f.engine, f.issue.Key, "m", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
				return f.engine.start(ctx, tx, s, claim.RoleMerger, record.WaitedStart{}, taskPull{})
			})
			runs, queued := openMergerRuns(t, f.pool, f.issue.Key), len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "m"))
			t.Logf("after the second start: issue in %s; merger runs open %v; merger starts queued %d", issueAt(t, f.pool, f.issue.Key), runs, queued)
			if len(runs) > 1 || queued > 1 {
				t.Fatalf("the merger holds %d open runs %v and %d queued starts; want at most one live start", len(runs), runs, queued)
			}
		})
	}
}

// mergerAtItsMerge is M in its merge with its merger's start queued: M merges and waits at its
// merge's gate for X, its owner's sign-off standing, and X's implementer report moves it in.
func mergerAtItsMerge(t *testing.T) *attestationFixture {
	t.Helper()
	f := newAttestationFixture(t,
		planTask{id: "x", steps: []string{"implementer"}, agents: []claim.Agent{"impl-x"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "m", steps: []string{"implementer", "acceptance:owner"}, agents: []claim.Agent{"impl-m", "owner"}, needs: []string{"x"},
			state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		ctx, store := t.Context(), f.engine.store
		if err := store.SetPassedHead(ctx, tx, f.issue.Key, 1, "x", "head-x"); err != nil {
			return err
		}
		if err := store.SetJoinedHeads(ctx, tx, f.issue.Key, 1, "x", "head-x", map[string]string{
			record.HeadReadKey("x"): "head-x", record.ReadInputsKey("x"): record.ReadInputsDigest(map[string]string{})}); err != nil {
			return err
		}
		if err := store.SetPassedHead(ctx, tx, f.issue.Key, 1, "m", "head-m"); err != nil {
			return err
		}
		if err := store.SetJoinedHeads(ctx, tx, f.issue.Key, 1, "m", "head-m", map[string]string{"x": "head-x",
			record.HeadReadKey("m"): "head-m", record.ReadInputsKey("m"): record.ReadInputsDigest(map[string]string{"x": "head-x"})}); err != nil {
			return err
		}
		if err := store.PutPhase(ctx, tx, record.PhaseRow{Issue: f.issue.Key, Role: "acceptance", StepTask: "m", StepPlace: 2,
			HandoffCommit: "head-m", HandoffRecord: "owner-m", HandoffVersion: 1, Verdict: "pass", CompletedAt: stepClock}); err != nil {
			return err
		}
		stored, err := store.Plan(ctx, tx, f.issue.Key, 1)
		if err != nil {
			return err
		}
		row, _ := stored.TaskOf("m")
		if err := record.NewStore().MarkSignedOff(ctx, tx, row.ID, stepPlace(2), stepClock); err != nil {
			return err
		}
		since := stepClock
		return store.SetStepWait(ctx, tx, f.issue.Key, 1, "m", record.StepWaitAttestation, &since)
	})
	mustTake(t, "X's implementation", f.complete("x", claim.RoleImplementer, "impl-x", "", "x-report"))
	if at := issueAt(t, f.pool, f.issue.Key); at != phase.Merging || len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "m")) != 1 {
		t.Fatalf("after X's report the issue stands in %s with %d merger starts of M; want merging and one",
			at, len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "m")))
	}
	return f
}

// openMergerRuns is each open run of the merger on key the record holds (record.Store.OpenRuns), as
// task and entry.
func openMergerRuns(t *testing.T, pool *pgxpool.Pool, key string) []record.Run {
	t.Helper()
	var runs []record.Run
	seedRecord(t, pool, func(tx pgx.Tx) error {
		all, err := record.NewStore().OpenRuns(context.Background(), tx, []string{key})
		for _, run := range all {
			if string(run.Role) == string(claim.RoleMerger) {
				runs = append(runs, run)
			}
		}
		return err
	})
	return runs
}
