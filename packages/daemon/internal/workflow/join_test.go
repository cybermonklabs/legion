package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// seedJoinedDefaultPlan writes a stored join without passing through public plan registration.
// The real default fixture stays tied to the serial project default.
func seedJoinedDefaultPlan(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) {
	t.Helper()
	seedDefaultReviewJoin(t, pool, key, generation, false)
}

// seedDefaultReviewJoin stores either join order without using the public plan loader.
func seedDefaultReviewJoin(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, reviewerFirst bool) {
	t.Helper()
	version := record.PlanVersion{Issue: key, Generation: generation, Source: record.PlanSourceDefault, GivenAt: stepClock}
	task := record.PlanTask{Issue: key, Generation: generation, Task: plan.DefaultTask, BlockText: "The project's default steps.",
		StepsByDefault: true, State: record.TaskWaiting}
	steps := reviewJoinSteps(key, generation, plan.DefaultTask, reviewerFirst)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutPlan(t.Context(), tx, version, []record.PlanTask{task}, steps)
	})
}

// reviewJoinSteps is task's stored steps `planner implementer tester+reviewer acceptance:owner`,
// the tester and the reviewer in either order, with extra, steps of the task's own, between the
// join and the acceptance. The public plan loader takes no join, so the steps are written as the
// store holds them.
func reviewJoinSteps(key string, generation uint64, task string, reviewerFirst bool, extra ...record.PlanStep) []record.PlanStep {
	steps := []record.PlanStep{
		{Role: "planner", Type: plan.TypePlanning, Agent: "planner"},
		{Role: "implementer", Type: plan.TypeImplementation, Agent: "implementer"},
		{Role: "tester", Type: plan.TypeTesting, Agent: "tester"},
		{Role: "reviewer", Type: plan.TypeReview, Agent: "reviewer"},
	}
	if reviewerFirst {
		steps[2], steps[3] = steps[3], steps[2]
	}
	steps[3].Together = true
	steps = append(append(steps, extra...), record.PlanStep{Role: "acceptance", Type: plan.TypeReview, AgentKey: "owner"})
	for i := range steps {
		steps[i].Issue, steps[i].Generation, steps[i].Task, steps[i].Position = key, generation, task, i+1
	}
	return steps
}
