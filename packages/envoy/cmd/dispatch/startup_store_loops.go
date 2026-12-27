package main

import (
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/texttreefill"
	"github.com/sjawhar/envoy/poolguard"
)

const textTreeFillDeferredLine = "dispatch: the display tree fill is deferred; this process fills and drops no display tree"

const textTreeFillStartLine = "dispatch: starting the display tree fill"

const meaningVectorIndexBuildStartLine = "dispatch: starting the meaning vector index build"

// indexUpkeepStartLine is the line a process logs as it starts the index upkeep's loop
// (startIndexUpkeep).
const indexUpkeepStartLine = "dispatch: starting the index upkeep"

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
	if startup.embedder != nil {
		go api.RunMeaningVectorPrewarm(ctx, database, startup.built.MeaningVectors, boot.MeaningVectorPrewarm)
	}
	go api.RunSearchItemsWorker(ctx, database, wakes.searchItemsEvents)
	go func() {
		slog.Info("dispatch: the search word counts' walk waits for the search items fill and the BM25 counts fill")
		api.RunSearchItemsFill(ctx, database, searchItemsFillLeases)
		api.RunBM25CountsFill(ctx, database, searchItemsFillLeases, startup.answersLatency, startup.serving)
		api.RunSearchWordCountsFill(ctx, database, searchItemsFillLeases)
	}()
	go api.RunFileTextExtractor(ctx, database, startup.fileStore)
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
	if !boot.MigrateStep {
		startup.startIndexUpkeep()
	}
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
	go api.RunMeaningVectorIndexBuild(startup.ctx, startup.database, startup.boot.MeaningGraphBuild)
}

func (startup *startupState) startIndexUpkeep() {
	slog.Info(indexUpkeepStartLine)
	boot := startup.boot
	upkeep, err := indexupkeep.New(indexupkeep.Options{Store: startup.database, Gauge: boot.DatabaseGauge,
		GaugeConfig: boot.DatabaseGaugeConfig, Config: boot.IndexUpkeep})
	if err != nil {
		slog.Error("dispatch: build the index upkeep", "error", err)
		startup.exitBoot()
	}
	go upkeep.Run(startup.ctx, startup.leases.indexUpkeep)
}

// kept for one release: decisions-step
func decisionsStepInterval(boot bootConfig) time.Duration {
	if boot.DecisionsStepInterval > 0 {
		return boot.DecisionsStepInterval
	}
	return docs.BlockIndexReconcileInterval
}
