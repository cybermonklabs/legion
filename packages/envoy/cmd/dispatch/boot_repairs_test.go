package main

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/processes/processestest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestUnfinishedBootRepairRetriesWithCappedExponentialBackoff(t *testing.T) {
	t.Parallel()
	t.Run("the server's own first wait", func(t *testing.T) {
		t.Parallel()
		requireBootRepairWaits(t, bootRepairRetry, time.Minute)
	})
	t.Run("a first wait that its caller sets", func(t *testing.T) {
		t.Parallel()
		requireBootRepairWaits(t, 5*time.Second, 5*time.Second)
	})
}

func requireBootRepairWaits(t *testing.T, retry, first time.Duration) {
	t.Helper()
	clk := clocktest.New(time.Time{})
	ctx, cancel := context.WithCancel(t.Context())
	attempted := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		runBootRepairs(ctx, clk, retry, func(job bootRepairJob) bool {
			if job.name != "retire-plain-refresh-tokens" {
				return true
			}
			select {
			case attempted <- struct{}{}:
			case <-ctx.Done():
			}
			return false
		})
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "boot repairs to stop", done)
	})

	testwait.Receive(t, "the first failed repair attempt", attempted)
	jittered := false
	for i, multiplier := range []time.Duration{1, 2, 4, 8, 16, 32, 64, 64, 64} {
		deadline := clk.AwaitArmed(t, "the next boot repair retry", 1)[0]
		base := multiplier * first
		got := deadline.Sub(clk.Now())
		if got < base || got > base+base/10 {
			t.Fatalf("retry %d wait = %v, want between %v and %v", i+1, got, base, base+base/10)
		}
		jittered = jittered || got > base
		clk.Set(deadline)
		testwait.Receive(t, "the next failed repair attempt", attempted)
	}
	if !jittered {
		t.Error("no wait between two repair attempts has a random part")
	}
}

// TestTheRepairOfLinksIsTriedAgainUntilNoOlderServerServes: a pass that waits for a server of another build is not done,
// so the boot repairs run it again, and the pass after that server has ended is done.
func TestTheRepairOfLinksIsTriedAgainUntilNoOlderServerServes(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	older, err := processes.Register(t.Context(), database.Pool, processes.Instance{SchemaVersion: 25, Commit: "older", SigningKeys: []string{"the key of an older build"}}, nil)
	if err != nil {
		t.Fatalf("register a server of an older build: %v", err)
	}
	pass := func() bool {
		return runBootRepairPass(t.Context(), clock.Real(), bootRepairJobNamed(t, "rewrite-links"), &bootRepairDeps{Deps: core.Deps{Store: database}})
	}
	if pass() {
		t.Error("the pass is done while a server of an older build serves, so no later one runs")
	}
	processestest.AgeHeartbeat(t, database, older.ID, 2*processes.LiveWindow)
	if !pass() {
		t.Error("the pass is not done once that server has ended")
	}
}
