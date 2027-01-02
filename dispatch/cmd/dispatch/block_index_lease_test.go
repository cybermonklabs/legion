package main

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/docs"
	"github.com/cybermonklabs/legion/dispatch/internal/duty"
	"github.com/cybermonklabs/legion/dispatch/internal/store/advisorystore"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

func holdPassLeases(t *testing.T, leases duty.Leases, name string, wait time.Duration, output func() string) func() {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	release, err := tryHoldPassLeases(ctx, t.Name(), leases, output)
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("the leases %q and %q were not taken within %s, so %s could not go on with the passes held off: %v",
			docs.BlockIndexLease, docs.ObjectNodesLease, wait, name, err)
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

func tryHoldPassLeases(ctx context.Context, testName string, leases duty.Leases, output func() string) (func() error, error) {
	releaseIndex, err := tryHoldLease(ctx, testName, leases, docs.BlockIndexLease, output)
	if err != nil {
		return nil, err
	}
	releaseObjects, err := tryHoldLease(ctx, testName, leases, docs.ObjectNodesLease, output)
	if err != nil {
		return nil, errors.Join(err, releaseIndex())
	}
	return func() error { return errors.Join(releaseObjects(), releaseIndex()) }, nil
}

func tryHoldLease(ctx context.Context, testName string, leases duty.Leases, lease string, output func() string) (func() error, error) {
	conn, err := leases.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("take a connection for the lease %q: %w", lease, err)
	}
	err = waitForMemory(ctx, testName, fmt.Sprintf("the lease %q", lease), func() (string, bool, error) {
		var held bool
		if err := conn.QueryRow(ctx, `select pg_try_advisory_lock($1, hashtext($2))`,
			advisorystore.LeaseNamespace, lease).Scan(&held); err != nil {
			return "", false, fmt.Errorf("take the lease %q: %w", lease, err)
		}
		return fmt.Sprintf("a pass still holds the lease %q", lease), held, nil
	})
	if err != nil {
		conn.Release()
		return nil, fmt.Errorf("%w; the server's output ends:\n%s", err, output())
	}
	return func() error {
		if err := duty.FreeSessionLock(conn, `select pg_advisory_unlock($1, hashtext($2))`,
			advisorystore.LeaseNamespace, lease); err != nil {
			return fmt.Errorf("give the lease %q back: %w", lease, err)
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
