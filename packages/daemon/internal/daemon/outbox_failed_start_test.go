package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The one row a transition writes, run on a failed claim: the row that carries the task is the
// row that retries the claim, and it does both when the issue's slot lets it run
// (workflow.StartOrOwe).
//
// A retry revives a failed claim with fresh budgets and sends the task it was working, so a row
// that retried such a claim before the slot came put the worker back to work with no slot — the
// one thing the cap counts. There is nothing left to come behind this row: it carries the task,
// so the retry and the task arrive together, and the worker is prompted once.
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
		Issue: issue.Key, Role: claim.RoleImplementer, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatalf("create implementer claim: %v", err)
	}
	runtime.ScriptSpawn(fake.SpawnResult{Err: errors.New("pane launch failed")}, fake.SpawnResult{Err: errors.New("pane launch failed")})
	_ = machine.Handle(ctx, supervise.RequestSpawn{Claim: token, From: supervise.AutomaticLaunch()})
	if got := machine.Claim().State; got != supervise.StateFailed {
		t.Fatalf("claim state = %s, want failed: the fixture's own premise", got)
	}

	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup,
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	const task = "Continue. Reason: retry held phase."

	// The transition's own request: the task, the phase it is for, and the mark that held the
	// row until the issue's slot came.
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

type observedRetryStore struct {
	*outboxClaimStore
	atGate []supervise.TryFacts
}

func (s *observedRetryStore) AdmitTry(ctx context.Context, token claim.Token) (supervise.TryFacts, error) {
	facts, err := s.outboxClaimStore.AdmitTry(ctx, token)
	s.atGate = append(s.atGate, facts)
	return facts, err
}

// A workflow retry of a failed claim names its start row to the launch gate: it writes the claim,
// launches once, and the gate reads the workflow launch of that row. A retry that names no row, or
// a row that is not positive, is no longer refused before the machine acts on it (base A2 launches
// it), so only the named row is asserted here.
func TestAWorkflowRetryNamesItsStartRowToTheGate(t *testing.T) {
	t.Parallel()
	const issue, row = "LEGION-208", int64(23)
	ctx := context.Background()
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	st := &observedRetryStore{outboxClaimStore: sup.deps.Store.(*outboxClaimStore)}
	sup.deps.Store = st
	token, err := claim.NewToken("legion", issue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	m, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue,
		Issue: issue, Role: claim.RoleImplementer, State: supervise.StateFailed, Generation: 1,
		LastStartRow: 19, Failure: "previous launch failed"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := m.StartedBy(ctx, supervise.StartRow{ID: row}); err != nil {
		t.Fatalf("record start row %d: %v", row, err)
	}
	writes := 0
	st.afterPut(func(supervise.Claim) { writes++ })
	payload := record.SuperviseRequest{Op: "start", Tree: issue, Role: claim.RoleImplementer,
		Phase: phase.Implementing, Generation: 3, FreshSession: true}
	work := supervise.StartWork{Phase: payload.Phase, Generation: payload.Generation}
	err = m.Handle(ctx, startRetry(token, row, payload, work))
	if launches := len(rt.CallsOf("Spawn")) + len(rt.CallsOf("Resume")); err != nil || writes == 0 || launches != 1 {
		t.Fatalf("the workflow retry: error %v, %d writes, %d launches; want writes and one launch", err, writes, launches)
	}
	if len(st.atGate) != 1 || st.atGate[0].LaunchFrom != (supervise.LaunchFrom{Origin: "started", StartRow: row}) {
		t.Fatalf("the launch gate read %+v; want one workflow launch with row %d", st.atGate, row)
	}
}
