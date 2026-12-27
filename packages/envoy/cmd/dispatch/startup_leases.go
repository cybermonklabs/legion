package main

import (
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/push"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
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
	reserve := func(name string) duty.Leases {
		leases, err := leaseCallers.For(name)
		if err != nil {
			slog.Error("dispatch: reserve a connection of the lease pool", "caller", name, "error", err)
			startup.exitBoot()
		}
		return leases
	}

	var leases startupLeases
	leases.settlementResumption = reserve("settlement resumption")
	leases.searchTermStats = reserve("search term statistics")
	leases.referenceExcerpt = reserve("reference excerpts")
	leases.documentCompaction = reserve("document compaction")
	leases.editNotices = reserve("edit notices")
	leases.hnswFreeze = reserve("HNSW freeze")
	leases.blockIndex = reserve("block index")
	leases.refsForms = reserve("refs forms")
	leases.issueAskRepair = reserve("issue ask repair")
	leases.redeliver = reserve("webhook redelivery")
	leases.ciReconcile = reserve("CI reconcile")
	leases.windowReconcile = reserve("merge window reconcile")
	leases.windowReadinessRepair = reserve("merge window GitHub readiness repair")
	leases.windowReadinessSweep = reserve("merge window GitHub readiness sweep")
	leases.mergeWindow = reserve("merge window")
	leases.ciVerify = reserve("CI verify")
	leases.architectureImport = reserve("architecture import")
	leases.deliveryReconcile = reserve("delivery reconcile")
	leases.maintenanceSweep = reserve("maintenance sweep")
	leases.registryPrune = reserve("process registry prune")
	leases.embeddingProjectKeyFill = reserve("embeddings project key fill")
	leases.meaningVectorsFill = reserve("meaning vectors fill")
	leases.searchItemsFill = reserve("search items fill")
	leases.textTreeFill = reserve("text tree fill")
	leases.checkStates = reserve("check states")
	leases.bootRepairs = reserve("boot repairs")
	leases.legionFacts = reserve("Legion facts")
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
	if leases.upkeep, err = upkeep.ReserveLeases(leaseCallers); err != nil {
		slog.Error("dispatch: reserve the lease pool for search upkeep", "error", err)
		startup.exitBoot()
	}
	if leases.embeddingQueue, err = embedqueue.ReserveLeases(leaseCallers); err != nil {
		slog.Error("dispatch: reserve the lease pool for the embedding queue", "error", err)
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
