package main

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/testwait"
)

var blockIndexLoopLeases = []string{docs.BlockIndexLease, docs.MovedPostsLease}

const freeBlockIndexLoopLeases = `select bool_and(pg_advisory_unlock($1, hashtext(name))) from unnest($2::text[]) as name`

func holdBlockIndexLease(t *testing.T, leases duty.Leases, name string, wait time.Duration, output func() string) func() {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	release, err := tryHoldBlockIndexLease(ctx, t.Name(), leases, output)
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("the block-index loop's leases %q were not taken within %s, so %s could not go on with its ticks held off: %v",
			blockIndexLoopLeases, wait, name, err)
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
	var held []string
	for _, lease := range blockIndexLoopLeases {
		err = waitForMemory(ctx, testName, "the "+lease+" lease", func() (string, bool, error) {
			var took bool
			if err := conn.QueryRow(ctx, `select pg_try_advisory_lock($1, hashtext($2))`,
				advisorystore.LeaseNamespace, lease).Scan(&took); err != nil {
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
		} else if freeErr := duty.FreeSessionLock(conn, freeBlockIndexLoopLeases, advisorystore.LeaseNamespace, held); freeErr != nil {
			err = errors.Join(err, fmt.Errorf("give back the leases %q taken before it: %w", held, freeErr))
		}
		return nil, fmt.Errorf("%w; the server's output ends:\n%s", err, output())
	}
	return func() error {
		if err := duty.FreeSessionLock(conn, freeBlockIndexLoopLeases, advisorystore.LeaseNamespace, held); err != nil {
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
