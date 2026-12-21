package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan" // the package's own `plan` type holds the bare name
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// startAgent hands a start the agent the decision that brings its claim back records as its
// session's (supervise.StartWork.Agent): the agent the start names and, where it names none, the
// agent the steps give the claim's name (store.ClaimAgentFromSteps, claim_agent_from_steps of
// 20261203110224) for a claim that records none (supervise.Claim.SessionAgent) and has run nothing
// (supervise.Claim.Launched) — the rule the migration that added the record filled every claim of
// the release before by. A start that names an agent keeps it; a claim that already records one, or
// that has launched, is handed none, so an agent coming back to its own step or session is never
// handed a step's agent that starts it fresh. The plan in force here runs key k's agent at step 1,
// `implementer:k`, so the steps give the claim implementer the name key k.
//
// The control: a launched claim recording no agent is handed none. Drop the Launched() guard and
// such a claim takes the steps' latest agent, which the next start of its own agent would leave its
// conversation behind for, and the launched case fails.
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
		v := record.PlanVersion{Issue: issue, Generation: 1, Version: 1, ArtifactID: testOwnerPlanArtifactID,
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
