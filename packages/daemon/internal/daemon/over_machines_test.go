package daemon

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

func openClaimsStore(t *testing.T, pool *store.Pool) *store.Store {
	t.Helper()
	st, err := testpg.OpenStore(context.Background(), pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	return st
}

func onTheClaimsStore(sup *supervisor, st *store.Store, keep bool) {
	sup.store, sup.deps.Store = st, st
	sup.keepOverMachines = keep
}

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

func loadOverMachine(t *testing.T, sup *supervisor, token claim.Token) {
	t.Helper()
	_, release, found, err := sup.MachineOf(context.Background(), token)
	if err != nil || !found || release == nil {
		t.Fatalf("load over claim: found=%t err=%v", found, err)
	}
	release()
}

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
