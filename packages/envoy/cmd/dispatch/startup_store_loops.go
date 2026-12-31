package main

import (
	"cmp"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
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
	sampler := store.NewDBSampler(database.Pool, startup.met, cmp.Or(boot.DBSampleInterval, store.DBSampleInterval), cievents.ReadCIReceipts)
	runner.startJob(jobDatabaseSampler, func() { sampler.Run(ctx) })
	if runner.allows(jobTableSizes) {
		sizes := store.NewDBSizes(database.Pool, startup.met, cmp.Or(boot.DBSizeInterval, store.DBSizeInterval))
		runner.startJob(jobTableSizes, func() {
			if boot.DBSizeRetry > 0 {
				sizes.RunOn(ctx, clock.Real(), boot.DBSizeRetry)
			} else {
				sizes.Run(ctx)
			}
		})
	}
	runner.startJob(jobKeyFill, func() {
		api.RunKeyFill(ctx, database, leases.jobs[jobKeyFill], boot.LeaseInterval)
	})
	runner.startJob(jobSessionTuples, func() { api.RunSessionTuples(ctx, database) })
	runner.startJob(jobMeaningVectorsFill, func() {
		api.RunMeaningVectorsFill(ctx, database, leases.jobs[jobMeaningVectorsFill], boot.MeaningVectorsFillPacing, boot.LeaseInterval)
	})
	if !boot.MigrateStep {
		startup.startMeaningVectorIndexBuild()
	}
	runner.startJob(jobSearchItemsWorker, func() { api.RunSearchItemsWorker(ctx, database, wakes.searchItemsEvents) })
	runner.startJob(jobFileTextExtractor, func() {
		// kept for one release: file-search-roll-repair
		api.RunFileTextExtractor(ctx, database, startup.fileStore, buildCommit, wakes.fileText)
	})
	runner.startJob(jobSearchWordCountsWalk, func() {
		api.RunSearchWordCountsFill(ctx, database, leases.jobs[jobSearchWordCountsWalk], boot.LeaseInterval)
	})
	runner.startJob(jobBM25CountsFill, func() {
		api.RunBM25CountsFill(ctx, database, leases.jobs[jobBM25CountsFill], startup.answersLatency, startup.serving, boot.LeaseInterval)
	})
	startup.startSearchIndexBuild()
	runner.startJob(jobIndexRetirement, func() {
		api.RunIndexRetirement(ctx, database, api.IndexRetirementRetry, startup.serving)
	})
	if !boot.IndexBuildJobOff {
		runner.startJob(jobOwedIndexBuild, func() {
			api.RunOwedIndexBuild(ctx, database, cmp.Or(boot.IndexBuildRetry, api.OwedIndexBuildRetry), startup.serving)
		})
	}
	runner.startJob(jobSearchIndexCompaction, func() { api.RunSearchIndexCompaction(ctx, database) })
	runner.startJob(jobMergeWindowJournalPrune, func() { mergewindow.RunJournalPrune(ctx, database.Pool, slog.Default()) })
	runner.startJob(jobSettlementResumption, func() {
		documentService.RunSettlementResumption(ctx, leases.jobs[jobSettlementResumption], boot.LeaseInterval)
	})
	if runner.allows(jobRoomSync) {
		runRoomSync := documentService.RegisterRoomSync(listenerHub)
		runner.startJob(jobRoomSync, func() { runRoomSync(ctx) })
	}
	runner.startJob(jobSchemaAdmission, func() { documentService.RunSchemaAdmission(ctx, schemaAdmissionInterval(boot)) })
	runner.startJob(jobTermStatisticsRefresh, func() {
		api.RunSearchTermStatsRefresh(ctx, database.Pool, cmp.Or(boot.LeaseInterval, core.SearchTermStatsInterval), leases.jobs[jobTermStatisticsRefresh])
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
	startup.startVersionPass()
	runner.startJob(jobHNSWFreeze, func() {
		(&hnswfreeze.Worker{Pool: database.Pool, Threshold: boot.HNSWFreezeThreshold,
			Every: boot.HNSWFreezeInterval}).Run(ctx, leases.jobs[jobHNSWFreeze])
	})
	runner.startJob(jobEditNotices, func() {
		documentService.RunEditNotices(ctx, leases.jobs[jobEditNotices], editNoticesWake, boot.LeaseInterval)
	})
	runner.startJob(jobBlockIndexReconciliation, func() {
		if !wakes.blockIndexTest.run(ctx, documentService, leases.jobs[jobBlockIndexReconciliation]) {
			documentService.RunBlockIndexReconciliation(ctx, leases.jobs[jobBlockIndexReconciliation], boot.LeaseInterval)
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

// schemaAdmissionInterval is how often a process re-checks its writable document sockets against
// the live fleet: the registry's live window (processes.LiveWindow), which preflight sets from
// the heartbeat, or a test process's DISPATCH_TEST_SCHEMA_ADMISSION_INTERVAL.
func schemaAdmissionInterval(boot bootConfig) time.Duration {
	return cmp.Or(boot.SchemaAdmissionInterval, processes.LiveWindow)
}

// kept for one release: decisions-step
func decisionsStepInterval(boot bootConfig) time.Duration {
	if boot.DecisionsStepInterval > 0 {
		return boot.DecisionsStepInterval
	}
	return docs.BlockIndexReconcileInterval
}
