package store

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/jackc/pgx/v5"
)

func TestAStoreTransactionThatTakesTheFactLockCountsAsFacts(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	ctx := pg.Track(context.Background(), pg.ClassAPI)
	called := false
	_, err := store.OpenOperatorTreeLifecycle(ctx, "legion", "LEGION-CLASS-1", func(context.Context, pgx.Tx) error {
		called = true
		counts := store.PG().ClassCounts()
		if counts[pg.ClassFacts].InUse != 1 || counts[pg.ClassAPI].InUse != 0 {
			t.Errorf("while the lifecycle holds the fact lock: facts=%d api=%d, want 1 and 0", counts[pg.ClassFacts].InUse, counts[pg.ClassAPI].InUse)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("the open did not invoke its creation callback")
	}
	counts := store.PG().ClassCounts()
	if counts[pg.ClassFacts].InUse != 0 || counts[pg.ClassAPI].InUse != 0 {
		t.Fatalf("after the transaction: facts=%d api=%d, want zero", counts[pg.ClassFacts].InUse, counts[pg.ClassAPI].InUse)
	}
}

func TestAControllerClaimWithoutTheFactLockKeepsTheCallersClass(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	before := store.PG().ClassCounts()
	ctx := pg.Track(context.Background(), pg.ClassSupervise)
	controller := supervise.Claim{
		Token: claim.ControllerToken("legion"), Project: "legion", Role: claim.RoleController,
		Generation: 1, State: supervise.StateIdle,
	}
	if _, err := store.AdmitClaim(ctx, controller); err != nil {
		t.Fatal(err)
	}
	after := store.PG().ClassCounts()
	supervision := after[pg.ClassSupervise].Wait.Count - before[pg.ClassSupervise].Wait.Count
	facts := after[pg.ClassFacts].Wait.Count - before[pg.ClassFacts].Wait.Count
	if supervision != 1 || facts != 0 {
		t.Fatalf("controller admission acquisitions: supervise=%d facts=%d, want 1 and 0", supervision, facts)
	}
}

func TestAClaimAdmissionThatTakesTheFactLockCountsAsFacts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		role               claim.Role
		supervision, facts uint64
	}{
		{"a worker of the tree takes the fact lock", claim.RoleImplementer, 0, 1},
		{"control: the root's architect binds without it and keeps the caller's class", claim.RoleArchitect, 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := migratedStore(t)
			openLingeringTree(t, store)
			before := store.PG().ClassCounts()
			ctx := pg.Track(context.Background(), pg.ClassSupervise)
			admitted := supervise.Claim{
				Token: claim.Token("legion-legion-legion-208-" + string(tc.role)), Project: "legion",
				Tree: rootIssue, Issue: rootIssue, Role: tc.role, State: supervise.StateQueued,
			}
			if _, err := store.AdmitClaim(ctx, admitted); err != nil {
				t.Fatal(err)
			}
			after := store.PG().ClassCounts()
			supervision := after[pg.ClassSupervise].Wait.Count - before[pg.ClassSupervise].Wait.Count
			facts := after[pg.ClassFacts].Wait.Count - before[pg.ClassFacts].Wait.Count
			if supervision != tc.supervision || facts != tc.facts {
				t.Fatalf("%s claim admission acquisitions: supervise=%d facts=%d, want %d and %d", tc.role, supervision, facts, tc.supervision, tc.facts)
			}
		})
	}
}
