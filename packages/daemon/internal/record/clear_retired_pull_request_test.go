package record_test

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	. "github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

// A clear must not save task a's retired #41 as the merge of the task that reused its branch.
// The newer merge, #42, was recorded without a clock. The control leaves #41 unretired:
// it still wins because the clear can date its merge.
func TestClearGenerationDoesNotSaveARetiredPullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		retire bool
	}{
		{name: "unretired control"},
		{name: "retired", retire: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st, records := migratedStore(t), NewStore()
			issue := issueFixture(planIssue)
			issue.Parent = nil
			const first, replacement = "a", "default"
			var want Merge
			inTx(t, st, func(tx pgx.Tx) {
				must(t, recordtest.WriteIssue(ctx, tx, records, issue))
				version := PlanVersion{Issue: issue.Key, Generation: issue.Generation, Version: 1, ArtifactID: planAuthor,
					Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
				putPlan(t, tx, version, []PlanTask{{Issue: issue.Key, Generation: issue.Generation, Task: first,
					PlanVersion: 1, BlockText: "Build.", State: TaskRunning, Place: TaskPlace{Kind: PlaceStep, Position: 1}}}, nil)
				a := taskOf(t, tx, issue.Key, issue.Generation, first)
				branch, err := records.AssignTaskBranch(ctx, tx, a.ID)
				must(t, err)
				mergedAt := planGivenAt.Add(2 * time.Minute)
				old := PullRequest{Issue: issue.Key, Repo: issue.Repo, Number: 41, Branch: branch, Base: issue.DefaultBranch,
					HeadSHA: strings.Repeat("a", 40), HeadUpdatedAt: mergedAt.Add(-time.Minute), MergeSHA: strings.Repeat("b", 40),
					State: PullRequestMerged, MergedAt: mergedAt, MergedAsOwn: true, Failing: []string{}}
				must(t, records.PutPullRequest(ctx, tx, old))
				must(t, records.StopTask(ctx, tx, a.ID, "Replaced by the new plan"))
				must(t, records.DeleteTasks(ctx, tx, issue.Key, issue.Generation, []string{first}))
				version.Version, version.GivenAt = 2, mergedAt.Add(time.Minute)
				putPlan(t, tx, version, []PlanTask{{Issue: issue.Key, Generation: issue.Generation, Task: replacement,
					PlanVersion: 2, BlockText: "Finish.", State: TaskWaiting}}, nil)
				b := taskOf(t, tx, issue.Key, issue.Generation, replacement)
				gotBranch, err := records.AssignTaskBranch(ctx, tx, b.ID)
				must(t, err)
				allocation := taskOf(t, tx, issue.Key, issue.Generation, replacement).BranchAllocation
				if gotBranch != branch || allocation == 0 {
					t.Fatalf("replacement took branch %q with allocation %d, want a new allocation on %q", gotBranch, allocation, branch)
				}
				if tc.retire {
					must(t, RetireTaskRefPullRequests(ctx, tx, issue.Key, issue.GitHubRepo, []int{old.Number}))
				}
				_, err = KeepTaskRefStart(ctx, tx, allocation, branch, old.MergeSHA)
				must(t, err)
				must(t, CheckTaskRefStart(ctx, tx, allocation, branch))
				must(t, FinishTaskRefStart(ctx, tx, allocation, branch))

				newPR := old
				newPR.Number, newPR.HeadSHA, newPR.MergeSHA = 42, strings.Repeat("c", 40), strings.Repeat("d", 40)
				newPR.MergedAt, newPR.HeadUpdatedAt = time.Time{}, time.Time{}
				must(t, records.PutPullRequest(ctx, tx, newPR))
				want = old.MergeSnapshot()
				if tc.retire {
					want = newPR.MergeSnapshot()
				}
				own, err := records.MergePullRequest(ctx, tx, issue.Key, replacement)
				must(t, err)
				if own == nil || own.Number != want.Number {
					t.Fatalf("replacement task's merge pull request = %+v, want #%d", own, want.Number)
				}
				_, err = records.ClearGeneration(ctx, tx, issue, forgetNothing)
				must(t, err)
				cleared, _, err := records.PullRequestOpening(ctx, tx, old.Repo, "", old.Number, issue.Key, branch)
				must(t, err)
				if !cleared.Clock.Equal(old.HeadUpdatedAt) || cleared.RetiredTask != tc.retire {
					t.Fatalf("clear of #41 = %+v, want its head clock and retired = %t", cleared, tc.retire)
				}
			})
			if got := readIssue(t, st, records, issue.Key).Merge; got != want {
				t.Fatalf("merge snapshot after clear = %+v, want %+v", got, want)
			}
		})
	}
}
