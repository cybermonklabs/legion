package main

import (
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
)

func (startup *startupState) openLeasePool() {
	database := startup.database
	// A leased pass takes a named session advisory lock (duty.Exclusive) on its own
	// connection, not a request connection. If the lease pool cannot open, boot stops.
	// main.go defines the classes; each start in this command names its own class.
	leaseCallers, err := database.Pool.Leases()
	if err != nil {
		slog.Error("dispatch: open the lease pool for the maintenance loops", "error", err)
		startup.exitBoot()
	}
	startup.leaseCallers = leaseCallers
}

// reserveLeases reserves a lease-pool connection for every caller by name at boot, before the
// pool's first use, whether or not this configuration runs its loop. The inventory is in the
// store.LeasePoolSize comment (internal/dispatch/store/pool.go). The reserve helper ends the
// process if a name has reserved one already, and store.LeaseCallers.Complete refuses to serve
// unless the reservations are exactly the pool's size.
//
// The check sees only callers that reserve. For hands every name the same pool, so a
// goroutine added inside a caller that has reserved already, or one reservation variable
// passed to a second consumer, takes a connection nothing counted, and the count still
// matches. Each caller that can hold a connection while another does needs a reserve of its
// own here.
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

	// Every caller's connection, reserved before a stage starts the first lease-using loop.
	// Each reservation goes to the one consumer named after it, by the field that names it.
	var leases startupLeases
	leases.settlementResumption = reserve("settlement resumption")
	leases.searchTermStats = reserve("search term statistics")
	leases.referenceExcerpt = reserve("reference excerpts")
	leases.documentCompaction = reserve("document compaction")
	leases.editNotices = reserve("edit notices")
	leases.hnswFreeze = reserve("HNSW freeze")
	leases.blockIndex = reserve("block index")
	// The reference forms drain's, a caller of its own beside the block index's: the two passes
	// run on their own goroutines under their own leases, so each can hold a connection while the
	// other does. It drains all of its queues under the one lease, a pass of each one after the
	// other (docs.Service.RunRefsFormsReconciliation), so it keeps the one connection it had
	// before the added queues, and the pool's size stays what it was.
	leases.refsForms = reserve("refs forms")
	leases.issueAskRepair = reserve("issue ask repair")
	// The webhook redelivery sweep's and the CI reconcile pass's, reserved whether or not this
	// configuration runs them, as every caller's here is: the count the pool is sized for is the
	// same in every configuration.
	leases.redeliver = reserve("webhook redelivery")
	leases.ciReconcile = reserve("CI reconcile")
	leases.windowReconcile = reserve("merge window reconcile")
	// The merge window's evaluator (mergewindow.Run), apart from its reconcile: a reconcile pass
	// holds its lease for minutes of GitHub reads while the evaluator judges and posts beside it.
	leases.mergeWindow = reserve("merge window")
	// The CI verify loop's (cireconcile.Reconciler.Verify), apart from the reconcile pass's: a
	// reconcile pass holds its lease connection for up to five minutes while a verify pass that has
	// requests to answer holds another under its own lease.
	leases.ciVerify = reserve("CI verify")
	leases.architectureImport = reserve("architecture import")
	leases.deliveryReconcile = reserve("delivery reconcile")
	leases.maintenanceSweep = reserve("maintenance sweep")
	// The registry's prune (processes.RunPrune): reserved here so that this process's count is the
	// same whether or not the registry admits it.
	leases.registryPrune = reserve("process registry prune")
	// The embeddings project_key fill (api.RunEmbeddingProjectKeyFill): it is leased like any
	// loop, and it holds its connection for the one pass of one to two hours it makes, so it
	// reserves a caller of its own here as the loops do.
	leases.embeddingProjectKeyFill = reserve("embeddings project key fill")
	// The meaning vector fill can run alongside the embeddings fill and holds its own lease.
	leases.meaningVectorsFill = reserve("meaning vectors fill")
	// The search items fill (api.RunSearchItemsFill) under the lease search-items-fill: leased
	// like the embeddings fill above, it holds the connection for the whole of its one pass, so it
	// reserves a caller of its own here, which goes back for good once its record reads done. The
	// search items worker beside it takes no lease and so no caller: it writes through the shared
	// pool, its batches serialised by their own transaction lock.
	leases.searchItemsFill = reserve("search items fill")
	// The display tree fill (texttreefill.Run): a leased loop like the rest, reserved here so
	// that this process's count is the same whether or not it has work to do.
	leases.textTreeFill = reserve("text tree fill")
	// The check states settler (Background.RunCheckStates): each settle holds its issue's lease on
	// this connection while it computes through the shared pool, so it reserves one like a loop.
	leases.checkStates = reserve("check states")
	// The four sequential one-shot boot repairs (startBootRepairs) take their leases on one
	// caller: each runs only once the one before it has returned, so no two hold a connection at
	// once.
	leases.bootRepairs = reserve("boot repairs")
	// The per-issue Legion facts (legionfacts.Run): a leased loop like the rest, reserved here so
	// that this process's count is the same whatever work it finds.
	leases.legionFacts = reserve("Legion facts")
	// The delivery intakes' six callers - a consumer lease, a hold and the hold's renewal per
	// durable - whether or not this configuration starts them (delivery.ReserveIntakeLeases).
	var err error
	if leases.intake, err = delivery.ReserveIntakeLeases(leaseCallers); err != nil {
		slog.Error("dispatch delivery: reserve the lease pool for the intakes", "error", err)
		startup.exitBoot()
	}
	// The CI intake's two callers - its hold and the hold's renewal - whether or not this
	// configuration starts it (delivery.ReserveCIIntakeLeases). It takes no consumer lease: it
	// creates its durable when the hub holds none, and never deletes or changes it.
	if leases.ciIntake, err = delivery.ReserveCIIntakeLeases(leaseCallers); err != nil {
		slog.Error("dispatch: reserve the lease pool for the CI intake", "error", err)
		startup.exitBoot()
	}
	// The Legion state intake's three callers - its durable's consumer lease, its hold and the
	// hold's renewal - whether or not this configuration starts it (legion.ReserveLeases).
	if leases.legionIntake, err = legion.ReserveLeases(leaseCallers); err != nil {
		slog.Error("dispatch: reserve the lease pool for the Legion state intake", "error", err)
		startup.exitBoot()
	}
	// The keyword fill's two callers - its own goroutine's hold statements, batches and reads, and
	// its hold's renewal (textversions.ReserveLeases).
	if leases.textVersions, err = textversions.ReserveLeases(leaseCallers); err != nil {
		slog.Error("dispatch: reserve the lease pool for the keyword fill", "error", err)
		startup.exitBoot()
	}
	// The search upkeep worker's two callers - the worker's own and its hold's renewal
	// (upkeep.ReserveLeases) - whether or not the fleet gate lets it work.
	if leases.upkeep, err = upkeep.ReserveLeases(leaseCallers); err != nil {
		slog.Error("dispatch: reserve the lease pool for search upkeep", "error", err)
		startup.exitBoot()
	}
	// The embedding queue's two callers - its coordinator's own and its hold's renewal
	// (embedqueue.ReserveLeases) - whether or not this configuration has an embedder.
	if leases.embeddingQueue, err = embedqueue.ReserveLeases(leaseCallers); err != nil {
		slog.Error("dispatch: reserve the lease pool for the embedding queue", "error", err)
		startup.exitBoot()
	}
	// Every caller of the lease pool has reserved its connection now, so the count is this
	// process's real one: a caller short of a connection would wait for one for as long as the
	// longest pass - minutes, for the compaction - with an intake's hold reported lost
	// meanwhile, and a connection short of a caller is one the process opens and nothing uses.
	// Either is a wiring mistake, so the process refuses to serve rather than run short.
	// No lease-using loop or intake has started yet.
	if err := leaseCallers.Complete(); err != nil {
		slog.Error("dispatch: the lease pool's callers are not its connections", "error", err)
		startup.exitBoot()
	}
	startup.leases = leases
}
