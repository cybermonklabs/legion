package record

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// A hand-over that carries its run reopens the report of each tester that waits on Dispatch's check
// states where the carried plan runs its task at that tester's step: the row reads no report, no
// serial, no return step, no failed task and no tested head, so the new generation runs the step
// again and its report is owed again. A tester's row that a verdict decided, and a tester's row with
// a serial whose task stands at another step, are carried as they were.
//
// The fault it catches is a carry that keeps a waiting report (its control: the reopening statement
// left out of CarryPlan, which fails on task a's row).
func TestACarriedPlanReopensATestersReportThatWaitsOnCheckStates(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	serial := int64(3)
	issue := issueFixture(planIssue)
	gen := issue.Generation
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, NewStore(), issue))
		v := PlanVersion{Issue: planIssue, Generation: gen, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
		tasks := []PlanTask{
			{Issue: planIssue, Generation: gen, Task: "a", PlanVersion: 1, BlockText: "Do a.", State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 2}},
			{Issue: planIssue, Generation: gen, Task: "c", PlanVersion: 1, BlockText: "Do c.", State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 2}},
			{Issue: planIssue, Generation: gen, Task: "d", PlanVersion: 1, BlockText: "Do d.", State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 1}},
		}
		var steps []PlanStep
		for _, task := range tasks {
			steps = append(steps,
				PlanStep{Issue: planIssue, Generation: gen, Task: task.Task, Position: 1, Role: "implementer", Type: "implementation"},
				PlanStep{Issue: planIssue, Generation: gen, Task: task.Task, Position: 2, Role: "tester", Type: "test"})
		}
		putPlan(t, tx, v, tasks, steps)
		report := func(task string, serial *int64, verdict string) PhaseRow {
			return PhaseRow{Issue: planIssue, Role: claim.RoleTester, Claim: claim.Token("tok-" + task), HandoffCommit: "h" + task,
				HandoffRecord: "rec-" + task, HandoffVersion: 1, HandoffReport: `{"head":"h` + task + `"}`, HandoffSession: "s-" + task,
				StatesSerial: serial, Verdict: verdict, Summary: "tests pass", CompletedAt: planGivenAt, ReturnTo: 1,
				FailedTasks: []string{"x"}, TestedHead: "h" + task, StepTask: task, StepPlace: 2}
		}
		must(t, NewStore().PutPhase(ctx, tx, report("a", &serial, "")))
		must(t, NewStore().PutPhase(ctx, tx, report("c", nil, "pass")))
		must(t, NewStore().PutPhase(ctx, tx, report("d", &serial, "")))
		must(t, NewStore().CarryPlan(ctx, tx, planIssue, gen, gen+1, true))

		rows, err := NewStore().Phases(ctx, tx, planIssue)
		must(t, err)
		byTask := map[string]PhaseRow{}
		for _, row := range rows {
			if row.Role == claim.RoleTester {
				byTask[row.StepTask] = row
			}
		}
		a := byTask["a"]
		if a.HandoffRecord != "" || a.HandoffCommit != "" || a.Completed() || a.StatesSerial != nil || a.TestedHead != "" ||
			a.ReturnTo != 0 || len(a.FailedTasks) != 0 || a.Summary != "" {
			t.Fatalf("task a's waiting tester row after the carry = %+v, want it reopened: no report, serial, return step, failed task or tested head", a)
		}
		if c := byTask["c"]; c.HandoffRecord != "rec-c" || c.Verdict != "pass" || !c.Completed() {
			t.Fatalf("task c's tester row, decided by its verdict, after the carry = %+v, want it as it was", c)
		}
		if d := byTask["d"]; d.HandoffRecord != "rec-d" || d.StatesSerial == nil || *d.StatesSerial != serial || d.TestedHead != "hd" {
			t.Fatalf("task d's tester row, whose task stands at its implementer's step, after the carry = %+v, want it as it was", d)
		}
	})
}
