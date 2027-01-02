package daemon

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

type placedClaimStore struct {
	outboxClaimStore
	tree atomic.Pointer[string]
}

func (s *placedClaimStore) AdmitClaim(ctx context.Context, c supervise.Claim) (supervise.Claim, error) {
	if tree := s.tree.Load(); tree != nil {
		c.Tree = *tree
	}
	return s.outboxClaimStore.AdmitClaim(ctx, c)
}

// TestALateStopOfTheTreeAnIssueLeftLeavesTheWorkerInItsNewTree lets another stop end the worker in the old tree, and
// the worker start again in another tree, between the first checks of a late stop and what it ends. The worker is in
// no turn there, so only its tree keeps the late stop from it.
func TestALateStopOfTheTreeAnIssueLeftLeavesTheWorkerInItsNewTree(t *testing.T) {
	t.Parallel()
	const oldTree, key, thirdTree = "LEGION-207", "LEGION-208", "LEGION-300"
	senders := []struct {
		name string
		stop func(t *testing.T, runner *outbox) error
	}{
		{"a start that stops the issue's workers elsewhere", func(t *testing.T, runner *outbox) error {
			return runner.stopElsewhereWhile(t.Context(), record.Issue{Key: key, Tree: key}, nil)
		}},
		{"a stop written for the old tree", func(t *testing.T, runner *outbox) error {
			return runner.execute(t.Context(), mustOutboxRow(t, key, record.SuperviseRequest{Op: "end_session", Tree: oldTree,
				Role: claim.RoleImplementer, Generation: 1, Reason: "the stop was written before the tree changed", CutsTurn: true}, time.Now()))
		}},
	}
	moves := []struct {
		name, tree string
		waits      bool
	}{
		{"it is in the issue's tree", key, false},
		{"the issue moved twice, and it is in a third tree", thirdTree, true},
	}
	for _, sender := range senders {
		for _, move := range moves {
			t.Run(sender.name+"/"+move.name, func(t *testing.T) {
				t.Parallel()
				pool, records := isolatedOutboxPool(t), record.NewStore()
				putOutboxIssue(t, pool, records, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key, Repo: "acme/widgets",
					DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Planning, Generation: 2, Status: "todo", Rank: "V"})
				sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
				placed := &placedClaimStore{}
				sup.deps.Store = placed
				ends := func() int { return len(rt.CallsOf("Stop")) + len(rt.CallsOf("Release")) }
				var armed atomic.Bool
				var before int
				moved := false
				var machine *supervise.Machine
				token := mustClaimToken(t, key, claim.RoleImplementer)
				sup.deps.BeforeStartCut = func(ctx context.Context, _ supervise.RequestEnd) {
					if !armed.CompareAndSwap(true, false) {
						return
					}
					if err := machine.Handle(ctx, supervise.RequestEnd{Claim: token, Reason: "another stop ended the worker first"}); err != nil {
						t.Errorf("end the worker in the old tree: %v", err)
						return
					}
					placed.tree.Store(&move.tree)
					if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil {
						t.Errorf("start the worker in tree %s: %v", move.tree, err)
						return
					}
					readyClaimAs(t, sup, token, claim.RoleImplementer, "ses-"+string(claim.RoleImplementer))
					before, moved = ends(), true
				}
				launchedClaim(t, sup, oldTree, key, claim.RoleImplementer)
				machine, _ = sup.Machine(token)
				runner := &outbox{pool: pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, oldTree),
					project: "legion", log: quietLogger(), now: time.Now}

				armed.Store(true)
				err := sender.stop(t, runner)
				if !moved {
					t.Fatalf("the late stop (%v) never came between its first checks and its cut, so this case tests nothing", err)
				}
				if waits := errors.Is(err, wait.ErrWaiting); waits != move.waits || err != nil && !waits {
					t.Fatalf("the late stop = %v, want waiting for the worker %t", err, move.waits)
				}
				if c := machine.Claim(); c.State != supervise.StateReady || c.Generation != 2 || c.Tree != move.tree || ends() != before {
					t.Fatalf("the worker is %s at generation %d in tree %s after %d more stops or releases, want it ready at generation 2 in tree %s",
						c.State, c.Generation, c.Tree, ends()-before, move.tree)
				}
			})
		}
	}
}

// TestAStopOfTheTreeAnIssueLeftCutsNoTurn runs a stop that may cut a turn, written while its issue was in the old
// tree, once the issue is in a tree of its own and its worker is still in the turn that began before the move.
func TestAStopOfTheTreeAnIssueLeftCutsNoTurn(t *testing.T) {
	t.Parallel()
	const oldTree, key = "LEGION-207", "LEGION-208"
	ctx := t.Context()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: key, Tree: key, Project: "LEGION", Title: key, Repo: "acme/widgets",
		DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Planning, Generation: 2, Status: "todo", Rank: "V"})
	sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
	token := launchedClaim(t, sup, oldTree, key, claim.RoleImplementer)
	machine, _ := sup.Machine(token)
	if err := machine.Handle(ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
		t.Fatalf("start the worker's turn in tree %s: %v", oldTree, err)
	}
	runner := &outbox{pool: pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, oldTree),
		project: "legion", log: quietLogger(), now: time.Now}
	stop := mustOutboxRow(t, key, record.SuperviseRequest{Op: "end_session", Tree: oldTree, Role: claim.RoleImplementer, Generation: 1,
		Reason: "the tree of " + oldTree + " lingers", CutsTurn: true}, time.Now())
	ends := func() int { return len(rt.CallsOf("Stop")) + len(rt.CallsOf("Release")) }

	if err := runner.execute(ctx, stop); !errors.Is(err, wait.ErrWaiting) || machine.Claim().State != supervise.StateWorking || ends() != 0 {
		t.Fatalf("the stop during the turn = %v, with the worker %s after %d ends; want it waiting and the turn going on", err, machine.Claim().State, ends())
	}
	endTurn(ctx, t, machine, token)
	if err := runner.execute(ctx, stop); err != nil || !machine.Claim().RunsNothing() || ends() != 1 {
		t.Fatalf("the stop after the turn = %v, with the worker %s after %d ends; want the worker ended once", err, machine.Claim().State, ends())
	}
}

func TestOutboxStopLeavesTheRefusedGenerationUntilItsOwnReceipt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newProjectReleaseCustodyFixture(t, false, false)
	rt := &scopeReceiptRuntime{Runtime: f.rig.rt}
	f.rig.sup.deps.Runtime = rt
	loc := podUpdateLocator(f.launch.Claim, custodyTestIssue, podUpdatePod)
	rt.ScriptSpawn(fake.SpawnResult{Locator: *loc})
	c, _ := f.process(supervise.StateReady, true)
	scope := runtime.ExecutionScope{Claim: c.Token, Generation: c.Generation, Project: c.Project, Issue: c.Issue, Tree: c.Tree, Locator: loc}
	if err := f.store.OpenExecutionScope(ctx, scope); err != nil {
		t.Fatal(err)
	}
	r := f.releaser.taskWorkflow.outbox
	r.project, r.trees, r.log = c.Project, f.store, quietLogger()
	req := record.SuperviseRequest{Op: "end_session", Role: c.Role, Tree: c.Tree, Generation: 1, CutsTurn: true}
	row := mustOutboxRow(t, c.Issue, req, time.Now())
	row.ID = 40
	rt.FailStop(apierrors.NewForbidden(schema.GroupResource{Resource: "pods"}, "worker", errors.New("stop refused")))
	if err := r.supervise(ctx, row, req); err == nil || len(rt.CallsOf("Stop")) != 1 {
		t.Fatalf("the live process must reach the refused stop once, got %v and %v", err, rt.CallsOf("Stop"))
	}
	failed, found, err := f.store.ReadClaim(ctx, c.Token)
	if err != nil || !found || failed.State != supervise.StateFailed || failed.InfrastructureFailure == nil || failed.InfrastructureFailure.Code != "Forbidden" {
		t.Fatalf("stored stop refusal = %+v, found %t, %v", failed, found, err)
	}
	if err := f.store.RequestExecutionScopeStop(ctx, scope); err != nil {
		t.Fatal(err)
	}
	rt.receipt.Store(podUpdateLocator(c.Token, c.Issue, podUpdateReplacementPod))
	if err := r.supervise(ctx, row, req); !wait.OnlyWaits(err) || len(rt.CallsOf("Stop")) != 1 {
		t.Fatalf("mismatched proof = %v, stops %d", err, len(rt.CallsOf("Stop")))
	}
	if _, err := f.store.Pool().Exec(ctx, `update claims set last_start_row = 41, locator = null, generation = 2 where token = $1`, c.Token); err != nil {
		t.Fatal(err)
	}
	after := newIssueRig(t)
	after.sup.store, after.sup.deps.Store, after.sup.deps.Runtime = f.store, f.store, rt
	r.supervisor = after.sup
	if err := r.stopWithoutMachine(ctx, row, c.Token); err != nil {
		t.Fatalf("stale stop without a machine: %v", err)
	}
	if err := r.supervise(ctx, row, req); err != nil {
		t.Fatalf("stale stop after restore: %v", err)
	}
	if pending, err := f.store.UnresolvedClaimScopes(ctx, c.Token); err != nil || len(pending) != 1 || pending[0].Generation != 1 {
		t.Fatalf("stale command changed the old scope: %+v, %v", pending, err)
	}
	row.ID = 42
	if err := r.supervise(ctx, row, req); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("a current stop over the retired locator = %v, want a wait", err)
	}
	rt.receipt.Store(loc)
	if err := r.supervise(ctx, row, req); err != nil {
		t.Fatalf("exact receipt = %v", err)
	}
	if pending, err := f.store.UnresolvedClaimScopes(ctx, c.Token); err != nil || len(pending) != 0 || len(rt.CallsOf("Stop")) != 1 {
		t.Fatalf("after receipt, pending = %+v, %v, stops %d", pending, err, len(rt.CallsOf("Stop")))
	}
}

func TestAStopRetainsTheExactScopeAcrossAnUnknownRefusalAndRestart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newProjectReleaseCustodyFixture(t, false, false)
	rt := &scopeReceiptRuntime{Runtime: f.rig.rt}
	firstClock := &heldClock{at: fleetStart}
	f.rig.sup.deps.Runtime, f.rig.sup.deps.Clock = rt, firstClock
	want := podUpdateLocator(f.launch.Claim, custodyTestIssue, podUpdatePod)
	rt.ScriptSpawn(fake.SpawnResult{Locator: *want})
	c, loc := f.process(supervise.StateReady, true)
	m, found := f.rig.sup.Machine(c.Token)
	if !found {
		t.Fatal("the ready claim was not supervised")
	}
	rt.HoldStop(func(address runtime.Locator) {
		scope, found, err := f.store.ReadExecutionScope(ctx, c.Token, c.Generation)
		if err != nil || !found || scope.StopRequestedAt.IsZero() || scope.Locator == nil ||
			scope.Locator.Incarnation != address.Incarnation {
			t.Errorf("Stop reached %s before the exact obligation was durable: %+v, %t, %v", address.Incarnation, scope, found, err)
		}
		if len(rt.CallsOf("Stop")) == 2 {
			rt.receipt.Store(&address)
		}
	})
	checkFailure := func(code string) supervise.Claim {
		t.Helper()
		stored, found, err := f.store.ReadClaim(ctx, c.Token)
		if err != nil || !found || stored.InfrastructureFailure == nil ||
			stored.InfrastructureFailure.Code != code || stored.Budgets != (supervise.Budgets{}) {
			t.Fatalf("stored Stop failure = %+v, %t, %v, want %s without a budget charge", stored.InfrastructureFailure, found, err, code)
		}
		return stored
	}

	rt.FailStop(apierrors.NewServiceUnavailable("the API server is restarting"))
	if err := m.Handle(ctx, supervise.RequestEnd{Claim: c.Token, Tree: c.Tree, CutsTurn: true}); err == nil {
		t.Fatal("the first Stop unexpectedly succeeded")
	}
	checkFailure("ServiceUnavailable")
	original, found, err := f.store.ReadExecutionScope(ctx, c.Token, c.Generation)
	if err != nil || !found || original.StopRequestedAt.IsZero() {
		t.Fatalf("first durable stop = %+v, %t, %v", original, found, err)
	}

	rt.FailStop(errors.New("connection lost before the cause was classified"))
	if timers := firstClock.fireKind(supervise.TimerInfrastructureStop); timers != 1 {
		t.Fatalf("transient Stop armed %d retry timers, want one", timers)
	}
	stored := checkFailure("unknown")
	f.rig.sup.stop()
	restarted := newIssueRig(t)
	secondClock := &heldClock{at: fleetStart.Add(time.Minute)}
	restarted.sup.store, restarted.sup.deps.Store, restarted.sup.deps.Runtime, restarted.sup.deps.Clock = f.store, f.store, rt, secondClock
	if _, err := restarted.sup.restore(ctx, []supervise.Claim{stored}); err != nil {
		t.Fatal(err)
	}
	m, found = restarted.sup.Machine(c.Token)
	if !found {
		t.Fatal("the stopped claim's supervisor was not restored")
	}
	if err := m.StartTaskProcess(ctx, "", false, supervise.EndsWithIssue, nil); !errors.Is(err, supervise.ErrLaunchWaits) {
		t.Fatalf("start before the old scope ended = %v, want a wait", err)
	}
	if starts := len(rt.CallsOf("Spawn")) + len(rt.CallsOf("Resume")); starts != 1 {
		t.Fatalf("%d processes started before the receipt, want only the original", starts)
	}
	rt.FailStop(nil)
	if timers := secondClock.fireKind(supervise.TimerInfrastructureStop); timers != 1 {
		t.Fatalf("restored unresolved Stop armed %d retry timers, want one", timers)
	}
	calls := rt.CallsOf("Stop")
	if len(calls) != 3 {
		t.Fatalf("Stop calls = %v, want two refused calls and one successful retry", calls)
	}
	for _, call := range calls {
		if call.Locator.Claim != loc.Claim || call.Locator.Incarnation != loc.Incarnation || call.Locator.Sandbox == nil ||
			*call.Locator.Sandbox != *loc.Sandbox {
			t.Fatalf("Stop targeted %+v, want %+v", call.Locator, loc)
		}
	}
	closed, found, err := f.store.ReadExecutionScope(ctx, c.Token, c.Generation)
	if err != nil || !found || !closed.StopRequestedAt.Equal(original.StopRequestedAt) ||
		closed.EndedAt.IsZero() || closed.EndKind != runtime.ScopeEnded {
		t.Fatalf("settled stop = %+v, %t, %v, want the original obligation with exact proof", closed, found, err)
	}
}

func TestLeftTreeWaitsForAnUnlocatedStopEvenWithoutAMachine(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newProjectReleaseCustodyFixture(t, false, false)
	r := f.releaser.taskWorkflow.outbox
	r.project, r.trees = f.rig.project, f.store
	issue := record.Issue{Key: custodyTestIssue, Tree: "LEGION-210"}
	c := supervise.Claim{Token: f.launch.Claim, Project: f.rig.project, Tree: custodyTestIssue, Issue: custodyTestIssue,
		Role: claim.RoleImplementer, State: supervise.StateFailed, Generation: 1}
	if _, err := f.store.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	row := record.OutboxRow{ID: 2, Issue: c.Issue}
	req := record.SuperviseRequest{Op: "end_session", Role: c.Role, Tree: c.Tree}
	if err := r.stopInLeftTree(ctx, row, req, issue, c.Token); err != nil {
		t.Fatalf("no issued launch and no stop: %v", err)
	}
	if err := f.store.RequestExecutionScopeStop(ctx, runtime.ExecutionScope{Claim: c.Token, Generation: 1,
		Project: c.Project, Issue: c.Issue, Tree: c.Tree}); err != nil {
		t.Fatal(err)
	}
	if err := r.stopWithoutMachine(ctx, row, c.Token); !errors.Is(err, wait.ErrWaiting) {
		t.Errorf("ordinary stop without a machine = %v", err)
	}
	if err := r.stopInLeftTree(ctx, row, req, issue, c.Token); !errors.Is(err, wait.ErrWaiting) {
		t.Errorf("left-tree stop without a machine = %v", err)
	}
	if err := r.stopElsewhere(ctx, issue); !errors.Is(err, wait.ErrWaiting) {
		t.Error("the successor could start despite the unresolved scope in the old tree")
	}
	if _, _, err := createPinnedForTest(t, f.rig.sup, ctx, c); err != nil {
		t.Fatal(err)
	}
	if err := r.stopInLeftTree(ctx, row, req, issue, c.Token); !errors.Is(err, wait.ErrWaiting) {
		t.Errorf("left-tree stop with a terminal machine = %v", err)
	}
}

func TestFoldedCloseNeedsMoreThanChildExit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newProjectReleaseCustodyFixture(t, false, false)
	rt := &scopeReceiptRuntime{Runtime: f.rig.rt}
	f.rig.sup.deps.Runtime = rt
	c, loc := f.process(supervise.StateReady, true)
	if err := f.store.RequestExecutionScopeStop(ctx, runtime.ExecutionScope{Claim: c.Token, Generation: c.Generation,
		Project: c.Project, Issue: c.Issue, Tree: c.Tree, Locator: &loc}); err != nil {
		t.Fatal(err)
	}
	r := f.releaser.taskWorkflow.outbox
	woken := false
	r.wakeFoldTasks = func(string) { woken = true }
	rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	if err := r.waitForFoldTaskRelease(ctx, c.Issue); !errors.Is(err, wait.ErrWaiting) || !woken {
		t.Fatalf("child exit alone = %v, woke release %t", err, woken)
	}
	rt.receipt.Store(&loc)
	if err := r.waitForFoldTaskRelease(ctx, c.Issue); err != nil {
		t.Fatal(err)
	}
	launch, err := f.store.ReadTaskLaunch(ctx, f.launch.TaskLaunch, f.launch.TeamRun)
	if err != nil || launch.EndedAt == nil {
		t.Fatalf("launch after proof = %+v, %v", launch, err)
	}
}
