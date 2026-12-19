package main

import (
	"log/slog"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
)

func (startup *startupState) openLeasePool() {
	database := startup.database
	// Two or more envoy-dispatch processes serve one Postgres and one NATS, so each background
	// loop the later startup stages start either runs once overall or is deliberately
	// per-process. The ones that must run once overall take a named lease on this pool for the
	// length of their pass (duty.Exclusive): a lease is a session-level advisory lock on a
	// connection of its own, so it needs a pool the shared one's request connections are not spent
	// on. A boot that cannot open it is a boot whose loops would each run everywhere, so it ends
	// here.
	//
	// The loops come in these shapes, so that a database nobody writes costs them nothing except
	// where GitHub gives them nothing to wake on, and the timers of the last shape:
	//   - woken loops, which run a pass at start and then only when a Postgres notification on the
	//     shared listener (configureWakes) says their work may have changed, or when a due time
	//     their last pass asked for comes round: the embedding queue (embedqueue.WakeChannel), the
	//     reference excerpts (docs.ExcerptsOwedChannel), the edit notices (docs.EditNoticesChannel),
	//     the suggestion outcomes (api.EventsChannel), the check states (api.CheckStatesOwedChannel),
	//     the delivery settings both delivery intakes route by (delivery.SettingsChannel), the
	//     Legion settings, on whose every write the Legion state intake checks each project's
	//     starting point (legion.SettingsChannel), and the Legion facts (legionfacts.Run, whose due
	//     times are a pass legionfacts.PassRetry after one that failed and one soon after one whose
	//     safe horizon held an event back). The facts consumer holds no pass a change woke: it
	//     starts as soon as the pass running when the change came ends. The check states settler
	//     (Background.RunCheckStates) takes no lease of the loop: each settle takes its issue's own
	//     lease, and the pass the hub's wake after each LISTEN earns settles a mark whose
	//     notification no process received (api/check_states.go). The three leased ones,
	//     reference-excerpts, edit-notices and legion-facts, take their lease with no period
	//     (duty.RunWoken): a process that finds it held retries until a pass of its own runs, since
	//     the other process's pass may have read before the change that woke this one. The
	//     suggestion-outcome loop takes none: each of its pages runs in a transaction holding the
	//     suggestion_outcome_cursor row for update, which serialises two processes woken by one
	//     commit, the first pass on a database included
	//     (api/suggestion_outcomes.go). The keyed writes' own sweep - the Idempotency-Keys past
	//     their window, and the deliveries a process that died left owed - keeps a timer of its
	//     own below, because no wake announces either: a death commits nothing. The backlink
	//     count's mark loop (refs.RunBacklinkMarks, on refs.BacklinkMarksChannel, which every write
	//     the issue's count reads notifies at its commit) is woken the same way; after a pass that
	//     skipped an issue another worker's claim held, and only then, it is woken too by a count's
	//     commit, which let a claim go: a notice on refs.BacklinkCountsChannel, which a count that
	//     stored a changed part set, in any process, sends at its commit
	//     (refs.BacklinkIdentity.CountCommitted), or the end of a round of this process's fill that
	//     counted an issue. It is woken as well when the identity timer below registers a
	//     definition the process did not hold, and passes every 5 s besides
	//     (refs.BacklinkFallbackTick), which bounds what a wake lost any other way costs, a claim
	//     whose holder's commit sent no signal among them.
	//   - boot passes, which run at start: the embedding coverage pass, which embedqueue.Run starts
	//     on a process with an embedder once it has registered, and part of which it then repeats
	//     on a timer of its own (runCoverage), and the search items fill (api.RunSearchItemsFill),
	//     which runs once overall under the lease search-items-fill, with no period, and which a
	//     process that finds the lease held tries for again every five minutes until the fill's
	//     record reads done.
	//   - timers that stay, because GitHub has no feed of what they would miss - a webhook that
	//     never arrived, a delivery that failed: the delivery reconcile and the architecture
	//     import every 5 minutes, each starting after a random delay within one interval
	//     (duty.RunJittered), and the webhook redelivery sweep every 2, sweeping at start
	//     (redeliver.Sweeper.Run). A push of a source's branch imports that source at once
	//     (delivery.PushImports, architecture.Importer.Pushed), so the architecture import's
	//     timer repairs a push that never arrived. Each then
	//     waits its interval less up to a tenth of it, drawn afresh every time
	//     (duty.JitteredWithin), so no wait is longer than
	//     the interval and two processes' ticks drift apart rather than staying in step. Under
	//     the lease each of these passes is recorded with its loop's own period, 0.9 of its
	//     interval (duty.LeasePeriod, duty_passes, migration 0115), which every wait is longer
	//     than: that is what makes it run once per period rather than once per process, and
	//     never refuses a lone process's tick. Two tickers started minutes apart almost never
	//     meet inside a pass, so the lease alone would exclude nothing.
	//   - timers that poll the database: the block-index reconciliation (every 30 s, 2 s while a
	//     batch is full), the reference forms drain (docs.Service.RunRefsFormsReconciliation, at
	//     the same pace under a lease of its own), the repair of closed and reopened issues' asks
	//     (api.RunIssueAskRepair, every 10 minutes on a plain ticker, after the boot's own
	//     unleased pass), the prune of the server process registry (processes.RunPrune, every
	//     minute, which joinRegistry starts in serve), the keyed writes' maintenance sweep
	//     (api.RunMaintenanceSweep, every minute), the document compaction sweep
	//     (docs.Service.RunCompactionSweep, every hour from a tick at start, with or without NATS),
	//     the display tree fill (texttreefill.Run, every hour from a tick at start, whose
	//     first pass of a display parser version runs until every stored text has a tree at it),
	//     the HNSW freeze (hnswfreeze.Worker.Run, hourly from a tick at start, independent of NATS
	//     and the embedder) and the backlink count's sweep (refs.RunBacklinkSweep, lease
	//     backlink-count-sweep, once a day from its first attempt at start, tried again with a
	//     growing wait until a sweep ends, which compares every stored count with a count made now
	//     and marks each issue whose count differs), each recording its passes in duty_passes.
	//     Four more poll without a lease, apart from duty_passes: the search items worker
	//     (api.RunSearchItemsWorker, every second, at once again while a batch is full), which runs
	//     in every process and records no pass, because each of its batches takes the one
	//     transaction-scoped advisory lock the search items fill's batches take too, so two
	//     processes' workers and the fill write search_items one batch at a time; the backlink
	//     count's identity timer (refs.RunBacklinkIdentity, every second), which reads the catalog
	//     the count's statement reads in one statement and registers the build's definition again
	//     when it moved, since no notification announces a migration another process committed;
	//     the backlink count's fill (refs.RunBacklinkFill), which counts every issue the definition
	//     holds no count of, starts at once when the identity timer registers a definition the
	//     process did not hold (each registration signals the fill and the mark loop in this
	//     process), and otherwise reads every 5 s (refs.BacklinkFallbackTick) whether the
	//     process's definition, which the identity timer may change, has a fill to run; and the
	//     backlink count's report (refs.RunBacklinkReport, every minute), which records the age of
	//     the definition's oldest mark as a row, a gauge and a line, and refreshes the
	//     definition's seen_at. The task progress reconciliation
	//     (docs.Service.RunTaskProgressReconciliation) runs beside these, in every process with
	//     no lease and no record of its passes: at start alone, on no tick and no event, since
	//     each round reads every issue.
	//
	// The shared listener is one pglisten.Hub per process, on one held connection of the store's
	// listener pool, carrying every woken loop's channel and the document rooms' room-sync
	// channels alike. Every wake and handler is registered before it runs (a channel added later
	// would never be LISTENed on), and no loop waits for it: each runs its boot pass whether or
	// not the hub has connected. Postgres does not replay a notification sent while nothing
	// listened, so the hub signals every wake after each successful LISTEN, and a change made
	// while it was redialing (backing off up to 30 s) is caught up then.
	//
	// The events outbox publishes under a hold of its own rather than such a lease
	// (outbox.Outbox): it renews duty.Hold "dispatch-outbox" on its own pool every second, so
	// one process publishes at a time and the other takes over within seconds of a holder that
	// stops, dies or loses NATS.
	//
	// The keyword fill writes search_text_versions under a hold of its own as well
	// (textversions.Run): one process fills at a time, and the others stand by for its hold.
	//
	// The search coverage counts loop (embedqueue.RunCounts) takes no lease either: its fill,
	// each fold and each recount take one transaction-scoped advisory lock, so two processes'
	// loops, as during a roll, run one of them at a time, and each is exact beside the other's.
	//
	// Deliberately NOT leased, in three classes:
	//   - already claims its own work, so two processes never do one unit of it twice: the
	//     embedding queue (embedqueue, `for update skip locked`), the task progress
	//     reconciliation (store.TryLockOwners, which skips an issue another writer holds), the
	//     delivery intakes (each delivers from its durable only while it holds that durable's
	//     duty.Hold, which delivery.StartIntakes takes), the Legion state intake (likewise under
	//     its own durable's hold, legion.StartIntake) and the backlink count's mark loop and fill
	//     (each raw mark the mark loop takes `for update skip locked`, and each issue either counts
	//     by its row of issue_backlink_count_claims, `for update skip locked`, which the workers of
	//     every definition share).
	//   - per-process by design, because each serves this process's own connections or memory:
	//     the delivery live hub and its listener (migration 0107_events_notify.up.sql states that
	//     purpose), the event stream relay, the document rooms' timers, the document compaction
	//     queue (docs.New starts it; it compacts the documents this process's own appends and
	//     loads noted, and the hourly compaction sweep startStoreLoops starts is the leased pass
	//     over the documents doc_compaction_owed names, those with rows to fold), the process's shared
	//     listener hub (its connection is this process's membership and every loop above waits on
	//     a wake of this process's own, so it has to run in every process), the room sync
	//     registered on it (it serves the rooms resident in this process: it catches them up with
	//     the other processes' writes and answers their room queries), the document sockets'
	//     schema re-check (it closes this process's own sockets), the GitHub rate reading
	//     (runRateReading: the own calls it reports are this process's, and its lines name the
	//     process), the backlink count's identity timer (it keeps this process's own definition,
	//     which its worker counts and its reads answer under; each registration is an upsert under
	//     the advisory lock distribution takes) and the backlink count's report (each process
	//     reports its own queue and its own sight of its definition, so two pods write two lines a
	//     minute, which the queue-age alert reads as two samples).
	//   - a boot one-shot already serialised by an advisory lock or idempotent: the migrations,
	//     the drain of the delivery change log's outbox (two drains take turns on the change
	//     log's lock and move each row once), retirePlainRefreshTokens and restoreDecidedWordings
	//     before this stage, repairIssueAsks after the parent status fix in buildAppContext, and
	//     the embedding coverage pass (two processes' passes at once leave what one leaves).
	leaseCallers, err := database.Pool.Leases()
	if err != nil {
		slog.Error("dispatch: open the lease pool for the maintenance loops", "error", err)
		os.Exit(1)
	}
	startup.leaseCallers = leaseCallers
}

// reserveLeases reserves a lease-pool connection for every caller by name at boot, before any
// loop starts, whether or not this configuration runs its loop. The inventory is in the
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
			os.Exit(1)
		}
		return leases
	}

	// Every caller's connection, taken here, before a later stage starts the first loop. Each
	// reservation goes to the one consumer named after it, by the field that names it.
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
	// The registry's prune (processes.RunPrune), which the registration in serve starts: reserved
	// here so that this process's count is the same whether or not the registry admits it.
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
	// The backlink count's daily sweep (refs.RunBacklinkSweep): a leased loop like the rest, which
	// holds its connection for the whole of a sweep, hours on production's data. Under the test
	// hooks, POST /api/v1/_test/backlink-sweep takes the same lease through this reservation
	// (api.Deps.BacklinkSweepLeases): it sweeps only while it holds that lease, so the two never
	// sweep at once, and a deployment, which serves no test hook, has this one consumer.
	leases.backlinkSweep = reserve("backlink count sweep")
	// R25's one-time fix of parents' statuses at boot (api.RunParentStatusFixAtBoot, in
	// buildAppContext): it takes its lease only with DISPATCH_PARENT_STATUS_RULE on, and is
	// reserved here so that this process's count is the same with the setting off.
	leases.parentStatusFix = reserve("parent status fix")
	// The per-issue Legion facts (legionfacts.Run): a leased loop like the rest, reserved here so
	// that this process's count is the same whatever work it finds.
	leases.legionFacts = reserve("Legion facts")
	// The delivery intakes' six callers - a consumer lease, a hold and the hold's renewal per
	// durable - whether or not this configuration starts them (delivery.ReserveIntakeLeases).
	var err error
	if leases.intake, err = delivery.ReserveIntakeLeases(leaseCallers); err != nil {
		slog.Error("dispatch delivery: reserve the lease pool for the intakes", "error", err)
		os.Exit(1)
	}
	// The Legion state intake's three callers - its durable's consumer lease, its hold and the
	// hold's renewal - whether or not this configuration starts it (legion.ReserveLeases).
	if leases.legionIntake, err = legion.ReserveLeases(leaseCallers); err != nil {
		slog.Error("dispatch: reserve the lease pool for the Legion state intake", "error", err)
		os.Exit(1)
	}
	// The keyword fill's two callers - its own goroutine's hold statements, batches and reads, and
	// its hold's renewal (textversions.ReserveLeases).
	if leases.textVersions, err = textversions.ReserveLeases(leaseCallers); err != nil {
		slog.Error("dispatch: reserve the lease pool for the keyword fill", "error", err)
		os.Exit(1)
	}
	// Every caller of the lease pool has reserved its connection now, so the count is this
	// process's real one: a caller short of a connection would wait for one for as long as the
	// longest pass - minutes, for the compaction - with an intake's hold reported lost
	// meanwhile, and a connection short of a caller is one the process opens and nothing uses.
	// Either is a wiring mistake, so the process refuses to serve rather than run short. Nothing
	// has started yet - no loop, no intake, no listener - so this exit has nothing to stop.
	if err := leaseCallers.Complete(); err != nil {
		slog.Error("dispatch: the lease pool's callers are not its connections", "error", err)
		os.Exit(1)
	}
	startup.leases = leases
}
