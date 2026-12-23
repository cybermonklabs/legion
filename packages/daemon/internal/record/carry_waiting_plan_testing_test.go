package record

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// A hand-over that carries its run reopens the report of a role the plan defines whose step is of
// the type testing and waits on Dispatch's check states, as it reopens the tester's: task a's
// checker, at its step 2 of the type testing, reads no report, no serial and no tested head in the
// new generation. Task b's checker, the same report at a step of the type review, is carried as it
// was, since only a step of the type testing waits on the check states.
func TestACarriedPlanReopensAPlanTestingStepsReportThatWaitsOnCheckStates(t *testing.T) {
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
			{Issue: planIssue, Generation: gen, Task: "b", PlanVersion: 1, BlockText: "Do b.", State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 2}},
		}
		steps := []PlanStep{
			{Issue: planIssue, Generation: gen, Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation},
			{Issue: planIssue, Generation: gen, Task: "a", Position: 2, Role: "checker", Type: plan.TypeTesting},
			{Issue: planIssue, Generation: gen, Task: "b", Position: 1, Role: "implementer", Type: plan.TypeImplementation},
			{Issue: planIssue, Generation: gen, Task: "b", Position: 2, Role: "checker", Type: plan.TypeReview},
		}
		putPlan(t, tx, v, tasks, steps)
		for _, task := range []string{"a", "b"} {
			must(t, NewStore().PutPhase(ctx, tx, PhaseRow{Issue: planIssue, Role: "checker", Claim: claim.Token("tok-" + task), HandoffCommit: "h" + task,
				HandoffRecord: "rec-" + task, HandoffVersion: 1, HandoffSession: "s-" + task, StatesSerial: &serial, Summary: "checks ran",
				CompletedAt: planGivenAt, TestedHead: "h" + task, StepTask: task, StepPlace: 2}))
		}
		must(t, NewStore().CarryPlan(ctx, tx, planIssue, gen, gen+1, true))

		rows, err := NewStore().Phases(ctx, tx, planIssue)
		must(t, err)
		byTask := map[string]PhaseRow{}
		for _, row := range rows {
			if row.Role == "checker" {
				byTask[row.StepTask] = row
			}
		}
		if a := byTask["a"]; a.HandoffRecord != "" || a.HandoffCommit != "" || a.Completed() || a.StatesSerial != nil || a.TestedHead != "" || a.Summary != "" {
			t.Fatalf("task a's waiting checker row at its testing step after the carry = %+v, want it reopened: no report, serial or tested head", a)
		}
		if b := byTask["b"]; b.HandoffRecord != "rec-b" || !b.Completed() || b.StatesSerial == nil || *b.StatesSerial != serial || b.TestedHead != "hb" {
			t.Fatalf("task b's checker row at its review step after the carry = %+v, want it as it was", b)
		}
	})
}
