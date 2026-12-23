package main

import (
	"cmp"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/texttreefill"
	"github.com/sjawhar/envoy/poolguard"
)

// textTreeFillDeferredLine is the line a process logs once at boot when DISPATCH_TEXT_TREE_FILL=off
// keeps it from starting the display tree fill.
const textTreeFillDeferredLine = "dispatch: the display tree fill is deferred; this process fills and drops no display tree"

// textTreeFillStartLine is the line a process logs as it starts the display tree fill
// (startTextTreeFill).
const textTreeFillStartLine = "dispatch: starting the display tree fill"

// meaningVectorIndexBuildStartLine is the line a process logs as it starts the meaning vector
// partitions' and indexes' task (startMeaningVectorIndexBuild).
const meaningVectorIndexBuildStartLine = "dispatch: starting the meaning vector index build"

func (startup *startupState) startStoreLoops() {
	ctx, database, documentService := startup.ctx, startup.database, startup.documentService
	boot, decisionStep := startup.boot, startup.decisionStep
	listenerHub, wakes, leases, runner := startup.listenerHub, startup.wakes, startup.leases, &startup.runner
	schemaWake := wakes.schema
	excerptsWake, editNoticesWake := wakes.excerpts, wakes.editNotices

	// The block schema the store holds, read again each time a supertag write announces itself.
	// A read that fails, and a value the install refuses, leaves the installed schema in place
	// and is read again; a store a newer build migrated is installed at this build's own
	// version (pmdoc.Install). A read that moved the schema this process serves first writes the
	// numbers it serves now into its registry row, which every process's socket admission reads,
	// and then closes its document sockets, so each editor connects again and its admission
	// decides against the schema installed now, rather than writing against types this process
	// no longer holds. The installer reaches the registration through registered, which serve
	// fills; a step-off process registers there only after binding its listener.
	registered := &startup.registered
	// Woken loop.
	runner.startJob(jobSchemaInstaller, func() {
		(&schemanodes.Installer{
			Store: database.Pool,
			Wake:  schemaWake,
			OnSwitch: func() {
				if registration := registered.Load(); registration != nil {
					refreshRegistrySchema(ctx, registration)
				}
				documentService.CloseDocumentSockets()
			},
		}).Run(poolguard.WithTransactionTracking(ctx))
	})
	// project_key (migration 20261109120000) is the project each embeddings row belongs to, the
	// predicate every arm of a project-scoped meaning search reads (api/search.go). Both write
	// functions set it from the deploy on, and this labels the rows stored before it, in
	// committed batches of its own (20261109120100 holds the cursor it records its place in).
	//
	// In the background, where the document_search fill in openDatabase blocks the boot: a label
	// costs about 253 bytes of heap and 4.9 KiB of growth in the vector index, and the pass is one
	// to two hours on a deployment of a million rows (INFRA-988, store.EmbeddingProjectKeyBatch), so
	// a boot that waited for it would outlast any rollout. What waiting would buy is nothing a
	// search needs: an unlabelled row is invisible to the column's own predicate, which is worse
	// than the release before this one, so a project-scoped meaning search is answered by the
	// owner each arm joins, as that release answered it, until this pass records itself done
	// (api/search.go, meaningProjectScope), and every batch moves rows onto the faster predicate
	// the pass exists for. A failure is logged and the process serves on, for the same reason.
	//
	// Here, among the loops, and not beside the document_search fill in openDatabase, because a
	// worker holds the lease for the pass: one process of a roll fills and the other skips,
	// since two of them would each pay the same hours for one result. With boot.LeaseInterval
	// zero, the process that skipped tries again at the default five-minute retry, jittered,
	// until the labelling is over. A nonzero value, which only a test sets
	// (DISPATCH_TEST_LEASE_INTERVAL), replaces that wait before jitter. A holder killed mid-pass
	// costs the fill that wait rather than lasting until something next boots (runLeasedFill in
	// api/leased_fill.go, the loop this fill, the meaning vector fill and the search items fill
	// below make their passes through, says why the retry is written there and not taken from
	// duty's loops). Each fill stops of its own accord, so its goroutine and its connection of the
	// lease pool go back for good once its pass is over.
	// Boot fill.
	runner.startJob(jobEmbeddingProjectKeyFill, func() {
		api.RunEmbeddingProjectKeyFill(ctx, database, leases.jobs[jobEmbeddingProjectKeyFill], boot.LeaseInterval)
	})
	// The meaning vector fill holds its own lease, independently of the embeddings fill; it may
	// remain paused for the backup even after the embeddings fill has completed. With
	// boot.LeaseInterval zero, a process that skipped or failed tries again after a minute.
	// Boot fill.
	runner.startJob(jobMeaningVectorsFill, func() {
		api.RunMeaningVectorsFill(ctx, database, leases.jobs[jobMeaningVectorsFill], boot.MeaningVectorsFillPacing, boot.LeaseInterval)
	})
	// The index builder takes no lease-pool connection: it uses its own advisory locks on the
	// database connections on which it builds the indexes. A step-on process starts it in serve
	// once its readiness gate has opened (startMeaningVectorIndexBuild).
	if !boot.MigrateStep {
		startup.startMeaningVectorIndexBuild()
	}
	// search_items (migrations 20261201082431 and 20261201082432) holds one row for every item
	// the five keyword arms search, and a search of the present reads it through its bm25 and
	// GIN indexes (api/search_bm25.go) once the fill below has finished (api's searchItemsReady),
	// reading around any of those indexes still being built (api's searchIndexesMissing, and the
	// build below). Two writers keep it, both started here, among the loops, and stopping with ctx
	// as they do.
	//
	// The worker runs on each worker process with no lease: every second it drains the queue the
	// triggers fill inside each person's write, at once again while a batch is full, and each of
	// its batches takes the one transaction lock the fill's batches take, so two processes'
	// workers and the fill write the table one batch at a time (api.RunSearchItemsWorker).
	// Timer that stays.
	runner.startJob(jobSearchItemsWorker, func() { api.RunSearchItemsWorker(ctx, database) })
	// The fill writes the row of every item stored before the triggers, once, in the background
	// like the embeddings fill above and for the same reasons: the boot does not wait for a pass
	// over every item, and one process of a roll makes it under the lease search-items-fill. With
	// boot.LeaseInterval zero, the other uses the default five-minute retry, jittered, until the
	// fill's record reads done. A nonzero value, which only a test sets
	// (DISPATCH_TEST_LEASE_INTERVAL), replaces that wait before jitter. A database with no
	// searchable item at 20261201082431 has that record done already, so there the fill costs one
	// take of the lease and one read of the record.
	// Boot fill.
	runner.startJob(jobSearchItemsFill, func() {
		api.RunSearchItemsFill(ctx, database, leases.jobs[jobSearchItemsFill], boot.LeaseInterval)
	})
	// The search indexes, where a step-off boot did not build them before serving
	// (buildSearchIndexesAtBoot): the task takes no lease, since the build's own advisory key keeps
	// a second process from building beside it, and it tries again every minute until every index
	// is built, by this process or another, and then stops. A step-on process starts nothing here
	// and starts the same task once it is ready instead (startSearchIndexBuildOnceReady).
	startup.startSearchIndexBuild()
	// The indexes this release retires (store.RetiredIndexes), dropped concurrently once the
	// process serves and never before, so a drop that waits behind maintenance of its table holds
	// neither the boot nor readiness (api.RunIndexRetirement). It takes no lease: its own advisory
	// key keeps a second process from dropping beside it, and it tries again every minute until
	// nothing retired stands, dropped by this process or another, and then stops.
	// Boot pass with retries.
	runner.startJob(jobIndexRetirement, func() {
		api.RunIndexRetirement(ctx, database, api.IndexRetirementRetry, startup.serving)
	})
	// priority_members (migrations 20261203101732 to 20261203101734) stores the materialized
	// `advances` membership projection kept by deferred constraint triggers. The fill populates
	// rows written before the triggers existed, once, in the background on the shared pool with no
	// lease: each short batch serializes on the triggers' advisory transaction lock and the
	// singleton cursor row, so processes booting together share the work and exit as soon as
	// `priority_members_fill.done` reads true (api.RunPriorityMembersFill). Until it is done, the
	// priorities read walks the tuples itself, so a process that does not run the fill reads the
	// same answer.
	// Boot fill.
	runner.startJob(jobPriorityMembersFill, func() { api.RunPriorityMembersFill(ctx, database) })
	// issue_resolved (migrations 20261205103100 to 20261205103102) stores what each issue resolves
	// by its parent chain, kept by deferred constraint triggers on issues and issue_components. Its
	// fill writes the row of every issue stored before the triggers existed, once, in the
	// background on the shared pool with no lease, as priority_members' does and for the same
	// reasons (api.RunIssueResolvedFill). It runs in `worker`, as the priority members fill does.
	// Until it is done, a listing that names an `advances` key walks each row's chain itself
	// (api's issueResolvedFilled), so a process that does not run the fill lists the same answer.
	// Boot fill.
	runner.startJob(jobIssueResolvedFill, func() { api.RunIssueResolvedFill(ctx, database) })
	// The issue fields priority_members stores on each row (migrations 20261206010100 to
	// 20261206010102) are filled the same way, by a fill with a progress row of its own, which
	// writes the issue values onto the rows written before the recompute wrote them, in place; the priorities read takes the
	// fields from the table once `priority_members_fields_fill.done` reads true
	// (api.RunPriorityMembersFieldsFill). It runs in `worker`, as the priority members fill does.
	// Until it is done, the priorities read takes each member issue's fields from its issues row
	// (api's priorityMembersFieldsFilled, priorityReadIssuesQuery), so a process that does not run
	// the fill reads the same answer.
	// Boot fill.
	runner.startJob(jobPriorityMembersFieldsFill, func() { api.RunPriorityMembersFieldsFill(ctx, database) })
	// The rank and the creation time priority_members stores on each row (migrations
	// 20261206095642 to 20261206095644), which a page of one priority's issue list reads its order
	// from, are filled the same way, by a fill with a progress row of its own; the listing reads them
	// once `priority_members_order_fill.done` reads true (api.RunPriorityMembersOrderFill). It runs
	// in `worker`, as the priority members fill does.
	// Boot fill.
	runner.startJob(jobPriorityMembersOrderFill, func() { api.RunPriorityMembersOrderFill(ctx, database) })
	// The merge window's decision journal and the Dispatch changes its evaluator journals are
	// pruned in `worker`, whether or not its window runs, so a repository the window stopped
	// reading, or a stack whose window never runs, keeps no row for ever (mergewindow.PruneJournal).
	// A second worker's delete finds the rows already gone, so it takes no lease.
	// Timer that stays.
	runner.startJob(jobMergeWindowJournalPrune, func() { mergewindow.RunJournalPrune(ctx, database.Pool, slog.Default()) })
	// A settlement a shutdown cut short, here or in the task this one replaces, runs without
	// anyone opening its document. One process per period arms them (docs.RunSettlementResumption).
	// Timer that stays.
	runner.startJob(jobSettlementResumption, func() {
		documentService.RunSettlementResumption(ctx, leases.jobs[jobSettlementResumption], boot.LeaseInterval)
	})
	// The document rooms' room sync, registered on the hub configureWakes builds and run beside it:
	// a document written by another process is announced over Postgres, and the room this process
	// holds for it catches up from the stored updates within that round trip, so its browsers see
	// the write without a reconnect. The hub takes no registration once it runs, so every wake
	// configureWakes registers and every room-sync handler is registered before the line that
	// starts it. Both stop with ctx, like the loops beside them; the service's NOTIFY sender stays
	// open until documentService.Shutdown has drained the rooms.
	if runner.allows(jobRoomSync) {
		runRoomSync := documentService.RegisterRoomSync(listenerHub)
		// Per-process worker woken by the shared listener.
		runner.startJob(jobRoomSync, func() { runRoomSync(ctx) })
	}
	// Per-process worker for woken loops.
	runner.startJob(jobListenerHub, func() { listenerHub.Run(ctx) })
	// Every live window each document socket this process serves that is writable is
	// checked again against the live server processes' schema numbers (registered in serve), and one
	// the fleet no longer admits closes with contracts.DocumentAdmissionRevokedCloseCode, once the
	// message in flight on it is out, on which the provider reconnects and is admitted again
	// (docs.Service.authorize).
	// Timer that stays.
	runner.startJob(jobSchemaAdmission, func() { documentService.RunSchemaAdmission(ctx) })
	// The related-item check's keyword statistics (each project's df and N), rebuilt at
	// boot and every ten minutes, or every boot.LeaseInterval where a test sets one.
	// Timer that stays.
	runner.startJob(jobTermStatisticsRefresh, func() {
		api.RunSearchTermStatsRefresh(ctx, database.Pool, cmp.Or(boot.LeaseInterval, api.SearchTermStatsInterval), leases.jobs[jobTermStatisticsRefresh])
	})
	// Issues whose stored task count is not this build's count of their spec's latest version -
	// every row the migration that added the count columns found, every count an earlier build
	// wrote with no stamp of the rule it read by (issue_task_progress_rules), and any version such
	// a build writes while both run - are counted again at start
	// (docs.Service.RunTaskProgressReconciliation), which then rests until ctx ends. No tick and no
	// event starts another round, since each round reads every issue: a count an earlier build
	// writes after this process's boot round stays drift until a worker of this build next
	// starts. It takes no lease: every worker runs it, since a process of an earlier build could
	// hold a shared lease without doing this work, and its batches try each issue's owner lock
	// without waiting, so two processes never write one issue at once.
	// Boot pass.
	runner.startJob(jobTaskProgressReconciliation, func() { documentService.RunTaskProgressReconciliation(ctx) })
	// The references route serves each document mention's stored excerpt; this fills the ones no
	// version write stored: every mention indexed before migration 0092, and each rebuild-refs
	// inserts (LEGION-531), woken by the refs trigger that announces each mention left owed.
	// Woken loop.
	runner.startJob(jobReferenceExcerptReconciliation, func() {
		documentService.RunReferenceExcerptReconciliation(ctx, leases.jobs[jobReferenceExcerptReconciliation], excerptsWake, boot.LeaseInterval)
	})
	// Documents the compaction queues let go - every room a restart, a Shutdown or a Quiesce
	// dropped from one - fold on RunCompactionSweep's default hourly ticker with
	// boot.LeaseInterval zero, whether or not NATS is configured. A nonzero value,
	// which only a test sets (DISPATCH_TEST_LEASE_INTERVAL), replaces the ticker and lease period.
	// Timer that stays.
	runner.startJob(jobCompactionSweep, func() {
		documentService.RunCompactionSweep(ctx, leases.jobs[jobCompactionSweep], boot.LeaseInterval)
	})
	// Every stored text written before display trees were stored, and every stored text at all
	// after a deploy raises pmdoc.DisplayTreeVersion, gets its tree without waiting for a reader to
	// open it.
	// DISPATCH_TEXT_TREE_FILL=off starts neither the fill nor its retention: the lease it would take
	// stays reserved, the cursor stays where the last pass left it, and a read of a text with no tree
	// still reads the markdown and stores the tree, as it does with the fill on.
	if runner.allows(jobDisplayTreeFill) {
		if boot.TextTreeFillOff {
			slog.Info(textTreeFillDeferredLine, "setting", "DISPATCH_TEXT_TREE_FILL", "value", "off")
		} else if !boot.MigrateStep {
			startup.startTextTreeFill()
		}
	}
	// Freeze HNSW heaps before wraparound autovacuum is due, with no index pass. Each pass dials
	// one counted direct connection (store.HNSWFreezeConnections), not a shared request connection.
	// Timer that stays.
	runner.startJob(jobHNSWFreeze, func() {
		(&hnswfreeze.Worker{Pool: database.Pool, Threshold: boot.HNSWFreezeThreshold,
			Every: boot.HNSWFreezeInterval}).Run(ctx, leases.jobs[jobHNSWFreeze])
	})
	// Each document's edit notice goes once its quiet window after a person's last
	// settled version ends, as one artifact.human_edited event; the window is a row, so a notice
	// still pending when this process stops is sent by the next sweep of either process. The sweep
	// is woken by the trigger that announces each notice given a due time, and waits for the
	// earliest one.
	// Woken loop.
	runner.startJob(jobEditNotices, func() {
		documentService.RunEditNotices(ctx, leases.jobs[jobEditNotices], editNoticesWake, boot.LeaseInterval)
	})
	// The block index: each document version no block-aware write indexed - every document at
	// migration 0121, each version a build without the block index writes during a roll, and each
	// rebuild-refs marks - and each comment, ask and issue message citing a block (`#b-`) that such
	// a build indexed without the block grammar.
	// Timer that stays.
	runner.startJob(jobBlockIndexReconciliation, func() {
		documentService.RunBlockIndexReconciliation(ctx, leases.jobs[jobBlockIndexReconciliation], boot.LeaseInterval)
	})
	// The reference forms drain: each comment, ask, issue message and document a build that
	// predates an issue's tab addresses and a document's dashboard URLs indexed without them
	// (refs_forms_owed), each one the release before settled that reads an issue's Decisions
	// page as no more than its document (refs_decisions_forms_owed, and refs_decisions_forms_seed_owed
	// for the text stored before it), and each one an older build indexed without the
	// reference forms of the store's node kinds (refs_store_forms_owed) or of a check result
	// (refs_result_forms_owed). A loop of its own under a lease of its own, on the block index's
	// interval: a period a process of the previous release served under the block index's lease
	// would otherwise drain none of it, and a document's row is settled only by this build's own index.
	// It drains all of its queues under its one lease, a pass of each one after the other, so it
	// keeps its one caller of the lease pool.
	// Timer that stays.
	runner.startJob(jobRefsFormsReconciliation, func() {
		documentService.RunRefsFormsReconciliation(ctx, leases.jobs[jobRefsFormsReconciliation], boot.LeaseInterval)
	})
	// The decisions step's tick, for as long as the process runs: the backfill while a row the
	// release before wrote stands unmarked, the catch-up of what a process of another build
	// writes while one lives, and, once the fleet is this one build, the restore of the answered
	// asks that left their specs and the conversion of every decisions document. A step-on
	// process starts it in serve, once the gate opens.
	// kept for one release: decisions-step
	if !boot.MigrateStep && !boot.HoldDecisionsStep {
		// Timer that stays.
		runner.startJob(jobDecisionStep, func() { decisionStep.Run(ctx, decisionsStepInterval(boot)) })
	}
}

// startTextTreeFill starts the display tree fill and its retention (texttreefill.Run): a step-off
// boot with the store loops, a step-on process in serve once its readiness gate has opened. Each
// pass begins with the partition ensure (store.EnsureTextTreePartition), which makes a missing
// partition of this version or repairs a detach-pending one, and retention detaches and drops
// partitions: DDL that is the fill's own work, which a step-on process starts only once it is
// ready. It is a `worker` job.
func (startup *startupState) startTextTreeFill() {
	if !startup.runner.allows(jobDisplayTreeFill) {
		return
	}
	slog.Info(textTreeFillStartLine)
	// Timer that stays.
	startup.runner.startJob(jobDisplayTreeFill, func() {
		texttreefill.Run(startup.ctx, startup.database.Pool, startup.leases.jobs[jobDisplayTreeFill], buildCommit, startup.boot.LeaseInterval)
	})
}

// startMeaningVectorIndexBuild starts the task that makes each project's meaning vector partition
// and builds its HNSW index (api.RunMeaningVectorIndexBuild): a step-off boot with the store loops,
// a step-on process in serve once its readiness gate has opened. Both are DDL and the task's own
// work, which a step-on process starts only once it is ready. It is a `worker` job.
func (startup *startupState) startMeaningVectorIndexBuild() {
	if !startup.runner.allows(jobMeaningVectorIndexBuild) {
		return
	}
	slog.Info(meaningVectorIndexBuildStartLine)
	// Timer that stays.
	startup.runner.startJob(jobMeaningVectorIndexBuild, func() { api.RunMeaningVectorIndexBuild(startup.ctx, startup.database) })
}

// decisionsStepInterval is the pause startStoreLoops gives the decisions step between ticks:
// BlockIndexReconcileInterval in production, overridden only by a positive test setting.
// kept for one release: decisions-step
func decisionsStepInterval(boot bootConfig) time.Duration {
	if boot.DecisionsStepInterval > 0 {
		return boot.DecisionsStepInterval
	}
	return docs.BlockIndexReconcileInterval
}
