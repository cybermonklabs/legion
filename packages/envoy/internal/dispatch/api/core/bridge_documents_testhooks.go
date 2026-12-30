//go:build testhooks

package core

import (
	"encoding/json"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of documents alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AgentArtifactByNameOrSlugSQLForTest = agentArtifactByNameOrSlugSQL

const AgentArtifactSlugTakenSQLForTest = agentArtifactSlugTakenSQL

var AgentOwnerKeyForTest = agentOwnerKey

const AgentOwnsFilesOnlyForTest = agentOwnsFilesOnly

var ApiRouteKeyedForTest = ApiRoute.Keyed

var ApplyApprovePolicyForTest = ApplyApprovePolicy

type ApproveRouteFieldsForTest struct {
	ApprovalsOnly bool
	State         string
	V1            string
}

type ApproveRouteForTest = approveRoute

const ApprovedCheckHistorySQLForTest = ApprovedCheckHistorySQL

var ArtifactDeletedErrorForTest = ArtifactDeletedError

type ArtifactTargetForTest = ArtifactTarget

func ArtifactUploadInputSuppliedForTest(v *artifactUploadInput) *model.Actor { return v.Supplied }

var ArtifactUploadMediaTypeForTest = ArtifactUploadMediaType

var BlockDigestsAtTheCutStatementForTest = blockDigestsAtTheCutStatement

func BlockPlacementAmbiguousForTest(v *blockPlacement) bool { return v.ambiguous }

type BlockPlacementForTest = blockPlacement

func BlockPlacementPrefixForTest(v *blockPlacement) string { return v.prefix }

func BlockPlacementUnplacedForTest(v *blockPlacement) bool { return v.unplaced }

var BlockTextContentForTest = blockTextContent

var BodyTypesForTest = BodyTypes

var CheckTextsAtTheCutStatementForTest = checkTextsAtTheCutStatement

type CommentEventThreadForTest = CommentEventThread

var ContainerIndexPlaceForTest = (*containerIndex).place

var ContainerPlacementsForTest = containerPlacements

var ContainerPrefixForTest = containerPrefix

func DecodeTriStateForTest[T any](raw json.RawMessage, null func() *T, parse func(json.RawMessage) (*T, error)) (*T, bool, error) {
	return DecodeTriState[T](raw, null, parse)
}

var DeletedForForTest = DeletedFor

var DocumentsNearestForTest = documentsNearest

type EditLostErrorForTest = EditLostError

var FallbackMarkedVersionsSQLForTest = fallbackMarkedVersionsSQL

type GraphNodeReadForTest = GraphNodeRead

var HeldRequestKeyStateForTest = HeldRequestKey.State

var IsArtifactNotFoundForTest = IsArtifactNotFound

const IssueStatusReadForTest = issueStatusRead

const KeyAnsweredForTest = KeyAnswered

const KeyedBodyMaxForTest = keyedBodyMax

var LineStartForTest = lineStart

const MaxArtifactBlobSizeForTest = maxArtifactBlobSize

func NewApproveRouteForTest(f ApproveRouteFieldsForTest) *approveRoute {
	return &approveRoute{approvalsOnly: f.ApprovalsOnly, state: f.State, v1: f.V1}
}

var NewContainerIndexForTest = newContainerIndex

type OutsideSchemaTextForTest = OutsideSchemaText

var ParseIssueAssigneeForTest = parseIssueAssignee

var ParseIssueComponentsForTest = parseIssueComponents

var ParseIssueParentForTest = parseIssueParent

const PlacementWorkMaxForTest = placementWorkMax

func PremortemFirstSliceForTest(v *Premortem) string { return v.FirstSlice }

func PremortemRiskNumberForTest(v *PremortemRisk) int { return v.Number }

func PremortemVerdictForTest(v *Premortem) string { return v.Verdict }

func PremortemWorldClassForTest(v *Premortem) string { return v.WorldClass }

var RangedPrefixForTest = rangedPrefix

var RelatedExcludedOwnersForTest = relatedExcludedOwners

const RelatedFusedSQLForTest = relatedFusedSQL

var RelatedKeywordLegsForTest = relatedKeywordLegs

var RelatedTermWeightsForTest = relatedTermWeights

var SearchKindsExclusionForTest = SearchKinds.exclusion

var SearchMeaningArmsForTest = searchMeaningArms

const SearchMeaningSimilarityForTest = searchMeaningSimilarity

var SearchPresentTextsForTest = searchPresentTexts

var ShapedCommentShapeForTest = (*ShapedComment).Shape

type SuccessorForTest = Successor

type SuggestionSourceForTest = suggestionSource

const TextRefusalMarkForTest = TextRefusalMark

const UnguardedFileReplacementMessageForTest = unguardedFileReplacementMessage

var VersionAnswerTypeForTest = versionAnswerType

var WithoutPrefixForTest = withoutPrefix

var WriteAmbiguousIDForTest = writeAmbiguousID

// What the tests of documents alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ApprovalAskOptionsForTest = ApprovalAskOptions

var ApprovalQuestionForTest = ApprovalQuestion

const MaxApprovalVersionForTest = MaxApprovalVersion

var ParseAnswerPreconditionForTest = parseAnswerPrecondition
