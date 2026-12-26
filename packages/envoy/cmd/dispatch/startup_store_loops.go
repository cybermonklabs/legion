package main

import (
	"cmp"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/texttreefill"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/poolguard"
)

const textTreeFillDeferredLine = "dispatch: the display tree fill is deferred; this process fills and drops no display tree"

const textTreeFillStartLine = "dispatch: starting the display tree fill"

const meaningVectorIndexBuildStartLine = "dispatch: starting the meaning vector index build"

var bm25PauseLines = textversions.PauseLines{
	Paused:    "dispatch: BM25 count fill paused: database load reached the bound",
	Continues: "dispatch: BM25 count fill continues: database load fell below the bound",
	ReadError: "dispatch: BM25 count fill could not read database load",
}

func (startup *startupState) startStoreLoops() {
	ctx, database, documentService := startup.ctx, startup.database, startup.documentService
	boot, decisionStep := startup.boot, startup.decisionStep
	if boot.CursorFillBatchSize != 0 {
		database.CursorFillBatchSize = boot.CursorFillBatchSize
	}
	listenerHub, wakes, leases, runner := startup.listenerHub, startup.wakes, startup.leases, &startup.runner
	schemaWake := wakes.schema
	excerptsWake, editNoticesWake := wakes.excerpts, wakes.editNotices

	registered := &startup.registered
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
	runner.startJob(jobEmbeddingProjectKeyFill, func() {
		api.RunEmbeddingProjectKeyFill(ctx, database, leases.jobs[jobEmbeddingProjectKeyFill], boot.LeaseInterval)
	})
	runner.startJob(jobMeaningVectorsFill, func() {
		api.RunMeaningVectorsFill(ctx, database, leases.jobs[jobMeaningVectorsFill], boot.MeaningVectorsFillPacing, boot.LeaseInterval)
	})
	if !boot.MigrateStep {
		startup.startMeaningVectorIndexBuild()
	}
	runner.startJob(jobSearchItemsWorker, func() { api.RunSearchItemsWorker(ctx, database, wakes.searchItemsEvents) })
	runner.startJob(jobFileTextExtractor, func() { api.RunFileTextExtractor(ctx, database, startup.fileStore) })
	runner.startJob(jobSearchItemsFill, func() {
		lease := leases.jobs[jobSearchItemsFill]
		if api.RunSearchItemsFill(ctx, database, lease, boot.LeaseInterval) {
			pause := textversions.NewPause(textversions.NewLoadSignal(database.Pool), boot.TextFillPauseBackends, clock.Real(), slog.Default(), bm25PauseLines)
			api.RunBM25CountsFill(ctx, database, lease, pause, startup.serving, boot.LeaseInterval)
		}
	})
	startup.startSearchIndexBuild()
	runner.startJob(jobIndexRetirement, func() {
		api.RunIndexRetirement(ctx, database, api.IndexRetirementRetry, startup.serving)
	})
	runner.startJob(jobPriorityMembersFill, func() { api.RunPriorityMembersFill(ctx, database) })
	runner.startJob(jobIssueResolvedFill, func() { api.RunIssueResolvedFill(ctx, database) })
	runner.startJob(jobPriorityMembersFieldsFill, func() { api.RunPriorityMembersFieldsFill(ctx, database) })
	runner.startJob(jobPriorityMembersOrderFill, func() { api.RunPriorityMembersOrderFill(ctx, database) })
	runner.startJob(jobMergeWindowJournalPrune, func() { mergewindow.RunJournalPrune(ctx, database.Pool, slog.Default()) })
	runner.startJob(jobSettlementResumption, func() {
		documentService.RunSettlementResumption(ctx, leases.jobs[jobSettlementResumption], boot.LeaseInterval)
	})
	if runner.allows(jobRoomSync) {
		runRoomSync := documentService.RegisterRoomSync(listenerHub)
		runner.startJob(jobRoomSync, func() { runRoomSync(ctx) })
	}
	runner.startJob(jobSchemaAdmission, func() { documentService.RunSchemaAdmission(ctx) })
	runner.startJob(jobTermStatisticsRefresh, func() {
		api.RunSearchTermStatsRefresh(ctx, database.Pool, cmp.Or(boot.LeaseInterval, api.SearchTermStatsInterval), leases.jobs[jobTermStatisticsRefresh])
	})
	runner.startJob(jobTaskProgressReconciliation, func() {
		documentService.RunTaskProgressReconciliation(ctx, wakes.taskProgressOwed, wakes.taskProgressMembership)
	})
	runner.startJob(jobReferenceExcerptReconciliation, func() {
		documentService.RunReferenceExcerptReconciliation(ctx, leases.jobs[jobReferenceExcerptReconciliation], excerptsWake, boot.LeaseInterval)
	})
	runner.startJob(jobCompactionSweep, func() {
		documentService.RunCompactionSweep(ctx, leases.jobs[jobCompactionSweep], boot.LeaseInterval)
	})
	if runner.allows(jobDisplayTreeFill) {
		if boot.TextTreeFillOff {
			slog.Info(textTreeFillDeferredLine, "setting", "DISPATCH_TEXT_TREE_FILL", "value", "off")
		} else if !boot.MigrateStep {
			startup.startTextTreeFill()
		}
	}
	runner.startJob(jobHNSWFreeze, func() {
		(&hnswfreeze.Worker{Pool: database.Pool, Threshold: boot.HNSWFreezeThreshold,
			Every: boot.HNSWFreezeInterval}).Run(ctx, leases.jobs[jobHNSWFreeze])
	})
	runner.startJob(jobEditNotices, func() {
		documentService.RunEditNotices(ctx, leases.jobs[jobEditNotices], editNoticesWake, boot.LeaseInterval)
	})
	runner.startJob(jobBlockIndexReconciliation, func() {
		if wakes.blockIndexTest == nil {
			documentService.RunBlockIndexReconciliation(ctx, leases.jobs[jobBlockIndexReconciliation], boot.LeaseInterval)
		} else {
			documentService.RunBlockIndexReconciliationOnWake(ctx, leases.jobs[jobBlockIndexReconciliation], wakes.blockIndexTest)
		}
	})
	runner.startJob(jobRefsFormsReconciliation, func() {
		documentService.RunRefsFormsReconciliation(ctx, leases.jobs[jobRefsFormsReconciliation], boot.LeaseInterval)
	})
	// kept for one release: decisions-step
	if !boot.MigrateStep && !boot.HoldDecisionsStep {
		runner.startJob(jobDecisionStep, func() { decisionStep.Run(ctx, decisionsStepInterval(boot)) })
	}
}

func (startup *startupState) startTextTreeFill() {
	if !startup.runner.allows(jobDisplayTreeFill) {
		return
	}
	slog.Info(textTreeFillStartLine)
	startup.runner.startJob(jobDisplayTreeFill, func() {
		texttreefill.Run(startup.ctx, startup.database.Pool, startup.leases.jobs[jobDisplayTreeFill], buildCommit, startup.boot.LeaseInterval)
	})
}

func (startup *startupState) startMeaningVectorIndexBuild() {
	if !startup.runner.allows(jobMeaningVectorIndexBuild) {
		return
	}
	slog.Info(meaningVectorIndexBuildStartLine)
	startup.runner.startJob(jobMeaningVectorIndexBuild, func() { api.RunMeaningVectorIndexBuild(startup.ctx, startup.database) })
}

// kept for one release: decisions-step
func decisionsStepInterval(boot bootConfig) time.Duration {
	if boot.DecisionsStepInterval > 0 {
		return boot.DecisionsStepInterval
	}
	return docs.BlockIndexReconcileInterval
}
