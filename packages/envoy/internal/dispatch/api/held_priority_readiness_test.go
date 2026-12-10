package api

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestPriorityNodeReadinessBoundsSequentialTupleAndTransactionWaits: one try of a priority node's
// readiness (prioritystore.AwaitNode) can wait first on the tuple lock of an earlier waiter and
// then on that waiter's transaction once it holds the row. lock_timeout bounds each of those waits
// apart and starts again at the second; the try's statement_timeout bounds the whole statement.
// Here a first holder keeps the row for most of one try while a second queues behind it and the
// readiness behind the second; then the second holds the row past storetest.HeldWaitSpan. Every
// sample of the readiness's backend shows no transaction older than
// storetest.HeldWaitTransactionBound.
func TestPriorityNodeReadinessBoundsSequentialTupleAndTransactionWaits(t *testing.T) {
	// Not parallel: it checks HeldWaitTransactionBound across two sequential lock waits.
	handler, database, deps := newTestServer(t, testServerOptions{})
	createHeldPriorities(t, handler, "first", "second")
	_, callStore, pid := heldWaitHandler(t, deps)
	first, _ := earlierPriorityPatch(t, database)
	second, secondPID := earlierPriorityPatch(t, database)
	const lock = `select 1 from priority_nodes where kind = 'priority' and id = 'second' for update`
	if _, err := first.Exec(context.Background(), lock); err != nil {
		t.Fatal(err)
	}
	secondReady := make(chan error, 1)
	go func() {
		_, err := second.Exec(context.Background(), lock)
		secondReady <- err
	}()
	if err, early := storetest.WaitForQueuedBehind(t, first, secondPID, secondReady); early {
		t.Fatalf("the second locker answered %v before waiting for the first", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	answered := make(chan error, 1)
	go func() { answered <- prioritystore.AwaitNode(ctx, callStore.Pool, "second") }()
	// Polled through the first locker's connection: the second's is busy with its own wait, and the
	// readiness queued behind the second counts as queued behind the first.
	if err, early := storetest.WaitForQueuedBehind(t, first, pid, answered); early {
		t.Fatalf("the readiness statement answered %v before waiting for the queued locker", err)
	}
	stop := storetest.SampleHeldWait(t, database, pid)
	firstPart := time.NewTimer(3 * store.SessionLockTry / 4)
	<-firstPart.C
	if err := first.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the second locker to hold the row", secondReady); err != nil {
		t.Fatal(err)
	}
	secondPart := time.NewTimer(storetest.HeldWaitSpan)
	<-secondPart.C
	samples := stop()
	if err := second.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the readiness statement to finish", answered); err != nil {
		t.Fatal(err)
	}
	t.Logf("sequential node locks: %d samples over %v; longest transaction %v", samples.Samples, samples.Span, samples.Longest)
	if samples.Samples == 0 || samples.Longest >= storetest.HeldWaitTransactionBound {
		t.Fatalf("sequential node waits kept a transaction for %v in %d samples, want below %v", samples.Longest, samples.Samples, storetest.HeldWaitTransactionBound)
	}
}
