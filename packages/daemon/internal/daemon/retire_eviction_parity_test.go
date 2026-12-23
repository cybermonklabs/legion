package daemon

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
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
