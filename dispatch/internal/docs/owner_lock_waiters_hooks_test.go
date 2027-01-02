//go:build testhooks

package docs

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/testcleanup"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

// TestASettlementIsNoOwnerLockWaiter: storetest.OwnerLockWaiters does not count the settlement of a document that waits for its
// issue's owner lock, and it counts a write that waits there beside it.
func TestASettlementIsNoOwnerLockWaiter(t *testing.T) {
	t.Parallel()
	database, service := boundedResumptionService(t)
	document := seedOwedDocuments(t, service, "CORE", "CORE-1", "owed", 1)[0]
	ctx, owner := testwait.Context(t), store.IssueOwner("CORE-1")
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if err := store.LockOwner(ctx, holder, owner); err != nil {
		t.Fatalf("hold the issue's owner lock: %v", err)
	}

	state := service.lockState(document)
	generation := state.roomGeneration
	service.unlockState(document, state)
	settled := make(chan settleOutcome, 1)
	go func() {
		settled <- service.settleRoomWithin(withSettlementLoad(context.Background()), document, generation, true)
	}()
	waitForHeldOwnerLock(t, service, owner, settled)
	if waiting, _ := storetest.OwnerLockWaiters(t, database); waiting != 0 {
		t.Errorf("%d owner-lock waiters while only a settlement waits, want none", waiting)
	}

	wrote := make(chan error, 1)
	go func() {
		wrote <- pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error { return store.LockOwner(ctx, tx, owner) })
	}()
	if err, early, _ := storetest.AwaitOwnerLockWaiter(t, database, "the write", wrote); early {
		t.Fatalf("the write ended (%v) while another transaction held the owner lock", err)
	}
	if waiting, _ := storetest.OwnerLockWaiters(t, database); waiting != 1 {
		t.Errorf("%d owner-lock waiters while a settlement and one write wait, want the write alone", waiting)
	}

	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the owner lock: %v", err)
	}
	if err := testwait.Receive(t, "the write to end", wrote); err != nil {
		t.Errorf("the write: %v", err)
	}
	if outcome := testwait.Receive(t, "the settlement to end", settled); outcome.err != nil {
		t.Errorf("the settlement: %v", outcome.err)
	}
}
