//go:build testhooks

package api

import (
	"context"
	"net/http"
	"time"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func AnswerHoldingsIdsForTest(v *answerHoldings) []string { return v.ids }

var AnswerHoldingsOfForTest = answerHoldingsOf

func AnswerHoldingsVersionDocumentsForTest(v *answerHoldings) []string { return v.versionDocuments }

func AnswerHoldingsVersionNumbersForTest(v *answerHoldings) []int64 { return v.versionNumbers }

var AtCallStepForTest = atCallStep

type AskKitFieldsForTest struct {
	Server *server
}

var BeginSuggestionPageForTest = beginSuggestionPage

type BodyKindForTest = bodyKind

var BoundIssueReadAtCutForTest = boundIssueReadAtCut

var BoundedTransactionForTest = core.BoundedTransaction

type CallerWriterForTest = callerWriter

var CliBindingStepsForTest = cliBindingSteps

var CommandCallOfForTest = commandCallOf

var CommandCallTextForTest = (*commandCall).text

var CommitUnderBoundForTest = commitUnderBound

var CompressAnswersForTest = compressAnswers

type CompressingWriterForTest = compressingWriter

var ConversationVisibilityForTest = conversationVisibility

type CreatedProjectForTest = createdProject

type DashboardBuildsForTest = dashboardBuilds

var DecodeDelegatedBodyForTest = decodeDelegatedBody

type DefinitionAnswerReadForTest = definitionAnswerRead

const DefinitionClaimWaitForTest = definitionClaimWait

const DefaultCredentialCheckForTest = defaultCredentialCheck

const SignInCommitAgeForTest = signInCommitAge

var DeniedStepForTest = deniedStep

var DispatchLinkForTest = dispatchLink

type DrainedBodyFieldsForTest struct {
	Ended bool
}

type DrainingWriterFieldsForTest struct {
	ResponseWriter http.ResponseWriter
	Body           *drainedBody
}

var EncodeOpenAPISpecForTest = encodeOpenAPISpec

var ErrSweepCutoffForTest = errSweepCutoff

const EventFeedRouteForTest = eventFeedRoute

var FindEndUnderIssueForTest = findEndUnderIssue

const GapRouteNotChosenForTest = gapRouteNotChosen

var GraphExcerptBlockTextsForTest = graphExcerptBlockTexts

type GraphExcerptTextsForTest = graphExcerptTexts

func GraphExcerptTextsTimedOutForTest(v *graphExcerptTexts) bool { return v.timedOut }

func HandlerRefusalMessageForTest(v *handlerRefusal) string { return v.message }

const GoingRunCallerCheckForTest = goingRunCallerCheck

const GoingRunStreamIdleForTest = goingRunStreamIdle

const GoingStoppedByPersonForTest = goingStoppedByPerson

const IndexBuildOverdueLineForTest = indexBuildOverdueLine

const IndexRetirementDeferredLineForTest = indexRetirementDeferredLine

const IndexRetirementFailedLineForTest = indexRetirementFailedLine

const IndexRetirementHeldLineForTest = indexRetirementHeldLine

const IndexesRetiredLineForTest = indexesRetiredLine

func InvocationRefusalWriterBodyForTest(v *invocationRefusalWriter) []byte { return v.body }

type InvocationRefusalWriterForTest = invocationRefusalWriter

func InvocationRefusalWriterHoldingForTest(v *invocationRefusalWriter) bool { return v.holding }

const InvocationStateAnsweredForTest = invocationStateAnswered

const InvocationStateCommittedForTest = invocationStateCommitted

const InvocationStateInFlightForTest = invocationStateInFlight

const InvocationStateRecoveredForTest = invocationStateRecovered

const IssueReadAtCutStatementTimeoutForTest = issueReadAtCutStatementTimeout

func LayerJudgementAtCallForTest(v *layerJudgement) *core.RuleAtCall { return v.atCall }

func LayerJudgementMarkedForTest(v *layerJudgement) context.Context { return v.marked }

func LayerJudgementUnreadInHandlerForTest(v *layerJudgement) bool { return v.unreadInHandler }

func LayerJudgementUnreadableForTest(v *layerJudgement) bool { return v.unreadable }

var ListIssueRootMessagesQueryForTest = listIssueRootMessagesQuery

const ListenerNotConfiguredTextForTest = listenerNotConfiguredText

var LiveSocketPathForTest = liveSocketPath

var LockCommentAttemptTxForTest = lockCommentAttemptTx

var LockDeliveredMessageForTest = lockDeliveredMessage

var LockRemovedDocumentForTest = lockRemovedDocument

var LockInboxAgentRootsForTest = lockInboxAgentRoots

var LockInboxAgentThreadsForTest = lockInboxAgentThreads

var LockInboxThreadsForTest = lockInboxThreads

var LockMessageAttemptTxForTest = lockMessageAttemptTx

var LockReplyParentMessageForTest = lockReplyParentMessage

var LockSessionMovesForTest = lockSessionMoves

var LockWithdrawnMessagesForTest = lockWithdrawnMessages

var MessageThreadPageQueryForTest = messageThreadPageQuery

func NewAskKitForTest(f AskKitFieldsForTest) *core.AskKit {
	return &core.AskKit{Server: f.Server.Server}
}

func NewDrainedBodyForTest(f DrainedBodyFieldsForTest) *drainedBody {
	return &drainedBody{ended: f.Ended}
}

func NewDrainingWriterForTest(f DrainingWriterFieldsForTest) *drainingWriter {
	return &drainingWriter{ResponseWriter: f.ResponseWriter, body: f.Body}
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

func NewTestHookFanoutForTest(f TestHookFanoutFieldsForTest) *core.TestHookFanout {
	return &core.TestHookFanout{Lifetime: f.Lifetime, Partial: f.Partial, Server: f.Server.Server, Waiting: f.Waiting}
}

var OpenAPIDocumentForForTest = openAPIDocumentFor

var PathObjectOfForTest = pathObjectOf

const PendingDefinitionForTest = pendingDefinition

type PendingMessageDeliveryFieldsForTest struct {
	Resolved ResolvedMention
}

func PlannedStepValuesForTest(v *plannedStep) core.StepPath { return v.values }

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

var PushWaitingIDsForTest = pushWaitingIDs

func QueryKeyUnknownErrorDeclaredForTest(v *queryKeyUnknownError) []string { return v.declared }

type QueryKeyUnknownErrorForTest = queryKeyUnknownError

func QueryKeyUnknownErrorKeyForTest(v *queryKeyUnknownError) string { return v.key }

var ReadPreparedOpenPullForTest = readPreparedOpenPull

const ReasonInputRefusedForTest = reasonInputRefused

const ReasonTargetNotReadableForTest = reasonTargetNotReadable

var ReceiptErrorForTest = receiptError

type RequestPartForTest = requestPart

type ResolvedCheckForTest = resolvedCheck

var RouteFromPolicyForTest = routeFromPolicy

func RouteLayerJudgeForTest(v *routeLayer) layerJudge { return v.judge }

func RouteLayerWrapForTest(v *routeLayer) func(*server, core.ApiRoute, http.HandlerFunc) http.HandlerFunc {
	return v.wrap
}

var RunIndexRetirementOnForTest = runIndexRetirementOn

type SendOutcomeFieldsForTest struct {
	EnvelopeID *string
	Queued     bool
}

var ServerAsOfGateForTest = (*server).asOfGate

var ServerAskRewriteRefusalForTest = (*server).askRewriteRefusal

var ServerBearerSessionActorForTest = (*server).BearerSessionActor

var ServerCallerPrincipalForTest = (*server).callerPrincipal

func ServerCallerProjectFuncForTest(v *server) func(r *http.Request) (string, bool, error) {
	return v.CallerProject
}

func ServerCallerSessionFuncForTest(v *server) func(r *http.Request) (string, bool, error) {
	return v.CallerSession
}

var ServerClaimSideQuestionForTest = (*server).claimSideQuestion

var ServerGateApproveOnlyAskAnswerForTest = (*server).gateApproveOnlyAskAnswer

var ServerGateApproveOnlyStatesForTest = (*server).gateApproveOnlyStates

var ServerGateCredentialCreationStatesForTest = (*server).gateCredentialCreationStates

var ServerGateDelegatedWriteForTest = (*server).gateDelegatedWrite

var ServerGoingGrantOfForTest = (*server).GoingGrantOf

func ServerGoingRunEventsForTest(v *server) *core.GoingRunEventSignal { return v.GoingRunEvents }

var ServerHoldToSightClassForTest = (*server).holdToSightClass

var ServerHoldToSightForTest = (*server).holdToSight

var ServerIssueEventBasisForTest = (*server).issueEventBasis

var ServerJudgeSightForTest = (*server).judgeSight

var ServerKeptRoleHolderForTest = (*server).keptRoleHolder

var ServerKeepUnchangedGoingUndoForTest = (*server).keepUnchangedGoingUndo

var ServerKeyLeaseForTest = (*server).keyLease

var ServerLateBodyAskForTest = (*server).lateBodyAsk

var ServerLookUpRoleHolderReplyForTest = (*server).lookUpRoleHolderReply

var ServerModelAidRecordForTest = (*server).ModelAidRecord

var ServerQueueForUnknownSessionForTest = (*server).queueForUnknownSession

var ServerReadIssuePartsForTest = (*server).readIssueParts

var ServerRefuseKeyedForTest = (*server).RefuseKeyed

var ServerRefuseOwnerlessCommentAfterDecoderForTest = (*server).refuseOwnerlessCommentAfterDecoder

var ServerRefuseStatusChangeKeyForTest = (*server).refuseStatusChangeKey

var ServerRefusesSessionOtherThanProvedForTest = (*server).refusesSessionOtherThanProved

var ServerRequireCIAbsenceForTest = (*server).requireCIAbsence

var ServerResolveIDPrefixesForTest = (*server).resolveIDPrefixes

var ServerResolverOfForTest = (*server).resolverOf

var ServerResumeDefinitionForTest = (*server).resumeDefinition

var ServerResumeSideQuestionForTest = (*server).resumeSideQuestion

var ServerSecondProjectResolverForForTest = (*server).secondProjectResolverFor

var ServerSettleLapsedSideQuestionsForTest = (*server).settleLapsedSideQuestions

var ServerSettleSideQuestionForTest = (*server).settleSideQuestion

func ServerSignInRequiredFuncForTest(v *server) func(r *http.Request) (string, bool, error) {
	return v.SignInRequired
}

var ServerSocketCheckRefusalForTest = (*server).socketCheckRefusal

var ServerStatusChangeKeyedRouteForTest = (*server).statusChangeKeyedRoute

func ServerTestHooksForTest(v *server) **core.TestHookFanout { return &v.Hooks.Fanout }

var ServerTrackWriteCredentialForTest = (*server).trackWriteCredential

var ServerVerifyRefusalForTest = (*server).VerifyRefusal

var ServerWithDocumentWriterForTest = (*server).WithDocumentWriter

var ServerWithResolvedCallerForTest = (*server).WithResolvedCaller

var ServerWithWriteCredentialCheckForTest = (*server).withWriteCredentialCheck

var ServerWithinProjectScopeForTest = (*server).withinProjectScope

var ServerWithinReviewLimitForTest = (*server).withinReviewLimit

var ServerWriteAuthenticationErrorForTest = (*server).WriteAuthenticationError

var ServerWriteBrokerLookupErrorForTest = (*server).writeBrokerLookupError

var ServerWriteRoundTripForTest = (*server).WriteRoundTrip

var ServerWriteStatusChangeRefusalForTest = (*server).writeStatusChangeRefusal

var ServerWriteTextRefusalForTest = (*server).WriteTextRefusal

var ServerWriteV2DecodeErrorForTest = (*server).writeV2DecodeError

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

type StoreAttributeReadForTest = storeAttributeRead

type SuccessorWriterFieldsForTest struct {
	ResponseWriter http.ResponseWriter
	Linked         bool
}

const SuggestionPageStatementTimeoutForTest = suggestionPageStatementTimeout

var SweepPassErrorForTest = sweepPassError

type TaggingWriterForTest = taggingWriter

type TestHookFanoutFieldsForTest struct {
	Lifetime context.Context
	Partial  map[string]*core.TestHookParts
	Server   *server
	Waiting  map[string]*core.TestHookWait
}

var TestHookRoutesForTest = testHookRoutes

type TypedWriterForTest = typedWriter

var UnreadableTargetStepForTest = unreadableTargetStep

var V2DecoderReadBodyForTest = (*v2Decoder).readBody

var V2DecoderReadJSONBytesForTest = (*v2Decoder).readJSONBytes

var ValidateCLIMetadataForTest = validateCLIMetadata

const VerdictAllowedForTest = verdictAllowed

const VerdictAtCallForTest = verdictAtCall

const VerdictDeniedForTest = verdictDenied

var WithSweepCutoffForTest = withSweepCutoff

const OwedIndexBuildRetryLineForTest = owedIndexBuildRetryLine

const OwedIndexBuildWaitsLineForTest = owedIndexBuildWaitsLine

const OwedIndexReadFailedLineForTest = owedIndexReadFailedLine

var OwedIndexBuildReadsForTest = owedIndexBuildReads

var RunIndexBuildOverdueCheckOnForTest = runIndexBuildOverdueCheckOn

var RunOwedIndexBuildOnForTest = runOwedIndexBuildOn

var WriteOverdueLinesForTest = writeOverdueLines

var CollectMyReviewsForTest = collectMyReviews

var GateReaderConfirmJoinedApprovalForTest = (*GateReader).confirmJoinedApproval

var GateReaderRecordLandedTaskCarryForTest = (*GateReader).recordLandedTaskCarry

var GateReaderSettleMergedJoinedInputsForTest = (*GateReader).settleMergedJoinedInputs

var GateReaderTaskMergeEvidenceForTest = (*GateReader).taskMergeEvidence

func TaskGateResultJoinedProofForTest(v *taskGateResult) *workflowstore.JoinedMergeProof {
	return v.joinedProof
}

func TaskGateResultVerificationBasisForTest(v *taskGateResult) *checkapply.VerificationBasis {
	return &v.verificationBasis
}
