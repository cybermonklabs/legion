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

var blockIndexLoopLeases = []string{docs.BlockIndexLease, docs.MovedPostsLease}

const freeBlockIndexLoopLeases = `select bool_and(pg_advisory_unlock($1, hashtext(name))) from unnest($2::text[]) as name`

func holdBlockIndexLease(t *testing.T, leases duty.Leases, name string, wait time.Duration, output func() string) func() {
	t.Helper()
<<<<<<< tree19g
	release, err := tryHoldBlockIndexLease(context.Background(), t.Name(), leases, wait, output)
	var timeout *blockIndexLeaseTimeout
	if errors.As(err, &timeout) {
		t.Fatalf("the block-index loop held its leases %q for more than %s, so %s could not go on with its ticks held off:\n%s",
			blockIndexLoopLeases, wait, name, timeout.output)
=======
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	release, err := tryHoldBlockIndexLease(ctx, t.Name(), leases, output)
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("the %q lease was not taken within %s, so %s could not go on with the pass held off: %v",
			docs.BlockIndexLease, wait, name, err)
>>>>>>> e9bb2ad27c8a75ca91e4844d11ee6aa7ad5185a0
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

func tryHoldBlockIndexLease(ctx context.Context, testName string, leases duty.Leases, output func() string) (func() error, error) {
	conn, err := leases.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("take a connection for the block-index loop's leases: %w", err)
	}
<<<<<<< tree19g
	deadline := time.Now().Add(wait)
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	var held []string
	for _, lease := range blockIndexLoopLeases {
		err = waitForMemory(ctx, testName, "the "+lease+" lease", func() (string, bool, error) {
			var took bool
			if err := conn.QueryRow(ctx, `select pg_try_advisory_lock($1, hashtext($2))`,
				duty.LeaseNamespace, lease).Scan(&took); err != nil {
				return "", false, fmt.Errorf("take the %s lease: %w", lease, err)
			}
			return "a tick of the block-index loop still holds the " + lease + " lease", took, nil
		})
		if err != nil {
			break
=======
	err = waitForMemory(ctx, testName, "the block-index lease", func() (string, bool, error) {
		var held bool
		if err := conn.QueryRow(ctx, `select pg_try_advisory_lock($1, hashtext($2))`,
			duty.LeaseNamespace, docs.BlockIndexLease).Scan(&held); err != nil {
			return "", false, fmt.Errorf("take the block-index lease: %w", err)
>>>>>>> e9bb2ad27c8a75ca91e4844d11ee6aa7ad5185a0
		}
		held = append(held, lease)
	}
	if err != nil {
<<<<<<< tree19g
		if len(held) == 0 {
			conn.Release()
		} else if freeErr := duty.FreeSessionLock(conn, freeBlockIndexLoopLeases, duty.LeaseNamespace, held); freeErr != nil {
			err = errors.Join(err, fmt.Errorf("give back the leases %q taken before it: %w", held, freeErr))
		}
		if errors.Is(err, context.DeadlineExceeded) && time.Now().After(deadline) {
			return nil, &blockIndexLeaseTimeout{output: output()}
		}
		return nil, err
=======
		conn.Release()
		return nil, fmt.Errorf("%w; the server's output ends:\n%s", err, output())
>>>>>>> e9bb2ad27c8a75ca91e4844d11ee6aa7ad5185a0
	}
	return func() error {
		if err := duty.FreeSessionLock(conn, freeBlockIndexLoopLeases, duty.LeaseNamespace, held); err != nil {
			return fmt.Errorf("give the block-index loop's leases back: %w", err)
		}
		return nil
	}, nil
}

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
