package workflow

import (
	"context"
	"encoding/json"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// A run a re-admission carried to the generation it opened (record.Store.CarryOpenRuns: a carried
// orphan's run goes on in the tree it roots) is still the one run its start began, so its end names
// the step record that start wrote, at the generation it started in (StepID), never a record of the
// run under the generation the carry moved it to, which no start wrote and Dispatch never opened.
// Here the tester's open run of generation 1 is carried to generation 2 with its plan, and the
// tester's pass at generation 2 ends it on its walk (endStep).
func TestACarriedRunEndsUnderTheRecordItsStartWrote(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	root := stepRoot(t, pool, phase.Testing)
	seedAt(t, pool, root, phase.Testing)
	tester := wakeTokenOf(t, root.Key, claim.RoleTester)
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleTester, Claim: tester})
	var run record.Run
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, records := context.Background(), record.NewStore()
		open, err := records.OpenRuns(ctx, tx, []string{root.Key})
		if err != nil {
			return err
		}
		at := slices.IndexFunc(open, func(r record.Run) bool { return r.Role == claim.RoleTester })
		if at < 0 || open[at].Ref.Generation() != 1 || open[at].Kept.ID == "" {
			t.Fatalf("the open runs of %s = %+v, want the tester's of generation 1 with its kept record: the case's premise", root.Key, open)
		}
		run = open[at]
		if err := records.CarryPlan(ctx, tx, root.Key, 1, 2, true); err != nil {
			return err
		}
		next := root
		next.Generation, next.TreeGeneration = 2, 2
		if err := recordtest.WriteIssue(ctx, tx, records, next); err != nil {
			return err
		}
		// The carry of the open run (record.Store.CarryOpenRuns), written as its one row change.
		_, err = tx.Exec(ctx, `update step_starts set generation = 2 where issue = $1 and generation = 1 and run = 'open' and role = $2`,
			root.Key, string(claim.RoleTester))
		return err
	})
	mustTake(t, "the generation 2 tester's pass", complete(t, pool, engine, "carried-tester-pass", intake.HandoffComplete{Generation: 2,
		Issue: root.Key, Role: claim.RoleTester, Claim: tester, Summary: "tested", Verdict: "pass", Commit: "head",
		HandoffRecord: "test-1", HandoffVersion: 1}))
	startID := StepID(root.Key, 1, run.Ref.Place(), run.Ref.Starts())
	movedID := StepID(root.Key, 2, run.Ref.Place(), run.Ref.Starts())
	var ended []string
	for _, row := range issueOutboxOf(t, pool, root.Key, string(record.OutboxKindStepRecord)) {
		var write record.StepRecord
		if err := json.Unmarshal(row.payload, &write); err != nil {
			t.Fatalf("decode a step record of %s: %v", root.Key, err)
		}
		if write.EndedAt != nil {
			ended = append(ended, write.ID)
		}
	}
	if !slices.Contains(ended, startID) || slices.Contains(ended, movedID) {
		t.Fatalf("the ended step records of %s = %q; want the carried run's end to name its start's record %s, and no record %s",
			root.Key, ended, startID, movedID)
	}
}
