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
	// Two or more envoy-dispatch processes serve one Postgres and one NATS, so each background
	// loop the later startup stages start either runs once overall or is deliberately
	// per-process. The ones that must run once overall take a named lease for the length of their
	// pass (duty.Exclusive): a lease is a session-level advisory lock on a connection of its own,
	// so it needs a pool separate from the shared one. Boot reserves these connections before it
	// opens any pools.
	//
	// A database nobody writes costs the woken loops nothing after their first pass. The
	// intervals described here are the defaults with boot.LeaseInterval zero. A nonzero value,
	// which only a test sets (DISPATCH_TEST_LEASE_INTERVAL), replaces the waits named by the Run
	// functions it is passed to. The other loops take timers, for work no change in Dispatch's
	// database announces:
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
	//     (api/suggestion_outcomes.go). The maintenance and delivery resume loops keep their
	//     own timers in startLateBackgroundLoops, because no wake announces their work.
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
	//     minute, which joinRegistry starts in serve), the maintenance and delivery resume loops
	//     (every minute), the document compaction sweep
	//     (docs.Service.RunCompactionSweep, every hour from a tick at start, with or without NATS),
	//     the display tree fill (texttreefill.Run, every hour from a tick at start, whose
	//     first pass of a display parser version runs until every stored text has a tree at it)
	//     and the HNSW freeze (hnswfreeze.Worker.Run, hourly from a tick at start, independent
	//     of NATS and the embedder), each recording its passes in duty_passes. The search items
	//     worker (api.RunSearchItemsWorker, every second, at once again while a batch is full)
	//     records no pass and takes no session lease, because
	//     each of its batches takes the one transaction-scoped advisory lock the search items
	//     fill's batches take too, so two processes' workers and the fill write search_items one
	//     batch at a time. The task progress reconciliation
	//     (docs.Service.RunTaskProgressReconciliation) runs beside these, in every worker with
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
	//     duty.Hold, which delivery.StartIntakes takes) and the Legion state intake (likewise under
	//     its own durable's hold, legion.StartIntake).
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
	//     schema re-check (it closes this process's own sockets) and the GitHub rate reading
	//     (runRateReading: the own calls it reports are this process's, and its lines name the
	//     process).
	//   - a boot one-shot already serialised by an advisory lock or idempotent: the migrations,
	//     the drain of the delivery change log's outbox (two drains take turns on the change
	//     log's lock and move each row once), retirePlainRefreshTokens, restoreDecidedWordings,
	//     repairIssueAsks after the parent status fix in buildAppContext, and the embedding
	//     coverage pass (two processes' passes at once leave what one leaves).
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
