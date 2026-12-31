package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	stepplan "github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestStartAgentHandsTheStepsAgentOnlyToANeverLaunchedClaimRecordingNone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const issue = "LEGION-208"
	owner := mustClaimToken(t, issue, claim.RoleArchitect)
	token := mustClaimToken(t, issue, claim.RoleImplementer)
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		steps := record.NameAgents(nil, nil, nil, []record.PlanStep{
			{Issue: issue, Generation: 1, Task: "p", Position: 1, Role: "implementer", Type: stepplan.TypeImplementation, AgentKey: "k"},
			{Issue: issue, Generation: 1, Task: "p", Position: 2, Role: "reviewer", Type: stepplan.TypeReview},
		})
		v := record.PlanVersion{Issue: issue, Generation: 1, Version: 1, ArtifactID: "plan-artifact",
			Source: record.PlanSourceOwner, GivenBy: owner, GivenAt: time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)}
		task := record.PlanTask{Issue: issue, Generation: 1, Task: "p", PlanVersion: 1, BlockText: "Build the widget.", State: record.TaskWaiting}
		return records.PutPlan(ctx, tx, v, []record.PlanTask{task}, steps)
	}); err != nil {
		t.Fatalf("write the plan: %v", err)
	}
	runner := &outbox{log: quietLogger(), pool: pool, records: records, project: "legion", owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	stepsAgent := stepplan.Agent{Key: "k"}.ID()
	named := stepplan.Agent{Key: "b"}.ID()
	recorded := stepplan.Agent{Key: "a"}.ID()

	for _, tc := range []struct {
		name  string
		named stepplan.AgentID
		held  supervise.Claim
		want  stepplan.AgentID
	}{
		{name: "a never-launched claim recording no agent is handed the steps' agent", held: supervise.Claim{Token: token}, want: stepsAgent},
		{name: "a start that names an agent keeps it", named: named, held: supervise.Claim{Token: token}, want: named},
		{name: "a claim that records an agent is handed none", held: supervise.Claim{Token: token, SessionAgent: recorded}, want: ""},
		{name: "a launched claim recording no agent is handed none", held: supervise.Claim{Token: token, Generation: 1}, want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := runner.startAgent(ctx, issue, token, tc.named, tc.held)
			if err != nil || got != tc.want {
				t.Fatalf("startAgent for a claim recording %q, launched %t, with the start naming %q = %q, %v; want %q",
					tc.held.SessionAgent, tc.held.Launched(), tc.named, got, err, tc.want)
			}
		})
	}
}
