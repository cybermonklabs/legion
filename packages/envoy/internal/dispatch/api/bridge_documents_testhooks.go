//go:build testhooks

package api

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// What the tests of documents alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AgentArtifactsListMaxForTest = agentArtifactsListMax

const ApprovedCheckIndexSQLForTest = approvedCheckIndexSQL

type ArtifactBlockChangeForTest = artifactBlockChange

type AskRepairHookAnswerForTest = askRepairHookAnswer

const BodyDrainLimitForTest = bodyDrainLimit

const ChangeChangedForTest = changeChanged

var CompareVersionsForTest = compareVersions

func CutVersionBlocksForTest(v *cutVersion) []cutBlock { return v.blocks }

const DocumentRepairsMetricForTest = documentRepairsMetric

var ErrSocketNotAdmittedForTest = errSocketNotAdmitted

var FileObjectOpenerForTest = fileObjectOpener

const FileTextBacklogItemWaitForTest = fileTextBacklogItemWait

var FileTextExtractorBacklogForTest = (*fileTextExtractor).backlog

var FileTextExtractorFreshForTest = (*fileTextExtractor).fresh

// kept for one release: file-search-roll-repair
const FileTextRollRetryForTest = fileTextRollRetry

var GoingItemTextQueryForTest = goingItemTextQuery

func IndexedCheckApprovalCandidateForTest(v *indexedCheck) int { return v.approvalCandidate }

var IssueAskRepairCandidatesForTest = issueAskRepairCandidates

var JudgeSuggestionPageInTransactionForTest = judgeSuggestionPageInTransaction

var MarkRequestKeyCommittedForTest = markRequestKeyCommitted

const MaxApprovalVersionForTest = maxApprovalVersion

func NewFileTextExtractorForTest(database *store.Store, commit string, c clock.Clock) *fileTextExtractor {
	return &fileTextExtractor{database: database, commit: commit, clock: c}
}

var ReadArtifactMultipartHeaderForTest = readArtifactMultipartHeader

var ReadCutVersionForTest = readCutVersion

var RefuseLongSummaryForTest = refuseLongSummary

var RepeatedUploadActorForTest = repeatedUploadActor

func ServerMyAnswersSnapshotForTest(v *server, ctx context.Context, read func(store.Tx) error) error {
	return v.askRoutes().Asks.Reads.Snapshot(ctx, read)
}

func ServerBeforeTreeStoreForTest(v *server) *func() { return &v.BeforeTreeStore }

var ServerCommentEventPayloadForTest = (*server).CommentEventPayload

var ServerDocumentSocketStillResolvesForTest = (*server).documentSocketStillResolves

var ServerFindArtifactByNameOrSlugForTest = (*server).FindArtifactByNameOrSlug

var ServerLimitedTokenMessagesForTest = (*server).LimitedTokenMessages

var ServerLoadAnchorArtifactForTest = (*server).LoadAnchorArtifact

var ServerLoadArtifactAtSlugForTest = (*server).LoadArtifactAtSlug

var ServerMultipartArtifactUploadForTest = (*server).MultipartArtifactUpload

var ServerReadHeldRequestKeyForTest = (*server).readHeldRequestKey

var ServerResolveSuggestionProjectForTest = (*server).ResolveSuggestionProject

var ServerStoreBodyDisplayTreesForTest = (*server).StoreBodyDisplayTrees

var ServerStoreEventDisplayTreesForTest = (*server).StoreEventDisplayTrees

var ServerVerificationDocumentOfReadForTest = (*server).VerificationDocumentOfRead

var SuggestionOutcomePassForTest = suggestionOutcomePass

func SuggestionScheduleSettleForTest(v *suggestionSchedule) *time.Duration { return &v.settle }

var SweepSuggestionOutcomePagesForTest = sweepSuggestionOutcomePages

var TextNotFoundForTest = textNotFound

var VerificationOfForTest = verificationOf

type WritePauseStateForTest = writePauseState

var WrittenIDsInForTest = writtenIDsIn

var WrittenIDsNamesForTest = (*writtenIDs).names
