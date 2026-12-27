package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAMoveIntoTheMergeAfterTheMovingTasksOwnPullRequestMergedTakesThatMerge(t *testing.T) {
	t.Parallel()
	f := checkedMergeTask(t)
	merged := f.pulls["m"]
	merged.State = record.PullRequestMerged
	seedPR(t, f.pool, merged)
	mustTake(t, "X's tester's pass", f.complete("x", claim.RoleTester, "test-x", "pass", "x-report"))
	tasks := tasksOf(t, f.pool, f.engine, f.issue.Key)
	at, starts := issueAt(t, f.pool, f.issue.Key), len(startsOfTask(t, f.pool, f.issue.Key, claim.RoleMerger, "m"))
	if at != phase.Verifying || starts != 0 {
		t.Fatalf("after X's report the issue stands in %s with %d merger starts of M (X %+v, M %+v); want verifying and none",
			at, starts, tasks["x"], tasks["m"])
	}
}
