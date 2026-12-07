// The block-index pass's lease, which a test takes to hold the pass off: the memory harness
// (memory_harness_test.go, under the `memory` tag) for each window it measures, and the cost
// measurements and the stale-lens roll (graph_cost_test.go and stale_lens_test.go, under the
// `basebuild` tag) for theirs. A tag adds its own files to the package, so the one helper both
// take is in this file, which carries no tag: every build of the package's tests compiles it, the
// untagged one with no caller. A constraint naming both tags would keep it out of that build, but
// .github/scripts/go-tagged-tests.sh, which lists the tests each tag adds, takes a tag only in its
// bare form and refuses a file whose constraint names it any other way.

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

// blockIndexLeaseNamespace is the first key every loop lease is taken under - duty's
// leaseNamespace, which stays unexported - the four bytes of "LOOP". The second key is the
// lease's own name, which Postgres hashes with hashtext.
const blockIndexLeaseNamespace int32 = 0x4C4F4F50

// holdBlockIndexLease takes the block-index pass's own lease (docs.BlockIndexLease) on a
// connection of leases, one of the test's own pools of connections to the database the server
// serves, and answers the call that gives it back. duty.Exclusive takes that lease before every
// pass and skips the pass where another session holds it, so no block-index pass runs while the
// test holds it: what the test writes meanwhile is indexed by a tick after the lease is given
// back.
//
// The lock belongs to the session that took it, so one connection takes it, holds it until the
// call and gives it back (duty.FreeSessionLock, which destroys rather than returns a connection
// whose unlock failed, since what such a session holds is unknown).
//
// name is what every failure is about. wait bounds the wait for the lease, a hang guard on a wait
// nothing healthy reaches; past it the test fails with the server's output (output). The wait
// polls through waitForMemory, that is testwait, under the test's name (t.Name()). It is
// tryHoldBlockIndexLease for a caller on the test's goroutine, which ends the test on a failure.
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

// tryHoldBlockIndexLease is holdBlockIndexLease for a caller that cannot end its test, such as a
// memory window that holds the lease on a goroutine of its own (memoryServer.holdBlockIndexLease):
// it answers an error in place of failing a test, and the call that gives the lease back answers
// one too. ctx bounds the take of the connection and the wait; wait bounds the wait, past which it
// answers a *blockIndexLeaseTimeout that holds what output answered then. The wait polls through
// waitForMemory, that is testwait, under testName, and answers any other error it ends on as it is.
func tryHoldBlockIndexLease(ctx context.Context, testName string, leases duty.Leases, wait time.Duration, output func() string) (func() error, error) {
	conn, err := leases.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("take a connection for the block-index lease: %w", err)
	}
	deadline := time.Now().Add(wait)
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	// pg_try_advisory_lock answers false rather than queueing behind the holder, so a pass
	// running at this moment is waited out here: it gives the lease back when it ends.
	err = waitForMemory(ctx, testName, "the block-index lease", func() (string, bool, error) {
		var held bool
		if err := conn.QueryRow(ctx, `select pg_try_advisory_lock($1, hashtext($2))`,
			blockIndexLeaseNamespace, docs.BlockIndexLease).Scan(&held); err != nil {
			return "", false, fmt.Errorf("take the block-index lease: %w", err)
		}
		return "the block-index pass still holds the lease", held, nil
	})
	if err != nil {
		conn.Release()
		if errors.Is(err, context.DeadlineExceeded) && time.Now().After(deadline) {
			return nil, &blockIndexLeaseTimeout{output: output()}
		}
		return nil, err
	}
	return func() error {
		if err := duty.FreeSessionLock(conn, `select pg_advisory_unlock($1, hashtext($2))`,
			blockIndexLeaseNamespace, docs.BlockIndexLease); err != nil {
			return fmt.Errorf("give the block-index lease back: %w", err)
		}
		return nil
	}, nil
}

// blockIndexLeaseTimeout is the error of a wait for the lease that reached its bound, with what
// the server had written by then.
type blockIndexLeaseTimeout struct {
	output string
}

func (*blockIndexLeaseTimeout) Error() string { return "the block-index lease timed out" }

// waitForMemory keeps the shared polling bound and returns the last reading or a terminal error
// to a caller that cannot end the test. It is in this file, which every build of the package's
// tests compiles, rather than with the memory harness that calls it most, because the lease wait
// above (tryHoldBlockIndexLease) uses it as well.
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
