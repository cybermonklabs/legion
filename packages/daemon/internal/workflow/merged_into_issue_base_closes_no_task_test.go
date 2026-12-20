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

// otherIssueBranch is the branch of LEGION-300's open pull request #50, which
// mergedIntoBase seeds: a merge into it is a merge into another issue's branch.
var otherIssueBranch = claim.IssueBranch("LEGION-300")

// mergedIntoBase is mergesAfterTwo with LEGION-300's pull request #50 open on otherIssueBranch, after
// the merge of a's own #42 into base. stacked is whether that merge went into another issue's
// branch (record.PullRequest.MergedIntoIssueBase), a premise the test fails on where the record
// says otherwise.
func mergedIntoBase(t *testing.T, base string, stacked bool) (*pgxpool.Pool, func(string, intake.Fact) intake.Result) {
	t.Helper()
	pool, apply := mergesAfterTwo(t)
	seedIssue(t, pool, record.Issue{Key: "LEGION-300", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-300", Project: "LEGION", Title: "other", Phase: phase.Implementing, Generation: 1, Status: "in_progress",
		Rank: "V", LastDispatchSeq: 1})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-300", Repo: "sjawhar/legion", Number: 50,
		Branch: otherIssueBranch, Base: "main", HeadSHA: "head-50", Failing: []string{}})
	merge := ownMergedFact()
	merge.Base, merge.MergedAt = base, linkedAt.Add(time.Minute)
	mustTake(t, "the merge of #42 into "+base, apply("merged-42", merge))
	if pr := storedPullRequest(t, pool, "sjawhar/legion", 42); pr == nil || pr.State != record.PullRequestMerged ||
		pr.MergedIntoIssueBase != stacked {
		t.Fatalf("premise: after its merge into %s #42 is %+v, want it merged with MergedIntoIssueBase %t", base, pr, stacked)
	}
	return pool, apply
}

// A merge of the own pull request of the task that merges into another issue's branch
// (record.PullRequest.MergedIntoIssueBase) is no merge of the issue: it takes no merge and moves no
// phase (merged), so the work of the other tasks has not merged in it, and it queues the close of
// none of their open pull requests (closeOtherTaskPullRequests). LEGION-208's task a, which merges,
// holds #42; b's #45 and c's #46 are open. #42 merges into the branch of LEGION-300's open #50, and
// the outbox holds no close. The control is the same merge into main, the issue's own base, which
// queues the close of #45 and #46, "Merged in #42.".
//
// The fault it catches is a merge into another issue's branch that closes the open pull requests of
// the other tasks, as if their work had merged in the issue's merge.
func TestAMergeIntoAnotherIssuesBranchClosesNoOtherTasksPullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		base    string
		stacked bool
		want    []record.TaskPullRequestsClose
	}{
		{"into another issue's branch", otherIssueBranch, true, []record.TaskPullRequestsClose{}},
		{"into the issue's own base", "main", false,
			[]record.TaskPullRequestsClose{{Generation: 1, Numbers: []int{45, 46}, Comment: "Merged in #42."}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, _ := mergedIntoBase(t, tc.base, tc.stacked)
			if closes := pullRequestCloses(t, pool); !reflect.DeepEqual(closes, tc.want) {
				t.Fatalf("the rows that close pull requests after the merge of #42 into %s = %+v, want %+v", tc.base, closes, tc.want)
			}
		})
	}
}

// After a merge of the own pull request of the task that merges into another issue's branch, the
// close of another task's open pull request is a close without a merge: that merge closed nothing
// and merged no work of the issue (closingMerge). So a person's close of b's #45, after a's #42
// merged into the branch of LEGION-300's open #50, tells the architect in pr-closed-others-open,
// naming #45 closed and #46 still open. The control is the same close after #42 merged into main,
// the close that merge queued, which tells nobody (closedAfterMerge).
//
// The fault it catches is a close handler that reads every merge of the task that merges as the
// one that queued the close, under which the architect never learns that #45 closed with its work
// unmerged.
func TestACloseAfterAMergeIntoAnotherIssuesBranchIsACloseWithoutAMerge(t *testing.T) {
	t.Parallel()

	t.Run("after the merge into another issue's branch", func(t *testing.T) {
		t.Parallel()
		pool, apply := mergedIntoBase(t, otherIssueBranch, true)
		mustTake(t, "a person's close of #45", apply("closed-45", closeOf(45, 2)))
		told := noticesOf(t, pool, "LEGION-208", "pr-closed-others-open")
		if len(told) != 1 {
			t.Fatalf("a person's close of #45 after #42 merged into %s sent pr-closed-others-open %+v, want one: #46 is still open",
				otherIssueBranch, told)
		}
		for _, name := range []string{"sjawhar/legion#45", "sjawhar/legion#46"} {
			if !strings.Contains(told[0].Reason, name) {
				t.Fatalf("the notice of a person's close of #45 = %q, want it to name %s", told[0].Reason, name)
			}
		}
	})

	t.Run("after the merge into the issue's own base", func(t *testing.T) {
		t.Parallel()
		pool, apply := mergedIntoBase(t, "main", false)
		mustTake(t, "Legion's close of #45", apply("closed-45", closeOf(45, 2)))
		toldNoClose(t, pool, "LEGION-208", "Legion's close of #45")
	})
}
