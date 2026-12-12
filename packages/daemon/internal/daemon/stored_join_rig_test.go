package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// seedStoredReviewJoin writes expanded rows, including each step's agent identity. It exercises
// the stored join engine without changing the serial default or using public plan registration.
func seedStoredReviewJoin(t *testing.T, pool *store.Pool, version record.PlanVersion, task record.PlanTask, reviewerFirst bool) {
	t.Helper()
	steps := []record.PlanStep{
		{Role: "planner", Type: stepplan.TypePlanning, Agent: "planner"},
		{Role: "implementer", Type: stepplan.TypeImplementation, Agent: "implementer"},
		{Role: "tester", Type: stepplan.TypeTesting, Agent: "tester"},
		{Role: "reviewer", Type: stepplan.TypeReview, Agent: "reviewer"},
		{Role: "acceptance", Type: stepplan.TypeReview, AgentKey: "owner"},
	}
	if reviewerFirst {
		steps[2], steps[3] = steps[3], steps[2]
	}
	steps[3].Together = true
	for i := range steps {
		steps[i].Issue, steps[i].Generation, steps[i].Task, steps[i].Position = version.Issue, version.Generation, task.Task, i+1
	}
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPlan(ctx, tx, version, []record.PlanTask{task}, steps)
	}); err != nil {
		t.Fatalf("seed the stored review join of %s at generation %d: %v", version.Issue, version.Generation, err)
	}
}

// seedStoredDefaultReviewJoin keeps an existing run's joined defaults while the project stays serial.
// Call it before the run's first step, so later owner versions keep these steps through the real route.
func (r *stepRecordsRig) seedStoredDefaultReviewJoin() {
	r.t.Helper()
	version := record.PlanVersion{Issue: r.key, Generation: 1, Source: record.PlanSourceDefault, GivenAt: time.Now()}
	task := record.PlanTask{Issue: r.key, Generation: 1, Task: stepplan.DefaultTask, BlockText: "The project's default steps.",
		StepsByDefault: true, State: record.TaskWaiting}
	seedStoredReviewJoin(r.t, r.st.Pool(), version, task, false)
}
