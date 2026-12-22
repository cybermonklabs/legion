package workflow

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The merges of a run (mergesOfRun) are every taken merge of each of its tasks that merges by
// itself. LEGION-209's plan holds tasks a and b, which need nothing of each other, so each merges by
// itself, and each is done at its merge with its own pull request merged as its own: #43 of a and
// #45 of b. The run's merges, which the leave's production checks, the merge snapshot and the close
// read, are #43 and #45, in task order.
//
// The fault it catches is a read of the run's merges that reads one merge for the issue and so
// drops a merging task's merged pull request as another task's (its control: the issue's one
// merging task read for the run, record.Store.MergePullRequestRow of no task, under which a plan of
// two tasks that merge reads no own pull request and the run counts no merge).
func TestTheMergesOfARunAreEachMergingTasksOwnMerge(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, stepRoot(t, pool, phase.Implementing), phase.Implementing)
	child := stepChildOn(t, pool, "LEGION-209", phase.Merging, func() {
		seedTasks(t, pool, "LEGION-209", 3,
			planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskDone,
				place: record.TaskPlace{Kind: record.PlaceMerge}},
			planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskDone,
				place: record.TaskPlace{Kind: record.PlaceMerge}})
	})
	branches := map[string]string{}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		for _, task := range []string{"a", "b"} {
			branch, err := record.NewStore().AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, record.NewStore(), child.Key, child.Generation, task))
			if err != nil {
				return err
			}
			branches[task] = branch
		}
		return nil
	})
	if branches["a"] == "" || branches["b"] == "" || branches["a"] == branches["b"] {
		t.Fatalf("the tasks of LEGION-209 took the branches %v, want a branch of its own for each", branches)
	}
	seedPR(t, pool, record.PullRequest{State: record.PullRequestMerged, Issue: child.Key, Repo: "sjawhar/legion", Number: 43, Branch: branches["a"],
		Base: "main", HeadSHA: "head-a", MergeSHA: "merge-43", MergedAsOwn: true, Failing: []string{}})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestMerged, Issue: child.Key, Repo: "sjawhar/legion", Number: 45, Branch: branches["b"],
		Base: "main", HeadSHA: "head-b", MergeSHA: "merge-45", MergedAsOwn: true, Failing: []string{}})
	engine := returnEngine()
	var got []int
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, child.Key)
		if err != nil {
			return err
		}
		merges, _, err := engine.mergesOfRun(ctx, tx, *issue, "the leave")
		for _, pr := range merges {
			got = append(got, pr.Number)
		}
		return err
	})
	if !slices.Equal(got, []int{43, 45}) {
		t.Fatalf("the merges of LEGION-209's run = %v, want #43 of task a and #45 of task b, each merging by itself", got)
	}
}

// A merged pull request of a task that is not the one its run selected is no merge of the run unless
// a run named it (ReviewSMQuality's Q1): task a's own merge is #43, and #44 also merged on a's branch,
// unlinked and named by no run. The run's merges, which open the production checks the close
// requires, are #43 and b's #45, not #44. The control is the same run without #44, whose merges are
// the same two.
func TestAMergedPullRequestItsTasksRunDidNotSelectIsNoMergeOfTheRun(t *testing.T) {
	t.Parallel()
	for _, extra := range []bool{true, false} {
		name := "with a's unselected merged #44"
		if !extra {
			name = "without it"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedAt(t, pool, stepRoot(t, pool, phase.Implementing), phase.Implementing)
			child := stepChildOn(t, pool, "LEGION-209", phase.Merging, func() {
				seedTasks(t, pool, "LEGION-209", 3,
					planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskDone,
						place: record.TaskPlace{Kind: record.PlaceMerge}},
					planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskDone,
						place: record.TaskPlace{Kind: record.PlaceMerge}})
			})
			branches := map[string]string{}
			seedRecord(t, pool, func(tx pgx.Tx) error {
				for _, task := range []string{"a", "b"} {
					branch, err := record.NewStore().AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, record.NewStore(), child.Key, child.Generation, task))
					if err != nil {
						return err
					}
					branches[task] = branch
				}
				return nil
			})
			seedPR(t, pool, record.PullRequest{State: record.PullRequestMerged, Issue: child.Key, Repo: "sjawhar/legion", Number: 43, Branch: branches["a"],
				Base: "main", HeadSHA: "head-a", MergeSHA: "merge-43", MergedAsOwn: true, Failing: []string{}})
			if extra {
				seedPR(t, pool, record.PullRequest{State: record.PullRequestMerged, Issue: child.Key, Repo: "sjawhar/legion", Number: 44, Branch: branches["a"],
					Base: "main", HeadSHA: "head-a-other", MergeSHA: "merge-44", Failing: []string{}})
			}
			seedPR(t, pool, record.PullRequest{State: record.PullRequestMerged, Issue: child.Key, Repo: "sjawhar/legion", Number: 45, Branch: branches["b"],
				Base: "main", HeadSHA: "head-b", MergeSHA: "merge-45", MergedAsOwn: true, Failing: []string{}})
			engine := returnEngine()
			var got []int
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				issue, err := engine.store.Issue(ctx, tx, child.Key)
				if err != nil {
					return err
				}
				merges, _, err := engine.mergesOfRun(ctx, tx, *issue, "the close's required production checks")
				for _, pr := range merges {
					got = append(got, pr.Number)
				}
				return err
			})
			slices.Sort(got)
			if !slices.Equal(got, []int{43, 45}) {
				t.Fatalf("the merges of LEGION-209's run %s = %v, want #43 of task a and #45 of task b only", name, got)
			}
		})
	}
}
