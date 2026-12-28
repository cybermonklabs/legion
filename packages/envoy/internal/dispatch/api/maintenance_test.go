package api

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheMaintenanceLoopSweepsOncePerPeriodAcrossTwoRunners(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	second := storetest.SecondProcess(t, database)
	var resumes, rechecks atomic.Int64
	resume := func(context.Context) error {
		resumes.Add(1)
		return nil
	}
	start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	timing := maintenanceTickClock{Fake: clocktest.New(start), deadlines: clocktest.New(start)}
	fake := timing.Fake
	for _, process := range []*store.Store{database, second} {
		pool := process.Pool
		leases := sweepLeases(t, process)
		runSweep(t, func(ctx context.Context) {
			runMaintenanceSweepOn(ctx, timing, pool, MaintenanceSweepInterval, leases, resume, func(context.Context) error {
				rechecks.Add(1)
				return nil
			})
		})
	}

	const periods = 6
	for period := int64(1); period <= periods; period++ {
		due := start.Add(time.Duration(period) * MaintenanceSweepInterval)
		fake.AwaitArmedCountAt(t, "both runners' ticks of period "+fmt.Sprint(period), due, 2)
		fake.Set(due)
		fake.AwaitArmedCountAt(t, "both runners' ticks after period "+fmt.Sprint(period), due.Add(MaintenanceSweepInterval), 2)
		if got := rechecks.Load(); got != period {
			t.Fatalf("%d passkey rechecks across the two runners after %d periods, want %d", got, period, period)
		}
		if got := resumes.Load(); got != period {
			t.Fatalf("%d passes across the two runners after %d periods of %v: one pass per period, want %d (more is both processes sweeping one period, fewer a period nobody swept)",
				got, period, MaintenanceSweepInterval, period)
		}
	}
}

type maintenanceTickClock struct {
	*clocktest.Fake
	deadlines *clocktest.Fake
}

func (c maintenanceTickClock) WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc) {
	return c.deadlines.WithDeadline(ctx, at)
}
