package main

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/testwait"
)

var passLeases = []string{docs.BlockIndexLease, docs.MovedPostsLease, docs.ObjectNodesLease}

func freeDutyLeases(conn *pgxpool.Conn, leases []string) error {
	last := len(leases) - 1
	for _, lease := range leases[:last] {
		freed, err := advisorystore.LockDutyLease(lease).Unlock().Try(context.Background(), conn)
		if err == nil && !freed {
			err = fmt.Errorf("the session did not hold the lease %q", lease)
		}
		if err != nil {
			err = duty.CloseSession(conn.Conn(), err)
			conn.Release()
			return err
		}
	}
	return duty.FreeSessionUnlock(conn, advisorystore.LockDutyLease(leases[last]).Unlock())
}

func holdPassLeases(t *testing.T, leases duty.Leases, name string, wait time.Duration, output func() string) func() {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	release, err := tryHoldPassLeases(ctx, t.Name(), leases, output)
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("the leases %q were not taken within %s, so %s could not go on with the passes held off: %v",
			passLeases, wait, name, err)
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
	conn, err := leases.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("take a connection for the leases %q: %w", passLeases, err)
	}
	var held []string
	for _, lease := range passLeases {
		err = waitForMemory(ctx, testName, fmt.Sprintf("the lease %q", lease), func() (string, bool, error) {
			took, err := advisorystore.LockDutyLease(lease).Try(ctx, conn)
			if err != nil {
				return "", false, fmt.Errorf("take the lease %q: %w", lease, err)
			}
			return fmt.Sprintf("a pass still holds the lease %q", lease), took, nil
		})
		if err != nil {
			break
		}
		held = append(held, lease)
	}
	if err != nil {
		if len(held) == 0 {
			conn.Release()
		} else if freeErr := freeDutyLeases(conn, held); freeErr != nil {
			err = errors.Join(err, fmt.Errorf("give back the leases %q taken before it: %w", held, freeErr))
		}
		return nil, fmt.Errorf("%w; the server's output ends:\n%s", err, output())
	}
	return func() error {
		if err := freeDutyLeases(conn, held); err != nil {
			return fmt.Errorf("give the leases %q back: %w", held, err)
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
