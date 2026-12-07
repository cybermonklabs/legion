// The leases a test takes to hold a loop's passes off: the block-index pass's, which the memory
// harness (memory_harness_test.go, under the `memory` tag) takes for each window it measures and
// the cost measurements and the stale-lens roll (graph_cost_test.go and stale_lens_test.go, under
// the `basebuild` tag) take for theirs, and the block-index pass's and the forms drain's, which
// TestADeferredVersionWritesItsTypedNodesInItsOwnCommit (deferred_typed_nodes_test.go, untagged)
// takes while its write must be the only writer of its nodes. A tag adds its own files to the
// package, so the helpers they share are in this file, which carries no tag: every build of the
// package's tests compiles it. A constraint naming several tags would keep it out of the untagged
// build, and .github/scripts/go-tagged-tests.sh, which lists the tests each tag adds, takes a tag
// only in its bare form and refuses a file whose constraint names it any other way.

package main

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

// loopLeaseNamespace is the first key every loop lease is taken under - duty's leaseNamespace,
// which stays unexported - the four bytes of "LOOP". The second key is the lease's own name, which
// Postgres hashes with hashtext.
const loopLeaseNamespace int32 = 0x4C4F4F50

// holdBlockIndexLease takes the block-index pass's own lease (docs.BlockIndexLease) as
// holdLoopLease takes a lease, so no block-index pass runs while the test holds it: what the test
// writes meanwhile is indexed by a tick after the lease is given back.
func holdBlockIndexLease(t *testing.T, leases duty.Leases, name string, wait time.Duration, output func() string) func() {
	t.Helper()
	return holdLoopLease(t, leases, docs.BlockIndexLease, name, wait, output)
}

// holdLoopLease takes lease, the lease one of the server's loops takes before each of its passes,
// on a connection of leases, one of the test's own pools of connections to the database the
// server serves, and answers the call that gives it back. duty.Exclusive takes the lease before
// every pass and skips the pass where another session holds it, so no pass of that loop runs
// while the test holds it.
//
// The lock belongs to the session that took it, so one connection takes it, holds it until the
// call and gives it back (duty.FreeSessionLock, which destroys rather than returns a connection
// whose unlock failed, since what such a session holds is unknown).
//
// name is what every failure is about. wait bounds the wait for the lease, a hang guard on a wait
// nothing healthy reaches; past it the test fails with the server's output (output).
func holdLoopLease(t *testing.T, leases duty.Leases, lease, name string, wait time.Duration, output func() string) func() {
	t.Helper()
	ctx := context.Background()
	conn, err := leases.Acquire(ctx)
	if err != nil {
		t.Fatalf("%s: take a connection for the %q lease: %v", name, lease, err)
	}
	deadline := time.Now().Add(wait)
	for {
		var held bool
		if err := conn.QueryRow(ctx, `select pg_try_advisory_lock($1, hashtext($2))`,
			loopLeaseNamespace, lease).Scan(&held); err != nil {
			conn.Release()
			t.Fatalf("%s: take the %q lease: %v", name, lease, err)
		}
		if held {
			break
		}
		if time.Now().After(deadline) {
			conn.Release()
			t.Fatalf("a pass held the %q lease for more than %s, so %s could not go on with the pass held off:\n%s",
				lease, wait, name, output())
		}
		// pg_try_advisory_lock answers false rather than queueing behind the holder, so a pass
		// running at this moment is waited out here: it gives the lease back when it ends.
		time.Sleep(50 * time.Millisecond)
	}
	return func() {
		if err := duty.FreeSessionLock(conn, `select pg_advisory_unlock($1, hashtext($2))`,
			loopLeaseNamespace, lease); err != nil {
			t.Errorf("%s: give the %q lease back: %v", name, lease, err)
		}
	}
}
