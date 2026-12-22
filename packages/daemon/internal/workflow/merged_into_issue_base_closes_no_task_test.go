package workflow

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// otherIssueBranch is the branch of LEGION-300, the other issue mergedIntoBase seeds, with its open
// pull request #50 or with none yet: a merge into it is a merge into another issue's branch.
var otherIssueBranch = claim.IssueBranch("LEGION-300")

// unrecordedIssueBranch is the branch of LEGION-999, an issue the record does not hold: its name
// alone makes it another issue's branch (workflow's OtherIssueBase).
var unrecordedIssueBranch = claim.IssueBranch("LEGION-999")

// otherJoinBranch is the join branch Legion makes for the task of LEGION-300 that holds its own
// branch (claim.JoinBranchSuffix, record.PlanTask.JoinBranchOf): a branch of LEGION-300 too.
var otherJoinBranch = claim.IssueBranch("LEGION-300") + claim.JoinBranchSuffix

// mergeCase is the merge of a's own #42 that mergedIntoBase makes: the base it merges into, whether
// LEGION-300 holds its open pull request #50 on otherIssueBranch (otherPull) or none yet, whether
// the record already holds #50 merged into main a minute after #42's merge, as when that merge's
// event came first (carriedFirst), whether LEGION-208 is closed (done) before #42's merge
// (doneFirst), whether LEGION-208 is a child of LEGION-300 (child), and whether the merge went into
// another issue's branch (record.PullRequest.MergedIntoIssueBase, stacked).
type mergeCase struct {
	base         string
	otherPull    bool
	carriedFirst bool
	doneFirst    bool
	child        bool
	stacked      bool
}

var (
	noCloses   = []record.TaskPullRequestsClose{}
	closesOf42 = []record.TaskPullRequestsClose{{Generation: 1, Numbers: []int{45, 46}, Comment: "Merged in #42."}}
)

// mergedIntoBase is mergesAfterTwo with LEGION-300 recorded as c says, after the merge of a's own
// #42 into c.base. A record that does not hold #42 merged with MergedIntoIssueBase c.stacked fails
// the test, which goes on to say what the merge did.
func mergedIntoBase(t *testing.T, c mergeCase) (*pgxpool.Pool, func(string, intake.Fact) intake.Result) {
	t.Helper()
	pool, apply := mergesAfterTwo(t)
	seedIssue(t, pool, record.Issue{Key: "LEGION-300", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-300", Project: "LEGION", Title: "other", Phase: phase.Implementing, Generation: 1, Status: "in_progress",
		Rank: "V", LastDispatchSeq: 1})
	if c.otherPull {
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-300", Repo: "sjawhar/legion", Number: 50,
			Branch: otherIssueBranch, Base: "main", HeadSHA: "head-50", Failing: []string{}})
	}
	if c.carriedFirst {
		seedPR(t, pool, carrierOf50())
	}
	if c.child {
		parent := "LEGION-300"
		child := storedIssue(t, pool, "LEGION-208")
		child.Parent, child.Tree = &parent, parent
		seedIssue(t, pool, child)
		seedTreeLifecycle(t, pool, parent)
		if got := storedIssue(t, pool, "LEGION-208"); got.Parent == nil || *got.Parent != parent || got.Tree != parent {
			t.Fatalf("premise: LEGION-208 is %+v, want a child of %s in its tree", got, parent)
		}
	}
	if c.doneFirst {
		mustTake(t, "the close of LEGION-208 before #42's merge", apply("closed-208", intake.DispatchIssue{Key: "LEGION-208",
			ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.closed", Status: record.DoneStatus, Title: "root", Rank: "U"}))
		if got := storedIssue(t, pool, "LEGION-208").Phase; got != phase.Done {
			t.Fatalf("premise: LEGION-208 after its close stands at %s, want %s", got, phase.Done)
		}
	}
	merge := ownMergedFact()
	merge.Base, merge.MergedAt = c.base, linkedAt.Add(time.Minute)
	mustTake(t, "the merge of #42 into "+c.base, apply("merged-42", merge))
	if pr := storedPullRequest(t, pool, "sjawhar/legion", 42); pr == nil || pr.State != record.PullRequestMerged ||
		pr.MergedIntoIssueBase != c.stacked {
		t.Errorf("after its merge into %s #42 is %+v, want it merged with MergedIntoIssueBase %t", c.base, pr, c.stacked)
	}
	return pool, apply
}

// carrierOf50 is LEGION-300's #50 merged from otherIssueBranch into main two minutes after
// linkedAt, a minute after mergedIntoBase's merge of #42.
func carrierOf50() record.PullRequest {
	return record.PullRequest{State: record.PullRequestMerged, Issue: "LEGION-300", Repo: "sjawhar/legion", Number: 50,
		Branch: otherIssueBranch, Base: "main", HeadSHA: "head-50", MergeSHA: "merge-50", MergedAt: linkedAt.Add(2 * time.Minute),
		Failing: []string{}}
}

// A merge of the own pull request of the task that merges into another issue's branch
// (record.PullRequest.MergedIntoIssueBase) is no merge of the issue: it takes no merge and moves no
// phase (merged), so the work of the other tasks has not merged in it, and it queues the close of
// none of their open pull requests (closeOtherTaskPullRequests). LEGION-208's task a, which merges,
// holds #42; b's #45 and c's #46 are open. #42 merges into another issue's branch, and the outbox
// holds no close: the branch of LEGION-300 with its open #50, the same branch while LEGION-300 has
// opened no pull request yet, as a root or as LEGION-208's parent, the join branches Legion makes
// for LEGION-300's tasks, and the branch of LEGION-999, an issue the record does not hold. The
// controls are the merges into main, the issue's own base, for a root and for a child, into a
// branch of no Legion name and into the issue's own join branch, which queue the close of #45 and
// #46, "Merged in #42.".
//
// The fault it catches is a merge into another issue's branch that closes the open pull requests of
// the other tasks, as if their work had merged in the issue's merge. The branch name identifies
// another issue even when no pull request is recorded on it.
func TestAMergeIntoAnotherIssuesBranchClosesNoOtherTasksPullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		merge mergeCase
		want  []record.TaskPullRequestsClose
	}{
		{"into another issue's branch", mergeCase{base: otherIssueBranch, otherPull: true, stacked: true}, noCloses},
		{"into another issue's branch, which holds no pull request yet", mergeCase{base: otherIssueBranch, stacked: true}, noCloses},
		{"a child's into its parent's branch, which holds no pull request yet", mergeCase{base: otherIssueBranch, child: true, stacked: true}, noCloses},
		{"into the branch of an issue the record does not hold", mergeCase{base: unrecordedIssueBranch, stacked: true}, noCloses},
		{"into the issue's own base", mergeCase{base: "main", otherPull: true}, closesOf42},
		{"into the issue's own base, the other issue with no pull request", mergeCase{base: "main"}, closesOf42},
		{"a child's into its own base", mergeCase{base: "main", child: true}, closesOf42},
		{"into a branch of no Legion name", mergeCase{base: "release/2026-12"}, closesOf42},
		{"into another issue's join branch", mergeCase{base: otherJoinBranch, stacked: true}, noCloses},
		{"into the join branch of another issue's task", mergeCase{base: claim.TaskBranch("LEGION-300", "b") + claim.JoinBranchSuffix, stacked: true}, noCloses},
		{"into the issue's own join branch", mergeCase{base: claim.IssueBranch("LEGION-208") + claim.JoinBranchSuffix}, closesOf42},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, _ := mergedIntoBase(t, tc.merge)
			if closes := pullRequestCloses(t, pool); !reflect.DeepEqual(closes, tc.want) {
				t.Fatalf("the rows that close pull requests after the merge of #42 into %s = %+v, want %+v", tc.merge.base, closes, tc.want)
			}
		})
	}
}

// After a merge of the own pull request of the task that merges into another issue's branch, the
// close of another task's open pull request is a close without a merge: that merge closed nothing
// and merged no work of the issue (closingMerge). So a person's close of b's #45, after a's #42
// merged into the branch of LEGION-300, with its open #50 or with no pull request yet, tells the
// architect in pr-closed-others-open, naming #45 closed and #46 still open. The control is the same
// close after #42 merged into main, the close that merge queued, which tells nobody
// (closedAfterMerge).
//
// The fault it catches is a close handler that reads every merge of the task that merges as the
// one that queued the close, under which the architect never learns that #45 closed with its work
// unmerged.
func TestACloseAfterAMergeIntoAnotherIssuesBranchIsACloseWithoutAMerge(t *testing.T) {
	t.Parallel()

	for name, merge := range map[string]mergeCase{
		"after the merge into another issue's branch":                                  {base: otherIssueBranch, otherPull: true, stacked: true},
		"after the merge into another issue's branch, which holds no pull request yet": {base: otherIssueBranch, stacked: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, apply := mergedIntoBase(t, merge)
			mustTake(t, "a person's close of #45", apply("closed-45", closeOf(45, 2)))
			told := noticesOf(t, pool, "LEGION-208", "pr-closed-others-open")
			if len(told) != 1 {
				t.Fatalf("a person's close of #45 after #42 merged into %s sent pr-closed-others-open %+v, want one: #46 is still open",
					merge.base, told)
			}
			for _, name := range []string{"sjawhar/legion#45", "sjawhar/legion#46"} {
				if !strings.Contains(told[0].Reason, name) {
					t.Fatalf("the notice of a person's close of #45 = %q, want it to name %s", told[0].Reason, name)
				}
			}
		})
	}

	t.Run("after the merge into the issue's own base", func(t *testing.T) {
		t.Parallel()
		pool, apply := mergedIntoBase(t, mergeCase{base: "main", otherPull: true})
		mustTake(t, "Legion's close of #45", apply("closed-45", closeOf(45, 2)))
		toldNoClose(t, pool, "LEGION-208", "Legion's close of #45")
	})
}

// The merge that carries the stacked merge of the task that merges on to a branch that is not
// another issue's closes the other tasks' open pull requests, as a merge into the issue's own base
// does (closeOtherTasksOnceCarried), and the close GitHub then reports is Legion's own and tells
// nobody (closingMerge). It reads no stacked check wait, and the engine here runs no checking role.
// a's #42 merges into the branch of LEGION-300, and LEGION-300's #50 then merges that branch into
// main, LEGION-208 still in merging: the outbox holds the close of #45 and #46, "Merged in #42.".
// The same holds where the record held #50's merge before #42's merge came (found at #42's merge),
// the same where LEGION-208 was already done when #42's merge came, and where the record holds
// #50's merge with no event applied (found at LEGION-208's close). Where #50 merges into another
// issue's join branch instead, the change is stranded, and where #50 has not merged, nothing
// carries it: neither closes anything, and a person's close of #45 is a close without a merge. The
// control is #42's merge into main.
//
// The fault it catches is a stacked merge whose carrier never closes the other tasks' pull
// requests, which then stay open, each holding the issue's close, after their work reached main.
func TestAStackedMergeClosesTheOtherTasksPullRequestsOnceCarried(t *testing.T) {
	t.Parallel()
	strandedOn := claim.IssueBranch("LEGION-400") + claim.JoinBranchSuffix
	for _, tc := range []struct {
		name string
		base string
		// carry is where LEGION-300's #50 merges by its event, "" for not at all; carriedFirst
		// records #50 merged before #42's merge; doneFirst closes LEGION-208 before #42's merge;
		// atClose records #50 merged after #42's merge with no event, then closes LEGION-208.
		carry        string
		carriedFirst bool
		doneFirst    bool
		atClose      bool
		want         []record.TaskPullRequestsClose
	}{
		{name: "carried into main", base: otherIssueBranch, carry: "main", want: closesOf42},
		{name: "carrier recorded before the stacked merge", base: otherIssueBranch, carriedFirst: true, want: closesOf42},
		{name: "issue done before its stacked merge, carrier recorded before it", base: otherIssueBranch, carriedFirst: true, doneFirst: true, want: closesOf42},
		{name: "carrier recorded with no event, found at the close", base: otherIssueBranch, atClose: true, want: closesOf42},
		{name: "stranded on another issue's join branch", base: otherIssueBranch, carry: strandedOn, want: noCloses},
		{name: "not carried yet", base: otherIssueBranch, want: noCloses},
		{name: "control: into the issue's own base", base: "main", want: closesOf42},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stacked := tc.base != "main"
			pool, apply := mergedIntoBase(t, mergeCase{base: tc.base, otherPull: !tc.carriedFirst, carriedFirst: tc.carriedFirst,
				doneFirst: tc.doneFirst, stacked: stacked})
			if tc.carry != "" {
				carry := intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 50, HeadSHA: "head-50", MergeSHA: "merge-50",
					Base: tc.carry, MergedAt: linkedAt.Add(2 * time.Minute)}
				mustTake(t, "the merge of #50 into "+tc.carry, apply("merged-50", carry))
				if pr := storedPullRequest(t, pool, "sjawhar/legion", 50); pr == nil || pr.State != record.PullRequestMerged || pr.Base != tc.carry {
					t.Fatalf("premise: #50 after its merge into %s = %+v, want it merged there", tc.carry, pr)
				}
			}
			if tc.atClose {
				seedPR(t, pool, carrierOf50())
				if closes := pullRequestCloses(t, pool); !reflect.DeepEqual(closes, noCloses) {
					t.Fatalf("premise: with #50's merge recorded and no event applied, the rows that close pull requests = %+v, want none before the close", closes)
				}
				mustTake(t, "the close of LEGION-208", apply("closed-208", intake.DispatchIssue{Key: "LEGION-208", ResolvedRepo: "sjawhar/legion",
					Seq: 2, Type: "issue.closed", Status: record.DoneStatus, Title: "root", Rank: "U"}))
				if got := storedIssue(t, pool, "LEGION-208").Phase; got != phase.Done {
					t.Fatalf("premise: LEGION-208 after its close stands at %s, want %s", got, phase.Done)
				}
			}
			if closes := pullRequestCloses(t, pool); !reflect.DeepEqual(closes, tc.want) {
				t.Fatalf("the rows that close pull requests after #42 merged into %s and #50 merged into %q = %+v, want %+v",
					tc.base, tc.carry, closes, tc.want)
			}
			mustTake(t, "the close of #45", apply("closed-45", closeOf(45, 3)))
			if reflect.DeepEqual(tc.want, noCloses) {
				if told := noticesOf(t, pool, "LEGION-208", "pr-closed-others-open"); len(told) != 1 {
					t.Fatalf("a person's close of #45 sent pr-closed-others-open %+v, want one: nothing carried #42's merge to main", told)
				}
				return
			}
			toldNoClose(t, pool, "LEGION-208", "Legion's close of #45")
		})
	}

	// The walk down from a carrier (closeOtherTasksCarriedBy) reaches a stacked merge two bases below
	// it, of an issue already done: #42 merges into LEGION-300's branch, LEGION-208 closes,
	// LEGION-300's #50 merges into LEGION-400's branch, and LEGION-400's #60 merges that into main.
	// Only the walk from #60's branch down to LEGION-300's finds #42; the close of LEGION-208 found
	// no carrier yet, and #50's merge into another issue's branch carries nothing on.
	t.Run("carried through a deeper base after the issue is done", func(t *testing.T) {
		t.Parallel()
		pool, apply := mergedIntoBase(t, mergeCase{base: otherIssueBranch, otherPull: true, stacked: true})
		deeper := claim.IssueBranch("LEGION-400")
		seedIssue(t, pool, record.Issue{Key: "LEGION-400", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: "LEGION-400", Project: "LEGION", Title: "deeper", Phase: phase.Implementing, Generation: 1, Status: "in_progress",
			Rank: "W", LastDispatchSeq: 1})
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-400", Repo: "sjawhar/legion", Number: 60,
			Branch: deeper, Base: "main", HeadSHA: "head-60", Failing: []string{}})
		mustTake(t, "the close of LEGION-208", apply("closed-208", intake.DispatchIssue{Key: "LEGION-208", ResolvedRepo: "sjawhar/legion",
			Seq: 2, Type: "issue.closed", Status: record.DoneStatus, Title: "root", Rank: "U"}))
		if got := storedIssue(t, pool, "LEGION-208").Phase; got != phase.Done {
			t.Fatalf("premise: LEGION-208 after its close stands at %s, want %s", got, phase.Done)
		}
		mustTake(t, "the merge of #50 into "+deeper, apply("merged-50", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 50,
			HeadSHA: "head-50", MergeSHA: "merge-50", Base: deeper, MergedAt: linkedAt.Add(2 * time.Minute)}))
		if pr := storedPullRequest(t, pool, "sjawhar/legion", 50); pr == nil || pr.State != record.PullRequestMerged || !pr.MergedIntoIssueBase {
			t.Fatalf("premise: #50 after its merge into %s = %+v, want it merged into another issue's branch", deeper, pr)
		}
		if closes := pullRequestCloses(t, pool); !reflect.DeepEqual(closes, noCloses) {
			t.Fatalf("premise: the rows that close pull requests before #60's merge = %+v, want none", closes)
		}
		mustTake(t, "the merge of #60 into main", apply("merged-60", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 60,
			HeadSHA: "head-60", MergeSHA: "merge-60", Base: "main", MergedAt: linkedAt.Add(3 * time.Minute)}))
		if closes := pullRequestCloses(t, pool); !reflect.DeepEqual(closes, closesOf42) {
			t.Fatalf("the rows that close pull requests after #60 merged %s into main = %+v, want %+v: its walk down reaches #42 on %s",
				deeper, closes, closesOf42, otherIssueBranch)
		}
	})
}

// Once the child starts another change, the older merge can still be carried but it cannot
// close any pull request that the new tasks opened.
func TestAnOldStackedMergeDoesNotCloseTasksOfTheNextChange(t *testing.T) {
	t.Parallel()
	const child, repo = "LEGION-208", "sjawhar/legion"
	pool, apply := mergedIntoBase(t, mergeCase{base: otherIssueBranch, otherPull: true, stacked: true, child: true})
	issue := storedIssue(t, pool, child)
	if issue.Phase != phase.Verifying {
		t.Fatalf("premise: the child's stacked merge left it in %s, want verifying", issue.Phase)
	}
	engine := noCheckEngine()
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		_, err := engine.StartNextChange(ctx, tx, issue, nil, ChangeInPlace(issue))
		return err
	})
	issue = storedIssue(t, pool, child)
	if !record.OnNextChange(issue) || issue.NextChangeFollows != 42 || storedPullRequest(t, pool, repo, 42) != nil {
		t.Fatalf("premise: the old merged row is not cleared by the change: %+v", issue)
	}
	seedTasks(t, pool, child, issue.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, needs: []string{"b"},
			state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"},
			state: record.TaskRunning, place: stepPlace(1)})
	for _, task := range []struct {
		id     string
		number int
	}{{"a", 54}, {"b", 55}} {
		branch := claim.IssueBranch(child) + "." + task.id + "-next"
		seedTaskBranch(t, pool, child, task.id, branch)
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: child, Repo: repo, Number: task.number,
			Branch: branch, HeadSHA: "next-head-" + task.id, Base: "main"})
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		rows, err := record.NewStore().TaskPullRequestRows(t.Context(), tx, child)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if row.Number == 55 && row.Task == "b" && row.State == record.PullRequestOpen {
				return nil
			}
		}
		t.Fatalf("premise: the new task's open pull request #55 is absent from %+v", rows)
		return nil
	})
	mustTake(t, "the older merge's carrier", apply("merged-50", intake.PullRequestMerged{Repo: repo, Number: 50,
		HeadSHA: "head-50", MergeSHA: "merge-50", Base: "main", MergedAt: linkedAt.Add(2 * time.Minute)}))
	if closes := pullRequestCloses(t, pool); len(closes) != 0 {
		t.Fatalf("the old merge queued closes of the new change's pull requests: %+v", closes)
	}
}
