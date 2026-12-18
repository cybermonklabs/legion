package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A late report keeps the StepRef of its own run after the same place starts a newer run.
// Negative control: using LatestRun instead of Run in reportEndedStep, or ignoring fact.Entry in reportedRun, selects the open run 2 instead of reporting ended run 1.
func TestALateReportAfterANewerRunStartsKeepsItsOwnStepRef(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "planner", "implementer", "tester", "reviewer", "acceptance:owner")
	for _, trigger := range []TriggerKind{TriggerGateOpened, TriggerPlannerCompleted, TriggerImplementationReady, TriggerTesterPassed} {
		move(t, pool, engine, root.Key, trigger, record.TaskPlace{}, record.PhaseRow{})
	}
	run1 := entryOf(t, pool, root.Key, claim.RoleReviewer)
	step4 := record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 4}
	if run1.Ref.Place() != step4 || run1.Ref.Starts() != 1 || run1.Entry.Entry != 1 || run1.Mark != record.RunOpen {
		t.Fatalf("the first review run = %+v, want step 4's open run 1 at entry 1", run1)
	}

	for _, trigger := range []TriggerKind{TriggerReviewRejected, TriggerImplementationReady, TriggerTesterPassed} {
		move(t, pool, engine, root.Key, trigger, record.TaskPlace{}, record.PhaseRow{})
	}
	run2 := entryOf(t, pool, root.Key, claim.RoleReviewer)
	if run2.Ref.Place() != step4 || run2.Ref.Starts() != 2 || run2.Entry.Entry != 2 || run2.Mark != record.RunOpen || run2.Claim != run1.Claim {
		t.Fatalf("the second review run = %+v, want the same claim's open run 2 of step 4 at entry 2", run2)
	}

	before := len(stepWrites(t, pool, root.Key))
	onTask(t, pool, engine, root.Key, "a", func(ctx context.Context, tx pgx.Tx, scope TaskScope) error {
		ended, ran, err := engine.store.Run(ctx, tx, run1.Ref)
		if err != nil {
			return err
		}
		if !ran || ended.Mark != record.RunEnded {
			t.Fatalf("the first review run now = %+v (found %t), want ended while run 2 is open", ended, ran)
		}
		fact := intake.HandoffComplete{Issue: root.Key, Generation: root.Generation, Task: "a", Role: claim.RoleReviewer,
			Claim: run1.Claim, Entry: run1.Entry.Entry, HandoffRecord: "report-of-run-1"}
		reported, run, err := engine.reportedRun(ctx, tx, scope, fact)
		if err != nil {
			return err
		}
		if ref := run.Ref; reported != phase.Reviewing || ref != run1.Ref || ref == run2.Ref {
			t.Fatalf("the report at entry %d resolved to %s's run %+v, want run 1 %+v, not run 2 %+v",
				fact.Entry, reported, ref, run1.Ref, run2.Ref)
		}
		return engine.reportEndedStep(ctx, tx, scope, run1.Ref, "report-of-run-1")
	})

	writes := stepWrites(t, pool, root.Key)[before:]
	run1ID := StepID(root.Key, root.Generation, step4, 1)
	run2ID := StepID(root.Key, root.Generation, step4, 2)
	for _, write := range writes {
		if write.ID == run2ID {
			t.Fatalf("the late report wrote run 2's record %+v, want nothing for the newer open run", write)
		}
	}
	if len(writes) != 1 || writes[0].ID != run1ID || writes[0].Report == nil || *writes[0].Report != "report-of-run-1" {
		t.Fatalf("the late report queued %+v, want only run 1's record %s with report-of-run-1", writes, run1ID)
	}
}
