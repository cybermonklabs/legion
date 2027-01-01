//go:build testhooks

package testserver

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/usecases"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func OneTickOfMaintenance(t *testing.T, ticks *clocktest.Fake, pool *store.Pool, leases duty.Leases) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	done := make(chan struct{})
	first := ticks.Now().Add(usecases.MaintenanceSweepInterval)
	go func() {
		defer close(done)
		usecases.RunMaintenanceSweepOnForTest(ctx, ticks, pool, usecases.MaintenanceSweepInterval, &apitest.StopAfterSweep{Leases: leases, Stop: stop})
	}()
	ticks.AwaitArmedAt(t, "the maintenance loop's first tick", first)
	ticks.Set(first)
	testwait.Until(t, "the first maintenance pass to record its period", func() (bool, bool) {
		var recorded bool
		if err := pool.QueryRow(context.Background(), `select exists (select 1 from duty_passes where lease = $1)`, usecases.MaintenanceLeaseForTest).Scan(&recorded); err != nil {
			t.Fatal(err)
		}
		return recorded, recorded
	})
	stop()
	testwait.Receive(t, "the maintenance loop to stop after its first pass", done)
}
