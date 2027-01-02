package main

import (
	"cmp"
	"context"
	"log/slog"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/platform"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"

	"github.com/sjawhar/envoy/internal/dispatch/api/indexretirement"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/messagedrop"
	"github.com/sjawhar/envoy/internal/dispatch/texttreefill"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/poolguard"
)

const textTreeFillDeferredLine = "dispatch: the display tree fill is deferred; this process fills and drops no display tree"

const textTreeFillStartLine = "dispatch: starting the display tree fill"

const meaningVectorIndexBuildStartLine = "dispatch: starting the meaning vector index build"

var keywordPauseLines = textversions.PauseLines{
	Paused:    "dispatch: the keyword fill paused: database load reached the bound",
	Continues: "dispatch: the keyword fill continues: database load fell below the bound",
	ReadError: "dispatch: the keyword fill could not read database load",
}

var bm25CountsPauseLines = textversions.PauseLines{
	Paused:    "dispatch: BM25 count fill paused: database load reached the bound",
	Continues: "dispatch: BM25 count fill continues: database load fell below the bound",
	ReadError: "dispatch: BM25 count fill could not read database load",
}

var fileTextPauseLines = textversions.PauseLines{
	Paused:    "dispatch: the file text extractor's backlog lane paused: database load reached the bound",
	Continues: "dispatch: the file text extractor's backlog lane continues: database load fell below the bound",
	ReadError: "dispatch: the file text extractor's backlog lane could not read database load",
}

func (startup *startupState) fillPause(database store.Queryer, lines textversions.PauseLines) func(context.Context) error {
	return textversions.NewPause(textversions.NewLoadSignal(database), startup.boot.TextFillPauseBackends, clock.Real(), slog.Default(), lines)
}

func (startup *startupState) startStoreLoops() {
	ctx, database, documentService := startup.ctx, startup.database, startup.documentService
	boot := startup.boot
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
		runner.startJob(jobTableSizes, func() { sizes.Run(ctx, boot.DBSizeRetry) })
	}
	runner.startJob(jobKeyFill, func() {
		search.RunKeyFill(ctx, database, leases.jobs[jobKeyFill], boot.LeaseInterval)
	})
	runner.startJob(jobSessionTuples, func() { usecases.RunSessionTuples(ctx, database) })
	runner.startJob(jobItemClaimMarks, func() { usecases.RunItemClaimMarks(ctx, database, wakes.itemClaimMarks) })
	runner.startJob(jobMeaningVectorsFill, func() {
		search.RunMeaningVectorsFill(ctx, database, leases.jobs[jobMeaningVectorsFill], boot.MeaningVectorsFillPacing, boot.LeaseInterval)
	})
	if !boot.MigrateStep {
		startup.startMeaningVectorIndexBuild()
	}
	if startup.embedder != nil {
		runner.startJob(jobMeaningVectorPrewarm, func() {
			searchkit.RunMeaningVectorPrewarm(ctx, database, startup.meaningVectorResidency, boot.MeaningVectorPrewarm)
		})
	}
	runner.startJob(jobSearchItemsWorker, func() { search.RunSearchItemsWorker(ctx, database, wakes.searchItemsQueue) })
	runner.startJob(jobFileTextExtractor, func() {
		// kept for one release: file-search-roll-repair
		documents.RunFileTextExtractor(ctx, database, startup.fileStore, buildCommit, startup.fillPause(database.Pool, fileTextPauseLines), wakes.fileText)
	})
	runner.startJob(jobSearchCounts, func() {
		search.RunSearchCounts(ctx, database, leases.jobs[jobSearchCounts], startup.fillPause(database.Pool, bm25CountsPauseLines), startup.serving, boot.LeaseInterval)
	})
	runner.startJob(jobAnchorArtifactSpellingFill, func() {
		documents.RunAnchorArtifactSpellingFill(ctx, documentService, leases.jobs[jobAnchorArtifactSpellingFill], boot.LeaseInterval)
	})
	startup.startSearchIndexBuild()
	runner.startJob(jobIndexRetirement, func() {
		indexretirement.Run(ctx, database, indexretirement.RetryInterval, startup.serving)
	})
	runner.startJob(jobMessageDrop, func() {
		messagedrop.Run(ctx, database, buildCommit, messagedrop.RetryInterval, wakes.messageDropMembership)
	})
	if !boot.skipsOwedIndexBuild() {
		runner.startJob(jobOwedIndexBuild, func() {
			platform.RunOwedIndexBuild(ctx, database, cmp.Or(boot.IndexBuildRetry, platform.OwedIndexBuildRetry), startup.serving)
		})
	}
	upkeep := search.SearchIndexUpkeep{OneList: boot.SearchOneKeywordList, JoinsInSteps: boot.SearchIndexJoinsInSteps}
	runner.startJob(jobSearchIndexCompaction, func() { search.RunSearchIndexCompaction(ctx, database, upkeep) })
	runner.startJob(jobSearchIndexWriteOut, func() { search.RunSearchIndexWriteOut(ctx, database, upkeep) })
	if boot.SearchOneKeywordList {
		runner.startJob(jobSearchPagesWarm, func() { search.RunSearchPagesWarm(ctx, database, boot.SearchPagesWarmBytes) })
	}
	runner.startJob(jobSearchIndexReport, func() { search.RunSearchIndexReport(ctx, database, upkeep, startup.log) })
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
		search.RunSearchTermStatsRefresh(ctx, database.Pool, cmp.Or(boot.LeaseInterval, search.SearchTermStatsInterval), leases.jobs[jobTermStatisticsRefresh])
	})
	runner.startJob(jobSearchItemLengths, func() {
		search.RunSearchItemLengths(ctx, database, cmp.Or(boot.LeaseInterval, search.SearchItemLengthsInterval), boot.SearchLiveMean)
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
	startup.startGraphCopy()
	runner.startJob(jobVersionWords, func() { search.RunVersionWords(ctx, database, wakes.versionWords) })
	runner.startJob(jobHNSWFreeze, func() {
		(&hnswfreeze.Worker{Pool: database.Pool, Threshold: boot.HNSWFreezeThreshold,
			Every: boot.HNSWFreezeInterval, LockWait: boot.HNSWFreezeLockTimeout}).Run(ctx, leases.jobs[jobHNSWFreeze])
	})
	runner.startJob(jobEditNotices, func() {
		documentService.RunEditNotices(ctx, leases.jobs[jobEditNotices], editNoticesWake, boot.LeaseInterval)
	})
	runner.startJob(jobBlockIndexReconciliation, func() {
		if !wakes.blockIndexTest.run(ctx, documentService, leases.jobs[jobBlockIndexReconciliation]) {
			documentService.RunBlockIndexReconciliation(ctx, leases.jobs[jobBlockIndexReconciliation], wakes.leftBlockIndexes, boot.LeaseInterval)
		}
	})
	runner.startJob(jobObjectNodes, func() {
		documentService.RunObjectNodes(ctx, leases.jobs[jobObjectNodes], boot.LeaseInterval)
	})
	runner.startJob(jobRefsFormsReconciliation, func() {
		documentService.RunRefsFormsReconciliation(ctx, leases.jobs[jobRefsFormsReconciliation], boot.LeaseInterval)
	})
	startup.startTableCopy(jobTextLinksCopy, func() {
		database.NewTableCopyJob(refs.TextLinksCopy, refs.NewTextLinks(slog.Default()), slog.Default(), clock.Real(), boot.TableCopyInterval).Run(ctx)
	})
	startup.startTableCopy(jobTextEditionsCopy, func() {
		database.NewTableCopyJob(refs.TextEditionsCopy, &refs.TextEditions{}, slog.Default(), clock.Real(), boot.TableCopyInterval).Run(ctx)
	})
	runner.startJob(jobRecipientsCatchUp, func() {
		runRecipientsCatchUp(poolguard.WithTransactionTracking(ctx), database)
	})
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
	startup.runner.startJob(jobMeaningVectorIndexBuild, func() {
		search.RunMeaningVectorIndexBuild(startup.ctx, startup.database, startup.boot.MeaningGraphBuild)
	})
}
