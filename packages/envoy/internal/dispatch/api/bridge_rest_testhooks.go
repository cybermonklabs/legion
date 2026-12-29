//go:build testhooks

package api

import (
	"encoding/json"
	"net/http"
	"time"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func AnswerHoldingsIdsForTest(v *answerHoldings) []string { return v.ids }

var AnswerHoldingsOfForTest = answerHoldingsOf

func AnswerHoldingsVersionDocumentsForTest(v *answerHoldings) []string { return v.versionDocuments }

func AnswerHoldingsVersionNumbersForTest(v *answerHoldings) []int64 { return v.versionNumbers }

var ApproveOnlyRequestForTest = approveOnlyRequest

const AskOwnerForTransitionQueryForTest = askOwnerForTransitionQuery

var AskThreadPageQueryOpenForTest = askThreadPageQueryOpen

var BeginSearchTermRefreshForTest = beginSearchTermRefresh

var BeginSuggestionPageForTest = beginSuggestionPage

type BodyKindForTest = bodyKind

const BodyUploadForTest = bodyUpload

var BoundIssueReadAtCutForTest = boundIssueReadAtCut

var BoundedTransactionForTest = boundedTransaction

const BroadcastResolveTimeoutForTest = broadcastResolveTimeout

var CallsOfForTest = callsOf

type CheckResultRecordedForTest = checkResultRecorded

const CheckWhenAfterMergeForTest = checkWhenAfterMerge

const CheckWhenDefaultBranchForTest = checkWhenDefaultBranch

type CliBindingForTest = cliBinding

var CommentThreadPageQueryForTest = commentThreadPageQuery

var CommitUnderBoundForTest = commitUnderBound

func CommitUnknownErrorErrForTest(v *commitUnknownError) error { return v.err }

type CommitUnknownErrorForTest = commitUnknownError

type CompressingWriterForTest = compressingWriter

var ConversationVisibilityForTest = conversationVisibility

type CreatedProjectForTest = createdProject

type DashboardBuildsForTest = dashboardBuilds

type DataCheckForTest = dataCheck

var DecodedV2ForTest = decodedV2

const DefinitionAgentAnsweredForTest = definitionAgentAnswered

const DefinitionAgentUnansweredForTest = definitionAgentUnanswered

type DefinitionAnswerReadForTest = definitionAnswerRead

const DefinitionClaimWaitForTest = definitionClaimWait

const DefinitionDefinedForTest = definitionDefined

const DelegationResolveForTest = delegationResolve

var DeleteUnlistedRecipientsForTest = deleteUnlistedRecipients

type DrainedBodyFieldsForTest struct {
	Ended bool
}

type DrainingWriterFieldsForTest struct {
	ResponseWriter http.ResponseWriter
	Body           *drainedBody
}

var DuplicateNamesAnotherIssueForTest = duplicateNamesAnotherIssue

const DuplicateTitleKeyPatternForTest = duplicateTitleKeyPattern

var EncodeOpenAPISpecForTest = encodeOpenAPISpec

var ErrJSONTooLargeForTest = errJSONTooLarge

var ErrSearchTimedOutForTest = errSearchTimedOut

var ErrSweepCutoffForTest = errSweepCutoff

var ErrTransactionPastBoundForTest = errTransactionPastBound

const EventFeedRouteForTest = eventFeedRoute

var EventPageForTest = eventPage

const EverySuggestionForTest = everySuggestion

var GitHubCommitRefForTest = gitHubCommitRef

func HandlerRefusalCodeForTest(v *handlerRefusal) string { return v.code }

type HistoryColumnsFieldsForTest struct {
	ActRecorded string
	At          string
	Issue       string
	Project     string
	TokenName   string
}

var HistoryFiltersWhereForTest = historyFilters.where

var InboxCountRowWaitsOnForTest = inboxCountRow.waitsOn

const IndexRetirementDeferredLineForTest = indexRetirementDeferredLine

const IndexRetirementFailedLineForTest = indexRetirementFailedLine

const IndexRetirementHeldLineForTest = indexRetirementHeldLine

const IndexesRetiredLineForTest = indexesRetiredLine

var IsUniqueViolationForTest = isUniqueViolation

const IssueReadAtCutStatementTimeoutForTest = issueReadAtCutStatementTimeout

var LimitToTransactionBoundForTest = limitToTransactionBound

var ListAnswerCacheKeepForTest = (*listAnswerCache).keep

const ListAnswerEntryBytesForTest = listAnswerEntryBytes

func ListAnswerKeyEtagForTest(v *listAnswerKey) string { return v.etag }

type ListAnswerKeyFieldsForTest struct {
	Etag  string
	Owner string
	Route string
}

func ListAnswerKeyOwnerForTest(v *listAnswerKey) *string { return &v.owner }

func ListAnswerKeyRouteForTest(v *listAnswerKey) string { return v.route }

var ListIssueRootMessagesQueryForTest = listIssueRootMessagesQuery

const ListenerNotConfiguredTextForTest = listenerNotConfiguredText

var LockCommentAttemptTxForTest = lockCommentAttemptTx

var LockDeliveredMessageForTest = lockDeliveredMessage

var LockExternalIssueCreationForTest = lockExternalIssueCreation

var LockInboxAgentRootsForTest = lockInboxAgentRoots

var LockInboxAgentThreadsForTest = lockInboxAgentThreads

var LockInboxThreadsForTest = lockInboxThreads

var LockMessageAttemptTxForTest = lockMessageAttemptTx

var LockProvenSessionsSharedForTest = lockProvenSessionsShared

var LockReplyParentMessageForTest = lockReplyParentMessage

var LockSessionMovesForTest = lockSessionMoves

var LockSpecTermsForTest = lockSpecTerms

var LockWithdrawnMessagesForTest = lockWithdrawnMessages

const MarksBesideTheInboxForTest = marksBesideTheInbox

var MessageEventForTest = messageEvent

const MessageReplyChainsQueryForTest = messageReplyChainsQuery

var MessageReplyPreviewForTest = messageReplyPreview

type MessageReplyThreadForTest = messageReplyThread

var MessageReplyThreadPayloadForTest = messageReplyThread.payload

var MessageThreadPageQueryForTest = messageThreadPageQuery

var MissingRowV1ForTest = missingRowV1

var MyAnswerItemColumnsForTest = myAnswerItemColumns

const NearCopyNotMadeFailedForTest = nearCopyNotMadeFailed

var NearCopyNotMadeReasonForTest = nearCopyNotMadeReason

var NearCopyScoreTermsForTest = nearCopyScoreTerms

func NewDrainedBodyForTest(f DrainedBodyFieldsForTest) *drainedBody {
	return &drainedBody{ended: f.Ended}
}

func NewDrainingWriterForTest(f DrainingWriterFieldsForTest) *drainingWriter {
	return &drainingWriter{ResponseWriter: f.ResponseWriter, body: f.Body}
}

func NewHistoryColumnsForTest(f HistoryColumnsFieldsForTest) *historyColumns {
	return &historyColumns{actRecorded: f.ActRecorded, at: f.At, issue: f.Issue, project: f.Project, tokenName: f.TokenName}
}

func NewListAnswerKeyForTest(f ListAnswerKeyFieldsForTest) *listAnswerKey {
	return &listAnswerKey{etag: f.Etag, owner: f.Owner, route: f.Route}
}

func NewOpenApprovalRequestForTest(f OpenApprovalRequestFieldsForTest) *openApprovalRequest {
	return &openApprovalRequest{author: f.Author, id: f.Id, waitingOn: f.WaitingOn}
}

func NewPendingMessageDeliveryForTest(f PendingMessageDeliveryFieldsForTest) *pendingMessageDelivery {
	return &pendingMessageDelivery{resolved: f.Resolved}
}

func NewPreparedPullBasisForTest(f PreparedPullBasisFieldsForTest) *preparedPullBasis {
	return &preparedPullBasis{heads: f.Heads}
}

func NewPreparedPullObservationForTest(f PreparedPullObservationFieldsForTest) *preparedPullObservation {
	return &preparedPullObservation{preparedPull: f.PreparedPull}
}

func NewSendOutcomeForTest(f SendOutcomeFieldsForTest) *sendOutcome {
	return &sendOutcome{envelopeID: f.EnvelopeID, queued: f.Queued}
}

func NewSettlementTxForTest(f SettlementTxFieldsForTest) *settlementTx {
	return &settlementTx{Tx: f.Tx, cutoff: f.Cutoff}
}

func NewSuccessorWriterForTest(f SuccessorWriterFieldsForTest) *successorWriter {
	return &successorWriter{ResponseWriter: f.ResponseWriter, linked: f.Linked}
}

func NewThreadPageForTest(f ThreadPageFieldsForTest) *threadPage {
	return &threadPage{limit: f.Limit}
}

const NoRequirementsGapForTest = noRequirementsGap

var NoSetterRecordedForTest = noSetterRecorded

var OpenAPIDocumentForForTest = openAPIDocumentFor

var OpenApprovalAsksAtCutStatementForTest = openApprovalAsksAtCutStatement

var OpenApprovalAsksStatementForTest = openApprovalAsksStatement

func OpenApprovalRequestDocumentsForTest(v *openApprovalRequest) *[]model.AskApprovalDocument {
	return &v.documents
}

func OpenApprovalRequestDocumentsUnknownForTest(v *openApprovalRequest) bool {
	return v.documentsUnknown
}

type OpenApprovalRequestFieldsForTest struct {
	Author    model.Actor
	Id        string
	WaitingOn string
}

type OpenApprovalRequestForTest = openApprovalRequest

func OpenApprovalRequestIdForTest(v *openApprovalRequest) string { return v.id }

func OpenApprovalRequestWaitingOnForTest(v *openApprovalRequest) string { return v.waitingOn }

var ParseEventListOptionsForTest = parseEventListOptions

var ParseHistoryFiltersForTest = parseHistoryFilters

type PendingMessageDeliveryFieldsForTest struct {
	Resolved ResolvedMention
}

type PersonMarksLockForTest = personMarksLock

var PreparedPullBasisConflictsWithRecordedForTest = preparedPullBasis.conflictsWithRecorded

type PreparedPullBasisFieldsForTest struct {
	Heads []delivery.AttributedHead
}

type PreparedPullCheckInputForTest = preparedPullCheckInput

var PreparedPullCheckInputValidateForTest = preparedPullCheckInput.validate

var PreparedPullCommitForTest = preparedPullCommit

type PreparedPullObservationFieldsForTest struct {
	PreparedPull preparedPull
}

func PreparedPullObservationPreparedPullForTest(v *preparedPullObservation) preparedPull {
	return v.preparedPull
}

func PreparedPullObservationUpdatedAtForTest(v *preparedPullObservation) time.Time {
	return v.updatedAt
}

const ProjectDocumentReferencesSQLForTest = projectDocumentReferencesSQL

var PushWaitingIDsForTest = pushWaitingIDs

func PutChangesNothingForTest[T any](sent, current T, setter putSetter, caller string) bool {
	return putChangesNothing[T](sent, current, setter, caller)
}

type PutSetterForTest = putSetter

func QueryKeyUnknownErrorDeclaredForTest(v *queryKeyUnknownError) []string { return v.declared }

type QueryKeyUnknownErrorForTest = queryKeyUnknownError

func QueryKeyUnknownErrorKeyForTest(v *queryKeyUnknownError) string { return v.key }

var QueueLocalSettingForTest = queueLocalSetting

var QueueOwnAgentReplyRootLockForTest = queueOwnAgentReplyRootLock

var ReadJSONBodyForTest = readJSONBody

var ReadOnlyCredentialForTest = readOnlyCredential

var ReadPreparedOpenPullForTest = readPreparedOpenPull

var ReaderArtifactAsksQueryOpenForTest = readerArtifactAsksQueryOpen

type ReasoningEndForTest = reasoningEnd

var ReceiptErrorForTest = receiptError

var RefPrefixAmbiguousRefusalForTest = refPrefixAmbiguousRefusal

var RelatedRecordRetryableForTest = relatedRecordRetryable

func RelaySubscriptionWakeForTest(v *relaySubscription) func() { return v.wake }

type RequestPartForTest = requestPart

var RequestSessionForTest = requestSession

var ReviewerActorForTest = reviewerActor

var RouteFromPolicyForTest = routeFromPolicy

var RouteRowPolicyForTest = routeRow.policy

var RunIndexRetirementOnForTest = runIndexRetirementOn

var ScanOpenApprovalRequestsForTest = scanOpenApprovalRequests

var ScopedMessageReplyChainsQueryForTest = scopedMessageReplyChainsQuery

var SearchFailedForTest = searchFailed

const SearchTermRefreshStatementTimeoutForTest = searchTermRefreshStatementTimeout

type SendOutcomeFieldsForTest struct {
	EnvelopeID *string
	Queued     bool
}

var ServerAsOfGateForTest = (*server).asOfGate

var ServerAskRewriteRefusalForTest = (*server).askRewriteRefusal

var ServerBearerSessionActorForTest = (*server).bearerSessionActor

var ServerCallerPrincipalForTest = (*server).callerPrincipal

func ServerCallerProjectFuncForTest(v *server) func(r *http.Request) (string, bool, error) {
	return v.callerProject
}

func ServerCallerSessionFuncForTest(v *server) func(r *http.Request) (string, bool, error) {
	return v.callerSession
}

var ServerClaimSideQuestionForTest = (*server).claimSideQuestion

var ServerCollectMyAnswersForTest = (*server).collectMyAnswers

var ServerGateApproveOnlyAskAnswerForTest = (*server).gateApproveOnlyAskAnswer

var ServerGateApproveOnlyStatesForTest = (*server).gateApproveOnlyStates

var ServerGateCredentialCreationStatesForTest = (*server).gateCredentialCreationStates

var ServerGateDelegatedWriteForTest = (*server).gateDelegatedWrite

var ServerGoingGrantOfForTest = (*server).goingGrantOf

var ServerHandlerRefusalOfForTest = (*server).handlerRefusalOf

var ServerHoldToSightForTest = (*server).holdToSight

var ServerIssueEventBasisForTest = (*server).issueEventBasis

var ServerKeyLeaseForTest = (*server).keyLease

var ServerModelAidRecordForTest = (*server).modelAidRecord

var ServerPutAskSnoozeForTest = (*server).putAskSnooze

var ServerQueueForUnknownSessionForTest = (*server).queueForUnknownSession

var ServerReadIssuePartsForTest = (*server).readIssueParts

var ServerRefuseKeyedForTest = (*server).refuseKeyed

var ServerRefusePersonPodDecisionForTest = (*server).refusePersonPodDecision

var ServerRefuseStatusChangeKeyForTest = (*server).refuseStatusChangeKey

var ServerRefusesSessionOtherThanProvedForTest = (*server).refusesSessionOtherThanProved

var ServerResumeDefinitionForTest = (*server).resumeDefinition

var ServerResumeSideQuestionForTest = (*server).resumeSideQuestion

var ServerSettleLapsedSideQuestionsForTest = (*server).settleLapsedSideQuestions

var ServerSettleSideQuestionForTest = (*server).settleSideQuestion

func ServerSignInRequiredFuncForTest(v *server) func(r *http.Request) (string, bool, error) {
	return v.signInRequired
}

var ServerStatusChangeKeyedRouteForTest = (*server).statusChangeKeyedRoute

const ServerTransactionBoundForTest = serverTransactionBound

var ServerWithDocumentWriterForTest = (*server).withDocumentWriter

var ServerWithinProjectScopeForTest = (*server).withinProjectScope

var ServerWithinReviewLimitForTest = (*server).withinReviewLimit

var ServerWriteBrokerLookupErrorForTest = (*server).writeBrokerLookupError

var ServerWriteIDPrefixErrorForTest = (*server).writeIDPrefixError

var ServerWriteRoundTripForTest = (*server).writeRoundTrip

var ServerWriteStatusChangeRefusalForTest = (*server).writeStatusChangeRefusal

var ServerWriteTextRefusalForTest = (*server).writeTextRefusal

var ServerWriteV2DecodeErrorForTest = (*server).writeV2DecodeError

var SetByForTest = setBy

const SettleSentSideQuestionSQLForTest = settleSentSideQuestionSQL

const SettleUnsentSideQuestionSetForTest = settleUnsentSideQuestionSet

var SettlementBoundHitForTest = settlementBoundHit

var SettlementTxBeforeForTest = (*settlementTx).before

type SettlementTxFieldsForTest struct {
	Tx     pgx.Tx
	Cutoff sweepCutoff
}

func SideQuestionClaimAtForTest(v *sideQuestionClaim) *time.Time { return &v.at }

type SideQuestionClaimForTest = sideQuestionClaim

func SideQuestionClaimIdForTest(v *sideQuestionClaim) string { return v.id }

func SideQuestionClaimQuestionForTest(v *sideQuestionClaim) string { return v.question }

func SideQuestionClaimWriterForTest(v *sideQuestionClaim) string { return v.writer }

const SideQuestionPollForTest = sideQuestionPoll

var SocketRouteForTest = socketRoute

type StoreAttributeReadForTest = storeAttributeRead

type SuccessorWriterFieldsForTest struct {
	ResponseWriter http.ResponseWriter
	Linked         bool
}

const SuggestionPageStatementTimeoutForTest = suggestionPageStatementTimeout

var SuggestionRulesForTest = suggestionRules

var SweepPassErrorForTest = sweepPassError

type TaggingWriterForTest = taggingWriter

var TestHookRoutesForTest = testHookRoutes

type ThreadPageFieldsForTest struct {
	Limit int
}

type TransactionBoundKeyForTest = transactionBoundKey

type TypedWriterForTest = typedWriter

var UnaddressedForTest = unaddressed

const UnreadDirectRepliesCTEForTest = unreadDirectRepliesCTE

var V2BodyArmForTest = v2BodyArm

func V2BodyForTest[T any](r *http.Request) T { return v2Body[T](r) }

var V2DecoderReadBodyForTest = (*v2Decoder).readBody

func V2RequestBodyReadForTest(v *v2Request) bool { return v.bodyRead }

func V2RequestMembersForTest(v *v2Request) map[string]json.RawMessage { return v.members }

var V2UploadForTest = v2Upload

var ValidateCLIMetadataForTest = validateCLIMetadata

var WithSweepCutoffForTest = withSweepCutoff
