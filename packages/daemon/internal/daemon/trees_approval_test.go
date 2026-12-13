package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

// An approving review owes its issue's slot where its issue stands in reviewing: the move out of
// reviewing binds the slot past the review (record.SlotRule.BindsPastReview, the daemon's own
// rule), and admission restores it in the same fact (admit's SettleFact, restoreOwedSlots), an
// admission grant that reads the project's live issues and writes its slots. So the approval reads,
// in its transaction and before it takes any lock, whether its issue stands in reviewing
// (treelock.ForApproval). Where it does, the take answers treelock.ErrConditionFailed before it
// takes anything, and the approval runs again exclusive, as a grant must; its handlers run once,
// under the exclusive barrier. Where it does not, it takes its pull request's tree. So an approval
// of a pull request whose issue stands in reviewing takes the exclusive barrier on its only take,
// with the fallback named "condition", and an approval of one whose issue stands in implementing
// takes that issue's tree with no fallback. The control is the pull request's tree for every
// approval: the first approval then takes its tree first, and the test fails on its takes.
func TestAnApprovalThatOwesASlotRunsExclusiveFromItsFirstTake(t *testing.T) {
	// Not parallel: treelock.UseHooks and the default logger are the process's.
	const reviewing, implementing = "CAPTURE-1", "CAPTURE-2"
	pool := isolatedOutboxPool(t)
	w := guardRuntime(t, pool)
	for _, tree := range []string{reviewing, implementing} {
		seedLiveTree(t, pool, tree)
		seedTickMirror(t, pool, tree, "in_progress", 1)
	}
	seedMergeTreePullRequest(t, pool, reviewing, 1, "main", "open", "")
	seedMergeTreePullRequest(t, pool, implementing, 2, "main", "open", "")
	for key, at := range map[string]string{reviewing: "reviewing", implementing: "implementing"} {
		if _, err := pool.Exec(context.Background(), `update issues set phase = $2 where key = $1`, key, at); err != nil {
			t.Fatalf("move %s to %s: %v", key, at, err)
		}
	}
	takes := &takeRecord{}
	useTakeHolds(t, takes.hook)
	fallbacks := fallbackLines(t)
	approve := func(name string, number int, issue string) []string {
		t.Helper()
		before := len(fallbacks())
		review := intake.PullRequestReview{Repo: "acme/widgets", Number: number, ID: int64(number), SubmittedAt: time.Now().UTC(),
			State: "approved", CommitID: "aaaa" + issue, HeadSHA: "aaaa" + issue, Author: "legion-reviewer[bot]"}
		if _, err := intake.ApplyFact(markHold(context.Background(), name), w.pool, "github", name, review, w.handlers...); err != nil {
			// The handlers' answer to this fixture is not judged: the test judges the scope.
			t.Logf("%s: the handlers answered %v (not judged)", name, err)
		}
		return fallbacks()[before:]
	}
	if got := approve("approval-reviewing", 1, reviewing); !slices.Equal(got, []string{"intake.PullRequestReview (condition)"}) {
		t.Errorf("the approval of %s's pull request, its issue in reviewing, fell back %v, want its one condition fallback", reviewing, got)
	}
	if got := takes.of("approval-reviewing"); !slices.Equal(got, []string{"exclusive []"}) {
		t.Errorf("the approval of %s's pull request, its issue in reviewing, took %v, want the exclusive barrier alone", reviewing, got)
	}
	if got := approve("approval-implementing", 2, implementing); len(got) != 0 {
		t.Errorf("the approval of %s's pull request, its issue in implementing, fell back %v, want none", implementing, got)
	}
	if got := takes.of("approval-implementing"); !slices.Equal(got, []string{"trees [" + implementing + "]"}) {
		t.Errorf("the approval of %s's pull request, its issue in implementing, took %v, want its tree's key alone", implementing, got)
	}
}
