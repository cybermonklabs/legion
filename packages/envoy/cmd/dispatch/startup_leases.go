package main

import (
	"log/slog"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func reserveLeases(boot bootConfig) (runner jobRunner, leaseCallers *store.LeaseCallers, leases bootLeases, declaredCallers []string) {
	if boot.ConnectionBudget.Budget == 0 {
		if err := boot.PoolSizes.Check(boot.Roles); err != nil {
			slog.Error("dispatch: check pool sizes", "error", err)
			os.Exit(1)
		}
	}
	runner = jobRunner{roles: boot.Roles}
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
