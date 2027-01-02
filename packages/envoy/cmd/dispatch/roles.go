package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"

	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/push"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
)

type jobID int

const (
	jobListenerHub jobID = iota
	jobRoomSync
	jobSchemaInstaller
	jobStartupAnnouncer
	jobPprof
	jobNATSStreamPresence
	jobNATSAccess
	jobGitHubCallReceipts
	jobCallerShares
	jobCommitStamps
	jobGitHubRatePublisher
	jobPrivateProjects
	jobDatabaseSampler
	jobSignIn
	jobServiceTokens
	jobGitHubSnippetEvictions
	jobCommentListWarm
	jobEmbedderKeepWarm
	jobSocketAccessRefresh
	jobRecipientsCatchUp
	jobSchemaAdmission
	jobGitHubRateReading
	jobEventWakes
	jobHorizonObserver
	jobKeywordFill
	jobOutboxPublisher
	jobEmbeddingQueue
	jobKeyFill
	jobSessionTuples
	jobItemClaimMarks
	jobMeaningVectorsFill
	jobMeaningVectorIndexBuild
	jobMeaningVectorPrewarm
	jobSearchItemsWorker
	jobFileTextExtractor
	jobSearchCounts
	jobAnchorArtifactSpellingFill
	jobSearchIndexBuild
	jobIndexRetirement
	jobOwedIndexBuild
	jobIndexBuildOverdueCheck
	jobSearchIndexCompaction
	jobSearchIndexWriteOut
	jobSearchPagesWarm
	jobSearchIndexReport
	jobMergeWindowJournalPrune
	jobSettlementResumption
	jobTermStatisticsRefresh
	jobSearchItemLengths
	jobTaskProgressReconciliation
	jobCompactionSweep
	jobDisplayTreeFill
	jobVersionPass
	jobGraphCopy
	jobVersionWords
	jobHNSWFreeze
	jobEditNotices
	jobBlockIndexReconciliation
	jobObjectNodes
	jobRefsFormsReconciliation
	jobTextLinksCopy
	jobTextEditionsCopy
	jobIssueAskRepair
	jobGitHubReadsCopy
	jobWebhookRedelivery
	jobCIReconcile
	jobCIVerify
	jobKeptCounts
	jobTableSizes
	jobAccessLosses
	jobMergeStateReads
	jobMergeWindowReconcile
	jobMergeWindow
	jobMergeBot
	jobMergeGroupCancel
	jobArchitectureImport
	jobDeliveryReconcile
	jobDeployFanOut
	jobPushSender
	jobDeliveryIntakes
	jobLegionIntake
	jobSearchCoverageReport
	jobSearchUpkeep
	jobSearchUpkeepRecount
	jobSuggestionOutcomeSweep
	jobCheckStates
	jobMaintenanceSweep
	jobDeliveryResume
	jobRegistryPrune
	jobEventStoreMigrations
	jobBootRepairs
	jobCIIntake
	jobChangePlanner
	jobTesterWaitNotices
)

const (
	apiRole    = roles.Set(roles.API)
	roomsRole  = roles.Set(roles.Rooms)
	workerRole = roles.Set(roles.Worker)
)

var jobs = [...]struct {
	name    string
	roles   roles.Set
	callers []string
	duties  []string
}{
<<<<<<< 8070ef8d88344ac37717fec3ff8ef5c2ddf6e889
	jobListenerHub:                    {"listener hub", roles.All, nil, nil},
	jobRoomSync:                       {"room sync", roles.All, nil, nil},
	jobSchemaInstaller:                {"schema installer", roles.All, nil, nil},
	jobStartupAnnouncer:               {"startup announcer", roles.All, nil, nil},
	jobPprof:                          {"pprof", roles.All, nil, nil},
	jobNATSStreamPresence:             {"NATS stream presence", roles.All, nil, nil},
	jobNATSAccess:                     {"NATS access", apiRole | workerRole, nil, nil},
	jobGitHubCallReceipts:             {"GitHub call receipts", roles.All, nil, nil},
	jobCallerShares:                   {"caller shares", roles.All, nil, nil},
	jobCommitStamps:                   {"commit stamps", roles.All, nil, nil},
	jobGitHubRatePublisher:            {"GitHub rate publisher", roles.All, nil, nil},
	jobPrivateProjects:                {"private projects", roles.All, nil, nil},
	jobDatabaseSampler:                {"database sampler", roles.All, nil, nil},
	jobSignIn:                         {"sign-in discovery", apiRole, nil, nil},
	jobServiceTokens:                  {"service token discovery", apiRole, nil, nil},
	jobGitHubSnippetEvictions:         {"GitHub snippet evictions", apiRole, nil, nil},
	jobCommentListWarm:                {"comment list warm-up", apiRole, nil, nil},
	jobEmbedderKeepWarm:               {"embedder keep-warm", apiRole, nil, nil},
	jobSocketAccessRefresh:            {"socket access refresh", apiRole, nil, nil},
	jobRecipientsCatchUp:              {"recipients' catch-up", apiRole, nil, nil},
	jobSchemaAdmission:                {"schema admission", roomsRole, nil, nil},
	jobGitHubRateReading:              {"GitHub rate reading", apiRole | workerRole, nil, nil},
	jobEventWakes:                     {"event wakes", roles.All, nil, nil},
	jobHorizonObserver:                {"event horizon observer", apiRole | workerRole, nil, nil},
	jobKeywordFill:                    {"keyword fill", workerRole, textversions.LeaseCallers(), []string{textversions.HoldName}},
	jobOutboxPublisher:                {"outbox publisher", workerRole, nil, []string{"dispatch-outbox"}},
	jobEmbeddingQueue:                 {"embedding queue", workerRole, embedqueue.LeaseCallers(), []string{embedqueue.HoldName}},
	jobKeyFill:                        {"key fill", workerRole, []string{"key fill"}, []string{"key-fill"}},
	jobSessionTuples:                  {"session tuples", workerRole, nil, nil},
	jobItemClaimMarks:                 {"pull request claim marks", workerRole, nil, nil},
	jobMeaningVectorsFill:             {"meaning vectors fill", workerRole, []string{"meaning vectors fill"}, []string{"meaning-vectors-fill"}},
	jobMeaningVectorIndexBuild:        {"meaning vector index build", workerRole, nil, nil},
	jobMeaningVectorPrewarm:           {"meaning vector prewarm", workerRole, nil, nil},
	jobSearchItemsWorker:              {"search items worker", workerRole, nil, []string{"search-items-worker"}},
	jobFileTextExtractor:              {"file text extractor", workerRole, nil, nil},
	jobSearchCounts:                   {"search counts", workerRole, []string{"search counts"}, []string{search.BM25CountsFillLease, search.SearchWordCountsFillLease}},
	jobAnchorArtifactSpellingFill:     {"anchor artifact spelling fill", workerRole, []string{"anchor artifact spelling fill"}, []string{"anchor-artifact-spelling-fill"}},
	jobSearchIndexBuild:               {"search index build", workerRole, nil, nil},
	jobIndexRetirement:                {"index retirement", workerRole, nil, nil},
	jobOwedIndexBuild:                 {"owed index build", workerRole, nil, nil},
	jobIndexBuildOverdueCheck:         {"index build overdue check", roles.All, nil, nil},
	jobSearchIndexCompaction:          {"search index compaction", workerRole, nil, []string{"search-index-compaction", "search-index-compaction-end"}},
	jobSearchIndexWriteOut:            {"search index write-out", workerRole, nil, []string{"search-index-write-out"}},
	jobSearchPagesWarm:                {"search pages warm-up", workerRole, nil, []string{"search-pages-warm"}},
	jobSearchIndexReport:              {"search index report", workerRole, nil, nil},
	jobMergeWindowJournalPrune:        {"merge window journal prune", workerRole, nil, nil},
	jobSettlementResumption:           {"settlement resumption", workerRole, []string{"settlement resumption"}, []string{"settlement-resumption"}},
	jobTermStatisticsRefresh:          {"term statistics refresh", workerRole, []string{"search term statistics"}, []string{"search-term-stats"}},
	jobSearchItemLengths:              {"search item lengths", workerRole, nil, []string{"search-item-lengths"}},
	jobTaskProgressReconciliation:     {"task progress reconciliation", workerRole, nil, nil},
	jobReferenceExcerptReconciliation: {"reference excerpt reconciliation", workerRole, []string{"reference excerpts"}, []string{docs.ReferenceExcerptLease}},
	jobCompactionSweep:                {"compaction sweep", workerRole, []string{"document compaction"}, []string{"document-compaction"}},
	jobDisplayTreeFill:                {"display tree fill", workerRole, []string{"text tree fill"}, []string{"text-tree-fill"}},
	jobVersionPass:                    {"version pass", workerRole, nil, nil},
	jobGraphCopy:                      {"graph copy", workerRole, nil, nil},
	jobVersionWords:                   {"version words", workerRole, nil, []string{"version-words:"}},
	jobHNSWFreeze:                     {"HNSW freeze", workerRole, []string{"HNSW freeze"}, []string{hnswfreeze.Lease}},
	jobEditNotices:                    {"edit notices", workerRole, []string{"edit notices"}, []string{"edit-notices"}},
	jobBlockIndexReconciliation:       {"block index reconciliation", workerRole, []string{"block index"}, []string{docs.BlockIndexLease, docs.MovedPostsLease}},
	jobObjectNodes:                    {"object nodes", workerRole, []string{"object nodes"}, []string{docs.ObjectNodesLease}},
	jobRefsFormsReconciliation:        {"refs forms reconciliation", workerRole, []string{"refs forms"}, []string{docs.RefsFormsLease}},
	jobTextLinksCopy:                  {"text links copy", workerRole, nil, nil},
	jobTextEditionsCopy:               {"text editions copy", workerRole, nil, nil},
	jobIssueAskRepair:                 {"issue ask repair", workerRole, []string{"issue ask repair"}, []string{"issue-ask-repair"}},
	jobGitHubReadsCopy:                {"GitHub reads copy", workerRole, nil, nil},
	jobWebhookRedelivery:              {"webhook redelivery sweep", workerRole, []string{"webhook redelivery"}, []string{"webhook-redelivery"}},
	jobCIReconcile:                    {"CI reconcile", workerRole, []string{"CI reconcile"}, []string{cireconcile.Lease}},
	jobCIVerify:                       {"CI verify", workerRole, []string{"CI verify"}, []string{cireconcile.VerifyLease}},
	jobKeptCounts:                     {"kept backlink counts", workerRole, nil, nil},
	jobTableSizes:                     {"table sizes", workerRole, nil, nil},
	jobAccessLosses:                   {"access losses", workerRole, nil, nil},
	jobMergeStateReads:                {"merge-state reads", workerRole, nil, []string{mergeStateHold}},
	jobMergeWindowReconcile:           {"merge window reconcile", workerRole, []string{"merge window reconcile", "merge window GitHub readiness repair", "merge window GitHub readiness sweep"}, []string{"merge-window-reconcile", "merge-window-github-readiness-repair", "merge-window-github-readiness-sweep"}},
	jobMergeWindow:                    {"merge window", workerRole, []string{"merge window"}, []string{"merge-window"}},
	jobMergeBot:                       {"merge bot", workerRole, nil, nil},
	jobMergeGroupCancel:               {"merge-group cancel", workerRole, nil, nil},
	jobArchitectureImport:             {"architecture import", workerRole, nil, nil},
	jobDeliveryReconcile:              {"delivery reconcile", workerRole, []string{"delivery reconcile"}, []string{"delivery-reconcile", delivery.PullReplayLease}},
	jobDeployFanOut:                   {"deploy fan-out", workerRole, nil, nil},
	jobPushSender:                     {"push sender", workerRole, push.LeaseCallers(), push.Duties()},
	jobDeliveryIntakes:                {"delivery intakes", workerRole, delivery.IntakeLeaseCallers(), delivery.IntakeDuties()},
	jobLegionIntake:                   {"Legion state intake", workerRole, legion.LeaseCallers(), legion.Duties()},
	jobSearchCoverageReport:           {"search coverage report", workerRole, []string{"search coverage report"}, []string{embedqueue.ReportLease}},
	jobSearchUpkeep:                   {"search upkeep", workerRole, upkeep.LeaseCallers(), []string{upkeep.HoldName}},
	jobSearchUpkeepRecount:            {"search upkeep recount", workerRole, nil, nil},
	jobSuggestionOutcomeSweep:         {"suggestion outcome sweep", workerRole, nil, nil},
	jobCheckStates:                    {"check states settler", workerRole, []string{"check states"}, []string{"check-states:"}},
	jobMaintenanceSweep:               {"maintenance sweep", workerRole, []string{"maintenance sweep"}, []string{"suggestion-outcomes"}},
	jobDeliveryResume:                 {"delivery resume", workerRole, []string{"delivery resume"}, []string{conversations.DeliveryResumeLease}},
	jobRegistryPrune:                  {"registry prune", workerRole, []string{"process registry prune"}, []string{"server-processes"}},
	jobEventStoreMigrations:           {"event store migrations", workerRole, nil, nil},
	jobBootRepairs:                    {"boot repairs", workerRole, []string{"boot repairs"}, oneShotBootRepairLeases()},
	jobCIIntake:                       {"CI intake", workerRole, delivery.CIIntakeLeaseCallers(), delivery.CIIntakeDuties()},
	jobChangePlanner:                  {"change planner", apiRole, nil, nil},
	jobTesterWaitNotices:              {"tester wait notices", workerRole, nil, nil},
||||||| f9254d1281db75fc7a68718569b4eb9b6cb87b37
	jobListenerHub:                    {"listener hub", roles.All, nil, nil},
	jobRoomSync:                       {"room sync", roles.All, nil, nil},
	jobSchemaInstaller:                {"schema installer", roles.All, nil, nil},
	jobStartupAnnouncer:               {"startup announcer", roles.All, nil, nil},
	jobPprof:                          {"pprof", roles.All, nil, nil},
	jobNATSStreamPresence:             {"NATS stream presence", roles.All, nil, nil},
	jobNATSAccess:                     {"NATS access", workerRole, nil, nil},
	jobGitHubCallReceipts:             {"GitHub call receipts", roles.All, nil, nil},
	jobCallerShares:                   {"caller shares", roles.All, nil, nil},
	jobCommitStamps:                   {"commit stamps", roles.All, nil, nil},
	jobGitHubRatePublisher:            {"GitHub rate publisher", roles.All, nil, nil},
	jobPrivateProjects:                {"private projects", roles.All, nil, nil},
	jobDatabaseSampler:                {"database sampler", roles.All, nil, nil},
	jobSignIn:                         {"sign-in discovery", apiRole, nil, nil},
	jobServiceTokens:                  {"service token discovery", apiRole, nil, nil},
	jobGitHubSnippetEvictions:         {"GitHub snippet evictions", apiRole, nil, nil},
	jobCommentListWarm:                {"comment list warm-up", apiRole, nil, nil},
	jobEmbedderKeepWarm:               {"embedder keep-warm", apiRole, nil, nil},
	jobSocketAccessRefresh:            {"socket access refresh", apiRole, nil, nil},
	jobRecipientsCatchUp:              {"recipients' catch-up", apiRole, nil, nil},
	jobSchemaAdmission:                {"schema admission", roomsRole, nil, nil},
	jobGitHubRateReading:              {"GitHub rate reading", apiRole | workerRole, nil, nil},
	jobEventWakes:                     {"event wakes", roles.All, nil, nil},
	jobHorizonObserver:                {"event horizon observer", apiRole | workerRole, nil, nil},
	jobKeywordFill:                    {"keyword fill", workerRole, textversions.LeaseCallers(), []string{textversions.HoldName}},
	jobOutboxPublisher:                {"outbox publisher", workerRole, nil, []string{"dispatch-outbox"}},
	jobEmbeddingQueue:                 {"embedding queue", workerRole, embedqueue.LeaseCallers(), []string{embedqueue.HoldName}},
	jobKeyFill:                        {"key fill", workerRole, []string{"key fill"}, []string{"key-fill"}},
	jobSessionTuples:                  {"session tuples", workerRole, nil, nil},
	jobMeaningVectorsFill:             {"meaning vectors fill", workerRole, []string{"meaning vectors fill"}, []string{"meaning-vectors-fill"}},
	jobMeaningVectorIndexBuild:        {"meaning vector index build", workerRole, nil, nil},
	jobMeaningVectorPrewarm:           {"meaning vector prewarm", workerRole, nil, nil},
	jobSearchItemsWorker:              {"search items worker", workerRole, nil, []string{"search-items-worker"}},
	jobFileTextExtractor:              {"file text extractor", workerRole, nil, nil},
	jobSearchCounts:                   {"search counts", workerRole, []string{"search counts"}, []string{search.BM25CountsFillLease, search.SearchWordCountsFillLease}},
	jobAnchorArtifactSpellingFill:     {"anchor artifact spelling fill", workerRole, []string{"anchor artifact spelling fill"}, []string{"anchor-artifact-spelling-fill"}},
	jobSearchIndexBuild:               {"search index build", workerRole, nil, nil},
	jobIndexRetirement:                {"index retirement", workerRole, nil, nil},
	jobOwedIndexBuild:                 {"owed index build", workerRole, nil, nil},
	jobIndexBuildOverdueCheck:         {"index build overdue check", roles.All, nil, nil},
	jobSearchIndexCompaction:          {"search index compaction", workerRole, nil, []string{"search-index-compaction", "search-index-compaction-end"}},
	jobSearchIndexWriteOut:            {"search index write-out", workerRole, nil, []string{"search-index-write-out"}},
	jobSearchPagesWarm:                {"search pages warm-up", workerRole, nil, []string{"search-pages-warm"}},
	jobSearchIndexReport:              {"search index report", workerRole, nil, nil},
	jobMergeWindowJournalPrune:        {"merge window journal prune", workerRole, nil, nil},
	jobSettlementResumption:           {"settlement resumption", workerRole, []string{"settlement resumption"}, []string{"settlement-resumption"}},
	jobTermStatisticsRefresh:          {"term statistics refresh", workerRole, []string{"search term statistics"}, []string{"search-term-stats"}},
	jobSearchItemLengths:              {"search item lengths", workerRole, nil, []string{"search-item-lengths"}},
	jobTaskProgressReconciliation:     {"task progress reconciliation", workerRole, nil, nil},
	jobReferenceExcerptReconciliation: {"reference excerpt reconciliation", workerRole, []string{"reference excerpts"}, []string{docs.ReferenceExcerptLease}},
	jobCompactionSweep:                {"compaction sweep", workerRole, []string{"document compaction"}, []string{"document-compaction"}},
	jobDisplayTreeFill:                {"display tree fill", workerRole, []string{"text tree fill"}, []string{"text-tree-fill"}},
	jobVersionPass:                    {"version pass", workerRole, nil, nil},
	jobGraphCopy:                      {"graph copy", workerRole, nil, nil},
	jobVersionWords:                   {"version words", workerRole, nil, []string{"version-words:"}},
	jobHNSWFreeze:                     {"HNSW freeze", workerRole, []string{"HNSW freeze"}, []string{hnswfreeze.Lease}},
	jobEditNotices:                    {"edit notices", workerRole, []string{"edit notices"}, []string{"edit-notices"}},
	jobBlockIndexReconciliation:       {"block index reconciliation", workerRole, []string{"block index"}, []string{docs.BlockIndexLease, docs.MovedPostsLease}},
	jobObjectNodes:                    {"object nodes", workerRole, []string{"object nodes"}, []string{docs.ObjectNodesLease}},
	jobRefsFormsReconciliation:        {"refs forms reconciliation", workerRole, []string{"refs forms"}, []string{docs.RefsFormsLease}},
	jobTextLinksCopy:                  {"text links copy", workerRole, nil, nil},
	jobTextEditionsCopy:               {"text editions copy", workerRole, nil, nil},
	jobIssueAskRepair:                 {"issue ask repair", workerRole, []string{"issue ask repair"}, []string{"issue-ask-repair"}},
	jobGitHubReadsCopy:                {"GitHub reads copy", workerRole, nil, nil},
	jobWebhookRedelivery:              {"webhook redelivery sweep", workerRole, []string{"webhook redelivery"}, []string{"webhook-redelivery"}},
	jobCIReconcile:                    {"CI reconcile", workerRole, []string{"CI reconcile"}, []string{cireconcile.Lease}},
	jobCIVerify:                       {"CI verify", workerRole, []string{"CI verify"}, []string{cireconcile.VerifyLease}},
	jobKeptCounts:                     {"kept backlink counts", workerRole, nil, nil},
	jobTableSizes:                     {"table sizes", workerRole, nil, nil},
	jobAccessLosses:                   {"access losses", workerRole, nil, nil},
	jobMergeStateReads:                {"merge-state reads", workerRole, nil, []string{mergeStateHold}},
	jobMergeWindowReconcile:           {"merge window reconcile", workerRole, []string{"merge window reconcile", "merge window GitHub readiness repair", "merge window GitHub readiness sweep"}, []string{"merge-window-reconcile", "merge-window-github-readiness-repair", "merge-window-github-readiness-sweep"}},
	jobMergeWindow:                    {"merge window", workerRole, []string{"merge window"}, []string{"merge-window"}},
	jobMergeBot:                       {"merge bot", workerRole, nil, nil},
	jobMergeGroupCancel:               {"merge-group cancel", workerRole, nil, nil},
	jobArchitectureImport:             {"architecture import", workerRole, nil, nil},
	jobDeliveryReconcile:              {"delivery reconcile", workerRole, []string{"delivery reconcile"}, []string{"delivery-reconcile", delivery.PullReplayLease}},
	jobDeployFanOut:                   {"deploy fan-out", workerRole, nil, nil},
	jobPushSender:                     {"push sender", workerRole, push.LeaseCallers(), push.Duties()},
	jobDeliveryIntakes:                {"delivery intakes", workerRole, delivery.IntakeLeaseCallers(), delivery.IntakeDuties()},
	jobLegionIntake:                   {"Legion state intake", workerRole, legion.LeaseCallers(), legion.Duties()},
	jobSearchCoverageReport:           {"search coverage report", workerRole, []string{"search coverage report"}, []string{embedqueue.ReportLease}},
	jobSearchUpkeep:                   {"search upkeep", workerRole, upkeep.LeaseCallers(), []string{upkeep.HoldName}},
	jobSearchUpkeepRecount:            {"search upkeep recount", workerRole, nil, nil},
	jobSuggestionOutcomeSweep:         {"suggestion outcome sweep", workerRole, nil, nil},
	jobCheckStates:                    {"check states settler", workerRole, []string{"check states"}, []string{"check-states:"}},
	jobMaintenanceSweep:               {"maintenance sweep", workerRole, []string{"maintenance sweep"}, []string{"suggestion-outcomes"}},
	jobDeliveryResume:                 {"delivery resume", workerRole, []string{"delivery resume"}, []string{conversations.DeliveryResumeLease}},
	jobRegistryPrune:                  {"registry prune", workerRole, []string{"process registry prune"}, []string{"server-processes"}},
	jobEventStoreMigrations:           {"event store migrations", workerRole, nil, nil},
	jobBootRepairs:                    {"boot repairs", workerRole, []string{"boot repairs"}, oneShotBootRepairLeases()},
	jobCIIntake:                       {"CI intake", workerRole, delivery.CIIntakeLeaseCallers(), delivery.CIIntakeDuties()},
	jobChangePlanner:                  {"change planner", apiRole, nil, nil},
	jobTesterWaitNotices:              {"tester wait notices", workerRole, nil, nil},
=======
	jobListenerHub:                {"listener hub", roles.All, nil, nil},
	jobRoomSync:                   {"room sync", roles.All, nil, nil},
	jobSchemaInstaller:            {"schema installer", roles.All, nil, nil},
	jobStartupAnnouncer:           {"startup announcer", roles.All, nil, nil},
	jobPprof:                      {"pprof", roles.All, nil, nil},
	jobNATSStreamPresence:         {"NATS stream presence", roles.All, nil, nil},
	jobNATSAccess:                 {"NATS access", workerRole, nil, nil},
	jobGitHubCallReceipts:         {"GitHub call receipts", roles.All, nil, nil},
	jobCallerShares:               {"caller shares", roles.All, nil, nil},
	jobCommitStamps:               {"commit stamps", roles.All, nil, nil},
	jobGitHubRatePublisher:        {"GitHub rate publisher", roles.All, nil, nil},
	jobPrivateProjects:            {"private projects", roles.All, nil, nil},
	jobDatabaseSampler:            {"database sampler", roles.All, nil, nil},
	jobSignIn:                     {"sign-in discovery", apiRole, nil, nil},
	jobServiceTokens:              {"service token discovery", apiRole, nil, nil},
	jobGitHubSnippetEvictions:     {"GitHub snippet evictions", apiRole, nil, nil},
	jobCommentListWarm:            {"comment list warm-up", apiRole, nil, nil},
	jobEmbedderKeepWarm:           {"embedder keep-warm", apiRole, nil, nil},
	jobSocketAccessRefresh:        {"socket access refresh", apiRole, nil, nil},
	jobRecipientsCatchUp:          {"recipients' catch-up", apiRole, nil, nil},
	jobSchemaAdmission:            {"schema admission", roomsRole, nil, nil},
	jobGitHubRateReading:          {"GitHub rate reading", apiRole | workerRole, nil, nil},
	jobEventWakes:                 {"event wakes", roles.All, nil, nil},
	jobHorizonObserver:            {"event horizon observer", apiRole | workerRole, nil, nil},
	jobKeywordFill:                {"keyword fill", workerRole, textversions.LeaseCallers(), []string{textversions.HoldName}},
	jobOutboxPublisher:            {"outbox publisher", workerRole, nil, []string{"dispatch-outbox"}},
	jobEmbeddingQueue:             {"embedding queue", workerRole, embedqueue.LeaseCallers(), []string{embedqueue.HoldName}},
	jobKeyFill:                    {"key fill", workerRole, []string{"key fill"}, []string{"key-fill"}},
	jobSessionTuples:              {"session tuples", workerRole, nil, nil},
	jobMeaningVectorsFill:         {"meaning vectors fill", workerRole, []string{"meaning vectors fill"}, []string{"meaning-vectors-fill"}},
	jobMeaningVectorIndexBuild:    {"meaning vector index build", workerRole, nil, nil},
	jobMeaningVectorPrewarm:       {"meaning vector prewarm", workerRole, nil, nil},
	jobSearchItemsWorker:          {"search items worker", workerRole, nil, []string{"search-items-worker"}},
	jobFileTextExtractor:          {"file text extractor", workerRole, nil, nil},
	jobSearchCounts:               {"search counts", workerRole, []string{"search counts"}, []string{search.BM25CountsFillLease, search.SearchWordCountsFillLease}},
	jobAnchorArtifactSpellingFill: {"anchor artifact spelling fill", workerRole, []string{"anchor artifact spelling fill"}, []string{"anchor-artifact-spelling-fill"}},
	jobSearchIndexBuild:           {"search index build", workerRole, nil, nil},
	jobIndexRetirement:            {"index retirement", workerRole, nil, nil},
	jobOwedIndexBuild:             {"owed index build", workerRole, nil, nil},
	jobIndexBuildOverdueCheck:     {"index build overdue check", roles.All, nil, nil},
	jobSearchIndexCompaction:      {"search index compaction", workerRole, nil, []string{"search-index-compaction", "search-index-compaction-end"}},
	jobSearchIndexWriteOut:        {"search index write-out", workerRole, nil, []string{"search-index-write-out"}},
	jobSearchPagesWarm:            {"search pages warm-up", workerRole, nil, []string{"search-pages-warm"}},
	jobSearchIndexReport:          {"search index report", workerRole, nil, nil},
	jobMergeWindowJournalPrune:    {"merge window journal prune", workerRole, nil, nil},
	jobSettlementResumption:       {"settlement resumption", workerRole, []string{"settlement resumption"}, []string{"settlement-resumption"}},
	jobTermStatisticsRefresh:      {"term statistics refresh", workerRole, []string{"search term statistics"}, []string{"search-term-stats"}},
	jobSearchItemLengths:          {"search item lengths", workerRole, nil, []string{"search-item-lengths"}},
	jobTaskProgressReconciliation: {"task progress reconciliation", workerRole, nil, nil},
	jobCompactionSweep:            {"compaction sweep", workerRole, []string{"document compaction"}, []string{"document-compaction"}},
	jobDisplayTreeFill:            {"display tree fill", workerRole, []string{"text tree fill"}, []string{"text-tree-fill"}},
	jobVersionPass:                {"version pass", workerRole, nil, nil},
	jobGraphCopy:                  {"graph copy", workerRole, nil, nil},
	jobVersionWords:               {"version words", workerRole, nil, []string{"version-words:"}},
	jobHNSWFreeze:                 {"HNSW freeze", workerRole, []string{"HNSW freeze"}, []string{hnswfreeze.Lease}},
	jobEditNotices:                {"edit notices", workerRole, []string{"edit notices"}, []string{"edit-notices"}},
	jobBlockIndexReconciliation:   {"block index reconciliation", workerRole, []string{"block index"}, []string{docs.BlockIndexLease, docs.MovedPostsLease}},
	jobObjectNodes:                {"object nodes", workerRole, []string{"object nodes"}, []string{docs.ObjectNodesLease}},
	jobRefsFormsReconciliation:    {"refs forms reconciliation", workerRole, []string{"refs forms"}, []string{docs.RefsFormsLease}},
	jobTextLinksCopy:              {"text links copy", workerRole, nil, nil},
	jobTextEditionsCopy:           {"text editions copy", workerRole, nil, nil},
	jobIssueAskRepair:             {"issue ask repair", workerRole, []string{"issue ask repair"}, []string{"issue-ask-repair"}},
	jobGitHubReadsCopy:            {"GitHub reads copy", workerRole, nil, nil},
	jobWebhookRedelivery:          {"webhook redelivery sweep", workerRole, []string{"webhook redelivery"}, []string{"webhook-redelivery"}},
	jobCIReconcile:                {"CI reconcile", workerRole, []string{"CI reconcile"}, []string{cireconcile.Lease}},
	jobCIVerify:                   {"CI verify", workerRole, []string{"CI verify"}, []string{cireconcile.VerifyLease}},
	jobKeptCounts:                 {"kept backlink counts", workerRole, nil, nil},
	jobTableSizes:                 {"table sizes", workerRole, nil, nil},
	jobAccessLosses:               {"access losses", workerRole, nil, nil},
	jobMergeStateReads:            {"merge-state reads", workerRole, nil, []string{mergeStateHold}},
	jobMergeWindowReconcile:       {"merge window reconcile", workerRole, []string{"merge window reconcile", "merge window GitHub readiness repair", "merge window GitHub readiness sweep"}, []string{"merge-window-reconcile", "merge-window-github-readiness-repair", "merge-window-github-readiness-sweep"}},
	jobMergeWindow:                {"merge window", workerRole, []string{"merge window"}, []string{"merge-window"}},
	jobMergeBot:                   {"merge bot", workerRole, nil, nil},
	jobMergeGroupCancel:           {"merge-group cancel", workerRole, nil, nil},
	jobArchitectureImport:         {"architecture import", workerRole, nil, nil},
	jobDeliveryReconcile:          {"delivery reconcile", workerRole, []string{"delivery reconcile"}, []string{"delivery-reconcile", delivery.PullReplayLease}},
	jobDeployFanOut:               {"deploy fan-out", workerRole, nil, nil},
	jobPushSender:                 {"push sender", workerRole, push.LeaseCallers(), push.Duties()},
	jobDeliveryIntakes:            {"delivery intakes", workerRole, delivery.IntakeLeaseCallers(), delivery.IntakeDuties()},
	jobLegionIntake:               {"Legion state intake", workerRole, legion.LeaseCallers(), legion.Duties()},
	jobSearchCoverageReport:       {"search coverage report", workerRole, []string{"search coverage report"}, []string{embedqueue.ReportLease}},
	jobSearchUpkeep:               {"search upkeep", workerRole, upkeep.LeaseCallers(), []string{upkeep.HoldName}},
	jobSearchUpkeepRecount:        {"search upkeep recount", workerRole, nil, nil},
	jobSuggestionOutcomeSweep:     {"suggestion outcome sweep", workerRole, nil, nil},
	jobCheckStates:                {"check states settler", workerRole, []string{"check states"}, []string{"check-states:"}},
	jobMaintenanceSweep:           {"maintenance sweep", workerRole, []string{"maintenance sweep"}, []string{"suggestion-outcomes"}},
	jobDeliveryResume:             {"delivery resume", workerRole, []string{"delivery resume"}, []string{conversations.DeliveryResumeLease}},
	jobRegistryPrune:              {"registry prune", workerRole, []string{"process registry prune"}, []string{"server-processes"}},
	jobEventStoreMigrations:       {"event store migrations", workerRole, nil, nil},
	jobBootRepairs:                {"boot repairs", workerRole, []string{"boot repairs"}, oneShotBootRepairLeases()},
	jobCIIntake:                   {"CI intake", workerRole, delivery.CIIntakeLeaseCallers(), delivery.CIIntakeDuties()},
	jobChangePlanner:              {"change planner", apiRole, nil, nil},
	jobTesterWaitNotices:          {"tester wait notices", workerRole, nil, nil},
>>>>>>> abac30f31911fe080cf79f8e00c72be0b2c83342
}

func leaseCallersOf(set roles.Set) []string {
	callers := make([]string, 0, store.LeaseCallersFor(set))
	for _, job := range jobs {
		if set&job.roles != 0 {
			callers = append(callers, job.callers...)
		}
	}
	return callers
}

type bootLeases struct {
	jobs            [len(jobs)]*store.LeasePool
	keywordFill     *store.RawLeasePool
	embeddingQueue  *store.RawLeasePool
	upkeep          *store.RawLeasePool
	pushSender      *store.RawLeasePool
	deliveryIntakes delivery.IntakeLeases
	legionIntake    delivery.DurableLeases
	ciIntake        delivery.DurableLeases
}

func reserveBootLeases(set roles.Set, callers *store.LeaseCallers) (bootLeases, error) {
	var leases bootLeases
	var err error
	for id, job := range jobs {
		if set&job.roles == 0 || len(job.callers) == 0 {
			continue
		}
		switch jobID(id) {
		case jobKeywordFill:
			leases.keywordFill, err = callers.ForAll(job.callers...)
		case jobEmbeddingQueue:
			leases.embeddingQueue, err = callers.ForAll(job.callers...)
		case jobSearchUpkeep:
			leases.upkeep, err = callers.ForAll(job.callers...)
		case jobPushSender:
			leases.pushSender, err = callers.ForAll(job.callers...)
		case jobDeliveryIntakes:
			leases.deliveryIntakes, err = delivery.ReserveIntakeLeases(callers)
		case jobLegionIntake:
			leases.legionIntake, err = legion.ReserveLeases(callers)
		case jobCIIntake:
			leases.ciIntake, err = delivery.ReserveCIIntakeLeases(callers)
		default:
			for _, name := range job.callers {
				if leases.jobs[id], err = callers.For(name); err != nil {
					break
				}
			}
		}
		if err != nil {
			return bootLeases{}, fmt.Errorf("reserve lease callers for %s: %w", job.name, err)
		}
	}
	return leases, nil
}

type jobRunner struct {
	roles   roles.Set
	started []string
}

func (r *jobRunner) allows(id jobID) bool {
	if id < 0 || int(id) >= len(jobs) || jobs[id].name == "" {
		panic(fmt.Sprintf("dispatch: unknown job %d", id))
	}
	return r.roles&jobs[id].roles != 0
}

func (r *jobRunner) recordJob(id jobID) bool {
	if !r.allows(id) {
		return false
	}
	r.started = append(r.started, jobs[id].name)
	return true
}

func (r *jobRunner) startJob(id jobID, fn func()) {
	if r.recordJob(id) {
		go fn()
	}
}

func (r *jobRunner) startTrackedJob(id jobID, fn func()) <-chan struct{} {
	if !r.allows(id) {
		return nil
	}
	done := make(chan struct{})
	r.startJob(id, func() {
		defer close(done)
		fn()
	})
	return done
}

func waitForJob(done <-chan struct{}) {
	if done != nil {
		<-done
	}
}

func logProcessRoles(ctx context.Context, boot bootConfig, callers int, process string) {
	var attrs [14]slog.Attr
	fields := append(attrs[:0], slog.String("roles", boot.Roles.String()))
	defaults := store.DefaultPoolSizes(boot.Roles)
	pools := defaults.Settings()
	for i, override := range boot.PoolSizes.Settings() {
		size := *override.Size
		if size == nil {
			size = *pools[i].Size
		}
		if size != nil {
			fields = append(fields, slog.Int(override.LogKey, *size))
		}
	}
	requests, system := store.SharedPartsFor(boot.Roles, boot.PoolSizes)
	fields = append(fields,
		slog.Int("shared_requests", requests),
		slog.Int("shared_system", system),
		slog.Int("connections", store.ConnectionsFor(boot.Roles, boot.PoolSizes)),
		slog.Int("lease_callers", callers),
		slog.String("process", process),
	)
	slog.LogAttrs(ctx, slog.LevelInfo, accesslog.RolesMessage, fields...)
}
