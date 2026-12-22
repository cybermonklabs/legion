package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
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

// retiredTaskOutcome starts a stopped implementer without handing it any new work. At entry 2
// the saved delivery of entry 1 is stale even though its phase and issue generation still match.
// With entry 1 still current, the same start must deliver the task it found on the claim.
func retiredTaskOutcome(t *testing.T, keep bool, entry int64) {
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
	raise := func(entry int64, task string) {
		t.Helper()
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := recordtest.SeedEntry(ctx, tx, records, issue.Key, claim.RoleImplementer,
				record.RunEntry{Entry: entry, Task: task}, time.Now())
			return err
		}); err != nil {
			t.Fatalf("record implementing entry %d: %v", entry, err)
		}
	}
	raise(1, stopped)
	if err := runner.execute(ctx, mustOutboxRow(t, issue.Key, record.SuperviseRequest{
		Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing, Entry: 1, Task: stopped,
	}, time.Now())); err != nil {
		t.Fatalf("keep=%t: start the implementer on its phase: %v", keep, err)
	}
	if err := machine.Handle(ctx, supervise.RequestStop{Claim: token, By: supervise.SuspendedByOperator, Asked: true}); err != nil {
		t.Fatalf("keep=%t: stop the implementer: %v", keep, err)
	}
	machine.Wait()
	stoppedClaim := machine.Claim()
	if stoppedClaim.State != supervise.StateRetired || stoppedClaim.Pending == nil || stoppedClaim.Pending.Task != stopped {
		t.Fatalf("keep=%t: after the stop the implementer is %s holding %+v, want retired holding the phase's task",
			keep, stoppedClaim.State, stoppedClaim.Pending)
	}
	release()
	requireRetiredMachines(t, sup, keep)

	if entry > 1 {
		raise(entry, "Implement the revised change.")
	}
	row := mustOutboxRow(t, issue.Key, record.SuperviseRequest{
		Op: "start", Tree: issue.Tree, Role: claim.RoleImplementer, Generation: 1, ReleaseResume: true,
	}, time.Now())
	row.ID = 2
	if err := runner.execute(ctx, row); err != nil {
		t.Fatalf("keep=%t: start the retired implementer: %v", keep, err)
	}
	retried, release, found, err := sup.MachineOf(ctx, token)
	if err != nil || !found {
		t.Fatalf("keep=%t: look up the implementer after the start: found %t, %v", keep, found, err)
	}
	defer release()
	retried.Wait()
	if got := retried.Claim(); got.Generation <= stoppedClaim.Generation || got.Locator == nil {
		t.Fatalf("keep=%t: the start did not relaunch the retired claim: generation=%d (was %d), locator=%v",
			keep, got.Generation, stoppedClaim.Generation, got.Locator)
	}
	conn := fake.NewConn()
	sup.deps.Conns.(*fake.Conns).Register(token, conn)
	generation := retried.Claim().Generation
	for _, ev := range []supervise.Event{
		supervise.StreamHello{Claim: token, Generation: generation},
		supervise.RequestRegister{Claim: token, Generation: generation, Session: "ses-impl", SessionFile: "/tmp/impl.jsonl",
			PluginContract: sup.deps.PluginContract},
		supervise.RequestReady{Claim: token, Generation: generation, Session: "ses-impl"},
	} {
		if err := retried.Handle(ctx, ev); err != nil {
			t.Fatalf("keep=%t: handle %T: %v", keep, ev, err)
		}
	}
	retried.Wait()
	held, found, err := st.ReadClaim(ctx, token)
	if err != nil || !found || !supervise.SaidReady(held.State) {
		t.Fatalf("keep=%t: read the ready implementer: state=%s, found=%t, error=%v", keep, held.State, found, err)
	}
	prompts := conn.Prompts()
	if entry == 1 {
		id := stoppedClaim.Pending.ID
		if held.Pending == nil || held.Pending.ID != id || len(prompts) != 1 || prompts[0].DeliveryID != id {
			t.Fatalf("keep=%t: current entry: stored delivery=%+v, prompts=%+v; want delivery %s sent once", keep, held.Pending, prompts, id)
		}
	} else if held.Pending != nil || len(prompts) != 0 {
		t.Fatalf("keep=%t: superseded entry: stored delivery=%+v, prompts=%+v; want no delivery and no prompt", keep, held.Pending, prompts)
	}
}

// A retried start checks whether the saved delivery's step entry still stands.
// A cached claim and a claim rebuilt from storage must give the same answer.
func TestARetriedStartRespectsTheTaskEntryBeforeAndAfterEviction(t *testing.T) {
	t.Parallel()
	t.Run("current_entry", func(t *testing.T) {
		for _, keep := range []bool{true, false} {
			retiredTaskOutcome(t, keep, 1)
		}
	})
	t.Run("superseded_entry", func(t *testing.T) {
		for _, keep := range []bool{true, false} {
			retiredTaskOutcome(t, keep, 2)
		}
	})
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
