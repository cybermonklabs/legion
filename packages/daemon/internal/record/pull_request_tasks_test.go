package record_test

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	. "github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

func taskPullRequest(issue, task, branch string, number int) PullRequest {
	return PullRequest{Issue: issue, Task: task, Repo: "acme/widgets", Number: number, Branch: branch, HeadSHA: "head-" + branch,
		Failing: []string{}, State: PullRequestOpen}
}

func tasksAndBranchesOf(prs []PullRequest) []string {
	var got []string
	for _, pr := range prs {
		got = append(got, pr.Task+"#"+strings.TrimPrefix(pr.Branch, "legion/"))
	}
	return got
}

func pullRequestForTest(t *testing.T, tx pgx.Tx, issue string, generation uint64, task string) (*PullRequest, error) {
	t.Helper()
	if task == "" {
		return NewStore().MergePullRequest(context.Background(), tx, issue)
	}
	return NewStore().PullRequestOfTask(context.Background(), tx, taskOf(t, tx, issue, generation, task).ID)
}

// row leaves b's as it was. Each task's branch is the one its start gave it (StartTask).
func TestTwoTasksOfOneIssueKeepTwoPullRequests(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue, noPlan := issueFixture(planIssue), issueFixture("LEGION-209")
	a := taskPullRequest(planIssue, "a", "legion/LEGION-208", 41)
	b := taskPullRequest(planIssue, "b", "legion/LEGION-208.b", 42)
	alone := taskPullRequest(noPlan.Key, "", "legion/LEGION-209", 43)
	inTx(t, st, func(tx pgx.Tx) {
		v := PlanVersion{Issue: planIssue, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner,
			GivenBy: planOwner, GivenAt: planGivenAt}
		seedPlan(t, tx, v, []PlanTask{
			{Issue: planIssue, Generation: issue.Generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: TaskDone, Place: atFirstStep},
			{Issue: planIssue, Generation: issue.Generation, Task: "b", PlanVersion: 1, BlockText: "Test the widget.", Needs: []string{"a"},
				Merges: true, State: TaskRunning, Place: atFirstStep},
		}, implementerSteps(planIssue, issue.Generation, "a", "b"))
		seedAt(t, tx, issue, issue.Phase)
		seedAt(t, tx, noPlan, phase.Admitted)
		must(t, records.PutPullRequest(ctx, tx, a))
		must(t, records.PutPullRequest(ctx, tx, b))
		must(t, records.PutPullRequest(ctx, tx, alone))
		a.HeadSHA = "head-a-2"
		must(t, records.PutPullRequest(ctx, tx, a))
	})
	inTx(t, st, func(tx pgx.Tx) {
		for _, want := range []PullRequest{a, b, alone} {
			got, err := pullRequestForTest(t, tx, want.Issue, issue.Generation, want.Task)
			must(t, err)
			if got == nil || got.Number != want.Number || got.Branch != want.Branch || got.HeadSHA != want.HeadSHA || got.Task != want.Task {
				t.Fatalf("the pull request of task %q of %s = %+v, want #%d on %s at %s: each task keeps its own row", want.Task, want.Issue, got, want.Number, want.Branch, want.HeadSHA)
			}
		}
		if got, err := records.PullRequestOfTask(ctx, tx, removedTask(t, tx, planIssue, issue.Generation, "c")); err != nil || got != nil {
			t.Fatalf("the pull request of removed task c, which has none = %+v, %v, want none", got, err)
		}
		for _, want := range []PullRequest{b, alone} {
			got, err := records.MergePullRequest(ctx, tx, want.Issue)
			must(t, err)
			if got == nil || got.Number != want.Number {
				t.Fatalf("the merge pull request of %s = %+v, want #%d, the row of task %q", want.Issue, got, want.Number, want.Task)
			}
		}
		every, err := records.TaskPullRequests(ctx, tx, planIssue)
		must(t, err)
		if got, want := tasksAndBranchesOf(every), []string{"a#LEGION-208", "b#LEGION-208.b"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the pull requests of %s = %v, want %v: each task's, in task order", planIssue, got, want)
		}
		merges, err := records.PullRequestsOf(ctx, tx, []string{planIssue, noPlan.Key})
		must(t, err)
		if len(merges) != 2 || merges[planIssue].Number != b.Number || merges[noPlan.Key].Number != alone.Number {
			t.Fatalf("the pull requests of %s and %s = %+v, want #%d and #%d, the row of each one's merge", planIssue, noPlan.Key, merges, b.Number, alone.Number)
		}
	})
}

func TestTheProjectionReadsEachIssuesPullRequestsAsItsOwnReadsDo(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue, noPlan, noMerge := issueFixture(planIssue), issueFixture("LEGION-209"), issueFixture("LEGION-210")
	inTx(t, st, func(tx pgx.Tx) {
		must(t, recordtest.WriteIssue(ctx, tx, records, issue))
		must(t, recordtest.WriteIssue(ctx, tx, records, noPlan))
		must(t, recordtest.WriteIssue(ctx, tx, records, noMerge))
		v := PlanVersion{Issue: planIssue, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner,
			GivenBy: planOwner, GivenAt: planGivenAt}
		seedPlan(t, tx, v, []PlanTask{
			{Issue: planIssue, Generation: issue.Generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: TaskDone, Place: atFirstStep},
			{Issue: planIssue, Generation: issue.Generation, Task: "b", PlanVersion: 1, BlockText: "Test the widget.", Needs: []string{"a"},
				Merges: true, State: TaskRunning, Place: atFirstStep},
		}, implementerSteps(planIssue, issue.Generation, "a", "b"))
		must(t, records.PutPullRequest(ctx, tx, taskPullRequest(planIssue, "a", "legion/LEGION-208", 41)))
		must(t, records.PutPullRequest(ctx, tx, taskPullRequest(planIssue, "b", "legion/LEGION-208.b", 42)))
		must(t, records.PutPullRequest(ctx, tx, taskPullRequest(noPlan.Key, "", "legion/LEGION-209", 43)))
		seedPlan(t, tx, PlanVersion{Issue: noMerge.Key, Generation: noMerge.Generation, Version: 1, ArtifactID: planAuthor,
			Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}, []PlanTask{
			{Issue: noMerge.Key, Generation: noMerge.Generation, Task: "a", PlanVersion: 1, BlockText: "Build the gadget.", State: TaskDone, Place: atFirstStep},
			{Issue: noMerge.Key, Generation: noMerge.Generation, Task: "b", PlanVersion: 1, BlockText: "Test the gadget.",
				Needs: []string{"a"}, Merges: true, State: TaskRunning, Place: atFirstStep},
		}, implementerSteps(noMerge.Key, noMerge.Generation, "a", "b"))
		must(t, records.PutPullRequest(ctx, tx, taskPullRequest(noMerge.Key, "a", "legion/LEGION-210", 44)))
	})
	keys := []string{planIssue, noPlan.Key, noMerge.Key, "LEGION-404"}
	inTx(t, st, func(tx pgx.Tx) {
		projected, err := records.ProjectionPullRequests(ctx, tx, keys)
		must(t, err)
		merges, err := records.PullRequestsOf(ctx, tx, keys)
		must(t, err)
		if got, want := slices.Sorted(maps.Keys(projected)), []string{planIssue, noPlan.Key, noMerge.Key}; !slices.Equal(got, want) {
			t.Fatalf("ProjectionPullRequests answers the issues %v, want %v: each issue with a merge, set or task pull request", got, want)
		}
		for _, key := range keys {
			set := projected[key]
			merge, merged := merges[key]
			switch {
			case !merged && set.Merge != nil:
				t.Errorf("%s: ProjectionPullRequests names the merge #%d, PullRequestsOf none", key, set.Merge.Number)
			case merged && (set.Merge == nil || !reflect.DeepEqual(WithoutReadBy(*set.Merge), WithoutReadBy(merge))):
				t.Errorf("%s: ProjectionPullRequests names the merge %+v, want %+v, the one PullRequestsOf names", key, set.Merge, merge)
			}
			rows, err := records.TaskPullRequestRows(ctx, tx, key)
			must(t, err)
			want := map[string]PullRequest{}
			for _, pr := range rows {
				if pr.Task != "" {
					want[pr.Task] = WithoutReadBy(pr)
				}
			}
			got := map[string]PullRequest{}
			for task, pr := range set.Tasks {
				got[task] = WithoutReadBy(*pr)
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("%s: ProjectionPullRequests names the tasks' pull requests %+v, want %+v, the rows TaskPullRequestRows reads that hold a task", key, got, want)
			}
		}
		if own := projected[planIssue]; own.Merge == nil || own.Merge.Number != 42 || len(own.Tasks) != 2 {
			t.Fatalf("the projection of %s = %+v, want the merge #42 and two tasks' pull requests", planIssue, own)
		}
		if alone := projected[noPlan.Key]; alone.Merge == nil || alone.Merge.Number != 43 || len(alone.Tasks) != 0 {
			t.Fatalf("the projection of %s = %+v, want the merge #43 and no task's pull request", noPlan.Key, alone)
		}
		if pending := projected[noMerge.Key]; pending.Merge != nil || len(pending.Set) != 1 || pending.Set[0].Number != 44 ||
			len(pending.Tasks) != 1 || pending.Tasks["a"] == nil || pending.Tasks["a"].Number != 44 {
			t.Fatalf("the projection of %s = %+v, want a's #44 in its set and tasks, and no merge", noMerge.Key, pending)
		}
	})
}

// start gives it legion/LEGION-208 (StartTask), and #41 is a's from then on, read by task,
func TestThePullRequestOfABranchIsTheTaskThatHoldsIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture(planIssue)
	first := taskPullRequest(planIssue, "", "legion/LEGION-208", 41)
	ofB := taskPullRequest(planIssue, "", "legion/LEGION-208.b", 42)
	again := taskPullRequest(planIssue, "", "legion/LEGION-208", 44)
	read := func(what string, task string, want *PullRequest) {
		t.Helper()
		inTx(t, st, func(tx pgx.Tx) {
			got, err := pullRequestForTest(t, tx, planIssue, issue.Generation, task)
			must(t, err)
			if (got == nil) != (want == nil) || got != nil && (got.Number != want.Number || got.Task != task) {
				t.Fatalf("%s: the pull request of task %q = %+v, want %+v under task %q", what, task, got, want, task)
			}
		})
	}
	merge := func(what string, want *PullRequest) {
		t.Helper()
		inTx(t, st, func(tx pgx.Tx) {
			got, err := records.MergePullRequest(ctx, tx, planIssue)
			must(t, err)
			if (got == nil) != (want == nil) || got != nil && got.Number != want.Number {
				t.Fatalf("%s: the merge pull request = %+v, want %+v", what, got, want)
			}
		})
	}
	every := func(what string, want []string) {
		t.Helper()
		inTx(t, st, func(tx pgx.Tx) {
			prs, err := records.TaskPullRequests(ctx, tx, planIssue)
			must(t, err)
			if got := tasksAndBranchesOf(prs); !reflect.DeepEqual(got, want) {
				t.Fatalf("%s: the pull requests of %s = %v, want %v", what, planIssue, got, want)
			}
		})
	}
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issue, phase.Admitted)
		must(t, records.PutPullRequest(ctx, tx, first))
	})
	read("no plan rows", "", &first)
	merge("no plan rows", &first)

	inTx(t, st, func(tx pgx.Tx) {
		v := PlanVersion{Issue: planIssue, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner,
			GivenBy: planOwner, GivenAt: planGivenAt}
		putPlan(t, tx, v, []PlanTask{
			{Issue: planIssue, Generation: issue.Generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: TaskWaiting},
			{Issue: planIssue, Generation: issue.Generation, Task: "b", PlanVersion: 1, BlockText: "Test the widget.", Needs: []string{"a"},
				Merges: true, State: TaskWaiting},
		}, implementerSteps(planIssue, issue.Generation, "a", "b"))
	})
	read("both tasks wait with no branch", "a", nil)
	merge("both tasks wait with no branch", nil)
	every("both tasks wait with no branch", []string{"#LEGION-208"})

	inTx(t, st, func(tx pgx.Tx) {
		_, err := records.StartTask(ctx, tx, taskOf(t, tx, planIssue, issue.Generation, "a").ID, atFirstStep, planGivenAt)
		must(t, err)
		if branch := taskOf(t, tx, planIssue, issue.Generation, "a").Branch; branch != "legion/LEGION-208" {
			t.Fatalf("task a's start took %q, want the issue's branch", branch)
		}
	})
	read("a holds legion/LEGION-208", "a", &first)
	merge("a holds legion/LEGION-208 and b none", nil)
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutPullRequest(ctx, tx, ofB))
	})
	every("b waits with no branch", []string{"#LEGION-208.b", "a#LEGION-208"})
	inTx(t, st, func(tx pgx.Tx) {
		got, err := records.PullRequestByNumber(ctx, tx, first.Repo, first.Number)
		must(t, err)
		if got == nil || got.Task != "a" {
			t.Fatalf("#%d read by number = %+v, want it a's", first.Number, got)
		}
	})

	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.MoveTask(ctx, tx, taskOf(t, tx, planIssue, issue.Generation, "a").ID, atFirstStep, TaskDone))
		_, err := records.StartTask(ctx, tx, taskOf(t, tx, planIssue, issue.Generation, "b").ID, atFirstStep, planGivenAt)
		must(t, err)
		if branch := taskOf(t, tx, planIssue, issue.Generation, "b").Branch; branch != "legion/LEGION-208.b" {
			t.Fatalf("task b's start took %q, want legion/LEGION-208.b", branch)
		}
	})
	read("b holds legion/LEGION-208.b", "b", &ofB)
	merge("b holds legion/LEGION-208.b", &ofB)

	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutPullRequest(ctx, tx, again))
	})
	read("a second pull request opened on a's branch", "a", &first)
	every("a second pull request opened on a's branch", []string{"a#LEGION-208", "a#LEGION-208", "b#LEGION-208.b"})
}

func TestTheIdleViewReadsTheMergingTasksPullRequest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue, single := issueFixture(planIssue), issueFixture("LEGION-209")
	issue.Phase, single.Phase = phase.Merging, phase.Merging
	ofA := taskPullRequest(planIssue, "a", "legion/LEGION-208", 41)
	ofA.State, ofA.MergeSHA = PullRequestMerged, "merge-41"
	ofB := taskPullRequest(planIssue, "b", "legion/LEGION-208.b", 42)
	one := taskPullRequest(single.Key, "x", "legion/LEGION-209", 43)
	one.State, one.MergeSHA = PullRequestMerged, "merge-43"
	inTx(t, st, func(tx pgx.Tx) {
		v := PlanVersion{Issue: planIssue, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner,
			GivenBy: planOwner, GivenAt: planGivenAt}
		seedPlan(t, tx, v, []PlanTask{
			{Issue: planIssue, Generation: issue.Generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: TaskDone, Place: atFirstStep},
			{Issue: planIssue, Generation: issue.Generation, Task: "b", PlanVersion: 1, BlockText: "Test the widget.", Needs: []string{"a"},
				Merges: true, State: TaskRunning, Place: TaskPlace{Kind: PlaceMerge}},
		}, implementerSteps(planIssue, issue.Generation, "a", "b"))
		seedAt(t, tx, issue, issue.Phase)
		seedPlan(t, tx, PlanVersion{Issue: single.Key, Generation: single.Generation, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner,
			GivenBy: planOwner, GivenAt: planGivenAt}, []PlanTask{
			{Issue: single.Key, Generation: single.Generation, Task: "x", PlanVersion: 1, BlockText: "Build the widget.", Merges: true,
				State: TaskRunning, Place: TaskPlace{Kind: PlaceMerge}},
		}, implementerSteps(single.Key, single.Generation, "x"))
		seedAt(t, tx, single, single.Phase)
		for _, pr := range []PullRequest{ofA, ofB, one} {
			must(t, records.PutPullRequest(ctx, tx, pr))
		}
	})
	merged := func(issue Issue) bool {
		t.Helper()
		claims := []pods.IdleClaim{{Role: claim.RoleMerger}}
		inTx(t, st, func(tx pgx.Tx) {
			must(t, FillIdleClaims(ctx, records, tx, issue.Key, issue.Generation, pods.StepStanding{Phase: phase.Merging}, claims))
		})
		return claims[0].MergedInMerging
	}
	if merged(issue) {
		t.Fatalf("the merger of %s reads merged in merging while b's #%d is open, want not: a's merged #%d is the work of a task that does not merge",
			planIssue, ofB.Number, ofA.Number)
	}
	if !merged(single) {
		t.Fatalf("the merger of %s, an issue of one task, reads not merged in merging, want merged: its one pull request #%d merged", single.Key, one.Number)
	}
	ofB.State, ofB.MergeSHA = PullRequestMerged, "merge-42"
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutPullRequest(ctx, tx, ofB))
	})
	if !merged(issue) {
		t.Fatalf("the merger of %s reads not merged in merging once b's #%d merged, want merged", planIssue, ofB.Number)
	}
}

// both, on its .b branch, each the branch its start gave it. The rows are a's #7 and b's #8 in
func TestAConflictNoticeIsWrittenOnTheOnePullRequestItNames(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture(planIssue)
	a := taskPullRequest(planIssue, "a", "legion/LEGION-208", 7)
	b := taskPullRequest(planIssue, "b", "legion/LEGION-208.b", 8)
	c := taskPullRequest(planIssue, "c", "legion/LEGION-208.c", 8)
	c.Repo = "acme/gadgets"
	a.HeadSHA, b.HeadSHA, c.HeadSHA = "head-shared", "head-shared", "head-shared"
	notice := ConflictNoticeState{Head: "head-shared", Generation: issue.Generation, Phase: phase.Reviewing,
		Owner: "legion-legion-legion-208-reviewer"}
	delivered := ConflictNoticeState{Head: "head-shared", Generation: issue.Generation, Phase: phase.Implementing,
		Owner: "legion-legion-legion-208-implementer", Delivered: true, SentLaunch: 2}
	inTx(t, st, func(tx pgx.Tx) {
		v := PlanVersion{Issue: planIssue, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner,
			GivenBy: planOwner, GivenAt: planGivenAt}
		seedPlan(t, tx, v, []PlanTask{
			{Issue: planIssue, Generation: issue.Generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: TaskDone, Place: atFirstStep},
			{Issue: planIssue, Generation: issue.Generation, Task: "c", PlanVersion: 1, BlockText: "Package the widget.", State: TaskDone, Place: atFirstStep},
			{Issue: planIssue, Generation: issue.Generation, Task: "b", PlanVersion: 1, BlockText: "Test the widget.", Needs: []string{"a", "c"},
				Merges: true, State: TaskRunning, Place: atFirstStep},
		}, implementerSteps(planIssue, issue.Generation, "a", "b", "c"))
		seedAt(t, tx, issue, issue.Phase)
		must(t, records.PutPullRequest(ctx, tx, a))
		must(t, records.PutPullRequest(ctx, tx, b))
		must(t, records.PutPullRequest(ctx, tx, c))
		must(t, records.ReplacePullRequestLinks(ctx, tx, planIssue, []PullRequestLink{{Repo: c.Repo, Number: c.Number}}))
	})
	noticeOf := func(tx pgx.Tx, want PullRequest) *ConflictNoticeState {
		t.Helper()
		got, err := records.PullRequestRowByNumber(ctx, tx, want.Repo, want.Number)
		must(t, err)
		if got == nil || got.Repo != want.Repo || got.Number != want.Number {
			t.Fatalf("the pull request %s#%d = %+v, want its own row", want.Repo, want.Number, got)
		}
		return got.ConflictNotice
	}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutConflictNotice(ctx, tx, planIssue, b.Repo, b.Number, notice))
	})
	inTx(t, st, func(tx pgx.Tx) {
		if got := noticeOf(tx, b); got == nil || *got != notice {
			t.Fatalf("the conflict notice of b's #%d = %+v, want %+v, the notice written on it", b.Number, got, notice)
		}
		if got := noticeOf(tx, a); got != nil {
			t.Fatalf("the conflict notice of a's #%d = %+v, want none: the notice was written on #%d alone, though both stand at %s",
				a.Number, got, b.Number, notice.Head)
		}
		if got := noticeOf(tx, c); got != nil {
			t.Fatalf("the conflict notice of c's #%d in %s = %+v, want none: the notice was written on b's #%d in %s alone, though both stand at %s",
				c.Number, c.Repo, got, b.Number, b.Repo, notice.Head)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutConflictNotice(ctx, tx, planIssue, c.Repo, c.Number, delivered))
	})
	inTx(t, st, func(tx pgx.Tx) {
		if got := noticeOf(tx, c); got == nil || *got != delivered {
			t.Fatalf("the conflict notice of c's #%d in %s = %+v, want %+v, the notice written on it", c.Number, c.Repo, got, delivered)
		}
		if got := noticeOf(tx, b); got == nil || *got != notice {
			t.Fatalf("the conflict notice of b's #%d in %s = %+v, want %+v, the notice written on it before: the later notice was written on c's #%d in %s alone",
				b.Number, b.Repo, got, notice, c.Number, c.Repo)
		}
		if got := noticeOf(tx, a); got != nil {
			t.Fatalf("the conflict notice of a's #%d = %+v, want none", a.Number, got)
		}
	})
	moved := notice
	moved.Head = "head-other"
	inTx(t, st, func(tx pgx.Tx) {
		if err := records.PutConflictNotice(ctx, tx, planIssue, b.Repo, b.Number, moved); err == nil || !strings.Contains(err.Error(), "no longer recorded") {
			t.Fatalf("the notice of %s on #%d, which stands at %s = %v, want head %s no longer recorded", moved.Head, b.Number, b.HeadSHA, err, moved.Head)
		}
	})
}

// task b, on legion/LEGION-208.b (its start's branch), whose pull request #8 merged into
func TestAStackedCheckWaitIsWrittenOnTheOnePullRequestItsBranchNames(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture(planIssue)
	const base = "legion/LEGION-200"
	after := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	a := taskPullRequest(planIssue, "a", "legion/LEGION-208", 7)
	b := taskPullRequest(planIssue, "b", "legion/LEGION-208.b", 8)
	b.Base, b.State, b.MergedAt = base, PullRequestMerged, after
	inTx(t, st, func(tx pgx.Tx) {
		v := PlanVersion{Issue: planIssue, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner,
			GivenBy: planOwner, GivenAt: planGivenAt}
		seedPlan(t, tx, v, []PlanTask{
			{Issue: planIssue, Generation: issue.Generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: TaskDone, Place: atFirstStep},
			{Issue: planIssue, Generation: issue.Generation, Task: "b", PlanVersion: 1, BlockText: "Test the widget.", Needs: []string{"a"},
				Merges: true, State: TaskRunning, Place: atFirstStep},
		}, implementerSteps(planIssue, issue.Generation, "a", "b"))
		seedAt(t, tx, issue, issue.Phase)
		must(t, records.PutPullRequest(ctx, tx, a))
		must(t, records.PutPullRequest(ctx, tx, b))
	})
	waiting := func() []string {
		t.Helper()
		var got []string
		inTx(t, st, func(tx pgx.Tx) {
			rows, err := tx.Query(ctx, `select branch || ' ' || stacked_check_base from pull_requests where issue = $1 order by branch`, planIssue)
			must(t, err)
			got, err = pgx.CollectRows(rows, pgx.RowTo[string])
			must(t, err)
		})
		return got
	}

	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.SetStackedCheckWait(ctx, tx, planIssue, b.Branch, base, after))
	})
	if got, want := waiting(), []string{"legion/LEGION-208 ", "legion/LEGION-208.b " + base}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the waits of %s's rows = %q, want %q: the wait on b's merged #%d alone", planIssue, got, want, b.Number)
	}
	inTx(t, st, func(tx pgx.Tx) {
		waits, err := records.StackedCheckWaits(ctx, tx, issue.Project, issue.Repo, base)
		must(t, err)
		if len(waits) != 1 || waits[0].Issue != planIssue || waits[0].Branch != b.Branch || waits[0].Base != base || !waits[0].After.Equal(after) {
			t.Fatalf("the waits on %s = %+v, want %s's on %s after %s alone", base, waits, planIssue, b.Branch, after)
		}
		of, err := records.StackedCheckWaitsOf(ctx, tx, planIssue, issue.Repo)
		must(t, err)
		if len(of) != 1 || of[0].Issue != planIssue || of[0].Branch != b.Branch || of[0].Base != base || !of[0].After.Equal(after) {
			t.Fatalf("the waits of %s = %+v, want the one on %s for %s after %s", planIssue, of, b.Branch, base, after)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.ClearStackedCheckWaits(ctx, tx, planIssue))
	})
	if got, want := waiting(), []string{"legion/LEGION-208 ", "legion/LEGION-208.b "}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the waits of %s's rows after the clear = %q, want %q: no row waiting", planIssue, got, want)
	}
	inTx(t, st, func(tx pgx.Tx) {
		of, err := records.StackedCheckWaitsOf(ctx, tx, planIssue, issue.Repo)
		must(t, err)
		if len(of) != 0 {
			t.Fatalf("the waits of %s after the clear = %+v, want none", planIssue, of)
		}
	})
}

func TestALaterPullRequestOnATasksBranchKeepsTheMergeOfTheRowBesideIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture(planIssue)
	mergedAt := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	a := taskPullRequest(planIssue, "a", "legion/LEGION-208", 7)
	b := taskPullRequest(planIssue, "b", "legion/LEGION-208.b", 8)
	b.Base, b.MergeSHA, b.State, b.MergedAt = "main", strings.Repeat("b", 40), PullRequestMerged, mergedAt
	later := taskPullRequest(planIssue, "b", "legion/LEGION-208.b", 10)
	inTx(t, st, func(tx pgx.Tx) {
		v := PlanVersion{Issue: planIssue, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner,
			GivenBy: planOwner, GivenAt: planGivenAt}
		seedPlan(t, tx, v, []PlanTask{
			{Issue: planIssue, Generation: issue.Generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: TaskDone, Place: atFirstStep},
			{Issue: planIssue, Generation: issue.Generation, Task: "b", PlanVersion: 1, BlockText: "Test the widget.", Needs: []string{"a"},
				Merges: true, State: TaskRunning, Place: atFirstStep},
		}, implementerSteps(planIssue, issue.Generation, "a", "b"))
		seedAt(t, tx, issue, issue.Phase)
		must(t, records.PutPullRequest(ctx, tx, a))
		must(t, records.PutPullRequest(ctx, tx, b))
	})
	history := func() MergeHistoryRow {
		t.Helper()
		var row MergeHistoryRow
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			row, err = records.MergeHistoryOf(ctx, tx, planIssue)
			must(t, err)
		})
		return row
	}
	before := history()
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutPullRequest(ctx, tx, later))
	})
	inTx(t, st, func(tx pgx.Tx) {
		got, err := records.Issue(ctx, tx, planIssue)
		must(t, err)
		if got.Merge.Merged() {
			t.Fatalf("the snapshot of %s after #%d opened on b's branch = %+v, want none: the write replaces no row", planIssue, later.Number, got.Merge)
		}
		every, err := records.TaskPullRequestRows(ctx, tx, planIssue)
		must(t, err)
		if len(every) != 3 || every[0].Number != a.Number || every[0].HeadSHA != a.HeadSHA ||
			every[1].Number != b.Number || every[1].State != PullRequestMerged || every[1].MergeSHA != b.MergeSHA || !every[1].MergedAt.Equal(mergedAt) ||
			every[2].Number != later.Number {
			t.Fatalf("the pull requests of %s = %+v, want a's #%d as it was, then b's merged #%d as it was and b's #%d beside it",
				planIssue, every, a.Number, b.Number, later.Number)
		}
		merge, err := records.MergePullRequest(ctx, tx, planIssue)
		must(t, err)
		if merge == nil || merge.Number != b.Number || merge.State != PullRequestMerged {
			t.Fatalf("the merge pull request of %s = %+v, want b's merged #%d", planIssue, merge, b.Number)
		}
		histories, err := records.MergeHistoryRows(ctx, tx, issue.Project, nil)
		must(t, err)
		if len(histories) != 1 || histories[0].Key != planIssue || histories[0].Evidence.PullRequest == nil ||
			histories[0].Evidence.PullRequest.Number != a.Number {
			t.Fatalf("the merge histories of %s = %+v, want %s once, with a's #%d", issue.Project, histories, planIssue, a.Number)
		}
	})
	if after := history(); after.Evidence.PullRequest == nil || after.Evidence.PullRequest.Number != a.Number || !reflect.DeepEqual(after, before) {
		t.Fatalf("the merge history of %s = %+v, want a's #%d, the row on the issue's branch, as before #%d opened: %+v",
			planIssue, after, a.Number, later.Number, before)
	}
}

func TestAClearSavesTheSameMergeWhateverOrderItReadsTheIssuesRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	records := NewStore()
	at := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	a := taskPullRequest(planIssue, "a", "legion/LEGION-208", 7)
	b := taskPullRequest(planIssue, "b", "legion/LEGION-208.b", 8)
	c := taskPullRequest(planIssue, "c", "legion/LEGION-208.c", 9)
	for i, pr := range []*PullRequest{&a, &b, &c} {
		pr.Base, pr.MergeSHA, pr.State, pr.MergedAt = "main", strings.Repeat(pr.Task, 40), PullRequestMerged, at.Add(time.Duration(i)*time.Hour)
	}
	clearIssue := func(tx pgx.Tx, issue Issue) error {
		_, err := records.ClearGeneration(ctx, tx, issue, forgetNothing)
		return err
	}
	for _, tc := range []struct {
		name    string
		planned bool
		clear   func(tx pgx.Tx, issue Issue) error
		want    PullRequest
	}{
		{name: "the issue's clear", planned: true, clear: clearIssue, want: b},
		{name: "the tree's clear after a re-admission", planned: true, want: b, clear: func(tx pgx.Tx, issue Issue) error {
			readmitted := issue
			readmitted.Generation++
			if _, err := recordtest.SeedAt(ctx, tx, records, readmitted, phase.Admitted); err != nil {
				return err
			}
			_, err := records.ClearTreeGeneration(ctx, tx, issue.Tree, issue.Generation, forgetNothing)
			return err
		}},
		{name: "the issue's clear with no plan rows", clear: clearIssue, want: a},
	} {
		for _, order := range [][]PullRequest{{a, b, c}, {c, b, a}} {
			t.Run(fmt.Sprintf("%s, #%d written first", tc.name, order[0].Number), func(t *testing.T) {
				st := migratedStore(t)
				issue := issueFixture(planIssue)
				inTx(t, st, func(tx pgx.Tx) {
					if tc.planned {
						seedPlan(t, tx, PlanVersion{Issue: planIssue, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor,
							Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}, []PlanTask{
							{Issue: planIssue, Generation: issue.Generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: TaskDone, Place: atFirstStep},
							{Issue: planIssue, Generation: issue.Generation, Task: "c", PlanVersion: 1, BlockText: "Test the widget.", State: TaskDone, Place: atFirstStep},
							{Issue: planIssue, Generation: issue.Generation, Task: "b", PlanVersion: 1, BlockText: "Ship the widget.", Needs: []string{"a", "c"},
								Merges: true, State: TaskRunning, Place: atFirstStep},
						}, implementerSteps(planIssue, issue.Generation, "a", "b", "c"))
						seedAt(t, tx, issue, issue.Phase)
					} else {
						seedAt(t, tx, issue, phase.Admitted)
					}
					for _, pr := range order {
						must(t, records.PutPullRequest(ctx, tx, pr))
					}
				})
				inTx(t, st, func(tx pgx.Tx) { must(t, tc.clear(tx, issue)) })
				inTx(t, st, func(tx pgx.Tx) {
					got, err := records.Issue(ctx, tx, planIssue)
					must(t, err)
					w := tc.want
					if want := (Merge{Number: w.Number, Head: w.HeadSHA, SHA: w.MergeSHA, Base: w.Base, Repo: w.Repo, MergedAt: w.MergedAt}); got.Merge != want {
						t.Fatalf("the snapshot of %s after %s = %+v, want the merge of %s's #%d, %+v", planIssue, tc.name, got.Merge, w.Task, w.Number, want)
					}
					if left := rowsText(t, tx, `select branch from pull_requests where issue = $1`, planIssue); len(left) != 0 {
						t.Fatalf("the pull requests of %s after %s = %v, want none", planIssue, tc.name, left)
					}
					clocks := rowsText(t, tx, `select repo || ' ' || number from cleared_pull_requests where issue = $1 order by number`, planIssue)
					if want := []string{"acme/widgets 7", "acme/widgets 8", "acme/widgets 9"}; !reflect.DeepEqual(clocks, want) {
						t.Fatalf("the clocks of %s after %s = %v, want %v, one for each row deleted", planIssue, tc.name, clocks, want)
					}
				})
			})
		}
	}
}

func TestTheProjectionReadsTheTaskPullRequestItsEndedRunNames(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture(planIssue)
	step1 := TaskPlace{Kind: PlaceStep, Position: 1}
	const agent claim.Token = "legion-legion-legion-208-implementer"
	at := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	var a TaskID
	var ended StepRef
	inTx(t, st, func(tx pgx.Tx) {
		must(t, recordtest.WriteIssue(ctx, tx, records, issue))
		v, tasks, steps := ownersPlan(planIssue, issue.Generation, 1, planOwner, planGivenAt)
		tasks[0].State, tasks[0].Place = TaskRunning, step1
		seedPlan(t, tx, v, tasks, steps)
		a = tasks[0].ID
		first := taskPullRequest(planIssue, "a", tasks[0].Branch, 41)
		first.Base = "feature/widget"
		must(t, records.PutPullRequest(ctx, tx, first))
		run, err := startTestRun(ctx, tx, a, step1, agent, string(claim.RoleImplementer), RunEntry{}, at)
		must(t, err)
		if done, err := endTestRun(ctx, tx, run.Ref); err != nil || !done {
			t.Fatalf("end the implementer's run of task a = %t, %v; want it ended now", done, err)
		}
		ended = run.Ref
		later := taskPullRequest(planIssue, "a", tasks[0].Branch, 42)
		later.Base = issue.DefaultBranch
		must(t, records.PutPullRequest(ctx, tx, later))
	})
	inTx(t, st, func(tx pgx.Tx) {
		if ranked, err := records.PullRequestOfTask(ctx, tx, a); err != nil || ranked == nil || ranked.Number != 42 {
			t.Fatalf("PullRequestOfTask of task a = %+v, %v; want #42, the pull request onto the default branch, the premise of the case", ranked, err)
		}
		if named, err := records.PullRequestRowOfRun(ctx, tx, ended); err != nil || named == nil || named.Number != 41 {
			t.Fatalf("PullRequestRowOfRun of the ended run = %+v, %v; want #41, which the run kept", named, err)
		}
		projected, err := records.ProjectionPullRequests(ctx, tx, []string{planIssue})
		must(t, err)
		own := projected[planIssue].Tasks["a"]
		if own == nil || own.Number != 41 {
			t.Fatalf("the projection serves task a's own pull request %+v, want #41, the one its ended run names", own)
		}
		var set []int
		for _, pr := range projected[planIssue].Set {
			set = append(set, pr.Number)
		}
		slices.Sort(set)
		if !slices.Equal(set, []int{41, 42}) {
			t.Fatalf("the projection's set of %s = %v, want #41 and #42: the own pull request chooses no row out of it", planIssue, set)
		}
	})
}

// The narrow latest-run pull request reads distinguish a place with no run from a run that names
// none, including after that run ends and a pull request opens later on the branch. They read
// nothing at an unstarted place, fence the exact task generation and place, and keep the run
// present when its named pull request row is gone.
func TestTheLatestRunPullRequestReadsDistinguishNoRunFromNoPullRequest(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := NewStore()
	ctx := t.Context()
	inTx(t, st, func(tx pgx.Tx) {
		issue := issueFixture(planIssue)
		must(t, recordtest.WriteIssue(ctx, tx, records, issue))
		tasks := []PlanTask{{Issue: issue.Key, Generation: issue.Generation, Task: "a", PlanVersion: 1,
			BlockText: "Build the widget.", State: TaskRunning, Place: atFirstStep}}
		seedPlan(t, tx, PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner,
			GivenBy: planOwner, GivenAt: planGivenAt}, tasks, implementerSteps(issue.Key, issue.Generation, "a"))
		task, branch := tasks[0].ID, tasks[0].Branch
		place := TaskPlace{Kind: PlaceStep, Position: 1}
		check := func(why string, tx pgx.Tx, task TaskID, place TaskPlace, wantRun bool, wantNumber int) {
			t.Helper()
			for _, read := range []struct {
				name string
				read func(context.Context, pgx.Tx, TaskID, TaskPlace) (*PullRequest, bool, error)
			}{
				{"whole", records.PullRequestOfLatestRun},
				{"row", records.PullRequestRowOfLatestRun},
				{"identity", func(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace) (*PullRequest, bool, error) {
					named, ran, err := records.LatestRunPullRequest(ctx, tx, task, place)
					if named == nil {
						return nil, ran, err
					}
					return &PullRequest{Repo: named.Repo, Number: named.Number}, ran, err
				}},
			} {
				pr, ran, err := read.read(ctx, tx, task, place)
				if err != nil || ran != wantRun || (pr == nil) != (wantNumber == 0) ||
					pr != nil && (pr.Number != wantNumber || !strings.EqualFold(pr.Repo, issue.Repo)) {
					t.Fatalf("%s, %s read = %+v, ran %t, %v; want #%d, ran %t",
						why, read.name, pr, ran, err, wantNumber, wantRun)
				}
			}
		}
		check("unstarted place reads nothing", nil, task, TaskPlace{}, false, 0)
		check("before the first run", tx, task, place, false, 0)
		start := runStart(place.StepPlace("a"), "legion-legion-legion-208-implementer", planGivenAt)
		unnamed, err := records.StartRun(ctx, tx, task, place, start)
		must(t, err)
		check("open run naming none", tx, task, place, true, 0)
		end(t, tx, unnamed.Ref)
		must(t, records.PutPullRequest(ctx, tx, PullRequest{Issue: issue.Key, Repo: issue.Repo, Number: 41,
			Branch: branch, Base: issue.DefaultBranch, State: PullRequestOpen, HeadSHA: "head-41", Failing: []string{}}))
		check("ended unnamed run does not take a later row", tx, task, place, true, 0)
		named, err := records.StartRun(ctx, tx, task, place, start)
		must(t, err)
		check("open named run", tx, task, place, true, 41)
		end(t, tx, named.Ref)
		check("ended named run", tx, task, place, true, 41)
		check("another place has no run", tx, task, TaskPlace{Kind: PlaceStep, Position: 2}, false, 0)
		earlier := runTask(t, tx, issue.Key, issue.Generation-1, "a")
		check("another generation has no run", tx, earlier, place, false, 0)
		_, err = tx.Exec(ctx, `delete from pull_requests where issue = $1 and number = 41`, issue.Key)
		must(t, err)
		for _, read := range []func(context.Context, pgx.Tx, TaskID, TaskPlace) (*PullRequest, bool, error){
			records.PullRequestOfLatestRun, records.PullRequestRowOfLatestRun,
		} {
			if pr, ran, err := read(ctx, tx, task, place); err != nil || !ran || pr != nil {
				t.Fatalf("the run whose pull request row is gone = %+v, ran %t, %v; want no row, ran true", pr, ran, err)
			}
		}
		if kept, ran, err := records.LatestRunPullRequest(ctx, tx, task, place); err != nil || !ran || !kept.Names(issue.Repo, 41) {
			t.Fatalf("the run whose pull request row is gone keeps %+v, ran %t, %v; want the identity of #41", kept, ran, err)
		}
	})
}
