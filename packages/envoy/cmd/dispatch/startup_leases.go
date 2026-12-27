package main

import (
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/push"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
)

func (startup *startupState) openLeasePool() {
	database := startup.database
	leaseCallers, err := database.Pool.Leases()
	if err != nil {
		slog.Error("dispatch: open the lease pool for the maintenance loops", "error", err)
		startup.exitBoot()
	}
	startup.leaseCallers = leaseCallers
}

func (startup *startupState) reserveLeases() {
	leaseCallers := startup.leaseCallers
	reserve := func(name string) *store.LeasePool {
		leases, err := leaseCallers.For(name)
		if err != nil {
			slog.Error("dispatch: reserve a connection of the lease pool", "caller", name, "error", err)
			startup.exitBoot()
		}
		return leases
	}
	loop := func(name string) duty.Leases { return reserve(name) }

	var leases startupLeases
	leases.settlementResumption = loop("settlement resumption")
	leases.searchTermStats = loop("search term statistics")
	leases.referenceExcerpt = loop("reference excerpts")
	leases.documentCompaction = loop("document compaction")
	leases.editNotices = loop("edit notices")
	leases.hnswFreeze = loop("HNSW freeze")
	leases.blockIndex = loop("block index")
	leases.refsForms = loop("refs forms")
	leases.issueAskRepair = loop("issue ask repair")
	leases.redeliver = loop("webhook redelivery")
	leases.ciReconcile = loop("CI reconcile")
	leases.windowReconcile = loop("merge window reconcile")
	leases.windowReadinessRepair = loop("merge window GitHub readiness repair")
	leases.windowReadinessSweep = loop("merge window GitHub readiness sweep")
	leases.mergeWindow = reserve("merge window")
	leases.ciVerify = loop("CI verify")
	leases.architectureImport = loop("architecture import")
	leases.deliveryReconcile = loop("delivery reconcile")
	leases.maintenanceSweep = loop("maintenance sweep")
	leases.registryPrune = loop("process registry prune")
	leases.embeddingProjectKeyFill = loop("embeddings project key fill")
	leases.meaningVectorsFill = loop("meaning vectors fill")
	leases.searchItemsFill = loop("search items fill")
	leases.textTreeFill = loop("text tree fill")
	leases.checkStates = loop("check states")
	leases.bootRepairs = loop("boot repairs")
	leases.legionFacts = loop("Legion facts")
	var err error
	if leases.intake, err = delivery.ReserveIntakeLeases(leaseCallers); err != nil {
		slog.Error("dispatch delivery: reserve the lease pool for the intakes", "error", err)
		startup.exitBoot()
	}
	if leases.ciIntake, err = delivery.ReserveCIIntakeLeases(leaseCallers); err != nil {
		slog.Error("dispatch: reserve the lease pool for the CI intake", "error", err)
		startup.exitBoot()
	}
	if leases.legionIntake, err = legion.ReserveLeases(leaseCallers); err != nil {
		slog.Error("dispatch: reserve the lease pool for the Legion state intake", "error", err)
		startup.exitBoot()
	}
	if leases.textVersions, err = textversions.ReserveLeases(leaseCallers); err != nil {
		slog.Error("dispatch: reserve the lease pool for the keyword fill", "error", err)
		startup.exitBoot()
	}
	if leases.pushSender, err = push.ReserveLeases(leaseCallers); err != nil {
		slog.Error("dispatch: reserve the lease pool for the push sender", "error", err)
		startup.exitBoot()
	}
	if err := leaseCallers.Complete(); err != nil {
		slog.Error("dispatch: the lease pool's callers are not its connections", "error", err)
		startup.exitBoot()
	}
	startup.leases = leases
}
