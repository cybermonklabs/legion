//go:build testhooks

package api

import (
	"encoding/json"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of documents alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AgentArtifactByNameOrSlugSQLForTest = agentArtifactByNameOrSlugSQL

const AgentArtifactSlugTakenSQLForTest = agentArtifactSlugTakenSQL

const AgentArtifactsListMaxForTest = agentArtifactsListMax

var AgentOwnerKeyForTest = agentOwnerKey

const AgentOwnsFilesOnlyForTest = agentOwnsFilesOnly

var ApiRouteKeyedForTest = apiRoute.keyed

var ApplyApprovePolicyForTest = applyApprovePolicy

var ApprovalAskOptionsForTest = approvalAskOptions

var ApprovalQuestionForTest = approvalQuestion

type ApproveRouteFieldsForTest struct {
	ApprovalsOnly bool
	State         string
	V1            string
}

type ApproveRouteForTest = approveRoute

const ApprovedCheckHistorySQLForTest = approvedCheckHistorySQL

const ApprovedCheckIndexSQLForTest = approvedCheckIndexSQL

type ArtifactBlockChangeForTest = artifactBlockChange

var ArtifactDeletedErrorForTest = artifactDeletedError

type ArtifactTargetForTest = artifactTarget

func ArtifactUploadInputSuppliedForTest(v *artifactUploadInput) *model.Actor { return v.supplied }

var ArtifactUploadMediaTypeForTest = artifactUploadMediaType

type AskRepairHookAnswerForTest = askRepairHookAnswer

type AskRewriteInputForTest = askRewriteInput

var BlockDigestsAtTheCutStatementForTest = blockDigestsAtTheCutStatement

func BlockPlacementAmbiguousForTest(v *blockPlacement) bool { return v.ambiguous }

type BlockPlacementForTest = blockPlacement

func BlockPlacementPrefixForTest(v *blockPlacement) string { return v.prefix }

func BlockPlacementUnplacedForTest(v *blockPlacement) bool { return v.unplaced }

var BlockTextContentForTest = blockTextContent

const BodyDrainLimitForTest = bodyDrainLimit

var BodyTypesForTest = bodyTypes

const ChangeChangedForTest = changeChanged

var CheckTextsAtTheCutStatementForTest = checkTextsAtTheCutStatement

type CommentEventThreadForTest = commentEventThread

var CompareVersionsForTest = compareVersions

var ContainerIndexPlaceForTest = (*containerIndex).place

var ContainerPlacementsForTest = containerPlacements

var ContainerPrefixForTest = containerPrefix

func CutVersionBlocksForTest(v *cutVersion) []cutBlock { return v.blocks }

func DecodeTriStateForTest[T any](raw json.RawMessage, null func() *T, parse func(json.RawMessage) (*T, error)) (*T, bool, error) {
	return decodeTriState[T](raw, null, parse)
}

var DeletedForForTest = deletedFor

const DocumentRepairsMetricForTest = documentRepairsMetric

var DocumentsNearestForTest = documentsNearest

type EditLostErrorForTest = editLostError

var ErrSocketNotAdmittedForTest = errSocketNotAdmitted

var FallbackMarkedVersionsSQLForTest = fallbackMarkedVersionsSQL

var FileObjectOpenerForTest = fileObjectOpener

var GoingItemTextQueryForTest = goingItemTextQuery

type GraphNodeReadForTest = graphNodeRead

var HeldRequestKeyStateForTest = heldRequestKey.state

func IndexedCheckApprovalCandidateForTest(v *indexedCheck) int { return v.approvalCandidate }

var IsArtifactNotFoundForTest = isArtifactNotFound

const IssueAskRepairCandidatesForTest = issueAskRepairCandidates

const IssueStatusReadForTest = issueStatusRead

var JudgeSuggestionPageForTest = judgeSuggestionPage

var JudgeSuggestionPageInTransactionForTest = judgeSuggestionPageInTransaction

const KeyAnsweredForTest = keyAnswered

const KeyedBodyMaxForTest = keyedBodyMax

var LineStartForTest = lineStart

var MarkRequestKeyCommittedForTest = markRequestKeyCommitted

const MaxApprovalVersionForTest = maxApprovalVersion

const MaxArtifactBlobSizeForTest = maxArtifactBlobSize

func NewApproveRouteForTest(f ApproveRouteFieldsForTest) *approveRoute {
	return &approveRoute{approvalsOnly: f.ApprovalsOnly, state: f.State, v1: f.V1}
}

var NewContainerIndexForTest = newContainerIndex

type OutsideSchemaTextForTest = outsideSchemaText

var ParseAnswerPreconditionForTest = parseAnswerPrecondition

var ParseIssueComponentsForTest = parseIssueComponents

var ParseIssueParentForTest = parseIssueParent

const PlacementWorkMaxForTest = placementWorkMax

func PremortemFirstSliceForTest(v *premortem) string { return v.firstSlice }

func PremortemRiskNumberForTest(v *premortemRisk) int { return v.number }

func PremortemVerdictForTest(v *premortem) string { return v.verdict }

func PremortemWorldClassForTest(v *premortem) string { return v.worldClass }

var RangedPrefixForTest = rangedPrefix

var ReadArtifactMultipartHeaderForTest = readArtifactMultipartHeader

var ReadCutVersionForTest = readCutVersion

const ReadSuggestionPageForTest = readSuggestionPage

var RelatedExcludedOwnersForTest = relatedExcludedOwners

const RelatedFusedSQLForTest = relatedFusedSQL

var RelatedKeywordLegsForTest = relatedKeywordLegs

const RelatedMeaningExcludingSeenForTest = relatedMeaningExcludingSeen

const RelatedMeaningSeenForTest = relatedMeaningSeen

var RelatedOpenerForTest = relatedOpener

var RepeatedUploadActorForTest = repeatedUploadActor

var SearchKindsExclusionForTest = searchKinds.exclusion

var SearchMeaningArmsForTest = searchMeaningArms

const SearchMeaningSimilarityForTest = searchMeaningSimilarity

var SearchPresentTextsForTest = searchPresentTexts

func ServerBeforeTreeStoreForTest(v *server) *func() { return &v.beforeTreeStore }

var ServerCommentEventPayloadForTest = (*server).commentEventPayload

var ServerDocumentSocketStillResolvesForTest = (*server).documentSocketStillResolves

var ServerFindArtifactByNameOrSlugForTest = (*server).findArtifactByNameOrSlug

var ServerLoadAnchorArtifactForTest = (*server).loadAnchorArtifact

var ServerLoadArtifactAtSlugForTest = (*server).loadArtifactAtSlug

var ServerLoadAskAnchorArtifactForTest = (*server).loadAskAnchorArtifact

var ServerMultipartArtifactUploadForTest = (*server).multipartArtifactUpload

var ServerParseIssueAssigneeForTest = (*server).parseIssueAssignee

var ServerReadHeldRequestKeyForTest = (*server).readHeldRequestKey

var ServerResolveSuggestionProjectForTest = (*server).resolveSuggestionProject

var ServerStoreBodyDisplayTreesForTest = (*server).storeBodyDisplayTrees

var ServerStoreEventDisplayTreesForTest = (*server).storeEventDisplayTrees

var ServerVerificationDocumentOfReadForTest = (*server).verificationDocumentOfRead

var ShapedCommentShapeForTest = (*shapedComment).shape

type SuccessorForTest = successor

var SuggestionOutcomePassForTest = suggestionOutcomePass

func SuggestionScheduleSettleForTest(v *suggestionSchedule) *time.Duration { return &v.settle }

type SuggestionSourceForTest = suggestionSource

var SweepSuggestionOutcomePagesForTest = sweepSuggestionOutcomePages

var TextNotFoundForTest = textNotFound

const TextRefusalMarkForTest = textRefusalMark

const UnguardedFileReplacementMessageForTest = unguardedFileReplacementMessage

var VerificationOfForTest = verificationOf

var VersionAnswerTypeForTest = versionAnswerType

var WithoutPrefixForTest = withoutPrefix

var WriteAmbiguousIDForTest = writeAmbiguousID

type WritePauseStateForTest = writePauseState

var WrittenIDsInForTest = writtenIDsIn

var WrittenIDsNamesForTest = (*writtenIDs).names
