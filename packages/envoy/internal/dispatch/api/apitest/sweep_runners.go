//go:build testhooks

package apitest

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func SweepLeases(t *testing.T, database *store.Store) *store.LeasePool {
	t.Helper()
	return storetest.Leases(t, database.Pool)
}

func RunSweep(t *testing.T, run func(ctx context.Context)) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		run(ctx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		testwait.Receive(t, "the suggestion outcome sweep's return once its context ended", done)
	})
}

type SweepWait struct {
	At    time.Time
	Armed bool
	Count int
}

func SweepWaitAfterPage(t *testing.T, what string, waits *testwait.Stream[SweepWait], pages int) SweepWait {
	t.Helper()
	report := testwait.Next(t, "the loop's wait after "+what, waits, func(w SweepWait) bool { return w.Count >= pages })
	if report.Count != pages {
		t.Fatalf("the loop had run %d pages after %s; want %d", report.Count, what, pages)
	}
	return report
}

func (w SweepWait) RequireRest(t *testing.T, fake *clocktest.Fake) {
	t.Helper()
	if armed := fake.Armed(); w.Armed || len(armed) != 0 {
		t.Fatalf("the loop reported %+v and holds timers for %v; want a rest with no timers", w, armed)
	}
}

func MoveToArmedPass(t *testing.T, what string, waits *testwait.Stream[SweepWait], fake *clocktest.Fake, gap time.Duration, pages int) SweepWait {
	t.Helper()
	want := fake.Now().Add(gap)
	report := testwait.Next(t, "the timer for "+what, waits, func(w SweepWait) bool { return w.Armed })
	if report.Count != pages || !report.At.Equal(want) {
		t.Fatalf("the loop reported %+v for %s; want %d pages and a timer for %v", report, what, pages, want)
	}
	armed, moved := fake.SetWhen(func(_ time.Time, armed []time.Time) (time.Time, bool) {
		return report.At, len(armed) == 1 && armed[0].Equal(report.At)
	})
	if !moved {
		t.Fatalf("loop timers for %s = %v; want only %v", what, armed, want)
	}
	return SweepWaitAfterPage(t, what, waits, pages+1)
}
