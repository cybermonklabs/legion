package record

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// putHeldPlan writes a plan of tasks at generation 3 of issue, each running at its second step
// with the steps implementer and reviewer, the first of them merging, and holds each task of held
// for reason (HoldTask), as the workflow holds a task at its end for its fix or its CI.
func putHeldPlan(t *testing.T, tx pgx.Tx, issue string, tasks []string, held map[string]HoldReason) {
	t.Helper()
	v := PlanVersion{Issue: issue, Generation: 3, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
	var rows []PlanTask
	var steps []PlanStep
	for i, task := range tasks {
		rows = append(rows, PlanTask{Issue: issue, Generation: 3, Task: task, PlanVersion: 1, BlockText: "Build " + task + ".",
			Merges: i == 0, State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 2}})
		steps = append(steps,
			PlanStep{Issue: issue, Generation: 3, Task: task, Position: 1, Role: "implementer", Type: "implementation"},
			PlanStep{Issue: issue, Generation: 3, Task: task, Position: 2, Role: "reviewer", Type: "review"})
	}
	putPlan(t, tx, v, rows, steps)
	for task, reason := range held {
		must(t, NewStore().HoldTask(context.Background(), tx, taskOf(t, tx, issue, 3, task).ID, reason))
	}
}

// What holds each task held at its end is read from the store, of the task the hold is on: for a
// fix hold, the check and the head of that task's fix that reads its job; for a CI hold, each
// check a CI job runs that has not passed at the head of that task's own open pull request, in
// the set's order, so a check that passed and one no CI job runs are not named.
//
// The controls name nothing, each for one reason the read finds nothing: a fix that ended, a
// generation with no plan rows, a pull request that is closed, a head with no set of checks held,
// and an issue held for its fix where its step keeps its slot, which the held list never gives
// the word, so nothing of it is read. An issue held for no end reads nothing either, and a pass
// with no such issue gets an empty map, never nil.
func TestWhatHoldsATasksEndIsReadFromTheStore(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	records := NewStore()
	const repo, head = "acme/widgets", fixHeadY
	held := func(key string, from phase.Phase, reason HoldReason) Issue {
		issue := issueFixture(key)
		issue.Phase, issue.Hold, issue.Status = phase.Held, &Hold{From: from, Reason: reason}, "needs_review"
		return issue
	}
	issues := []Issue{
		held("LEGION-80", phase.Retro, HoldForFix),
		held("LEGION-81", phase.Retro, HoldForCI),
		held("LEGION-82", phase.Retro, HoldForFix),
		held("LEGION-83", phase.Retro, HoldForFix),
		held("LEGION-84", phase.Retro, HoldForCI),
		held("LEGION-85", phase.Retro, HoldForCI),
		held("LEGION-86", phase.Reviewing, HoldForFix),
		held("LEGION-87", phase.Retro, HoldEscalated),
	}
	fixOf := func(key string) TaskFix {
		return TaskFix{Issue: key, Generation: 3, Task: "a", Fix: 1, State: FixReading, Check: fixCheck, Head: fixHeadX, Place: 1}
	}
	inTx(t, st, func(tx pgx.Tx) {
		for _, issue := range issues {
			must(t, records.PutStanding(ctx, tx, issue, PhaseCopy{Phase: issue.Phase, Hold: issue.Hold}))
		}
		// LEGION-80 and LEGION-86 each run a fix of their plan's task held for it that reads its
		// job; LEGION-82's fix ended; LEGION-83's generation has no plan rows, so no task names its
		// fix.
		for _, key := range []string{"LEGION-80", "LEGION-82", "LEGION-86"} {
			putHeldPlan(t, tx, key, []string{"a"}, map[string]HoldReason{"a": HoldForFix})
			must(t, records.PutFix(ctx, tx, fixOf(key)))
		}
		ended := fixOf("LEGION-82")
		ended.State, ended.Entry, ended.Result, ended.Way = FixEnded, 7, "passed", 1
		must(t, records.UpdateFix(ctx, tx, ended))
		must(t, records.PutFix(ctx, tx, fixOf("LEGION-83")))
		// LEGION-81's head holds a check whose job failed, one whose job runs, one that passed and
		// one no CI job runs; LEGION-84's pull request is closed; LEGION-85's head holds no set.
		for number, state := range map[int]PullRequestState{81: PullRequestOpen, 84: PullRequestClosed, 85: PullRequestOpen} {
			key := fmt.Sprint("LEGION-", number)
			putHeldPlan(t, tx, key, []string{"a"}, map[string]HoldReason{"a": HoldForCI})
			branch, err := records.AssignTaskBranch(ctx, tx, taskOf(t, tx, key, 3, "a").ID)
			must(t, err)
			must(t, records.PutPullRequest(ctx, tx, PullRequest{Issue: key, Task: "a", Repo: repo, Number: number, Branch: branch,
				HeadSHA: head, Generation: 3, State: state, Failing: []string{}}))
		}
		for _, key := range []string{"LEGION-81", "LEGION-84"} {
			_, err := records.PutCheckSet(ctx, tx, key, repo, head, []string{"k-failed", "k-passed", "k-unit", "k-running"}, 1)
			must(t, err)
			for i, state := range []HeldCheckState{
				{Check: "k-failed", State: "no", Reason: "fail", CICase: "failure"},
				{Check: "k-passed", State: "yes", CICase: "success"},
				{Check: "k-unit", State: "no", Reason: "fail"},
				{Check: "k-running", State: "no", Reason: "no_result", CICase: CINotCompleted},
			} {
				state.Issue, state.Repo, state.Head, state.Seq = key, repo, head, int64(i+2)
				_, err := records.PutCheckState(ctx, tx, state)
				must(t, err)
			}
		}
	})

	inTx(t, st, func(tx pgx.Tx) {
		got, err := EndHoldsOf(ctx, tx, records, issues, nil)
		must(t, err)
		want := map[string][]string{
			"LEGION-80": {fixCheck, fixHeadX},
			"LEGION-81": {"k-failed", "k-running"},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("EndHoldsOf = %v, want %v", got, want)
		}
		none, err := EndHoldsOf(ctx, tx, records, issues[len(issues)-1:], nil)
		must(t, err)
		if none == nil || len(none) != 0 {
			t.Fatalf("EndHoldsOf of an issue held for no end = %#v, want an empty map", none)
		}
	})
}

// On a plan of two tasks the end hold is read of the task the hold is on: task a held for its CI
// names its own failed check, not the passing head of task b, the task that merges, with and
// without the projection's merges supplied (EndHoldRead), since the issue's merge is task b's pull
// request; and once task b holds the issue for its CI in a's place, its passing head names nothing.
// The fix of the issue's task is the fix of the first task, in task id order, that holds one
// (TaskFixOf), whichever task the hold is on.
func TestEndHoldsReadTheHeldTasksFixAndPullRequest(t *testing.T) {
	st := migratedStore(t)
	ctx := context.Background()
	records := NewStore()
	issue := issueFixture("LEGION-88")
	issue.Phase, issue.Hold = phase.Held, &Hold{From: phase.Retro, Reason: HoldForCI}
	v := PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor,
		Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutStanding(ctx, tx, issue, PhaseCopy{Phase: issue.Phase, Hold: issue.Hold}))
		putPlan(t, tx, v, []PlanTask{
			{Issue: issue.Key, Generation: issue.Generation, Task: "a", PlanVersion: 1, BlockText: "Build a.", State: TaskRunning,
				Place: TaskPlace{Kind: PlaceStep, Position: 1}},
			{Issue: issue.Key, Generation: issue.Generation, Task: "b", PlanVersion: 1, BlockText: "Build b.", Needs: []string{"a"}, Merges: true, State: TaskWaiting},
		}, []PlanStep{
			{Issue: issue.Key, Generation: issue.Generation, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
			{Issue: issue.Key, Generation: issue.Generation, Task: "b", Position: 1, Role: "implementer", Type: "implementation"},
		})
		for i, task := range []string{"b", "a"} {
			branch, err := records.AssignTaskBranch(ctx, tx, taskOf(t, tx, issue.Key, issue.Generation, task).ID)
			must(t, err)
			pr := PullRequest{Issue: issue.Key, Task: task, Repo: "acme/widgets", Number: 88 + i, Branch: branch, HeadSHA: "head-" + branch,
				Failing: []string{}, State: PullRequestOpen}
			pr.Generation = int64(issue.Generation)
			must(t, records.PutPullRequest(ctx, tx, pr))
			_, err = records.PutCheckSet(ctx, tx, issue.Key, pr.Repo, pr.HeadSHA, []string{"k-" + task}, 1)
			must(t, err)
			state := HeldCheckState{Issue: issue.Key, Repo: pr.Repo, Head: pr.HeadSHA, Check: "k-" + task,
				State: StateYes, CICase: "success", Seq: 2}
			if task == "a" {
				state.State, state.Reason, state.CICase = "no", "fail", "failure"
			}
			_, err = records.PutCheckState(ctx, tx, state)
			must(t, err)
		}
		must(t, records.PutFix(ctx, tx, TaskFix{Issue: issue.Key, Generation: issue.Generation, Task: "a",
			Fix: 1, State: FixReading, Check: "k-a", Head: fixHeadX, Place: 1}))
		must(t, records.HoldTask(ctx, tx, taskOf(t, tx, issue.Key, issue.Generation, "a").ID, HoldForCI))
	})
	inTx(t, st, func(tx pgx.Tx) {
		got, err := EndHoldsOf(ctx, tx, records, []Issue{issue}, nil)
		must(t, err)
		if !reflect.DeepEqual(got[issue.Key], []string{"k-a"}) {
			t.Fatalf("the CI hold of task a = %v, want its own failed check, not task b's passing head", got)
		}
		projected, err := records.ProjectionPullRequests(ctx, tx, []string{issue.Key})
		must(t, err)
		merges := map[string]PullRequest{}
		if merge := projected[issue.Key].Merge; merge != nil {
			merges[issue.Key] = *merge
		}
		cached := &EndHoldRead{Issue: issue.Key, Merges: merges}
		got, err = EndHoldsOf(ctx, tx, records, []Issue{issue}, cached)
		must(t, err)
		if !reflect.DeepEqual(got[issue.Key], []string{"k-a"}) {
			t.Fatalf("the cached CI hold of task a = %v, want its own failed check, not task b's passing head", got)
		}
		fix, err := TaskFixOf(ctx, tx, records, issue)
		must(t, err)
		if fix == nil || fix.Task != "a" || fix.Check != "k-a" {
			t.Fatalf("the issue's task's fix = %+v, want task a's fix on a plan of two tasks", fix)
		}
		must(t, records.ReleaseTask(ctx, tx, taskOf(t, tx, issue.Key, issue.Generation, "a").ID))
		b := taskOf(t, tx, issue.Key, issue.Generation, "b").ID
		must(t, records.MoveTask(ctx, tx, b, TaskPlace{Kind: PlaceStep, Position: 1}, TaskRunning))
		must(t, records.HoldTask(ctx, tx, b, HoldForCI))
		got, err = EndHoldsOf(ctx, tx, records, []Issue{issue}, cached)
		must(t, err)
		if len(got) != 0 {
			t.Fatalf("the cached CI hold of task b = %v, want no hold at its passing head", got)
		}
	})
}
