package workflow

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func pullRequestOfWrite(write *record.StepRecord) string {
	if write == nil || write.StepPullRequest == nil {
		return ""
	}
	return prName(write.StepPullRequest.Repo, write.StepPullRequest.Number)
}

func TestARunWithNoPullRequestNamesNone(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	seedIssue(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	seedTreeLifecycle(t, pool, "LEGION-208")
	seedStepsPlan(t, pool, "LEGION-208", 1, "planner", "implementer", "reviewer")
	firstStep(t, pool, engine, "LEGION-208")
	move(t, pool, engine, "LEGION-208", TriggerPlannerCompleted, record.TaskPlace{}, record.PhaseRow{})

	start, end := runRecords(t, pool, 1, 1)
	if start == nil || end == nil || start.StepPullRequest != nil || end.StepPullRequest != nil {
		t.Fatalf("the planner's run before any pull request has start %+v and end %+v, want both naming no pull request", start, end)
	}

	t.Run("a planner that ends with #42 open names it", func(t *testing.T) {
		pool := migratedPool(t)
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "planner", "implementer", "reviewer")
		engine := returnEngine()
		firstStep(t, pool, engine, root.Key)
		move(t, pool, engine, root.Key, TriggerPlannerCompleted, record.TaskPlace{}, record.PhaseRow{})
		_, end := runRecords(t, pool, 1, 1)
		if got := pullRequestOfWrite(end); got != "sjawhar/legion#42" {
			t.Fatalf("the end of the planner's run with #42 open = %+v names %q, want sjawhar/legion#42", end, got)
		}
	})
}
