package api

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The completion of a run that runs a step again beside its task's merge (record.MergeRerunRun)
// stands where that run's place puts it: LEGION-208's one task a, `implementer tester`, stands at
// its merge, and the tester's open run of step 2 runs again there at fixed-a. The completion route's
// position for the tester's claim is step 2 in testing, the task running there, so the route's
// fences judge that step's entry, row and worker; the claim of another tester agent, whose run of
// step 2 ended and which runs nothing again, stands in merging as today, where no tester works and
// it owes nothing.
//
// Fault: a run again beside the merge whose completion is judged in merging and refused as a phase
// its role does not work. Control, in handoff_position.go's completionStanding:
// old: if ran && record.MergeRerunRun(run, *issue, task) {
// new: if false {
// The check fails with "the position of the tester's run again beside the merge is merging ...".
func TestARunBesideTheMergeCompletesAtItsStepAndAnOldClaimStandsInMerging(t *testing.T) {
	const key = "LEGION-208"
	h := newHarness(t)
	rerunning, old := seedRunBesideMerge(t, h, key)
	records := record.NewStore()
	s := &server{pool: h.store.Pool(), records: records, project: testProject}
	rerun, err := s.handoffPosition(h.ctx, key, claim.RoleTester, rerunning, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if rerun.phase != phase.Testing || rerun.at != (record.TaskPlace{Kind: record.PlaceStep, Position: 2}) || !rerun.besideMerge ||
		rerun.taskState != record.TaskRunning || rerun.hold != nil {
		t.Fatalf("the position of the tester's run again beside the merge is %s at %+v (beside the merge %t, task %s): want testing at step 2, running there",
			rerun.phase, rerun.at, rerun.besideMerge, rerun.taskState)
	}
	if row := rerun.roleRow(claim.RoleTester); row.StepTask != "a" || row.StepPlace != 2 {
		t.Fatalf("the run again's completion reads the tester's row %+v, want the row of task a's step 2", row)
	}
	stale, err := s.handoffPosition(h.ctx, key, claim.RoleTester, old, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if stale.phase != phase.Merging || stale.besideMerge {
		t.Fatalf("the position of the other tester's claim, whose run ended, is %s (beside the merge %t): want merging, as today", stale.phase, stale.besideMerge)
	}
	if owed := owedBy(supervise.Claim{Token: old, Project: testProject, Issue: key, Role: claim.RoleTester}, stale, ""); owed.Owes {
		t.Fatalf("the other tester's claim at a task in merging owes %+v, want nothing", owed)
	}
}

// seedRunBesideMerge gives task a an ended testing run and an open testing run again beside its
// merge. Both completion-position and claimed-record tests read these same stored inputs.
// It returns the open run's claim token, then the ended run's.
func seedRunBesideMerge(t *testing.T, h *harness, key string) (claim.Token, claim.Token) {
	t.Helper()
	seedIssueAt(t, h, key, phase.Merging)
	ctx, records := context.Background(), record.NewStore()
	rerunning, err := claim.NewToken(testProject, key, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	old, err := claim.AgentToken(testProject, key, "tester-2")
	if err != nil {
		t.Fatal(err)
	}
	v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: "owner", GivenAt: time.Date(2026, 12, 11, 6, 0, 0, 0, time.UTC)}
	tasks := []record.PlanTask{{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Task a.", State: record.TaskWaiting}}
	steps := []record.PlanStep{
		{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
		{Issue: key, Generation: 1, Task: "a", Position: 2, Role: "tester", Type: "testing", Agent: "tester"},
	}
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		open, err := records.OpenRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		for _, run := range open {
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		if err := records.DeletePlan(ctx, tx, key, 1); err != nil {
			return err
		}
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		return records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "a"), record.TaskPlace{Kind: record.PlaceMerge}, record.TaskRunning)
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
	ranStep(t, h, key, "a", 2, old, false)
	at := time.Now().UTC().Truncate(time.Microsecond)
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, key, 1, "a"), record.TaskPlace{Kind: record.PlaceStep, Position: 2},
			record.RunStart{Claim: rerunning, StartedAt: at, Rerun: &record.RunRerun{Cause: record.RerunOwnHead, Head: "fixed-a"},
				Record: func(record.StepRef) record.StepRecord {
					return record.StepRecord{Task: "a", Step: 2, Kind: record.PlaceStep, Agent: string(rerunning), Generation: 1, StartedAt: &at}
				}})
		return err
	}); err != nil {
		t.Fatalf("start the tester's run again beside the merge: %v", err)
	}
	return rerunning, old
}
