package record

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/plan"
)

func TestATasksExistingPullRequestSurvivesPlanWritesAndCarries(t *testing.T) {
	st := migratedStore(t)
	ctx := t.Context()
	first, err := plan.ParsePullRequest("Acme/Widgets#41")
	if err != nil {
		t.Fatal(err)
	}
	second, err := plan.ParsePullRequest("acme/widgets#42")
	if err != nil {
		t.Fatal(err)
	}
	inTx(t, st, func(tx pgx.Tx) {
		check := func(generation uint64, want plan.PullRequest) {
			t.Helper()
			task := taskOf(t, tx, planIssue, generation, "a")
			if task.PullRequest != want || task.Block().PullRequest != want {
				t.Errorf("generation %d has task pull request %q and block pull request %q; want %q in both", generation, task.PullRequest, task.Block().PullRequest, want)
			}
		}
		version, tasks, steps := ownersPlan(planIssue, 1, 1, planOwner, planGivenAt)
		tasks[0].PullRequest = first
		putPlan(t, tx, version, tasks, steps)
		check(1, first)
		version.Version, tasks[0].PlanVersion, tasks[0].PullRequest = 2, 2, second
		putPlan(t, tx, version, tasks, steps)
		check(1, second)
		must(t, NewStore().CarryPlan(ctx, tx, planIssue, 1, 2, false))
		check(2, second)
		must(t, NewStore().CarryPlan(ctx, tx, planIssue, 1, 3, true))
		check(3, second)
		version.Version, tasks[0].PlanVersion, tasks[0].PullRequest = 3, 3, plan.PullRequest{}
		putPlan(t, tx, version, tasks, steps)
		check(1, plan.PullRequest{})
	})
}
