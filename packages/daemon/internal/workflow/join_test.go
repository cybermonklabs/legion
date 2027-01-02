package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func seedJoinedDefaultPlan(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) {
	t.Helper()
	seedDefaultReviewJoin(t, pool, key, generation, false)
}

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
