package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan" // the package's own `plan` type holds the bare name
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The start a transition queues for a step's worker carries the agent of the step
// (record.SuperviseRequest.Agent, which the workflow reads from the walk), and the claim that start
// reaches records it as the agent of its session (supervise.Claim.SessionAgent): so a start whose
// session is another agent's starts in a session of its own, driven end to end from the workflow.
// The root's plan runs its implementer at step 1, step:1:p, so its first phase's start names that
// agent and the implementer's claim records it, where a release before the agent was named recorded
// none. The fault: the start names no agent, so the claim records none and takes whatever session it
// holds.
func TestAWorkflowStartCarriesItsStepsAgentToTheClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const key = "LEGION-208"
	issue := record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: key, Title: "Workflow", Phase: phase.Admitted, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)

	// The owner's plan, task p: its first step is the implementer, so the first phase the root
	// starts is implementing, under the agent step:1:p.
	owner := mustClaimToken(t, key, claim.RoleArchitect)
	receipt := record.WorkStart{At: time.Now(), Generation: issue.Generation, Claim: owner,
		Session: "ses-architect", Summary: "Design complete", Report: `{"summary":"Build the widget."}`}
	issue.WorkStart = &record.WorkStartMark{At: receipt.At, Generation: receipt.Generation, Claim: receipt.Claim}
	roles := stepplan.BuiltinRoles()
	steps := record.NameAgents(nil, nil, nil, []record.PlanStep{
		{Issue: key, Generation: 1, Task: "p", Position: 1, Role: "implementer", Type: roles["implementer"].Type},
		{Issue: key, Generation: 1, Task: "p", Position: 2, Role: "reviewer", Type: roles["reviewer"].Type},
		{Issue: key, Generation: 1, Task: "p", Position: 3, Role: "tester", Type: roles["tester"].Type},
	})
	version := record.PlanVersion{Issue: key, Generation: 1, Version: 2, ArtifactID: "plan-artifact",
		Source: record.PlanSourceOwner, GivenBy: owner, GivenAt: time.Date(2026, 11, 22, 0, 0, 0, 0, time.UTC)}
	task := record.PlanTask{Issue: key, Generation: 1, Task: "p", PlanVersion: 2, BlockText: "Build the widget.", State: record.TaskWaiting}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.RecordWorkStart(ctx, tx, key, issue.Generation, receipt); err != nil {
			return err
		}
		return records.PutPlan(ctx, tx, version, []record.PlanTask{task}, steps)
	}); err != nil {
		t.Fatalf("write the owner's plan: %v", err)
	}

	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateOff.Steps()}, quietLogger(), workflowtest.Core)
	reportDesign(t, pool, key, engine)
	factCtx := engine.OpenFact(pg.InClass(ctx, pg.ClassFacts))
	if err := store.Transact(factCtx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := engine.StartFirstPhase(ctx, tx, issue, nil); err != nil {
			return err
		}
		return engine.SettleFact(ctx, tx)
	}); err != nil {
		t.Fatalf("start the root's first phase: %v", err)
	}

	stepAgent := stepplan.Agent{Task: "p", Place: 1}.ID()
	starts := roleStartRows(t, pool, key, claim.RoleImplementer)
	if len(starts) != 1 {
		t.Fatalf("the implementer's start rows after the first phase = %+v, want the one the transition wrote", starts)
	}
	start := starts[0]
	if start.request.Phase != phase.Implementing || start.request.Agent != stepAgent {
		t.Fatalf("the implementer's start = %+v, want a start of implementing naming the agent %q", start.request, stepAgent)
	}

	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	token := mustClaimToken(t, key, claim.RoleImplementer)
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup,
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		acts: outboxActs{provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + key}, nil
		}},
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		now: time.Now,
	}
	if err := runner.execute(ctx, start.row); err != nil {
		t.Fatalf("run the implementer's start row: %v", err)
	}
	machine, found := sup.Machine(token)
	if !found {
		t.Fatal("the start row created no claim for the implementer")
	}
	machine.Wait()
	if got := machine.Claim().SessionAgent; got != stepAgent {
		t.Fatalf("the implementer's claim records the agent %q of its session, want the step's agent %q the start named", got, stepAgent)
	}
	if spawns := len(rt.CallsOf("Spawn")); spawns != 1 {
		t.Fatalf("the start made %d spawns, want one of the step's agent", spawns)
	}
}
