package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
	store := migratedStore(t)
	openLingeringTree(t, store)
	before := store.PG().ClassCounts()
	ctx := pg.Track(context.Background(), pg.ClassSupervise)
	child := supervise.Claim{
		Token: claim.Token("legion-legion-legion-209-implementer"), Project: "legion",
		Tree: rootIssue, Issue: childIssue, Role: claim.RoleImplementer, State: supervise.StateQueued,
	}
	if _, err := store.AdmitClaim(ctx, child); err != nil {
		t.Fatal(err)
	}
	after := store.PG().ClassCounts()
	supervision := after[pg.ClassSupervise].Wait.Count - before[pg.ClassSupervise].Wait.Count
	facts := after[pg.ClassFacts].Wait.Count - before[pg.ClassFacts].Wait.Count
	if supervision != 0 || facts != 1 {
		t.Fatalf("child claim admission acquisitions: supervise=%d facts=%d, want 0 and 1", supervision, facts)
	}
}

// A root architect's claim admission runs a plain transaction with no fact lock (edcb94e),
// so it keeps the class of its caller. TestRootArchitectCustodyDoesNotWaitOnUnrelatedLegacyTreeLock
// pins why: the admission must not wait behind an unrelated tree's lock.
func TestARootArchitectAdmissionKeepsTheCallersClass(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	openLingeringTree(t, store)
	before := store.PG().ClassCounts()
	ctx := pg.Track(context.Background(), pg.ClassSupervise)
	root := supervise.Claim{
		Token: claim.Token("legion-legion-legion-208-architect"), Project: "legion",
		Tree: rootIssue, Issue: rootIssue, Role: claim.RoleArchitect, State: supervise.StateQueued,
	}
	if _, err := store.AdmitClaim(ctx, root); err != nil {
		t.Fatal(err)
	}
	after := store.PG().ClassCounts()
	supervision := after[pg.ClassSupervise].Wait.Count - before[pg.ClassSupervise].Wait.Count
	facts := after[pg.ClassFacts].Wait.Count - before[pg.ClassFacts].Wait.Count
	if supervision != 1 || facts != 0 {
		t.Fatalf("root architect claim admission acquisitions: supervise=%d facts=%d, want 1 and 0", supervision, facts)
	}
}
