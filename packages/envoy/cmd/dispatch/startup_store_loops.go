package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttreefill"
	"github.com/sjawhar/envoy/poolguard"
)

const textTreeFillDeferredLine = "dispatch: the display tree fill is deferred; this process fills and drops no display tree"

const textTreeFillStartLine = "dispatch: starting the display tree fill"

const meaningVectorIndexBuildStartLine = "dispatch: starting the meaning vector index build"

func (startup *startupState) startStoreLoops() {
	ctx, database, documentService := startup.ctx, startup.database, startup.documentService
	boot, decisionStep := startup.boot, startup.decisionStep
	if boot.CursorFillBatchSize != 0 {
		database.CursorFillBatchSize = boot.CursorFillBatchSize
	}
	listenerHub, wakes, leases := startup.listenerHub, startup.wakes, startup.leases
	schemaWake := wakes.schema
	excerptsWake, editNoticesWake := wakes.excerpts, wakes.editNotices
	settlementResumptionLeases, searchTermStatsLeases := leases.settlementResumption, leases.searchTermStats
	referenceExcerptLeases, documentCompactionLeases, editNoticesLeases := leases.referenceExcerpt, leases.documentCompaction, leases.editNotices
	blockIndexLeases, refsFormsLeases := leases.blockIndex, leases.refsForms
	embeddingProjectKeyFillLeases, searchItemsFillLeases := leases.embeddingProjectKeyFill, leases.searchItemsFill
	meaningVectorsFillLeases := leases.meaningVectorsFill
	// The history fills this process has read done, read from their progress rows now and every
	// 30 s until all are done; until an entity's is, its reads at a cut keep its payload
	// derivation (store.RunHistoryGate, asof.WithCutDecorator).
	go store.RunHistoryGate(ctx, database, startup.histories)
	// The typed histories' fills (migrations 20261218191510 to 20261218191521 hold their progress
	// rows) write the rows of the events stored before each history's trigger, once, in the
	// background on the shared pool with no lease, as priority_members' fill does: each range is a
	// short transaction that takes its fill's progress row with skip locked, so processes booting
	// together take turns rather than wait, work on one fill at a time in the order of the
	// migrations, and stop once every row reads done. A process starts them with the migrate step
	// on as with it off: neither the step nor the readiness gate waits for a history fill, and a
	// fill this process records done reaches the gate above at once (store.RunHistoryFills).
	go store.RunHistoryFills(ctx, database, startup.histories)
	registered := &startup.registered
	go (&schemanodes.Installer{
		Store: database.Pool,
		Wake:  schemaWake,
		OnSwitch: func() {
			if registration := registered.Load(); registration != nil {
				refreshRegistrySchema(ctx, registration)
			}
			documentService.CloseDocumentSockets()
		},
	}).Run(poolguard.WithTransactionTracking(ctx))
	go api.RunEmbeddingProjectKeyFill(ctx, database, embeddingProjectKeyFillLeases)
	go api.RunMeaningVectorsFill(ctx, database, meaningVectorsFillLeases, boot.MeaningVectorsFillPacing)
	if !boot.MigrateStep {
		startup.startMeaningVectorIndexBuild()
	}
	go api.RunSearchItemsWorker(ctx, database, wakes.searchItemsEvents)
	go api.RunSearchItemsFill(ctx, database, searchItemsFillLeases)
	startup.startSearchIndexBuild()
	go api.RunIndexRetirement(ctx, database, api.IndexRetirementRetry, startup.serving)
	go api.RunPriorityMembersFill(ctx, database)
	go api.RunIssueResolvedFill(ctx, database)
	go api.RunPriorityMembersFieldsFill(ctx, database)
	go api.RunPriorityMembersOrderFill(ctx, database)
	go mergewindow.RunJournalPrune(ctx, database.Pool, slog.Default())
	go documentService.RunSettlementResumption(ctx, settlementResumptionLeases)
	runRoomSync := documentService.RegisterRoomSync(listenerHub)
	go runRoomSync(ctx)
	go documentService.RunSchemaAdmission(ctx)
	go api.RunSearchTermStatsRefresh(ctx, database.Pool, api.SearchTermStatsInterval, searchTermStatsLeases)
	go documentService.RunTaskProgressReconciliation(ctx, wakes.taskProgressOwed, wakes.taskProgressMembership)
	go documentService.RunReferenceExcerptReconciliation(ctx, referenceExcerptLeases, excerptsWake)
	go documentService.RunCompactionSweep(ctx, documentCompactionLeases)
	if boot.TextTreeFillOff {
		slog.Info(textTreeFillDeferredLine, "setting", "DISPATCH_TEXT_TREE_FILL", "value", "off")
	} else if !boot.MigrateStep {
		startup.startTextTreeFill()
	}
	go (&hnswfreeze.Worker{Pool: database.Pool, Threshold: boot.HNSWFreezeThreshold,
		Every: boot.HNSWFreezeInterval}).Run(ctx, leases.hnswFreeze)
	go documentService.RunEditNotices(ctx, editNoticesLeases, editNoticesWake)
	if wakes.blockIndexTest == nil {
		go documentService.RunBlockIndexReconciliation(ctx, blockIndexLeases)
	} else {
		go documentService.RunBlockIndexReconciliationOnWake(ctx, blockIndexLeases, wakes.blockIndexTest)
	}
	go documentService.RunRefsFormsReconciliation(ctx, refsFormsLeases)
	// kept for one release: decisions-step
	if !boot.MigrateStep && !boot.HoldDecisionsStep {
		go decisionStep.Run(ctx, decisionsStepInterval(boot))
	}
}

func (startup *startupState) startTextTreeFill() {
	slog.Info(textTreeFillStartLine)
	go runTextTreeFill(startup.ctx, startup.database, startup.budget, startup.leases.textTreeFill)
}

func (startup *startupState) startMeaningVectorIndexBuild() {
	slog.Info(meaningVectorIndexBuildStartLine)
	go api.RunMeaningVectorIndexBuild(startup.ctx, startup.database)
}

// kept for one release: decisions-step
func decisionsStepInterval(boot bootConfig) time.Duration {
	if boot.DecisionsStepInterval > 0 {
		return boot.DecisionsStepInterval
	}
	return docs.BlockIndexReconcileInterval
}

// runTextTreeFill runs the display tree fill (texttreefill.Run) on database's shared pool with
// database's own set of display-tree versions, the set the boot's ensure
// (ensureTextTreePartitionAtBoot) and the stores of display trees (texttrees.For) check too, so a
// version whose partition one of them made or found is one the others trust with no read of the
// catalog.
func runTextTreeFill(ctx context.Context, database *store.Store, budget store.Budget, leases duty.Leases) {
	texttreefill.Run(ctx, database.Pool, database.TextTreeVersions(), budget, leases, buildCommit)
}
