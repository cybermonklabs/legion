package workflow

import (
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

// mergesAfterTwo is the root standing in merging on a plan of three tasks: a needs b and c, so a
// is the task that merges, and stands at its merge, its pull request #42 on the issue's branch; b
// and c are done, b's pull request #45 open on b's own branch and c's #46 open on c's.
func mergesAfterTwo(t *testing.T) (*pgxpool.Pool, func(string, intake.Fact) intake.Result) {
	t.Helper()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Merging)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, needs: []string{"b", "c"},
			state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceMerge}},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskDone},
		planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-3"}, state: record.TaskDone})
	seedTaskBranch(t, pool, root.Key, "a", claim.IssueBranch(root.Key))
	for task, number := range map[string]int{"b": 45, "c": 46} {
		branch := claim.IssueBranch(root.Key) + "." + task
		seedTaskBranch(t, pool, root.Key, task, branch)
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: number,
			Branch: branch, HeadSHA: "head-" + task, Failing: []string{}})
	}
	return pool, applyFacts(t, pool, noCheckEngine())
}

// closeOf is GitHub's close of pull request number of sjawhar/legion, minutes after linkedAt.
func closeOf(number, minutes int) intake.PullRequestClosed {
	return intake.PullRequestClosed{Repo: "sjawhar/legion", Number: number, HeadSHA: "head-" + map[int]string{45: "b", 46: "c"}[number],
		UpdatedAt: linkedAt.Add(time.Duration(minutes) * time.Minute)}
}

func absorbClose(t *testing.T, pool *pgxpool.Pool, closed intake.PullRequestClosed, source record.TaskMergeSource) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutTaskPullRequestAbsorption(t.Context(), tx, record.TaskPullRequestAbsorption{
			Issue: "LEGION-208", Generation: 1, Repo: closed.Repo, Number: closed.Number, HeadSHA: closed.HeadSHA,
			MergeRepo: source.Repo, MergeNumber: source.MergeNumber, CarrierNumber: source.CarrierNumber, CarrierSHA: source.CarrierSHA,
		})
	})
}

// toldNoClose fails the test where key's architect holds a notice of a close without a merge, or
// the outbox holds a read of the branches of key's tasks, which decides such a close.
func toldNoClose(t *testing.T, pool *pgxpool.Pool, key, after string) {
	t.Helper()
	for _, kind := range []record.NoticeKind{"pr-closed-others-open", "pr-closed-unmerged"} {
		if told := noticesOf(t, pool, key, kind); len(told) != 0 {
			t.Fatalf("after %s %s's architect holds %s %+v, want none: Legion closed the pull request itself after the work it holds merged", after, key, kind, told)
		}
	}
	if reads := branchReadsOf(t, pool, key); len(reads) != 0 {
		t.Fatalf("after %s the outbox holds the branch reads %+v, want none: nothing of a close without a merge is left to decide", after, reads)
	}
}

// The merge of the pull request of the task that merges queues the close of each other task's open
// pull request, and Legion closes them itself (closeOtherTaskPullRequests). The close GitHub then
// reports for each is no close without a merge: the work it holds merged in #42. So neither the
// close of #45, while #46 is still open, nor the close of #46, the last one, tells the architect
// anything, and neither queues the read of the task branches that decides a close without a merge.
// A person's close of #45 before the merge is a close without a merge, and the architect is told as
// before, in pr-closed-others-open, naming #45 closed and #42 and #46 still open.
//
// The fault it catches is the close of a pull request that the merge queued, told to the owner as
// a close without a merge, and the last one decided as one (its control is the person's close,
// which a closed handler that told nobody of any close would also leave untold).
func TestLegionsCloseOfTheOtherTasksPullRequestsAfterTheMergeTellsNobody(t *testing.T) {
	t.Parallel()

	t.Run("Legion's own close after the merge", func(t *testing.T) {
		t.Parallel()
		pool, apply := mergesAfterTwo(t)
		mustTake(t, "the merge of #42", apply("merged-42", ownMergedFact()))
		want := closesOf42
		if closes := pullRequestCloses(t, pool); !reflect.DeepEqual(closes, want) {
			t.Fatalf("premise: the rows that close pull requests after the merge of #42 = %+v, want %+v", closes, want)
		}
		absorbClose(t, pool, closeOf(45, 2), *want[0].AbsorbedBy)
		absorbClose(t, pool, closeOf(46, 3), *want[0].AbsorbedBy)
		mustTake(t, "Legion's close of #45", apply("closed-45", closeOf(45, 2)))
		toldNoClose(t, pool, "LEGION-208", "Legion's close of #45")
		mustTake(t, "Legion's close of #46", apply("closed-46", closeOf(46, 3)))
		toldNoClose(t, pool, "LEGION-208", "Legion's close of #46")
		if pr := storedPullRequest(t, pool, "sjawhar/legion", 46); pr == nil || pr.State != record.PullRequestClosed {
			t.Fatalf("after Legion's close of #46 the record holds %+v, want it closed", pr)
		}
	})

	t.Run("a person's close before the merge", func(t *testing.T) {
		t.Parallel()
		pool, apply := mergesAfterTwo(t)
		mustTake(t, "a person's close of #45", apply("closed-45", closeOf(45, 2)))
		told := noticesOf(t, pool, "LEGION-208", "pr-closed-others-open")
		if len(told) != 1 {
			t.Fatalf("a person's close of #45 sent pr-closed-others-open %+v, want one: #42 and #46 are still open", told)
		}
		for _, name := range []string{"sjawhar/legion#45", "sjawhar/legion#42", "sjawhar/legion#46"} {
			if !strings.Contains(told[0].Reason, name) {
				t.Fatalf("the notice of a person's close of #45 = %q, want it to name %s", told[0].Reason, name)
			}
		}
	})
	t.Run("a person's close of an unabsorbed head after the merge", func(t *testing.T) {
		t.Parallel()
		pool, apply := mergesAfterTwo(t)
		mustTake(t, "the merge of #42", apply("merged-42", ownMergedFact()))
		closed := closeOf(45, 2)
		absorbClose(t, pool, closed, *closesOf42[0].AbsorbedBy)
		closed.HeadSHA = "new-unabsorbed-head"
		mustTake(t, "the close of a new head after the merge", apply("closed-45", closed))
		if told := noticesOf(t, pool, "LEGION-208", "pr-closed-others-open"); len(told) != 1 {
			t.Fatalf("an old receipt suppressed notice of the unabsorbed head: %+v; want one notice", told)
		}
	})
}
