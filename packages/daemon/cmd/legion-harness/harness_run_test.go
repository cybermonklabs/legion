package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

// runBesideWithin runs runBeside and fails the test when it has not returned within 10 s.
func runBesideWithin(t *testing.T, drive, serve func(context.Context) error) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- runBeside(t.Context(), drive, serve) }()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("run has not returned 10 s after its driver or its gateway stopped")
		return nil
	}
}

// `run` notices its driver stopping by itself: the gateway, which would serve sessions nobody
// drives, ends too, and the driver's error is the command's, so a supervisor starts the process
// again. A gateway that ends first stops the driver. Control: a run that reads the driver's end
// only after the gateway returns serves on with no driver, and never returns.
func TestRunEndsWhenItsDriverStops(t *testing.T) {
	t.Parallel()
	serveUntilStopped := func(ctx context.Context) error {
		<-ctx.Done()
		return nil
	}
	wake := errors.New("listen for wakes: the database is gone")
	for _, tc := range []struct {
		name  string
		drive func(context.Context) error
		want  string
	}{
		{"error", func(context.Context) error { return wake }, "the driver stopped: listen for wakes: the database is gone"},
		{"return", func(context.Context) error { return nil }, "the driver stopped: it returned"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := runBesideWithin(t, tc.drive, serveUntilStopped)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("run returned %v, want %q", err, tc.want)
			}
		})
	}
	t.Run("gateway_ends", func(t *testing.T) {
		t.Parallel()
		stopped := make(chan struct{})
		drive := func(ctx context.Context) error {
			<-ctx.Done()
			close(stopped)
			return nil
		}
		if err := runBesideWithin(t, drive, func(context.Context) error { return nil }); err != nil {
			t.Fatalf("run returned %v after its client left, want nil", err)
		}
		select {
		case <-stopped:
		default:
			t.Fatal("run returned before its driver stopped")
		}
	})
}
