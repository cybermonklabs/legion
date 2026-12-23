package daemon

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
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
// needs, keeping an over claim's machine in memory where keep holds (keepOverMachines).
func onTheClaimsStore(sup *supervisor, st *store.Store, keep bool) {
	sup.store, sup.deps.Store = st, st
	sup.keepOverMachines = keep
}

// putOverClaim stores c queued on its issue after it moves the issue's status to done, so the
// store's trigger marks the claim over (claims.over: queued, its issue out of the workflow for
// good), and fails t unless the stored claim reads over. The issue's row must exist. It answers the
// claim as stored.
func putOverClaim(t *testing.T, st *store.Store, pool *store.Pool, c supervise.Claim) supervise.Claim {
	t.Helper()
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `update issues set status = 'done' where key = $1`, c.Issue); err != nil {
		t.Fatalf("close %s: %v", c.Issue, err)
	}
	c.State = supervise.StateQueued
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatalf("store the queued claim %s: %v", c.Token, err)
	}
	stored, found, err := st.ClaimOfProject(ctx, c.Project, c.Token)
	if err != nil || !found || !supervise.ClaimOver(&stored) {
		t.Fatalf("the claim %s reads state %s, over %t (found %t, %v) once %s is done, want it queued and over",
			c.Token, stored.State, stored.Over, found, err, c.Issue)
	}
	return stored
}

// loadOverMachine has sup build token's machine from its row and release it, as an over claim's
// first lookup does; requireOverMachines then reads what sup kept of it.
func loadOverMachine(t *testing.T, sup *supervisor, token claim.Token) {
	t.Helper()
	_, release, found, err := sup.MachineOf(context.Background(), token)
	if err != nil || !found || release == nil {
		t.Fatalf("load over claim: found=%t err=%v", found, err)
	}
	release()
}

// requireOverMachines fails t unless sup holds the over claim's machine in memory exactly where
// keep holds: one machine kept, none once evicted.
func requireOverMachines(t *testing.T, sup *supervisor, keep bool) {
	t.Helper()
	want := 0
	if keep {
		want = 1
	}
	if got := sup.count(); got != want {
		t.Fatalf("keep=%t: %d machines, want %d", keep, got, want)
	}
}
