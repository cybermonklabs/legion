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

func tryHoldBlockIndexLease(ctx context.Context, testName string, leases duty.Leases, wait time.Duration, output func() string) (func() error, error) {
	return tryHoldIndexLease(ctx, testName, leases, docs.BlockIndexLease, wait, output)
}

func tryHoldIndexLease(ctx context.Context, testName string, leases duty.Leases, name string, wait time.Duration, output func() string) (func() error, error) {
	conn, err := leases.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("take a connection for the %s lease: %w", name, err)
	}
	deadline := time.Now().Add(wait)
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	err = waitForMemory(ctx, testName, "the "+name+" lease", func() (string, bool, error) {
		var held bool
		if err := conn.QueryRow(ctx, `select pg_try_advisory_lock($1, hashtext($2))`,
			blockIndexLeaseNamespace, name).Scan(&held); err != nil {
			return "", false, fmt.Errorf("take the %s lease: %w", name, err)
		}
		return "the background pass still holds the lease", held, nil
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
			blockIndexLeaseNamespace, name); err != nil {
			return fmt.Errorf("give the %s lease back: %w", name, err)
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
