package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// openClaimsStore opens a claims store of the test's own over pool, its pool naming the project
// whose barrier its tree lifecycle takes (testpg.OpenStore), as the daemon's store does.
func openClaimsStore(t *testing.T, pool *store.Pool) *store.Store {
	t.Helper()
	st, err := testpg.OpenStore(context.Background(), pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	return st
}

// onTheClaimsStore puts sup on st, the claims store a daemon's supervisor reads, as eviction
// needs, keeping a retired machine in memory where keep holds.
func onTheClaimsStore(sup *supervisor, st *store.Store, keep bool) {
	sup.store, sup.deps.Store = st, st
	sup.keepRetiredMachines = keep
}

// loadRetiredMachine has sup build token's machine from its row and release it, as a retired
// claim's first lookup does; requireRetiredMachines then reads what sup kept of it.
func loadRetiredMachine(t *testing.T, sup *supervisor, token claim.Token) {
	t.Helper()
	_, release, found, err := sup.MachineOf(context.Background(), token)
	if err != nil || !found || release == nil {
		t.Fatalf("load retired claim: found=%t err=%v", found, err)
	}
	release()
}

// requireRetiredMachines fails t unless sup holds the retired machine in memory exactly where
// keep holds: one machine kept, none once evicted.
func requireRetiredMachines(t *testing.T, sup *supervisor, keep bool) {
	t.Helper()
	want := 0
	if keep {
		want = 1
	}
	if got := sup.count(); got != want {
		t.Fatalf("keep=%t: %d machines, want %d", keep, got, want)
	}
}

// retiredTaskOutcome runs the sequence the review reproduced on a retired claim kept in memory or
// evicted: the implementer is started on implementing with its task held, the operator stops it
// (it retires and keeps the task), the parent's move to awaiting_children runs its `retire_task`
// row, the parent comes back to implementing at the same run, and the operator retries the claim,
// which comes up. It returns the task the store holds after the row, and the prompts the worker
// was sent once it came up.
func retiredTaskOutcome(t *testing.T, keep bool) (*supervise.Delivery, []rigTask) {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Parent", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.StepStands = (&workflowRuntime{pool: pool, records: records}).stepStands
	st := openClaimsStore(t, pool)
	onTheClaimsStore(sup, st, keep)
	life, err := st.OpenTreeLifecycle(ctx, "legion", issue.Tree, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	token := mustClaimToken(t, issue.Key, claim.RoleImplementer)
	machine, release, _, err := sup.Create(ctx, supervise.Claim{Token: token, Project: "legion", Tree: issue.Tree, Issue: issue.Key,
		Role: claim.RoleImplementer, TreeEpoch: life.Epoch, State: supervise.StateQueued}, "")
	if err != nil {
		t.Fatalf("keep=%t: create the implementer claim: %v", keep, err)
	}
	runner := &outbox{pool: pool, records: records, supervisor: sup, tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(),
		log: quietLogger(), now: time.Now,
		acts: outboxActs{
			provision: func(context.Context, workspace.Request) (workspace.Workspace, error) {
				return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/LEGION-208"}, nil
			},
		},
	}
	const stopped = "Continue Parent. Issue: LEGION-208. Phase: implementing. Reason: a review asked for changes."
	if err := runner.execute(ctx, mustOutboxRow(t, issue.Key, record.SuperviseRequest{
		Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing, Entry: 1, Task: stopped,
	}, time.Now())); err != nil {
		t.Fatalf("keep=%t: start the implementer on its phase: %v", keep, err)
	}
	if err := machine.Handle(ctx, supervise.RequestStop{Claim: token, By: supervise.SuspendedByOperator, Asked: true}); err != nil {
		t.Fatalf("keep=%t: stop the implementer: %v", keep, err)
	}
	testwait.Returns(t, "the implementer's machine's decisions in flight to end", machine.Wait)
	if c := machine.Claim(); c.State != supervise.StateRetired || c.Pending == nil || c.Pending.Task != stopped {
		t.Fatalf("keep=%t: after the stop the implementer is %s holding %+v, want retired holding the phase's task", keep, c.State, c.Pending)
	}
	release()
	requireRetiredMachines(t, sup, keep)

	waiting := issue
	waiting.Phase = phase.AwaitingChildren
	waiting.ChildrenWait = &record.ChildrenWait{Start: phase.Implementing, Task: stopped, Reason: "a child is open", Since: time.Now()}
	putOutboxIssue(t, pool, records, waiting)
	if err := runner.execute(ctx, mustOutboxRow(t, issue.Key, record.SuperviseRequest{
		Op: "retire_task", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing, Entry: 1,
	}, time.Now())); err != nil {
		t.Fatalf("keep=%t: run the retirement: %v", keep, err)
	}
	held, found, err := st.ReadClaim(ctx, token)
	if err != nil || !found {
		t.Fatalf("keep=%t: read the implementer after the retirement: found %t, %v", keep, found, err)
	}

	putOutboxIssue(t, pool, records, issue)
	retried, release, found, err := sup.MachineOf(ctx, token)
	if err != nil || !found {
		t.Fatalf("keep=%t: look the implementer up for the operator's retry: found %t, %v", keep, found, err)
	}
	defer release()
	if err := retried.Handle(ctx, supervise.RequestAskedRetry{Claim: token, By: supervise.SuspendedByOperator}); err != nil {
		t.Fatalf("keep=%t: the operator's retry: %v", keep, err)
	}
	conn := fake.NewConn()
	sup.deps.Conns.(*fake.Conns).Register(token, conn)
	generation := retried.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: generation},
		supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-impl", SessionFile: "/tmp/impl.jsonl"},
		supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-impl"},
	} {
		if err := retried.Handle(ctx, ev); err != nil {
			t.Fatalf("keep=%t: handle %T: %v", keep, ev, err)
		}
	}
	testwait.Returns(t, "the retried implementer's machine's decisions in flight to end", retried.Wait)
	return held.Pending, tasksOf(sup).to(token)
}

// A `retire_task` row retires the stopped phase's task of a retired claim the supervisor no longer
// holds in memory as it does one it holds: the row rebuilds the evicted machine (MachineOf), so
// the store keeps no task of the stopped phase, and the worker the operator's retry brings back
// after the parent's return to that phase is sent nothing of it. The evicted arm is the sequence
// that sent "Continue Parent. Issue: LEGION-208. Phase: implementing." while the row looked the
// claim up in memory alone.
func TestARetireTaskRowMatchesBeforeAndAfterEviction(t *testing.T) {
	t.Parallel()
	for _, keep := range []bool{true, false} {
		pending, prompts := retiredTaskOutcome(t, keep)
		if pending != nil || len(prompts) != 0 {
			t.Errorf("keep=%t: after the retirement the store holds %+v and the worker was sent %+v; want no task and no prompt", keep, pending, prompts)
		}
	}
}

// retiredLookOutcome runs a reported `retire_look` row of look 1 on a retired tester claim that
// spent prompt budgets, kept in memory or evicted, and returns the claim the store holds after it.
func retiredLookOutcome(t *testing.T, keep bool) supervise.Claim {
	t.Helper()
	r := newLookRetirement(t)
	st := openClaimsStore(t, r.pool)
	onTheClaimsStore(r.sup, st, keep)
	life, err := st.OpenTreeLifecycle(r.ctx, "legion", r.root.Tree, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.PutClaim(r.ctx, supervise.Claim{Token: r.token, Project: "legion", Tree: r.root.Tree, Issue: r.root.Key,
		Role: claim.RoleTester, TreeEpoch: life.Epoch, Generation: 1, State: supervise.StateRetired, Session: "ses_tester",
		SessionFile: "/sessions/tester.jsonl", Budgets: supervise.Budgets{PromptFailures: 2, PromptRetires: 1}}); err != nil {
		t.Fatal(err)
	}
	loadRetiredMachine(t, r.sup, r.token)
	requireRetiredMachines(t, r.sup, keep)
	r.retire(true)
	held, found, err := st.ReadClaim(r.ctx, r.token)
	if err != nil || !found {
		t.Fatalf("keep=%t: read the tester after the row: found %t, %v", keep, found, err)
	}
	return held
}

// A reported `retire_look` row counts the look served by a retired claim the supervisor no longer
// holds in memory, and starts its prompt budgets again, as it does for one it holds: the row
// rebuilds the evicted machine (MachineOf) rather than finishing without acting.
func TestARetireLookRowMatchesBeforeAndAfterEviction(t *testing.T) {
	t.Parallel()
	for _, keep := range []bool{true, false} {
		held := retiredLookOutcome(t, keep)
		if held.ServingCheckLook.Look != 1 || held.Budgets.PromptFailures != 0 || held.Budgets.PromptRetires != 0 {
			t.Errorf("keep=%t: after the reported row the store holds serving look %+v and budgets %+v; want look 1 served and no prompt failures or retirements",
				keep, held.ServingCheckLook, held.Budgets)
		}
	}
}
