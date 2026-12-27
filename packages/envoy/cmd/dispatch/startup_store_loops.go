package main

import (
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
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
	listenerHub, wakes, leases := startup.listenerHub, startup.wakes, startup.leases
	schemaWake := wakes.schema
	excerptsWake, editNoticesWake := wakes.excerpts, wakes.editNotices
	settlementResumptionLeases, searchTermStatsLeases := leases.settlementResumption, leases.searchTermStats
	referenceExcerptLeases, documentCompactionLeases, editNoticesLeases := leases.referenceExcerpt, leases.documentCompaction, leases.editNotices
	blockIndexLeases, refsFormsLeases := leases.blockIndex, leases.refsForms
	meaningVectorsFillLeases := leases.meaningVectorsFill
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
	sampleInterval := store.DBSampleInterval
	if boot.DBSampleInterval > 0 {
		sampleInterval = boot.DBSampleInterval
	}
	go store.NewDBSampler(database.Pool, startup.met, sampleInterval).Run(ctx)
	sizeInterval := store.DBSizeInterval
	if boot.DBSizeInterval > 0 {
		sizeInterval = boot.DBSizeInterval
	}
	sizes := store.NewDBSizes(database.Pool, startup.met, sizeInterval)
	if boot.DBSizeRetry > 0 {
		go sizes.RunOn(ctx, clock.Real(), boot.DBSizeRetry)
	} else {
		go sizes.Run(ctx)
	}
	go api.RunMeaningVectorsFill(ctx, database, meaningVectorsFillLeases, boot.MeaningVectorsFillPacing)
	if !boot.MigrateStep {
		startup.startMeaningVectorIndexBuild()
	}
	go api.RunSearchItemsWorker(ctx, database, wakes.searchItemsEvents)
	go func() {
		api.RunBM25CountsFill(ctx, database, leases.bm25CountsFill, startup.answersLatency, startup.serving)
		api.RunSearchWordCountsFill(ctx, database, leases.bm25CountsFill)
	}()
	go api.RunFileTextExtractor(ctx, database, startup.fileStore)
	startup.startSearchIndexBuild()
	go api.RunIndexRetirement(ctx, database, api.IndexRetirementRetry, startup.serving)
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
	go texttreefill.Run(startup.ctx, startup.database.Pool, startup.leases.textTreeFill, buildCommit)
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
