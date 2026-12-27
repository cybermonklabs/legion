package api

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func (f *pullFeed) planTaskOf(task string) record.PlanTask {
	f.t.Helper()
	var found record.PlanTask
	if err := store.TransactWith(f.t.Context(), f.h.store.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := record.NewStore().Plan(ctx, tx, feedIssue, 1)
		if err != nil || stored == nil {
			return err
		}
		found, _ = stored.TaskOf(task)
		return nil
	}); err != nil {
		f.t.Fatal(err)
	}
	return found
}

func (f *pullFeed) taskStarts(task string) int {
	f.t.Helper()
	var n int
	if err := f.h.store.Pool().QueryRow(f.t.Context(), `select count(*) from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'planTask' = $2`, feedIssue, task).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func (f *pullFeed) openRunAt(task, kind string) record.Run {
	f.t.Helper()
	var open record.Run
	commitSeed(f.t, f.h, feedIssue, func(ctx context.Context, tx pgx.Tx) error {
		runs, err := record.NewStore().OpenRuns(ctx, tx, []string{feedIssue})
		for _, run := range runs {
			if run.Ref.Task().String() == task && run.Ref.Kind() == kind {
				open = run
			}
		}
		return err
	})
	return open
}

func TestALegacyCheckerStartsOnItsInputsPassedReportWhileAnOrdinaryDependentWaitsForTheMerge(t *testing.T) {
	t.Parallel()
	f := newPullFeedOn(t)
	f.h.recordIssue(record.Issue{Key: feedIssue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: feedIssue,
		Project: testProject, Title: feedIssue, Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	seedPlan(t, f.h, feedIssue, []record.PlanTask{
		{Task: "a", BlockText: "Task a.", Merges: true, State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
		{Task: "c", BlockText: "Task c.", Needs: []string{"a"}, DoesNotMerge: true, State: record.TaskWaiting},
		{Task: "d", BlockText: "Task d.", Needs: []string{"a"}, DoesNotMerge: true, State: record.TaskWaiting},
	}, []record.PlanStep{
		{Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-a"},
		{Task: "c", Position: 1, Role: "tester", Type: "testing", Agent: "tester-c"},
		{Task: "d", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-d"},
	})
	implementer := newLiveClaim(t, f.h, feedIssue, claim.RoleImplementer)
	run := f.openRun(implementer, "a", record.TaskPlace{Kind: record.PlaceStep, Position: 1}, claim.RoleImplementer)
	f.prepare(implementer, run, headSHA, 1)
	f.feed(dispatchPull(42, headSHA, record.PullRequestOpen, false))
	if status, reason := f.report(implementer.token); status != report.Applied {
		t.Fatalf("a's implementer report answered %q (%q), want applied", status, reason)
	}
	f.settle()
	a, c, d := f.planTaskOf("a"), f.planTaskOf("c"), f.planTaskOf("d")
	if a.State == record.TaskDone || a.PassedHead != headSHA {
		t.Fatalf("after its passing report a is %s at %+v with passed head %q; want it not done, passed at %s", a.State, a.Place, a.PassedHead, headSHA)
	}
	if starts := f.taskStarts("c"); starts != 1 || c.State != record.TaskRunning || c.JoinedInputs["a"] != headSHA {
		t.Errorf("before a's merge the checker c was launched %d times and is %s joined to %v; want one launch, running, joined to a at %s",
			starts, c.State, c.JoinedInputs, headSHA)
	}
	if starts := f.taskStarts("d"); starts != 0 || d.State != record.TaskWaiting {
		t.Errorf("before a's merge the ordinary dependent d was launched %d times and is %s; want no launch, waiting", starts, d.State)
	}
	retro := f.openRunAt("a", record.PlaceRetro)
	retroist := claimInTurn(t, f.h, feedIssue, claim.RoleImplementer, retro.Claim, phase.Retro, retro.Entry.Entry)
	rating, why := 4, "The plan fit the work."
	f.prepareAs(retroist, retro, report.Facts{Summary: "retro", Commit: headSHA, Rating: &rating, RatingReason: &why}, 2)
	if status, reason := f.report(retroist.token); status != report.Applied {
		t.Fatalf("a's retro report answered %q (%q), want applied", status, reason)
	}
	f.feed(dispatchPull(42, headSHA, record.PullRequestMerged, true))
	f.settle()
	a, d = f.planTaskOf("a"), f.planTaskOf("d")
	if starts := f.taskStarts("d"); starts != 1 || d.State != record.TaskRunning {
		t.Errorf("after a's merge (a %s at %+v) the ordinary dependent d was launched %d times and is %s; want one launch, running",
			a.State, a.Place, starts, d.State)
	}
	if starts := f.taskStarts("c"); starts != 1 {
		t.Errorf("after a's merge the checker c was launched %d times in all, want one", starts)
	}
}
