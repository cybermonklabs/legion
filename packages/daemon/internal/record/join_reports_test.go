package record

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// joinedPlan is an explicitly stored joined default plan of issue at generation, with no planner:
// one task default whose steps are `implementer tester+reviewer acceptance:owner`, running at its
// tester's step 2, the first step of the join. This release's new default plans are serial.
func joinedPlan(issue string, generation uint64) (PlanVersion, []PlanTask, []PlanStep) {
	v := PlanVersion{Issue: issue, Generation: generation, Version: 0, Source: PlanSourceDefault, GivenAt: planGivenAt}
	tasks := []PlanTask{{Issue: issue, Generation: generation, Task: plan.DefaultTask, BlockText: "The project's default steps.",
		StepsByDefault: true, State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 2}}}
	steps := []PlanStep{
		{Issue: issue, Generation: generation, Task: plan.DefaultTask, Position: 1, Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer"},
		{Issue: issue, Generation: generation, Task: plan.DefaultTask, Position: 2, Role: "tester", Type: plan.TypeTesting, Agent: "tester"},
		{Issue: issue, Generation: generation, Task: plan.DefaultTask, Position: 3, Role: "reviewer", Type: plan.TypeReview, Agent: "reviewer", Together: true},
		{Issue: issue, Generation: generation, Task: plan.DefaultTask, Position: 4, Role: "acceptance", Type: plan.TypeReview, AgentKey: "owner"},
	}
	return v, tasks, steps
}

// A task that stands at a join runs each step of it: an issue in testing at `tester+reviewer`
// reads two running steps, the tester's and the reviewer's, each at the join's place and phase
// with its own role, agent and place (RunningStep.At: 2 for the tester and 3 for the reviewer).
// ReportJoinedStep takes the report of one of them, so that step runs no longer and the other
// still does, keeps a place taken twice once, and keeps the earliest step a
// failed report named as the one the task returns to. RetractJoinedReport takes a report back,
// after which that step runs again with the caller's retained return target. A carry that carries
// its run copies what the task kept, and one that does not copies none of it. A move and a stop of
// the task each clear it. A place below 1, a step to return to below 0, a task that does not run
// and a task the plan does not hold are refused by each writer.
//
// The fault it catches is a read of an issue's running steps that gives a task one step whatever
// its plan joins, under which the reviewer of a stored tester+reviewer join is no running step in
// testing, and a report that is not kept, under which the join moves on its first report.
func TestAJoinKeepsEachReportUntilItsTaskMoves(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	records := NewStore()
	issue := issueFixture(planIssue)
	issue.Phase, issue.Generation = phase.Testing, 1
	v, tasks, steps := joinedPlan(planIssue, 1)
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutIssue(ctx, tx, issue))
		putPlan(t, tx, v, tasks, steps)
	})
	at, reviewerAt := TaskPlace{Kind: PlaceStep, Position: 2}, TaskPlace{Kind: PlaceStep, Position: 3}
	tester := RunningStep{Task: plan.DefaultTask, Place: at, At: at, Role: claim.RoleTester, Phase: phase.Testing, Agent: "tester", RunsAsAgent: "tester"}
	reviewer := RunningStep{Task: plan.DefaultTask, Place: at, At: reviewerAt, Role: claim.RoleReviewer, Phase: phase.Testing, Agent: "reviewer", RunsAsAgent: "reviewer"}
	stands := func(tx pgx.Tx, when string, running []RunningStep, reported []int, returnTo int) {
		t.Helper()
		read, err := records.Issue(ctx, tx, planIssue)
		must(t, err)
		if read == nil {
			t.Fatalf("%s, %s reads back as no record", when, planIssue)
		}
		if !reflect.DeepEqual(read.Running, running) {
			t.Fatalf("%s, %s reads the running steps %+v, want %+v", when, planIssue, read.Running, running)
		}
		task := readPlan(t, tx, planIssue, 1).Tasks[0]
		if !slices.Equal(task.JoinReported, reported) || task.JoinReturnTo != returnTo {
			t.Fatalf("%s, the task keeps the reports of %v and returns to %d, want %v and %d", when, task.JoinReported, task.JoinReturnTo, reported, returnTo)
		}
	}
	report := func(tx pgx.Tx, place, returnTo int) {
		t.Helper()
		must(t, records.ReportJoinedStep(ctx, tx, planIssue, 1, plan.DefaultTask, place, returnTo))
	}
	retract := func(tx pgx.Tx, place, returnTo int) {
		t.Helper()
		must(t, records.RetractJoinedReport(ctx, tx, planIssue, 1, plan.DefaultTask, place, returnTo))
	}

	inTx(t, st, func(tx pgx.Tx) {
		stands(tx, "before any report", []RunningStep{tester, reviewer}, nil, 0)
		if read, _ := records.Issue(ctx, tx, planIssue); !read.RunsAt(phase.Testing, claim.RoleReviewer) || !read.ReviewOpen() || read.RunsAt(phase.Reviewing, claim.RoleReviewer) {
			t.Fatalf("%s at the join reads %+v, want its reviewer's step running at testing", planIssue, read.Running)
		}
		report(tx, 2, 0)
		stands(tx, "after the tester's pass", []RunningStep{reviewer}, []int{2}, 0)
		report(tx, 2, 2)
		stands(tx, "after the tester's fail naming step 2", []RunningStep{reviewer}, []int{2}, 2)
		report(tx, 3, 1)
		stands(tx, "after the reviewer's report naming step 1", nil, []int{2, 3}, 1)
		report(tx, 3, 3)
		stands(tx, "after a report naming the later step 3", nil, []int{2, 3}, 1)
		retract(tx, 2, 1)
		stands(tx, "after the tester's report is taken back", []RunningStep{tester}, []int{3}, 1)

		must(t, records.CarryPlan(ctx, tx, planIssue, 1, 2, true))
		must(t, records.CarryPlan(ctx, tx, planIssue, 1, 3, false))
		if carried := readPlan(t, tx, planIssue, 2).Tasks[0]; !slices.Equal(carried.JoinReported, []int{3}) || carried.JoinReturnTo != 1 {
			t.Fatalf("the task a carry carried with its run keeps %v and %d, want the report of step 3 and step 1 to return to", carried.JoinReported, carried.JoinReturnTo)
		}
		if fresh := readPlan(t, tx, planIssue, 3).Tasks[0]; fresh.JoinReported != nil || fresh.JoinReturnTo != 0 {
			t.Fatalf("the task a carry copied with no run keeps %v and %d, want none", fresh.JoinReported, fresh.JoinReturnTo)
		}
		retract(tx, 3, 0)
		stands(tx, "after the stale return target is discarded", []RunningStep{tester, reviewer}, nil, 0)

		must(t, records.MoveTask(ctx, tx, planIssue, 1, plan.DefaultTask, TaskPlace{Kind: PlaceStep, Position: 1}, TaskRunning))
		if moved := readPlan(t, tx, planIssue, 1).Tasks[0]; moved.JoinReported != nil || moved.JoinReturnTo != 0 {
			t.Fatalf("the task after its move keeps %v and %d, want none: a move ends the join's reports", moved.JoinReported, moved.JoinReturnTo)
		}
		must(t, records.MoveTask(ctx, tx, planIssue, 1, plan.DefaultTask, at, TaskRunning))
		report(tx, 3, 1)
		must(t, records.StopTask(ctx, tx, planIssue, 1, plan.DefaultTask, "its owner stopped it"))
		if stopped := readPlan(t, tx, planIssue, 1).Tasks[0]; stopped.JoinReported != nil || stopped.JoinReturnTo != 0 {
			t.Fatalf("the task after its stop keeps %v and %d, want none: a stop ends the join's reports", stopped.JoinReported, stopped.JoinReturnTo)
		}

		writers := []struct {
			name  string
			write func(task string, place, returnTo int) error
		}{
			{"ReportJoinedStep", func(task string, place, returnTo int) error {
				return records.ReportJoinedStep(ctx, tx, planIssue, 1, task, place, returnTo)
			}},
			{"RetractJoinedReport", func(task string, place, returnTo int) error {
				return records.RetractJoinedReport(ctx, tx, planIssue, 1, task, place, returnTo)
			}},
		}
		for _, writer := range writers {
			for _, refused := range []struct {
				task            string
				place, returnTo int
				want            string
			}{
				{plan.DefaultTask, 0, 0, "names no step of a task"},
				{plan.DefaultTask, 2, -1, "names no step of a task"},
				{plan.DefaultTask, 2, 0, "the plan holds no such task that is running"},
				{"b", 2, 0, "the plan holds no such task that is running"},
			} {
				if err := writer.write(refused.task, refused.place, refused.returnTo); err == nil || !strings.Contains(err.Error(), refused.want) {
					t.Fatalf("%s(%s, step %d, returning to %d) = %v, want a refusal saying %q", writer.name, refused.task, refused.place, refused.returnTo, err, refused.want)
				}
			}
		}
	})
}
