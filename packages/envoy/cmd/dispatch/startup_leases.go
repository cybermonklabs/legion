package main

import (
	"log/slog"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// reserveLeases checks boot's pool sizes against its roles and reserves the lease pool's callers
// of those roles, before the boot starts anything: the profiler, NATS and Postgres. A refused
// check or reservation ends the boot with 1. runner starts each background job of the jobs table
// (roles.go) the roles allow, and declaredCallers are the callers they declare (leaseCallersOf).
func reserveLeases(boot bootConfig) (runner jobRunner, leaseCallers *store.LeaseCallers, leases bootLeases, declaredCallers []string) {
	if boot.ConnectionBudget.Budget == 0 {
		// A configured connection budget already checked the sizes before using them.
		if err := boot.PoolSizes.Check(boot.Roles); err != nil {
			slog.Error("dispatch: check pool sizes", "error", err)
			os.Exit(1)
		}
	}
	runner = jobRunner{roles: boot.Roles}
	// A leased pass takes a named session advisory lock (duty.Exclusive) on its own connection,
	// not a request connection, so boot reserves the lease pool's callers before it opens any
	// pool. main.go defines the classes of background work; each start in this command names its
	// own class.
	leaseCallers = store.NewLeaseCallers(boot.Roles)
	var err error
	leases, err = reserveBootLeases(boot.Roles, leaseCallers)
	if err != nil {
		slog.Error("dispatch: reserve the lease pool", "error", err)
		os.Exit(1)
	}
	if boot.ExtraLeaseCaller != "" {
		if _, err := leaseCallers.For(boot.ExtraLeaseCaller); err != nil {
			slog.Error("dispatch: reserve the extra test lease caller", "error", err)
			os.Exit(1)
		}
	}
	declaredCallers = leaseCallersOf(boot.Roles)
	if err := leaseCallers.Complete(declaredCallers); err != nil {
		slog.Error("dispatch: check the lease callers", "error", err)
		os.Exit(1)
	}
	return runner, leaseCallers, leases, declaredCallers
}
