//go:build testhooks

package api

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of documents alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AgentArtifactsListMaxForTest = agentArtifactsListMax

const ApprovedCheckIndexSQLForTest = approvedCheckIndexSQL

type ArtifactBlockChangeForTest = artifactBlockChange

type ArtifactClearForTest struct {
	What, Statement string
	Args            []any
}

func ArtifactRemovalClearsForTest(artifact model.Artifact) []ArtifactClearForTest {
	var clears []ArtifactClearForTest
	for _, clear := range artifactRemovalClears(artifact) {
		clears = append(clears, ArtifactClearForTest{What: clear.what, Statement: clear.statement, Args: clear.args})
	}
	return clears
}

type AskRepairHookAnswerForTest = askRepairHookAnswer

const BodyDrainLimitForTest = bodyDrainLimit

const ChangeChangedForTest = changeChanged

var CompareVersionsForTest = compareVersions

func CutVersionBlocksForTest(v *cutVersion) []cutBlock { return v.blocks }

const DocumentRepairsMetricForTest = documentRepairsMetric

var ErrSocketNotAdmittedForTest = errSocketNotAdmitted

var FileObjectOpenerForTest = fileObjectOpener

var GoingItemTextQueryForTest = goingItemTextQuery

func IndexedCheckApprovalCandidateForTest(v *indexedCheck) int { return v.approvalCandidate }

var IssueAskRepairCandidatesForTest = issueAskRepairCandidates

var JudgeSuggestionPageInTransactionForTest = judgeSuggestionPageInTransaction

var MarkRequestKeyCommittedForTest = markRequestKeyCommitted

const MaxApprovalVersionForTest = maxApprovalVersion

var ReadArtifactMultipartHeaderForTest = readArtifactMultipartHeader

var ReadCutVersionForTest = readCutVersion

var RefuseLongSummaryForTest = refuseLongSummary

var RepeatedUploadActorForTest = repeatedUploadActor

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
