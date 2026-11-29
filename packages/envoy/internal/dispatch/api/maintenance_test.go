package api

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// maintenanceTestInterval is the period TestTheMaintenancePassEndsAGoingRunNobodyReads
// (going_test.go) runs RunMaintenanceSweep at, far shorter than the server's minute so a pass
// comes inside that test. The two runners below tick at the server's own period instead, on a
// fake clock the test moves.
const maintenanceTestInterval = 300 * time.Millisecond

// keySweep is the statement a pass of the key sweep is recognised by (sweepRequestKeys).
const keySweep = "delete from request_keys"

// Two envoy-dispatch processes run the maintenance sweep on one database, each on a pool of its
// own (storetest.SecondProcess, as a second process has). The keys past their window and the
// deliveries a dead process owed need one pass per period across the two, not one per process:
// each pass records its period under the lease (duty.RunLeasedOn), so the other process's tick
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
	// The resume is the last step of a pass, run after the key sweep's delete has returned and
	// still under the lease, so no pass of the other runner is in flight while it runs: there the
	// key sweeps that ever started are exactly the passes that ran, this one included. The
	// recorder sees a delete as it starts, so a count taken anywhere else could include a pass
	// still in its round trip.
	var resumes atomic.Int64
	var unpaired atomic.Pointer[string]
	resume := func(context.Context) error {
		pass := resumes.Add(1)
		if sweeps := swept(); int64(sweeps) != pass {
			message := fmt.Sprintf("pass %d resumed deliveries after %d key sweeps; every pass runs both", pass, sweeps)
			unpaired.CompareAndSwap(nil, &message)
		}
		return nil
	}
	// Both runners start a quarter of a period past a boundary (a whole minute, as duty.Exclusive
	// buckets a due time from the Unix epoch), so every tick of both falls well inside one bucket
	// rather than straddling two: this row is about the two processes' ticks inside one period,
	// not about which bucket a tick landed in.
	start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC).Add(MaintenanceSweepInterval / 4)
	fake := clocktest.New(start)
	for _, process := range []*store.Store{database, second} {
		recorder := &storetest.StatementRecorder{}
		pool := storetest.Traced(t, process.Pool, recorder, nil)
		leases := sweepLeases(t, &store.Store{Pool: pool})
		recorders = append(recorders, recorder)
		runSweep(t, func(ctx context.Context) {
			runMaintenanceSweepOn(ctx, fake, pool, MaintenanceSweepInterval, leases, resume)
		})
	}

	const periods = 6
	for period := int64(1); period <= periods; period++ {
		due := start.Add(time.Duration(period) * MaintenanceSweepInterval)
		fake.AwaitArmedCountAt(t, "both runners' ticks of period "+fmt.Sprint(period), due, 2)
		fake.Set(due)
		fake.AwaitArmedCountAt(t, "both runners' ticks after period "+fmt.Sprint(period), due.Add(MaintenanceSweepInterval), 2)
		if got := resumes.Load(); got != period {
			t.Fatalf("%d passes across the two runners after %d periods of %v: one pass per period, want %d (more is both processes sweeping one period, fewer a period nobody swept)",
				got, period, MaintenanceSweepInterval, period)
		}
	}
	if message := unpaired.Load(); message != nil {
		t.Fatal(*message)
	}
}
