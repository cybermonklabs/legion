//go:build testhooks

package core

import (
	"encoding/json"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ApproveOnlyRequestForTest = approveOnlyRequest

const AskOwnerForTransitionQueryForTest = askOwnerForTransitionQuery

var BeginSearchTermRefreshForTest = beginSearchTermRefresh

const BodyUploadForTest = BodyUploadForAPI

const BroadcastResolveTimeoutForTest = broadcastResolveTimeout

var CallsOfForTest = CallsOf

const CheckWhenAfterMergeForTest = CheckWhenAfterMerge

const CheckWhenDefaultBranchForTest = CheckWhenDefaultBranch

type CliBindingForTest = cliBinding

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

const DuplicateTitleKeyPatternForTest = duplicateTitleKeyPattern

var ErrJSONTooLargeForTest = ErrJSONTooLarge

var ErrSearchTimedOutForTest = ErrSearchTimedOut

var ErrTransactionPastBoundForTest = ErrTransactionPastBound

var EventPageForTest = EventPage

var GitHubCommitRefForTest = gitHubCommitRef

func HeadCIRecordsReadErrForTest(v *HeadCIRecords) error { return v.ReadErr }

var InboxCountRowWaitsOnForTest = InboxCountRow.WaitsOn

var IsUniqueViolationForTest = IsUniqueViolation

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

func PutChangesNothingForTest[T any](sent, current T, setter PutSetter, caller string) bool {
	return PutChangesNothing[T](sent, current, setter, caller)
}

type PutSetterForTest = PutSetter

var QueueLocalSettingForTest = QueueLocalSetting

var QueueOwnAgentReplyRootLockForTest = queueOwnAgentReplyRootLock

var ReadHeadCIRecordsForTest = ReadHeadCIRecords

var ReadJSONBodyForTest = ReadJSONBody

var ReadOnlyCredentialForTest = readOnlyCredential

var ReaderArtifactAsksQueryOpenForTest = readerArtifactAsksQueryOpen

type ReasoningEndForTest = ReasoningEnd

var RefPrefixAmbiguousRefusalForTest = RefPrefixAmbiguousRefusal

var RelatedRecordRetryableForTest = relatedRecordRetryable

func RelaySubscriptionWakeForTest(v *RelaySubscription) func() { return v.Wake }

var RequestSessionForTest = RequestSession

var ReviewerActorForTest = ReviewerActor

var RouteRowPolicyForTest = RouteRow.policy

var ScanOpenApprovalRequestsForTest = scanOpenApprovalRequests

var ScopedMessageReplyChainsQueryForTest = scopedMessageReplyChainsQuery

var SearchFailedForTest = SearchFailed

const SearchTermRefreshStatementTimeoutForTest = searchTermRefreshStatementTimeout

const ServerTransactionBoundForTest = ServerTransactionBound

var SetByForTest = SetBy

var SocketRouteForTest = SocketRoute

type StatusChangeRefusalForTest = StatusChangeRefusal

type TestHookCallForTest = TestHookCall

var TestHookFanoutHeardForTest = (*TestHookFanout).heard

var TestHookFanoutUnansweredForTest = (*TestHookFanout).unanswered

type TestHookPartsForTest = TestHookParts

const TestHookTimeoutForTest = testHookTimeout

type TestHookWaitForTest = TestHookWait

const TestHooksChannelForTest = TestHooksChannel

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
