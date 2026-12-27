package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

var (
	passedAt = strings.Repeat("e", 40)
	otherAt  = strings.Repeat("f", 40)
)

func passedMergingTask(task, head string) record.PlanTask {
	t := mergingTask(task)
	t.PassedHead = head
	return t
}

func (f *pullFeed) restarted() workflowcore.Events {
	adapter := workflowcore.New(record.NewStore(), f.engine)
	return workflowcore.NewEvents(workflowcore.Runner(nil, adapter).WithClock(f.engine), adapter)
}

func (f *pullFeed) feedWith(events workflowcore.Events, pulls ...record.DispatchPull) {
	f.t.Helper()
	if err := store.TransactScoped(f.t.Context(), f.h.store.Pool(), "feed Dispatch's pull requests", treelock.ForIssues(feedIssue),
		func(ctx context.Context, tx pgx.Tx) error {
			return events.DispatchPullRequests(ctx, tx, feedIssue, pulls, time.Now().UTC())
		}); err != nil {
		f.t.Fatalf("feed %+v: %v", pulls, err)
	}
}

func (f *pullFeed) takes(task string) int {
	f.t.Helper()
	var n int
	if err := f.h.store.Pool().QueryRow(f.t.Context(), `select count(*) from core_events e
		cross join lateral jsonb_array_elements(nullif(e.effects, 'null'::jsonb)) x(effect)
		where e.subject = $1 and x.effect #>> '{Workflow,Kind}' = 'take_merge' and x.effect #>> '{Workflow,Step,Task}' = $2`,
		feedIssue, task).Scan(&n); err != nil {
		f.t.Fatal(err)
	}
	return n
}

func (f *pullFeed) issueMerge() record.Merge {
	f.t.Helper()
	var merge record.Merge
	if err := store.TransactWith(f.t.Context(), f.h.store.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := record.NewStore().Issue(ctx, tx, feedIssue)
		if issue != nil {
			merge = issue.Merge
		}
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	return merge
}

func (f *pullFeed) storedPull(number int) record.PullRequest {
	f.t.Helper()
	var pr record.PullRequest
	if err := store.TransactWith(f.t.Context(), f.h.store.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := record.DispatchPullRequestRows(ctx, tx, feedIssue)
		for _, row := range rows {
			if row.Number == number {
				pr = row
			}
		}
		return err
	}); err != nil {
		f.t.Fatal(err)
	}
	return pr
}

func (f *pullFeed) requireTakes(task string, want int) {
	f.t.Helper()
	got, state := f.takes(task), f.taskState(task)
	if got != want || (want == 0) != (state == record.TaskRunning) {
		f.t.Fatalf("task %s took its merge %d times and is %s, want %d takes and it running exactly when none", task, got, state, want)
	}
}

func onlyHeld(f *pullFeed) {
	f.t.Helper()
	f.requireTakes("m", 0)
	if merge := f.issueMerge(); merge.Merged() {
		f.t.Fatalf("the issue records the merge %+v, want none", merge)
	}
}

func TestATaskAtItsMergeTakesOnlyAProtectedMergeOfItsPassedHeadOnce(t *testing.T) {
	t.Parallel()
	intermediate := dispatchPull(42, passedAt, record.PullRequestMerged, false)
	intermediate.Base = "release"
	unknownBase := dispatchPull(42, passedAt, record.PullRequestMerged, false)
	unknownBase.Base = ""
	for _, tc := range []struct {
		name  string
		pull  record.DispatchPull
		takes bool
	}{
		{name: "merged and protected at its passed head", pull: dispatchPull(42, passedAt, record.PullRequestMerged, true), takes: true},
		{name: "merged and not protected", pull: dispatchPull(42, passedAt, record.PullRequestMerged, false)},
		{name: "merged into another base, not protected", pull: intermediate},
		{name: "merged with no base, not protected", pull: unknownBase},
		{name: "merged and protected at another head", pull: dispatchPull(42, otherAt, record.PullRequestMerged, true)},
		{name: "still open at its passed head", pull: dispatchPull(42, passedAt, record.PullRequestOpen, false)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newPlannedFeed(t, []record.PlanTask{passedMergingTask("m", passedAt)}, implementedAndTested("m"))
			f.feed(tc.pull)
			f.feed(tc.pull)
			f.settle()
			if !tc.takes {
				onlyHeld(f)
				return
			}
			f.requireTakes("m", 1)
			if merge := f.issueMerge(); merge.Number != 42 || !strings.EqualFold(merge.Head, passedAt) {
				t.Fatalf("the issue records the merge %+v, want #42 at %s", merge, passedAt)
			}
		})
	}
}

func TestATakenMergeStillOpensTheProductionCheckOnce(t *testing.T) {
	t.Parallel()
	f := seedPlannedFeed(newPullFeedWith(t, workflow.Config{Project: testProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), ProductionCheckRole: claim.RoleTester}),
		[]record.PlanTask{passedMergingTask("m", passedAt)}, implementedAndTested("m"))
	merged := dispatchPull(42, passedAt, record.PullRequestMerged, true)
	f.feed(merged)
	f.feed(merged)
	f.settle()
	f.requireTakes("m", 1)
	var checks []record.ProductionCheck
	if err := store.TransactWith(t.Context(), f.h.store.Pool(), pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		checks, err = record.NewStore().ProductionChecksOfIssue(ctx, tx, feedIssue)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(checks) != 1 {
		t.Fatalf("the taken merge opened %d production checks, want one: %+v", len(checks), checks)
	}
}

func TestTasksAtDistinctHeadsEachTakeOnlyTheirOwnPullsMerge(t *testing.T) {
	t.Parallel()
	f := newPlannedFeed(t, []record.PlanTask{passedMergingTask("a", passedAt), passedMergingTask("b", otherAt)}, implementedAndTested("a", "b"))
	f.feed(dispatchPull(42, passedAt, record.PullRequestMerged, true))
	f.requireTakes("a", 1)
	f.requireTakes("b", 0)
	f.feed(dispatchPull(42, passedAt, record.PullRequestMerged, true), dispatchPull(43, otherAt, record.PullRequestMerged, true))
	f.requireTakes("a", 1)
	f.requireTakes("b", 1)
}

func TestAMergedUnprotectedPullHoldsItsTaskVisiblyUntilAProtectedMergeOfTheSameHead(t *testing.T) {
	t.Parallel()
	f := newPlannedFeed(t, []record.PlanTask{passedMergingTask("m", passedAt)}, implementedAndTested("m"))
	unprotected := dispatchPull(42, passedAt, record.PullRequestMerged, false)
	f.feed(unprotected)
	f.feed(unprotected)
	onlyHeld(f)
	if told := f.noticesOf("as merged, not protected"); told != 1 {
		t.Fatalf("the architect was told %d times that #42 is merged, not protected, want once", told)
	}
	if pr := f.storedPull(42); pr.State != record.PullRequestMerged || pr.DispatchProtected == nil || *pr.DispatchProtected {
		t.Fatalf("the record holds #42 as %+v, want its real state: merged, not protected", pr)
	}
	f.feed(unprotected, dispatchPull(43, otherAt, record.PullRequestMerged, true))
	onlyHeld(f)
	f.feed(dispatchPull(42, passedAt, record.PullRequestMerged, true), dispatchPull(43, otherAt, record.PullRequestMerged, true))
	f.requireTakes("m", 1)
}

func TestAMergeThatLandedWhileTheDaemonWasDownIsTakenOnceAtTheFirstReadAfterTheRestart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		pull  record.DispatchPull
		takes bool
	}{
		{name: "merged and protected at the passed head", pull: dispatchPull(42, passedAt, record.PullRequestMerged, true), takes: true},
		{name: "merged and not protected", pull: dispatchPull(42, passedAt, record.PullRequestMerged, false)},
		{name: "merged and protected at another head", pull: dispatchPull(42, otherAt, record.PullRequestMerged, true)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newPlannedFeed(t, []record.PlanTask{passedMergingTask("m", passedAt)}, implementedAndTested("m"))
			f.feed(dispatchPull(42, passedAt, record.PullRequestOpen, false))
			onlyHeld(f)
			booted := f.restarted()
			f.feedWith(booted, tc.pull)
			f.feedWith(booted, tc.pull)
			if !tc.takes {
				onlyHeld(f)
				return
			}
			f.requireTakes("m", 1)
		})
	}
}

func TestAPullThatLeavesTheSnapshotKeepsItsRowAndMovesNothing(t *testing.T) {
	t.Parallel()
	t.Run("a task at its merge", func(t *testing.T) {
		t.Parallel()
		f := newPlannedFeed(t, []record.PlanTask{passedMergingTask("m", passedAt)}, implementedAndTested("m"))
		f.feed(dispatchPull(42, passedAt, record.PullRequestOpen, false))
		f.feed(dispatchPull(43, otherAt, record.PullRequestOpen, false))
		f.settle()
		onlyHeld(f)
		if pr := f.storedPull(42); pr.State != record.PullRequestOpen || !strings.EqualFold(pr.HeadSHA, passedAt) {
			t.Fatalf("#42 left the snapshot and its row reads %+v, want it kept open at %s", pr, passedAt)
		}
	})
	t.Run("an implementer's step its pull ended", func(t *testing.T) {
		t.Parallel()
		f, implementer := newPullFeed(t, headSHA)
		f.feed(dispatchPull(42, headSHA, record.PullRequestOpen, false))
		f.report(implementer)
		f.feed(dispatchPull(43, otherAt, record.PullRequestOpen, false))
		f.settle()
		if at, testers := issuePhaseOf(t, f.h, feedIssue), f.starts("tester"); at != "testing" || testers != 1 {
			t.Fatalf("after #42 left the snapshot %s is in %s with %d tester starts, want testing with one", feedIssue, at, testers)
		}
	})
	t.Run("an implementer's step no pull ended", func(t *testing.T) {
		t.Parallel()
		f, implementer := newPullFeed(t, headSHA)
		f.feed(dispatchPull(42, otherAt, record.PullRequestOpen, false))
		f.report(implementer)
		f.feed(dispatchPull(43, otherAt, record.PullRequestOpen, false))
		f.settle()
		if at, testers := issuePhaseOf(t, f.h, feedIssue), f.starts("tester"); at != "implementing" || testers != 0 {
			t.Fatalf("after #42 left the snapshot %s is in %s with %d tester starts, want implementing with none", feedIssue, at, testers)
		}
	})
}
