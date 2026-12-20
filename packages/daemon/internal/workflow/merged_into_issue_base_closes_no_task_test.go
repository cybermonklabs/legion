package workflow

import (
	"reflect"
	"strings"
	"testing"
	"time"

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
// LEGION-208 is a child of LEGION-300 (child), and whether the merge went into another issue's
// branch (record.PullRequest.MergedIntoIssueBase, stacked).
type mergeCase struct {
	base      string
	otherPull bool
	child     bool
	stacked   bool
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
	merge := ownMergedFact()
	merge.Base, merge.MergedAt = c.base, linkedAt.Add(time.Minute)
	mustTake(t, "the merge of #42 into "+c.base, apply("merged-42", merge))
	if pr := storedPullRequest(t, pool, "sjawhar/legion", 42); pr == nil || pr.State != record.PullRequestMerged ||
		pr.MergedIntoIssueBase != c.stacked {
		t.Errorf("after its merge into %s #42 is %+v, want it merged with MergedIntoIssueBase %t", c.base, pr, c.stacked)
	}
	return pool, apply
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
// the other tasks, as if their work had merged in the issue's merge, the old judge that asked
// whether that issue had a pull request among them.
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
