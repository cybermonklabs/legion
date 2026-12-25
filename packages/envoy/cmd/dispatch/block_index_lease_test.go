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

const blockIndexLeaseNamespace int32 = 0x4C4F4F50

var blockIndexLoopLeases = []string{docs.BlockIndexLease, docs.MovedPostsLease}

const freeBlockIndexLoopLeases = `select bool_and(pg_advisory_unlock($1, hashtext(name))) from unnest($2::text[]) as name`

func holdBlockIndexLease(t *testing.T, leases duty.Leases, name string, wait time.Duration, output func() string) func() {
	t.Helper()
	release, err := tryHoldBlockIndexLease(context.Background(), t.Name(), leases, wait, output)
	var timeout *blockIndexLeaseTimeout
	if errors.As(err, &timeout) {
		t.Fatalf("the block-index loop held its leases %q for more than %s, so %s could not go on with its ticks held off:\n%s",
			blockIndexLoopLeases, wait, name, timeout.output)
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

func tryHoldBlockIndexLease(ctx context.Context, testName string, leases duty.Leases, wait time.Duration, output func() string) (func() error, error) {
	conn, err := leases.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("take a connection for the block-index loop's leases: %w", err)
	}
	deadline := time.Now().Add(wait)
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	var held []string
	for _, lease := range blockIndexLoopLeases {
		err = waitForMemory(ctx, testName, "the "+lease+" lease", func() (string, bool, error) {
			var took bool
			if err := conn.QueryRow(ctx, `select pg_try_advisory_lock($1, hashtext($2))`,
				blockIndexLeaseNamespace, lease).Scan(&took); err != nil {
				return "", false, fmt.Errorf("take the %s lease: %w", lease, err)
			}
			return "a tick of the block-index loop still holds the " + lease + " lease", took, nil
		})
		if err != nil {
			break
		}
		held = append(held, lease)
	}
	if err != nil {
		if len(held) == 0 {
			conn.Release()
		} else if freeErr := duty.FreeSessionLock(conn, freeBlockIndexLoopLeases, blockIndexLeaseNamespace, held); freeErr != nil {
			err = errors.Join(err, fmt.Errorf("give back the leases %q taken before it: %w", held, freeErr))
		}
		if errors.Is(err, context.DeadlineExceeded) && time.Now().After(deadline) {
			return nil, &blockIndexLeaseTimeout{output: output()}
		}
		return nil, err
	}
	return func() error {
		if err := duty.FreeSessionLock(conn, freeBlockIndexLoopLeases, blockIndexLeaseNamespace, held); err != nil {
			return fmt.Errorf("give the block-index loop's leases back: %w", err)
		}
		return nil
	}, nil
}

type blockIndexLeaseTimeout struct {
	output string
}

func (*blockIndexLeaseTimeout) Error() string { return "the block-index lease timed out" }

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
