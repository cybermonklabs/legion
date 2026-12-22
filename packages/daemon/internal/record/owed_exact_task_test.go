package record_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	. "github.com/sjawhar/legion/daemon/internal/record"
)

// Dropping the task filter in queuedStartStandsSQL would let the open run stand for the ended
// task. An old row with no task and no entry names no run of its own: its claim ran the steps of
// both tasks, so it stands for neither, though one of them runs (the daemon's boundUnnamedTask).
func TestOwedStartsFencesTheQueuedPlanTask(t *testing.T) {
	for _, tc := range []struct {
		name  string
		ended int
	}{
		{name: "ended_task_first", ended: 0},
		{name: "open_task_first", ended: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, st, records := t.Context(), migratedStore(t), NewStore()
			inTx(t, st, func(tx pgx.Tx) {
				issue := issueFixture(planIssue)
				must(t, records.PutStanding(ctx, tx, issue, PhaseCopy{Phase: phase.Testing}))
				const tester claim.Token = "legion-legion-legion-208-tester"
				place := TaskPlace{Kind: PlaceStep, Position: 1}
				v, _, _ := ownersPlan(issue.Key, issue.Generation, 1, planOwner, planGivenAt)
				tasks, steps := make([]PlanTask, 2), make([]PlanStep, 2)
				for i, task := range [2]string{"a", "b"} {
					tasks[i] = PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: task,
						PlanVersion: 1, BlockText: task, State: TaskRunning, Place: place}
					steps[i] = PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: task,
						Position: place.Position, Role: string(claim.RoleTester), Type: "testing"}
				}
				putPlan(t, tx, v, tasks, steps)

				startRun := func(i int, token claim.Token, at time.Time) Run {
					t.Helper()
					run, err := startTestRun(ctx, tx, tasks[i].ID, place, token, string(claim.RoleTester), RunEntry{}, at)
					must(t, err)
					return run
				}
				endRun := func(run Run) {
					t.Helper()
					ended, err := endTestRun(ctx, tx, run.Ref)
					if err != nil || !ended {
						t.Fatalf("end run of %s: ended = %t, err = %v", run.Ref.Task(), ended, err)
					}
				}
				runs := [2]Run{startRun(0, tester, planGivenAt), startRun(1, tester, planGivenAt.Add(time.Second))}
				endRun(runs[tc.ended])

				starts := [3]struct {
					name, task string
					claim      claim.Token
					id         int64
				}{
					{task: tasks[0].Task, claim: tester},
					{task: tasks[1].Task, claim: tester},
					{name: "unnamed legacy row"},
				}
				live := 1 - tc.ended
				starts[tc.ended].name, starts[live].name = "ended task", "open task"
				for i, start := range starts {
					row, err := NewOutboxRow(issue.Key, SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleTester,
						Claim: start.claim, PlanTask: start.task, Task: "Test the change.", Generation: issue.Generation,
						Phase: phase.Testing, NeedsSlot: true}, planGivenAt)
					must(t, err)
					starts[i].id, err = records.EnqueueID(ctx, tx, row)
					must(t, err)
				}
				check := func(matchingRun bool) {
					t.Helper()
					owed, err := records.OwedStarts(ctx, tx, issue.Project)
					must(t, err)
					if len(owed) != len(starts) {
						t.Fatalf("OwedStarts returned %d rows, want all %d queued rows", len(owed), len(starts))
					}
					for i, start := range starts {
						got := owed[i]
						if got.ID != start.id || got.Claim != tester {
							t.Fatalf("%s: OwedStarts id/claim = %d/%s, want %d/%s", start.name, got.ID, got.Claim, start.id, tester)
						}
						if want := matchingRun && i != tc.ended && start.task != ""; got.Stands != want {
							t.Errorf("%s: OwedStarts Stands = %t, want %t", start.name, got.Stands, want)
						}
					}
				}
				check(true)

				// The phase, generation, role and plan task still match. Only the claim changed.
				endRun(runs[live])
				startRun(live, tester+"-2", planGivenAt.Add(2*time.Second))
				check(false)
			})
		})
	}
}

// An old row with no task and no entry still stands where its claim's history proves whose work it
// is: the claim ran the steps of task b alone, and b's run is open, so the row is b's (the daemon's
// boundUnnamedTask binds it to b). The proof is the claim's history, not its open run: once the
// same claim has also run task a, though that run ended, the row's task is unprovable and it stands
// for neither.
func TestOwedStartsStandsAnUnnamedRowOfTheClaimsOneTask(t *testing.T) {
	ctx, st, records := t.Context(), migratedStore(t), NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		issue := issueFixture(planIssue)
		must(t, records.PutStanding(ctx, tx, issue, PhaseCopy{Phase: phase.Testing}))
		const tester claim.Token = "legion-legion-legion-208-tester"
		place := TaskPlace{Kind: PlaceStep, Position: 1}
		v, _, _ := ownersPlan(issue.Key, issue.Generation, 1, planOwner, planGivenAt)
		tasks, steps := make([]PlanTask, 2), make([]PlanStep, 2)
		for i, task := range [2]string{"a", "b"} {
			tasks[i] = PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: task,
				PlanVersion: 1, BlockText: task, State: TaskRunning, Place: place}
			steps[i] = PlanStep{Issue: issue.Key, Generation: issue.Generation, Task: task,
				Position: place.Position, Role: string(claim.RoleTester), Type: "testing"}
		}
		putPlan(t, tx, v, tasks, steps)
		_, err := startTestRun(ctx, tx, tasks[1].ID, place, tester, string(claim.RoleTester), RunEntry{}, planGivenAt)
		must(t, err)
		row, err := NewOutboxRow(issue.Key, SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleTester,
			Task: "Test the change.", Generation: issue.Generation, Phase: phase.Testing, NeedsSlot: true}, planGivenAt)
		must(t, err)
		id, err := records.EnqueueID(ctx, tx, row)
		must(t, err)
		stands := func() bool {
			t.Helper()
			owed, err := records.OwedStarts(ctx, tx, issue.Project)
			must(t, err)
			if len(owed) != 1 || owed[0].ID != id || owed[0].Claim != tester {
				t.Fatalf("OwedStarts = %+v, want the one queued row %d of %s", owed, id, tester)
			}
			return owed[0].Stands
		}
		if !stands() {
			t.Errorf("the unnamed row of a claim that ran only task b stands for no task; want it to stand for b, whose run is open")
		}

		ranA, err := startTestRun(ctx, tx, tasks[0].ID, place, tester, string(claim.RoleTester), RunEntry{}, planGivenAt.Add(time.Second))
		must(t, err)
		if ended, err := endTestRun(ctx, tx, ranA.Ref); err != nil || !ended {
			t.Fatalf("end the run of task a: ended = %t, err = %v", ended, err)
		}
		if stands() {
			t.Errorf("the unnamed row stands after its claim also ran task a, whose run ended; want it to stand for neither task")
		}
	})
}
