package api

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// keySweep is the statement a pass of the key sweep is recognised by (sweepRequestKeys).
const keySweep = "delete from request_keys"

// Two envoy-dispatch processes run the maintenance sweep on one database, each on a pool of its
// own (storetest.SecondProcess, as a second process has). The keys past their window need one
// pass per period across the two, not one per process: each pass records its period under the
// lease (duty.RunLeasedOn), so the other process's tick
// inside a period already served makes no statement of its own. Both runners tick at the
// server's own period on one fake clock, which the test moves a period at a time once both have
// armed their tick, and the passes are counted once both have armed the next one: each runner
// arms its next tick only once its tick before it has returned, its pass or its refusal included.
func TestTheMaintenanceLoopSweepsOncePerPeriodAcrossTwoRunners(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	second := storetest.SecondProcess(t, database)
	recorders := make([]*storetest.StatementRecorder, 0, 2)
	swept := func() int {
		return countStatements(recorders[0].Statements(), keySweep) +
			countStatements(recorders[1].Statements(), keySweep)
	}
	start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	for _, process := range []*store.Store{database, second} {
		recorder := &storetest.StatementRecorder{}
		pool := storetest.Traced(t, process.Pool, recorder, nil)
		leases := sweepLeases(t, &store.Store{Pool: pool})
		recorders = append(recorders, recorder)
		runSweep(t, func(ctx context.Context) {
			runMaintenanceSweepOn(ctx, fake, pool, MaintenanceSweepInterval, leases)
		})
	}

	const periods = 6
	for period := 1; period <= periods; period++ {
		due := start.Add(time.Duration(period) * MaintenanceSweepInterval)
		fake.AwaitArmedCountAt(t, "both runners' ticks of period "+fmt.Sprint(period), due, 2)
		fake.Set(due)
		fake.AwaitArmedCountAt(t, "both runners' ticks after period "+fmt.Sprint(period), due.Add(MaintenanceSweepInterval), 2)
		if got := swept(); got != period {
			t.Fatalf("%d passes across the two runners after %d periods of %v: one pass per period, want %d (more is both processes sweeping one period, fewer a period nobody swept)",
				got, period, MaintenanceSweepInterval, period)
		}
	}
}
