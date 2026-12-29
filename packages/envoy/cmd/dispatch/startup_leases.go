package main

import (
	"log/slog"
	"os"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func reserveLeases(boot bootConfig) (runner jobRunner, leaseCallers *store.LeaseCallers, leases bootLeases, declaredCallers []string) {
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
