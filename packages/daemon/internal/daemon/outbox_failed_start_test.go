package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestTheStartRowRetriesAFailedClaimOnFreshBudgets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: "LEGION-208", Title: "Workflow", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	sup, runtime := newOutboxSupervisor(t, "legion", t.TempDir())
	token, err := claim.NewToken("legion", issue.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatalf("claim token: %v", err)
	}
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree,
		Issue: issue.Key, Role: claim.RoleImplementer, State: supervise.StateQueued})
	if err != nil {
		t.Fatalf("create implementer claim: %v", err)
	}
	runtime.ScriptSpawn(fake.SpawnResult{Err: errors.New("pane launch failed")}, fake.SpawnResult{Err: errors.New("pane launch failed")})
	_ = machine.Handle(ctx, supervise.RequestSpawn{Claim: token})
	if got := machine.Claim().State; got != supervise.StateExhausted {
		t.Fatalf("claim state = %s, want exhausted: the fixture's own premise", got)
	}

	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup,
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	const task = "Continue. Reason: retry held phase."

	row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer,
		Generation: issue.Generation, Phase: issue.Phase, Task: task, NeedsSlot: true}, time.Now())
	row.ID = 92
	if err := runner.execute(ctx, row); err != nil {
		t.Fatalf("run the start row of a failed claim: %v", err)
	}
	got := machine.Claim()
	if got.State != supervise.StateLaunching || got.Budgets != (supervise.Budgets{}) {
		t.Fatalf("the claim after the start row = %+v, want it launching on fresh budgets: the row that carries the task is the one that retries it", got)
	}
	if got.Pending == nil || got.Pending.ID != "outbox:92" || got.Pending.Task != task {
		t.Fatalf("the pending delivery = %+v, want the row's own task, delivered once", got.Pending)
	}
}
