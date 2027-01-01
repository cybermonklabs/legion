package main

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/advisorystore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func holdBlockIndexLease(t *testing.T, leases duty.Leases, name string, wait time.Duration, output func() string) func() {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	release, err := tryHoldBlockIndexLease(ctx, t.Name(), leases, output)
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("the %q lease was not taken within %s, so %s could not go on with the pass held off: %v",
			docs.BlockIndexLease, wait, name, err)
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
		return nil, fmt.Errorf("take a connection for the block-index lease: %w", err)
	}
	err = waitForMemory(ctx, testName, "the block-index lease", func() (string, bool, error) {
		var held bool
		if err := conn.QueryRow(ctx, `select pg_try_advisory_lock($1, hashtext($2))`,
			advisorystore.LeaseNamespace, docs.BlockIndexLease).Scan(&held); err != nil {
			return "", false, fmt.Errorf("take the block-index lease: %w", err)
		}
		return "the block-index pass still holds the lease", held, nil
	})
	if err != nil {
		conn.Release()
		return nil, fmt.Errorf("%w; the server's output ends:\n%s", err, output())
	}
	return func() error {
		if err := duty.FreeSessionLock(conn, `select pg_advisory_unlock($1, hashtext($2))`,
			advisorystore.LeaseNamespace, docs.BlockIndexLease); err != nil {
			return fmt.Errorf("give the block-index lease back: %w", err)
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
