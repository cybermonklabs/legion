package record_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// Requiring a StepRef for a task operation would refuse these tasks before their first run.
// The first counted start must issue attempt 1, not a pre-run sentinel or attempt 0.
func TestTaskOpsWorkBeforeAnyRunAndFirstStartIssuesAStepRef(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := record.NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		ctx := t.Context()
		issue := issueFixture(planIssue)
		must(t, records.PutIssue(ctx, tx, issue))
		version, tasks, steps := ownersPlan(issue.Key, issue.Generation, 1, planOwner, planGivenAt)
		tasks[0].State = record.TaskRunning
		tasks = append(tasks, record.PlanTask{Issue: issue.Key, Generation: issue.Generation, Task: "b", PlanVersion: 1,
			BlockText: "A task stopped before its first run.", State: record.TaskWaiting})
		putPlan(t, tx, version, tasks, steps)
		branch, err := records.AssignTaskBranch(ctx, tx, issue.Key, issue.Generation, "a")
		must(t, err)
		a, err := recordtest.TaskOf(ctx, tx, records, issue.Key, issue.Generation, "a")
		must(t, err)
		b, err := recordtest.TaskOf(ctx, tx, records, issue.Key, issue.Generation, "b")
		must(t, err)
		pr := record.PullRequest{Issue: issue.Key, Repo: issue.Repo, Number: 41, Branch: branch,
			HeadSHA: "head", State: record.PullRequestOpen, MergeState: record.MergeStateClean, Failing: []string{}}
		must(t, records.PutPullRequest(ctx, tx, pr))
		noRuns := func() {
			t.Helper()
			runs, err := records.Runs(ctx, tx, []string{issue.Key})
			must(t, err)
			if len(runs) != 0 {
				t.Fatalf("task operations before any run left %+v, want no runs", runs)
			}
		}
		noRuns()
		must(t, records.HoldTask(ctx, tx, a, record.HoldEscalated))
		if held := taskOf(t, tx, issue.Key, issue.Generation, "a"); held.State != record.TaskHeld || held.Place.Started() {
			t.Fatalf("the pre-run hold reads %+v, want held at no act", held)
		}
		must(t, records.ReleaseTask(ctx, tx, a))
		if released := taskOf(t, tx, issue.Key, issue.Generation, "a"); released.State != record.TaskRunning || released.Place.Started() || released.HoldReason != "" {
			t.Fatalf("the pre-run release reads %+v, want running at no act with no hold reason", released)
		}
		if got, err := records.PullRequestOfTask(ctx, tx, a); err != nil || got == nil || got.Number != pr.Number {
			t.Fatalf("PullRequestOfTask before a run = %+v, %v; want #%d", got, err, pr.Number)
		}
		if got, err := records.PullRequestRowOfTask(ctx, tx, a); err != nil || got == nil || got.Number != pr.Number {
			t.Fatalf("PullRequestRowOfTask before a run = %+v, %v; want #%d", got, err, pr.Number)
		}
		must(t, records.StopTask(ctx, tx, b, "stopped before its first run"))
		if stopped := taskOf(t, tx, issue.Key, issue.Generation, "b"); stopped.State != record.TaskStopped || stopped.Place.Started() {
			t.Fatalf("the pre-run stop reads %+v, want stopped at no act", stopped)
		}
		noRuns()

		place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
		at := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
		started, err := records.StartRun(ctx, tx, a, place, record.RunStart{Claim: "legion-legion-legion-208-implementer", StartedAt: at,
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: "first-run", Task: ref.Task().String(), Kind: ref.Kind(), Step: ref.Position(), Generation: ref.Generation(), StartedAt: &at}
			}})
		must(t, err)
		ref := started.Ref
		if ref == (record.StepRef{}) || ref.Task() != a || ref.Starts() != 1 {
			t.Fatalf("the first start issued %+v, want a non-zero reference to attempt 1 of %+v", ref, a)
		}
		if got, found, err := records.Run(ctx, tx, ref); err != nil || !found || got.Ref != ref || got.Mark != record.RunOpen {
			t.Fatalf("Run of the first reference = %+v, %t, %v; want its open run", got, found, err)
		}
		if got, err := records.PullRequestOfRun(ctx, tx, ref); err != nil || got == nil || got.Number != pr.Number {
			t.Fatalf("PullRequestOfRun of the first reference = %+v, %v; want #%d", got, err, pr.Number)
		}
		if got, err := records.PullRequestRowOfRun(ctx, tx, ref); err != nil || got == nil || got.Number != pr.Number {
			t.Fatalf("PullRequestRowOfRun of the first reference = %+v, %v; want #%d", got, err, pr.Number)
		}
		if got, ended, err := records.EndRun(ctx, tx, ref); err != nil || !ended || got.Ref != ref || got.Mark != record.RunEnded {
			t.Fatalf("EndRun of the first reference = %+v, %t, %v; want that run ended", got, ended, err)
		}
	})
}

// Treating Starts() == 0 as a zero reference would reject this real boot-opened run.
func TestAttemptZeroBootOpenedRunIsAValidStepRef(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := record.NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		ctx := t.Context()
		issue := issueFixture(planIssue)
		must(t, records.PutIssue(ctx, tx, issue))
		putLine(t, tx, issue, "a", claim.RoleImplementer)
		task, err := recordtest.TaskOf(ctx, tx, records, issue.Key, issue.Generation, "a")
		must(t, err)
		branch, err := records.AssignTaskBranch(ctx, tx, issue.Key, issue.Generation, task.String())
		must(t, err)
		pr := record.PullRequest{Issue: issue.Key, Repo: issue.Repo, Number: 42, Branch: branch,
			HeadSHA: "head", State: record.PullRequestOpen, MergeState: record.MergeStateClean, Failing: []string{}}
		must(t, records.PutPullRequest(ctx, tx, pr))
		place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
		if _, found, err := records.LatestRun(ctx, tx, issue.Key, place.StepPlace(task.String())); err != nil || found {
			t.Fatalf("the place before boot-open has a run = %t, %v; want none", found, err)
		}
		opened, err := records.OpenUncountedStep(ctx, tx, task, place, record.RunStart{Claim: "legion-legion-legion-208-implementer",
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: "boot-run", Task: ref.Task().String(), Kind: ref.Kind(), Step: ref.Position(), Generation: ref.Generation()}
			}})
		if err != nil || !opened {
			t.Fatalf("OpenUncountedStep = %t, %v; want a new run", opened, err)
		}
		run, found, err := records.LatestRun(ctx, tx, issue.Key, place.StepPlace(task.String()))
		if err != nil || !found || run.Ref == (record.StepRef{}) || run.Ref.Task() != task || run.Ref.Starts() != 0 {
			t.Fatalf("the boot-opened run = %+v, %t, %v; want a non-zero reference at attempt 0", run, found, err)
		}
		ref := run.Ref
		if got, found, err := records.Run(ctx, tx, ref); err != nil || !found || got.Ref != ref || got.Mark != record.RunOpen {
			t.Fatalf("Run of attempt 0 = %+v, %t, %v; want its open run", got, found, err)
		}
		if got, err := records.PullRequestOfRun(ctx, tx, ref); err != nil || got == nil || got.Number != pr.Number {
			t.Fatalf("PullRequestOfRun of attempt 0 = %+v, %v; want #%d", got, err, pr.Number)
		}
		if got, err := records.PullRequestRowOfRun(ctx, tx, ref); err != nil || got == nil || got.Number != pr.Number {
			t.Fatalf("PullRequestRowOfRun of attempt 0 = %+v, %v; want #%d", got, err, pr.Number)
		}
		must(t, records.GiveRunTask(ctx, tx, ref, "the boot run's task"))
		if got, found, err := records.Run(ctx, tx, ref); err != nil || !found || got.Entry.Given != "the boot run's task" {
			t.Fatalf("GiveRunTask of attempt 0 left %+v, %t, %v; want its given task", got.Entry, found, err)
		}
		if got, ended, err := records.EndRun(ctx, tx, ref); err != nil || !ended || got.Ref != ref || got.Mark != record.RunEnded {
			t.Fatalf("EndRun of attempt 0 = %+v, %t, %v; want that run ended", got, ended, err)
		}
	})
}
