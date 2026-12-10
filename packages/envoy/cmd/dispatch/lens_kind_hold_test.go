package main

import (
	"bytes"
	"context"
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldLensKind is the kind the rows below add while another session holds its id's lock.
var heldLensKind = []string{"lens-kind-add", "--id", "held-kind", "--words", "a kind added behind a held lock",
	"--source", "A source", "--reference", "a reference"}

// runHeldLensKind runs `envoy-dispatch lens-kind-add` of heldLensKind against database through the
// command table the binary dispatches on, under ctx, and answers its exit code and stderr.
func runHeldLensKind(ctx context.Context, database *store.Store) (int, string) {
	var stdout, stderr bytes.Buffer
	env := envGetter(map[string]string{"DATABASE_URL": database.Pool.Config().ConnString()})
	code := runSubcommand(ctx, heldLensKind, env, &stdout, &stderr)
	return code, stderr.String()
}

// requireHeldLensKind fails t unless the catalogue holds the kind, or does not, as want says.
func requireHeldLensKind(t *testing.T, database *store.Store, want bool) {
	t.Helper()
	_, found, err := graphstore.ReadNode[graphstore.LensKindAttributes](context.Background(), database.Pool, graphstore.KindLensKind, "held-kind")
	if err != nil || found != want {
		t.Fatalf("the catalogue holds held-kind: %t (%v), want %t", found, err, want)
	}
}

// lensKindRun is what one run of the command answered.
type lensKindRun struct {
	code   int
	stderr string
}

// TestLensKindAddWaitsForItsLockOutsideItsTransaction: `envoy-dispatch lens-kind-add` waits for its
// id's lock (graphstore.LensKindKey), its transaction's first, before the transaction begins.
// Another session holds the lock for storetest.HeldWaitSpan once the command's backend queues
// behind it; every sample of that backend shows no transaction older than
// storetest.HeldWaitTransactionBound and a wait on the hold's statement, its first write after the
// release runs in another virtualtransaction than its wait, and once the lock is given back the
// command adds the kind and exits 0.
func TestLensKindAddWaitsForItsLockOutsideItsTransaction(t *testing.T) {
	// Not parallel: it checks HeldWaitTransactionBound, a wall-clock bound of 2.25 s, over a hold
	// of 5.5 s.
	database := storetest.Open(t)
	key := heldLensKindKey("held-kind")
	got, samples := storetest.HoldPastTries(t, database, 0, storetest.HeldKey(key).Writing("graph_nodes"), func() lensKindRun {
		code, stderr := runHeldLensKind(context.Background(), database)
		return lensKindRun{code, stderr}
	})
	samples.RequireOutside(t, key.Session)
	if got.code != 0 {
		t.Fatalf("lens-kind-add exited %d (%s) after the hold, want 0", got.code, got.stderr)
	}
	requireHeldLensKind(t, database, true)
}

// TestLensKindAddUnderContentionWaitsOutsideItsWritingTransaction runs the command once under
// contention (storetest.ContendedWrite): its wait for the id's lock and its write of graph_nodes run
// in different virtualtransactions, and it adds the kind.
func TestLensKindAddUnderContentionWaitsOutsideItsWritingTransaction(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	got, seen := storetest.ContendedWrite(t, database, storetest.HeldKey(heldLensKindKey("held-kind")).Writing("graph_nodes"), func() lensKindRun {
		code, stderr := runHeldLensKind(context.Background(), database)
		return lensKindRun{code, stderr}
	})
	seen.RequireSeparate(t)
	if got.code != 0 {
		t.Fatalf("lens-kind-add exited %d (%s) under contention, want 0", got.code, got.stderr)
	}
	requireHeldLensKind(t, database, true)
}

// TestLensKindAddCancelledWhileItWaitsHoldsNothing cancels the command while it waits for the held
// lock: it exits with a failure, adds nothing, leaves no advisory lock of its own and no connection
// of its own to the database, and once the holder lets go no session holds the lock.
func TestLensKindAddCancelledWhileItWaitsHoldsNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	key := heldLensKindKey("held-kind")
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	var holderPID uint32
	if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holderPID); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, key.Xact, key.Args...); err != nil {
		t.Fatalf("hold the kind's lock: %v", err)
	}
	running, cancel := context.WithCancel(ctx)
	defer cancel()
	answered := make(chan lensKindRun, 1)
	go func() {
		code, stderr := runHeldLensKind(running, database)
		answered <- lensKindRun{code, stderr}
	}()
	testwait.Until(t, "the command to wait for the held lock", func() (int, bool) {
		select {
		case got := <-answered:
			t.Fatalf("lens-kind-add exited %d (%s) before it waited for the held lock", got.code, got.stderr)
		default:
		}
		waiters, err := storetest.LockWaiters(ctx, holder)
		if err != nil {
			t.Fatal(err)
		}
		return waiters, waiters == 1
	})
	cancel()
	if got := testwait.Receive(t, "the cancelled command to exit", answered); got.code == 0 {
		t.Fatalf("the cancelled lens-kind-add exited 0, want a failure")
	}
	testwait.Until(t, "no backend but the holder's and the test's to hold an advisory lock", func() (string, bool) {
		var locks int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from pg_locks
			where locktype = 'advisory' and pid <> $1
				and database = (select oid from pg_database where datname = current_database())
		`, holderPID).Scan(&locks); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%d advisory locks besides the holder's", locks), locks == 0
	})
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var free bool
	if err := database.Pool.QueryRow(ctx, `select pg_try_advisory_lock(hashtext('lens-kind:' || $1)) and pg_advisory_unlock(hashtext('lens-kind:' || $1))`, "held-kind").Scan(&free); err != nil || !free {
		t.Fatalf("the kind's lock is held once the holder let go (taken %t, %v): the cancelled command kept it", free, err)
	}
	requireHeldLensKind(t, database, false)
}
