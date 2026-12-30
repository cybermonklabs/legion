//go:build testhooks

package core

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ArtifactKindForTest = artifactKind

const AskOwnerForTransitionQueryForTest = askOwnerForTransitionQuery

var BeginSearchTermRefreshForTest = beginSearchTermRefresh

const BroadcastResolveTimeoutForTest = broadcastResolveTimeout

var CallsOfForTest = CallsOf

const CheckWhenAfterMergeForTest = CheckWhenAfterMerge

const CheckWhenDefaultBranchForTest = CheckWhenDefaultBranch

var ChildEventIssueKeyPatternForTest = childEventIssueKeyPattern

var ChooseGoingRouteForTest = ChooseGoingRoute

type CliBindingForTest = CliBinding

var CommandUUIDForTest = CommandUUID

var CommentThreadPageQueryForTest = commentThreadPageQuery

func CommitUnknownErrorErrForTest(v *CommitUnknownError) error { return v.Err }

type CommitUnknownErrorForTest = CommitUnknownError

type DataCheckForTest = dataCheck

var DecodedV2ForTest = DecodedV2

const DefinitionAgentAnsweredForTest = DefinitionAgentAnswered

const DefinitionAgentUnansweredForTest = definitionAgentUnanswered

const DefinitionDefinedForTest = DefinitionDefined

const DelegationResolveForTest = DelegationResolveForAPI

type DisplaySchemaKeyForTest = DisplaySchemaKey

type DisplaySchemaStateFieldsForTest struct {
	Pinned bool
	Schema pmdoc.Schema
}

var DuplicateNamesAnotherIssueForTest = duplicateNamesAnotherIssue

var DuplicateTitleKeysForTest = duplicateTitleKeys

var ErrJSONTooLargeForTest = ErrJSONTooLarge

var ErrSearchTimedOutForTest = ErrSearchTimedOut

var ErrTransactionPastBoundForTest = ErrTransactionPastBound

var EventPageForTest = EventPage

type FootnoteParseKeyFieldsForTest struct {
	Ranged bool
	Schema pmdoc.Schema
	Sum    [32]byte
}

type FootnoteParseKeyForTest = footnoteParseKey

func FootnoteParseKeySumForTest(v *footnoteParseKey) [32]byte { return v.sum }

var FootnoteParsesForTest = footnoteParses

var FramesWithAnswerTreeForTest = framesWithAnswerTree

var GitHubCommitRefForTest = gitHubCommitRef

var InboxCountRowWaitsOnForTest = InboxCountRow.WaitsOn

var IsUniqueViolationForTest = IsUniqueViolation

type JudgedRouteForTest = judgedRoute

func JudgedRouteJudgeForTest(v *judgedRoute) CapabilityJudge { return v.Judge }

var LensAddressForTest = LensAddress

var LensKindNamedForTest = LensKindNamed

var LimitToTransactionBoundForTest = limitToTransactionBound

var ListAnswerCacheKeepForTest = (*ListAnswerCache).keep

const ListAnswerEntryBytesForTest = listAnswerEntryBytes

func ListAnswerKeyEtagForTest(v *ListAnswerKey) string { return v.Etag }

type ListAnswerKeyFieldsForTest struct {
	Etag  string
	Owner string
	Route string
}

func ListAnswerKeyOwnerForTest(v *ListAnswerKey) *string { return &v.owner }

func ListAnswerKeyRouteForTest(v *ListAnswerKey) string { return v.route }

var LockExternalIssueCreationForTest = lockExternalIssueCreation

var LockProvenSessionsSharedForTest = lockProvenSessionsShared

var LockSpecTermsForTest = lockSpecTerms

const MarksBesideTheInboxForTest = MarksBesideTheInbox

const MessageReplyChainsQueryForTest = messageReplyChainsQuery

var MissingRowV1ForTest = MissingRowV1

const NearCopyNotMadeFailedForTest = NearCopyNotMadeFailed

var NearCopyNotMadeReasonForTest = nearCopyNotMadeReason

var NearCopyScoreTermsForTest = nearCopyScoreTerms

func NewDisplaySchemaStateForTest(f DisplaySchemaStateFieldsForTest) *DisplaySchemaState {
	return &DisplaySchemaState{Pinned: f.Pinned, Schema: f.Schema}
}

func NewFootnoteParseKeyForTest(f FootnoteParseKeyFieldsForTest) *footnoteParseKey {
	return &footnoteParseKey{ranged: f.Ranged, schema: f.Schema, sum: f.Sum}
}

func NewListAnswerKeyForTest(f ListAnswerKeyFieldsForTest) *ListAnswerKey {
	return &ListAnswerKey{Etag: f.Etag, owner: f.Owner, route: f.Route}
}

func NewOpenApprovalRequestForTest(f OpenApprovalRequestFieldsForTest) *OpenApprovalRequest {
	return &OpenApprovalRequest{author: f.Author, id: f.Id, waitingOn: f.WaitingOn}
}

func NewThreadPageForTest(f ThreadPageFieldsForTest) *ThreadPage {
	return &ThreadPage{limit: f.Limit}
}

const NoRequirementsGapForTest = NoRequirementsGap

var NoSetterRecordedForTest = NoSetterRecorded

var OneFileOfEachKindForTest = oneFileOfEachKind

var OpenApprovalAsksAtCutStatementForTest = openApprovalAsksAtCutStatement

var OpenApprovalAsksStatementForTest = openApprovalAsksStatement

func OpenApprovalRequestDocumentsForTest(v *OpenApprovalRequest) *[]model.AskApprovalDocument {
	return &v.documents
}

func OpenApprovalRequestDocumentsUnknownForTest(v *OpenApprovalRequest) bool {
	return v.documentsUnknown
}

type OpenApprovalRequestFieldsForTest struct {
	Author    model.Actor
	Id        string
	WaitingOn string
}

type OpenApprovalRequestForTest = OpenApprovalRequest

func OpenApprovalRequestIdForTest(v *OpenApprovalRequest) string { return v.id }

func OpenApprovalRequestWaitingOnForTest(v *OpenApprovalRequest) string { return v.waitingOn }

var ParseEventListOptionsForTest = ParseEventListOptions

type PersonMarksLockForTest = personMarksLock

func PrepareDisplayResponseForTest[T any](ctx context.Context, work func(context.Context, pmdoc.Schema) (T, error)) (T, pmdoc.Schema, error) {
	return PrepareDisplayResponse[T](ctx, work)
}

const ProjectDocumentReferencesSQLForTest = projectDocumentReferencesSQL

type ProjectResolverForTest = ProjectResolver

func PutChangesNothingForTest[T any](sent, current T, setter PutSetter, caller string) bool {
	return PutChangesNothing[T](sent, current, setter, caller)
}

type PutSetterForTest = PutSetter

var QueueLocalSettingForTest = QueueLocalSetting

var QueueOwnAgentReplyRootLockForTest = queueOwnAgentReplyRootLock

var ReadJSONBodyForTest = ReadJSONBody

var ReaderArtifactAsksQueryOpenForTest = readerArtifactAsksQueryOpen

type ReasoningEndForTest = ReasoningEnd

var RefPrefixAmbiguousRefusalForTest = RefPrefixAmbiguousRefusal

var RelatedRecordRetryableForTest = relatedRecordRetryable

func RelaySubscriptionWakeForTest(v *RelaySubscription) func() { return v.Wake }

var RequestSessionForTest = RequestSession

var ReviewerActorForTest = ReviewerActor

var RouteRowPolicyForTest = RouteRow.policy

var RuleAtCallOfForTest = RuleAtCallOf

func RuleCallerViewerForTest(v *RuleCaller) model.Viewer { return v.Viewer }

func RuleStepDecodedForTest(v *RuleStep) *V2Request { return v.Decoded }

func RuleStepPathForTest(v *RuleStep) PathValues { return v.Path }

var ScanOpenApprovalRequestsForTest = scanOpenApprovalRequests

const ScopeProjectInBodyForTest = ScopeProjectInBodyForAPI

var ScopedMessageReplyChainsQueryForTest = scopedMessageReplyChainsQuery

var SearchFailedForTest = SearchFailed

const SearchTermRefreshStatementTimeoutForTest = searchTermRefreshStatementTimeout

const ServerTransactionBoundForTest = ServerTransactionBound

var SetByForTest = SetBy

var SocketRouteForTest = SocketRoute

type ThreadPageFieldsForTest struct {
	Limit int
}

type TransactionBoundKeyForTest = TransactionBoundKey

var UnaddressedForTest = Unaddressed

const UnreadDirectRepliesCTEForTest = UnreadDirectRepliesCTE

var V2BodyArmForTest = V2BodyArm

func V2BodyForTest[T any](r *http.Request) T { return V2Body[T](r) }

func V2QueryForTest[T any](r *http.Request) T { return V2Query[T](r) }

func V2RequestBodyReadForTest(v *V2Request) bool { return v.BodyRead }

func V2RequestMembersForTest(v *V2Request) map[string]json.RawMessage { return v.Members }

var V2UploadForTest = v2Upload
