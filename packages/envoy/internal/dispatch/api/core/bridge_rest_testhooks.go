//go:build testhooks

package core

import (
	"encoding/json"
	"net/http"

	pgx "github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"time"
)

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var BeginSearchTermRefreshForTest = beginSearchTermRefresh

const BroadcastResolveTimeoutForTest = broadcastResolveTimeout

var CallsOfForTest = CallsOf

const CheckWhenAfterMergeForTest = CheckWhenAfterMerge

const CheckWhenDefaultBranchForTest = CheckWhenDefaultBranch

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

var DuplicateNamesAnotherIssueForTest = duplicateNamesAnotherIssue

var ChildEventIssueKeyPatternForTest = childEventIssueKeyPattern

var DuplicateTitleKeysForTest = duplicateTitleKeys

var ErrJSONTooLargeForTest = ErrJSONTooLarge

var ErrSearchTimedOutForTest = ErrSearchTimedOut

var ErrTransactionPastBoundForTest = ErrTransactionPastBound

var EventPageForTest = EventPage

var GitHubCommitRefForTest = gitHubCommitRef

type GoingRouteMutationForTest = GoingRouteMutation

func HeadCIRecordsReadErrForTest(v *HeadCIRecords) error { return v.ReadErr }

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

func MessageEventForTest[T any](message model.Message, kind model.EventPayload[T], actor model.Actor, payload T) model.Event {
	return MessageEvent(message, kind, actor, payload)
}

var MessageReplyChainsQueryForTest = messageReplyChainsQuery

var MessageReplyPreviewForTest = MessageReplyPreview

type MessageReplyThreadForTest = MessageReplyThread

var MessageReplyThreadPayloadForTest = MessageReplyThread.Payload

var MissingRowV1ForTest = MissingRowV1

const NearCopyNotMadeFailedForTest = NearCopyNotMadeFailed

var NearCopyNotMadeReasonForTest = nearCopyNotMadeReason

var NearCopyScoreTermsForTest = nearCopyScoreTerms

func NewListAnswerKeyForTest(f ListAnswerKeyFieldsForTest) *ListAnswerKey {
	return &ListAnswerKey{Etag: f.Etag, owner: f.Owner, route: f.Route}
}

func NewOpenApprovalRequestForTest(f OpenApprovalRequestFieldsForTest) *OpenApprovalRequest {
	return &OpenApprovalRequest{author: f.Author, id: f.Id, waitingOn: f.WaitingOn}
}

const NoRequirementsGapForTest = NoRequirementsGap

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

const ProjectDocumentReferencesSQLForTest = projectDocumentReferencesSQL

type ProjectResolverForTest = ProjectResolver

var ProofStoreFaultForTest = proofStoreFault

var QueueOwnAgentReplyRootLockForTest = queueOwnAgentReplyRootLock

var ReadHeadCIRecordsForTest = ReadHeadCIRecords

var ReadJSONBodyForTest = ReadJSONBody

type ReasoningEndForTest = ReasoningEnd

var RefPrefixAmbiguousRefusalForTest = RefPrefixAmbiguousRefusal

var RelatedRecordRetryableForTest = relatedRecordRetryable

const ReplyChainQueryForTest = ReplyChainQuery

var RequestSessionForTest = RequestSession

var ReviewerActorForTest = ReviewerActor

var RouteRowPolicyForTest = RouteRow.policy

var RuleAtCallOfForTest = RuleAtCallOf

func RuleCallerViewerForTest(v *RuleCaller) model.Viewer { return v.Viewer }

func RuleStepDecodedForTest(v *RuleStep) *V2Request { return v.Decoded }

func RuleStepPathForTest(v *RuleStep) PathValues { return v.Path }

var ScanOpenApprovalRequestsForTest = scanOpenApprovalRequests

const ScopeProjectInBodyForTest = ScopeProjectInBodyForAPI

var SearchFailedForTest = SearchFailed

const SearchTermRefreshStatementTimeoutForTest = searchTermRefreshStatementTimeout

const ServerTransactionBoundForTest = ServerTransactionBound

var SocketRouteForTest = SocketRoute

type StatusChangeRefusalForTest = StatusChangeRefusal

type TestHookCallForTest = TestHookCall

var TestHookFanoutHeardForTest = (*TestHookFanout).heard

var TestHookFanoutUnansweredForTest = (*TestHookFanout).unanswered

type TestHookPartsForTest = TestHookParts

const TestHookTimeoutForTest = testHookTimeout

type TestHookWaitForTest = TestHookWait

const TestHooksChannelForTest = TestHooksChannel

type TransactionBoundKeyForTest = TransactionBoundKey

var UnaddressedForTest = Unaddressed

var UnreadDirectRepliesCTEForTest = UnreadDirectRepliesCTE("")

var UnreadDirectRepliesCTEOfForTest = UnreadDirectRepliesCTE

var V2BodyArmForTest = V2BodyArm

func V2BodyForTest[T any](r *http.Request) T { return V2Body[T](r) }

func V2RequestBodyReadForTest(v *V2Request) bool { return v.BodyRead }

func V2RequestMembersForTest(v *V2Request) map[string]json.RawMessage { return v.Members }

var V2UploadForTest = v2Upload

var ArtifactKindForTest = artifactKind

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const DefinitionClaimWaitForTest = definitionClaimWait

var ErrSweepCutoffForTest = ErrSweepCutoff

var OwnTimeErrorForTest = func(err error) error { return ownTimeError{err} }

const SettleSentSideQuestionSQLForTest = settleSentSideQuestionSQL

const SettleUnsentSideQuestionSetForTest = SettleUnsentSideQuestionSet

type SettlementTxFieldsForTest struct {
	Tx     pgx.Tx
	Cutoff SweepCutoff
}

func SideQuestionClaimAtForTest(v *SideQuestionClaim) *time.Time { return &v.at }

type SideQuestionClaimForTest = SideQuestionClaim

func SideQuestionClaimIdForTest(v *SideQuestionClaim) string { return v.id }

func SideQuestionClaimQuestionForTest(v *SideQuestionClaim) string { return v.question }

func SideQuestionClaimWriterForTest(v *SideQuestionClaim) string { return v.writer }

const SweepCutOffLineForTest = sweepCutOffLine

var SweepPassErrorForTest = SweepPassError

var WithSweepCutoffForTest = WithSweepCutoff
