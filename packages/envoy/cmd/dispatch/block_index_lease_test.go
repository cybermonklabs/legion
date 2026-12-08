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
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/testwait"
)

// loopLeaseNamespace is the first key every loop lease is taken under - duty's leaseNamespace,
// which stays unexported - the four bytes of "LOOP". The second key is the lease's own name, which
// Postgres hashes with hashtext.
const loopLeaseNamespace int32 = 0x4C4F4F50

// holdBlockIndexLease takes the block-index pass's own lease (docs.BlockIndexLease), so no pass
// runs while the test holds it. It is tryHoldBlockIndexLease for a caller on the test's goroutine,
// which ends the test on a failure.
func holdBlockIndexLease(t *testing.T, leases duty.Leases, name string, wait time.Duration, output func() string) func() {
	t.Helper()
	release, err := tryHoldBlockIndexLease(context.Background(), t.Name(), leases, wait, output)
	var timeout *blockIndexLeaseTimeout
	if errors.As(err, &timeout) {
		t.Fatalf("the block-index pass held the %q lease for more than %s, so %s could not go on with the pass held off:\n%s",
			docs.BlockIndexLease, wait, name, timeout.output)
	}
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return func() {
		if err := release(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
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
// nothing healthy reaches; past it the test fails with the server's output (output). It is
// tryHoldLoopLease for a caller on the test's goroutine, which ends the test on a failure.
func holdLoopLease(t *testing.T, leases duty.Leases, lease, name string, wait time.Duration, output func() string) func() {
	t.Helper()
	release, err := tryHoldLoopLease(context.Background(), t.Name(), leases, lease, wait, output)
	var timeout *loopLeaseTimeout
	if errors.As(err, &timeout) {
		t.Fatalf("a pass held the %q lease for more than %s, so %s could not go on with the pass held off:\n%s",
			lease, wait, name, timeout.output)
	}
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return func() {
		if err := release(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// tryHoldBlockIndexLease is holdBlockIndexLease for a caller that cannot end its test, such as a
// memory window that holds the lease on a goroutine of its own (memoryServer.holdBlockIndexLease):
// it answers an error in place of failing a test, and the call that gives the lease back answers
// one too. ctx bounds the take of the connection and the wait; wait bounds the wait, past which it
// answers a *blockIndexLeaseTimeout that holds what output answered then, and it answers any other
// error it ends on as it is.
func tryHoldBlockIndexLease(ctx context.Context, testName string, leases duty.Leases, wait time.Duration, output func() string) (func() error, error) {
	release, err := tryHoldLoopLease(ctx, testName, leases, docs.BlockIndexLease, wait, output)
	if timeout, ok := err.(*loopLeaseTimeout); ok {
		return nil, &blockIndexLeaseTimeout{output: timeout.output}
	}
	return release, err
}

// tryHoldLoopLease takes lease and returns its release without failing a test. ctx bounds the
// take of the connection and the wait; wait bounds the wait, past which it returns a
// *loopLeaseTimeout with the server's output. Other errors keep their causes.
func tryHoldLoopLease(ctx context.Context, testName string, leases duty.Leases, lease string, wait time.Duration, output func() string) (func() error, error) {
	conn, err := leases.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("take a connection for the %s lease: %w", lease, err)
	}
	deadline := time.Now().Add(wait)
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	// pg_try_advisory_lock answers false rather than queueing behind the holder, so a pass
	// running at this moment is waited out here: it gives the lease back when it ends.
	heldByPass := "the " + lease + " pass still holds the lease"
	err = waitForMemory(ctx, testName, "the "+lease+" lease", func() (string, bool, error) {
		var held bool
		if err := conn.QueryRow(ctx, `select pg_try_advisory_lock($1, hashtext($2))`,
			loopLeaseNamespace, lease).Scan(&held); err != nil {
			return "", false, fmt.Errorf("take the %s lease: %w", lease, err)
		}
		return heldByPass, held, nil
	})
	if err != nil {
		conn.Release()
		if errors.Is(err, context.DeadlineExceeded) && time.Now().After(deadline) {
			return nil, &loopLeaseTimeout{lease: lease, output: output()}
		}
		return nil, err
	}
	return func() error {
		if err := duty.FreeSessionLock(conn, `select pg_advisory_unlock($1, hashtext($2))`,
			loopLeaseNamespace, lease); err != nil {
			return fmt.Errorf("give the %s lease back: %w", lease, err)
		}
		return nil
	}, nil
}

// loopLeaseTimeout is a wait for a loop's lease that reached its bound, with the server's output.
type loopLeaseTimeout struct {
	lease  string
	output string
}

func (e *loopLeaseTimeout) Error() string { return "the " + e.lease + " lease timed out" }

// blockIndexLeaseTimeout is the error of a wait for the lease that reached its bound, with what
// the server had written by then.
type blockIndexLeaseTimeout struct {
	output string
}

func (*blockIndexLeaseTimeout) Error() string { return "the block-index lease timed out" }

// waitForMemory keeps the shared polling bound and returns the last reading or a terminal error
// to a caller that cannot end the test. It is in this file, which every build of the package's
// tests compiles, rather than with the memory harness that calls it most, because the lease wait
// above (tryHoldLoopLease) uses it as well.
func waitForMemory(ctx context.Context, testName, what string, read func() (string, bool, error)) error {
	var last string
	var readErr error
	waitErr := testwait.InHelper(testName, what, func() bool {
		if err := ctx.Err(); err != nil {
			readErr = fmt.Errorf("waiting for %s: %w; last read: %s", what, err, last)
			return true
		}
		var done bool
		last, done, readErr = read()
		return done || readErr != nil
	})
	if waitErr != nil {
		return fmt.Errorf("%w; last read: %s", waitErr, last)
	}
	return readErr
}
