package main

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheUpkeepCountsTheSeedAfterAServerRanOnTheEmptyDatabase(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	leases := upkeepLeases(t, db)
	stop := activateUpkeep(t, db, leases)
	stop()
	seedAtOnce(t, minScale, db)
	activateUpkeep(t, db, leases)
	if windows, deltas := upkeepDrift(t, db); len(windows) != 0 || len(deltas) != 0 {
		t.Fatalf("after the seed the upkeep base stands apart from its source: windows %v, counts %v", windows, deltas)
	}
}

func upkeepLeases(t *testing.T, db *store.Store) upkeep.Leases {
	t.Helper()
	callers, err := db.Pool.Leases()
	seedRequire(t, err)
	leases, err := callers.ForAll(upkeep.LeaseCallers()...)
	seedRequire(t, err)
	return leases
}

func activateUpkeep(t *testing.T, db *store.Store, leases upkeep.Leases) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		upkeep.Run(ctx, upkeep.Config{Leases: leases})
	}()
	stop := func() {
		cancel()
		testwait.Receive(t, "the search upkeep to stop", done)
	}
	t.Cleanup(stop)
	testwait.Eventually(t, "the search upkeep to activate", func() bool {
		gate, err := upkeep.ReadGate(t.Context(), db.Pool)
		seedRequire(t, err)
		return gate.On
	})
	return stop
}

func upkeepDrift(t *testing.T, db *store.Store) ([]upkeep.WindowKey, map[upkeep.Class]int64) {
	t.Helper()
	deltas := map[upkeep.Class]int64{}
	var windows []upkeep.WindowKey
	seedRequire(t, pgx.BeginFunc(t.Context(), db.Pool, func(tx pgx.Tx) error {
		var err error
		windows, err = upkeep.MeasureDrift(t.Context(), tx, deltas)
		return err
	}))
	return windows, deltas
}

func seedRequire(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}
