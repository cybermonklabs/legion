package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func storedTaskID(t *testing.T, tx pgx.Tx, records record.Store, issue string, generation uint64, task string) record.TaskID {
	t.Helper()
	id, err := recordtest.TaskOf(t.Context(), tx, records, issue, generation, task)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// stepChecker is a role the deployment defines: no phase of Legion's is its, so a step of it runs
// as the phase step, and the plan rows name it as the role of the issue's running step
// (record.Issue.Running).
const stepChecker claim.Role = "checker"

// seedCheckerStep writes key's plan `implementer checker` at generation, of the type
// implementation and testing, with its task waiting. The issue's seed (seedIssueAt) then
// places it at checker's step 2 and opens that step's run.
func seedCheckerStep(t *testing.T, pool *store.Pool, records record.Store, key string, generation uint64) {
	t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		v := record.PlanVersion{Issue: key, Generation: generation, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: mustClaimToken(t, key, claim.RoleArchitect), GivenAt: time.Now().UTC()}
		task := record.PlanTask{Issue: key, Generation: generation, Task: "a", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting}
		steps := []record.PlanStep{
			{Issue: key, Generation: generation, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
			{Issue: key, Generation: generation, Task: "a", Position: 2, Role: string(stepChecker), Type: "testing"},
		}
		return records.PutPlan(ctx, tx, v, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps))
	}); err != nil {
		t.Fatalf("seed the checker's step of %s: %v", key, err)
	}
}
