package main

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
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

func TestABootRepairsPassEndsAtItsBound(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ own, want time.Duration }{{0, 30 * time.Second}, {10 * time.Minute, 10 * time.Minute}} {
		clk := clocktest.New(time.Time{})
		ended := make(chan bool)
		go func() {
			ended <- runBootRepairPass(t.Context(), clk, bootRepairJob{timeout: test.own, run: func(ctx context.Context, _ *bootRepairDeps) bool {
				<-ctx.Done()
				return false
			}}, &bootRepairDeps{})
		}()
		clk.AwaitArmedAt(t, "the bound of the pass", clk.Now().Add(test.want))
		clk.Advance(test.want)
		if testwait.Receive(t, "the pass to end", ended) {
			t.Errorf("a pass of a repair with the bound %v reported that it finished", test.own)
		}
	}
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
