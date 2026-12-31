//go:build testhooks

package api

import (
	"context"

	"log/slog"
	"net/http"

	"sync"
	"sync/atomic"
	"time"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"

	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AcceptedAsUserTurnForTest = acceptedAsUserTurn

type AgentConversationReadForTest = agentConversationRead

const AgentEventResponderForTest = agentEventResponder

type AgentInterruptInputForTest = agentInterruptInput

type AgentListenerFieldsForTest struct {
	Cancel       context.CancelFunc
	Closed       chan struct{}
	Ctx          context.Context
	DecisionTime time.Duration
	Plans        bool
	S            *server
	Slots        chan struct{}
}

type AgentMessageV2ForTest = agentMessageV2

const AgentStreamReplayTimeoutForTest = agentStreamReplayTimeout

const AgentStreamWatchIntervalForTest = agentStreamWatchInterval

const AgentTokenPrefixLengthForTest = agentTokenPrefixLength

var AllowedStepForTest = allowedStep

var AppendGoingEventForTest = appendGoingEvent

var AppendTaskNoticeMessagesForTest = appendTaskNoticeMessages

type AskRewriteRunForTest = askRewriteRun

type AttemptClaimFieldsForTest struct {
	Attempt   int
	ClaimedAt time.Time
}

const AuthSecondsMetricForTest = authSecondsMetric

type BlockSchemaReadForTest = blockSchemaRead

const BodyNoneForTest = bodyNone

type BroadcastReadForTest = broadcastRead

type BroadcastTargetFieldsForTest struct {
	SessionID string
	Title     string
}

type BroadcastTargetForTest = broadcastTarget

var BrokerDecisionCallForTest = brokerDecisionCall

var BrokerDismissalCallForTest = brokerDismissalCall

var BrokerGrantsCallForTest = brokerGrantsCall

var BrokerMachineLoginsCallForTest = brokerMachineLoginsCall

var BrokerPendingCallForTest = brokerPendingCall

var BrokerRevokeGrantCallForTest = brokerRevokeGrantCall

var BrokerRevokeMachineLoginCallForTest = brokerRevokeMachineLoginCall

var BrokerRevokeSignInCallForTest = brokerRevokeSignInCall

var BrokerSignInsCallForTest = brokerSignInsCall

var BuildGoingCatalogueForTest = buildGoingCatalogue

var CallerHeaderValueForTest = callerHeaderValue

var CallerRuleAuthForTest = callerRuleAuth

var CallerRuleScopesForTest = callerRuleScopes

type CapabilityCheckAnswerForTest = capabilityCheckAnswer

type CheckBlockRefForTest = checkBlockRef

type CheckResultRecordedForTest = checkResultRecorded

func CheckStateAtCheckForTest(v *checkStateAt) *string { return &v.check }

func CheckStateAtCiCaseForTest(v *checkStateAt) string { return v.ciCase }

type CheckStateAtFieldsForTest struct {
	Check     string
	CiCase    string
	CiJobName string
	CiLogURL  string
	Reason    string
	State     string
	Version   int
}

type CheckStateAtForTest = checkStateAt

func CheckStateAtReasonForTest(v *checkStateAt) *string { return &v.reason }

func CheckStateAtResultsForTest(v *checkStateAt) []string { return v.results }

func CheckStateAtRolesForTest(v *checkStateAt) *[]string { return &v.roles }

func CheckStateAtStateForTest(v *checkStateAt) *string { return &v.state }

type CheckStatesComputedFieldsForTest struct {
	Artifact      *string
	BasisOwed     *string
	Heads         []headStates
	PullScopeOwed []string
	RecheckJoined bool
}

func CheckStatesComputedHeadsForTest(v *checkStatesComputed) []headStates { return v.heads }

var CheckStatesProductionForTest = checkStatesProduction

var CheckStatesSerialForTest = checkStatesSerial

func CheckStatesSettledEventsForTest(v *checkStatesSettled) int { return v.events }

func CheckStatesSettledPartsForTest(v *checkStatesSettled) int { return v.parts }

func CheckStatesSettlerCiRecordsForTest(v *checkStatesSettler) *delivery.CIRecords {
	return &v.ciRecords
}

var CheckStatesSettlerComputeForTest = (*checkStatesSettler).compute

type CheckStatesSettlerForTest = checkStatesSettler

func CheckStatesSettlerHooksForTest(v *checkStatesSettler) *core.CheckStatesHooks { return &v.hooks }

var CheckStatesSettlerPassForTest = (*checkStatesSettler).pass

var CheckStatesSettlerPublishForTest = (*checkStatesSettler).publish

var CheckStatesSettlerSettleForTest = (*checkStatesSettler).settle

var CheckStatesSettlerSettleRoundForTest = (*checkStatesSettler).settleRound

var ClosureBoundHitForTest = closureBoundHit

func CommandCallStandInsForTest(v *commandCall) []core.StandIn { return v.standIns }

var CommentBodyV2EtagForTest = commentBodyV2.etag

type CommentBodyV2ForTest = commentBodyV2

func CommentBodyV2RevisionForTest(v *commentBodyV2) *int { return &v.revision }

const CommentListCacheBytesForTest = commentListCacheBytes

type CommentRelayFieldsForTest struct {
	Actor   model.Actor
	Comment model.Comment
	Intent  model.DeliveryIntent
	S       *server
}

type CommentThreadFollowerForTest = commentThreadFollower

type CommentThreadFollowersForTest = commentThreadFollowers

const CommentThreadRepliesQueryForTest = commentThreadRepliesQuery

type ConstraintReadForTest = constraintRead

var DecisionEntriesReadForTest = decisionEntriesRead

type DecisionEntryForTest = decisionEntry

var DecodeV2RequestForTest = decodeV2Request

func DeliveryHubServerForTest(v *core.DeliveryHub) *server {
	return func(state *core.Server) *server {
		if state == nil {
			return nil
		}
		return &server{Server: state}
	}(v.Server)
}

var DeliveryOutcomeForTest = deliveryOutcome

type DeliveryRankDecisionForTest = deliveryRankDecision

type DeliveryRankOrderRequestForTest = deliveryRankOrderRequest

type DeliveryRankRequestForTest = deliveryRankRequest

func DeliveryTargetResolveErrorForTest(v *deliveryTarget) string { return v.resolveError }

func DeliveryTargetSessionIDForTest(v *deliveryTarget) string { return v.sessionID }

type DeploysResponseForTest = deploysResponse

const DocumentProjectsByIDForTest = documentProjectsByID

var DocumentRowOfForTest = documentRowOf

var DocumentSocketPathForTest = documentSocketPath

var DueMarksOfForTest = dueMarksOf

var EndGoingRunForTest = endGoingRun

var EntryFactKindsForTest = entryFactKinds

var ErrClosureBudgetSpentForTest = errClosureBudgetSpent

var ErrQueuedPublishNotStartedAtExitForTest = errQueuedPublishNotStartedAtExit

var ErrQueuedPublishWaitAtExitForTest = errQueuedPublishWaitAtExit

var EveryIssueReadPartForTest = everyIssueReadPart

var FirstTermForTest = firstTerm

var FixedRelatedViewerForTest = fixedRelatedViewer

const GapInputNotDeclaredForTest = gapInputNotDeclared

type GateReaderFieldsForTest struct {
	S *server
}

var GateReaderRecordTaskCarryForTest = (*GateReader).recordTaskCarry

func GateReaderSForTest(v *GateReader) *server { return v.s }

var GoRunGoneForTest = goRunGone

type GoingContextInputForTest = goingContextInput

type GoingConversationForTest = goingConversation

type GoingConversationReadForTest = goingConversationRead

func GoingConversationReadGoingConversationForTest(v *goingConversationRead) goingConversation {
	return v.goingConversation
}

type GoingApprovalModeForTest = goingApprovalMode

const GoingGoneBatchForTest = goingGoneBatch

var GoingItemTextForTest = goingItemText

var GoingNextFrameForTest = goingNextFrame

const GoingPlannerDecisionTimeForTest = goingPlannerDecisionTime

type GoingRequestForTest = goingRequest

type GoingReviewInputForTest = goingReviewInput

func GoingRunGoneRemovedForTest(v *goingRunGone) bool { return v.removed }

func GoingRunGoneStatedForTest(v *goingRunGone) bool { return v.stated }

type GoingRunInputForTest = goingRunInput

const GoingRunLeaseForTest = goingRunLease

var GoingStepsForTest = goingSteps

var GoneNodeUnderIssueQueryForTest = goneNodeUnderIssueQuery

func HandlerRefusalCodeForTest(v *handlerRefusal) string { return v.code }

type HandlerRefusalFieldsForTest struct {
	Code    string
	Message string
	Status  int
}

type HandlerRefusalForTest = handlerRefusal

func HandlerRefusalStatusForTest(v *handlerRefusal) int { return v.status }

const HandoffRequestLimitForTest = handoffRequestLimit

func HeadStatesChecksForTest(v *headStates) *[]string { return &v.checks }

type HeadStatesFieldsForTest struct {
	Checks              []string
	Head                string
	PullChecks          []workflowstore.PullCheckScope
	PullRequests        []int
	Repo                string
	States              []checkStateAt
	VerificationVersion int
}

type HeadStatesForTest = headStates

func HeadStatesHeadForTest(v *headStates) string { return v.head }

func HeadStatesPullRequestsForTest(v *headStates) *[]int { return &v.pullRequests }

func HeadStatesRepoForTest(v *headStates) string { return v.repo }

func HeadStatesStatesForTest(v *headStates) *[]checkStateAt { return &v.states }

var HeldV2AnswersForTest = &heldV2Answers

var HoldListedProjectForTest = holdListedProject

var HoldsForForTest = holdsFor

var HoldsSegmentsForTest = holdsSegments

type HubClockOfFieldsForTest struct {
	Clock clock.Clock
}

const InboxDismissAgentPrefixForTest = inboxDismissAgentPrefix

const InboxDismissReplyPrefixForTest = inboxDismissReplyPrefix

const InboxReadLockThreadsForTest = inboxReadLockThreads

var IndexedCheckBlockForTest = indexedCheckBlock

var IntentStateForOutcomeForTest = intentStateForOutcome

type IssueCloseRefusalBodyForTest = issueCloseRefusalBody

type IssueCloseStateForTest = issueCloseState

type IssueConstraintsForTest = issueConstraints

const IssueContinuationSweepLimitForTest = issueContinuationSweepLimit

const IssueContinuationWriteNoteForTest = core.IssueContinuationWriteNote

type IssueDecisionsForTest = issueDecisions

type IssueDesignGatesForTest = issueDesignGates

type IssueProposedForTest = issueProposed

type IssueRoleHolderForTest = issueRoleHolder

type IssueRoleHoldersForTest = issueRoleHolders

type IssueWorkflowSnapshotForTest = issueWorkflowSnapshot

var ItemBlockRowsQueriesForTest = itemBlockRowsQueries

const KeyedBodyInMemoryForTest = keyedBodyInMemory

type KnownSessionsForTest = knownSessions

type LayerJudgementForTest = layerJudgement

func LayerJudgementInputRefusalForTest(v *layerJudgement) error { return v.inputRefusal }

func LayerJudgementRefusalForTest(v *layerJudgement) error { return v.refusal }

var LegionRoleTokenOfForTest = legionRoleTokenOf

type LensFindingForTest = lensFinding

type LensFindingReadForTest = lensFindingRead

type LensInvokedForTest = lensInvoked

type LensKindSourceReadForTest = lensKindSourceRead

type LensReadForTest = lensRead

const ListAnswerCacheBytesForTest = listAnswerCacheBytes

const ListenerTakeoverWindowForTest = listenerTakeoverWindow

const LiveAgentViewForTest = liveAgentView

const LiveEndedBehindForTest = liveEndedBehind

const SocketAccessRefreshIntervalForTest = socketAccessRefreshInterval

var LiveEventFrameForTest = liveEventFrame

const LiveEventsBufferForTest = liveEventsBuffer

var LiveEventsStartForTest = liveEventsStart

const LiveEventsViewForTest = liveEventsView

var LockProvenSessionsForTest = lockProvenSessions

const MaintenanceLeaseForTest = maintenanceLease

var MaintenancePassForTest = maintenancePass

type MarkUpdatesV2ForTest = markUpdatesV2

const MaxLiveReplayForTest = maxLiveReplay

type MeInboxForTest = meInbox

type MeV2ForTest = meV2

type MessageReadForTest = messageRead

type MessageRelayFieldsForTest struct {
	Actor   model.Actor
	Intent  model.DeliveryIntent
	Message model.Message
	S       *server
}

var MountRowForTest = mountRow

var MustV2DecoderForTest = mustV2Decoder

var MyAgentDismissedRowsQueryForTest = myAgentDismissedRowsQuery

var MyAgentPageQueryForTest = myAgentPageQuery

var MyRepliesCountQueryForTest = myRepliesCountQuery

const MyRepliesDismissedPageForTest = myRepliesDismissedPage

var MyRepliesDismissedPageQueryForTest = myRepliesDismissedPageQuery

var MyRepliesPageQueryForTest = myRepliesPageQuery

const MyRepliesStateInboxForTest = myRepliesStateInbox

const MyRepliesStateUnreadForTest = myRepliesStateUnread

func NewAgentListenerForTest(f AgentListenerFieldsForTest) *core.AgentListener {
	return &core.AgentListener{Cancel: f.Cancel, Closed: f.Closed, Ctx: f.Ctx, DecisionTime: f.DecisionTime, Plans: f.Plans, S: f.S.Server, Slots: f.Slots}
}

var NewAgentTokenForTest = newAgentToken

func NewAttemptClaimForTest(f AttemptClaimFieldsForTest) *attemptClaim {
	return &attemptClaim{attempt: f.Attempt, claimedAt: f.ClaimedAt}
}

func NewBroadcastTargetForTest(f BroadcastTargetFieldsForTest) *broadcastTarget {
	return &broadcastTarget{sessionID: f.SessionID, title: f.Title}
}

var NewCIGateForTest = newCIGate

func NewCheckStateAtForTest(f CheckStateAtFieldsForTest) *checkStateAt {
	return &checkStateAt{check: f.Check, ciCase: f.CiCase, ciJobName: f.CiJobName, ciLogURL: f.CiLogURL, reason: f.Reason, state: f.State, version: f.Version}
}

func NewCheckStatesComputedForTest(f CheckStatesComputedFieldsForTest) *checkStatesComputed {
	return &checkStatesComputed{artifact: f.Artifact, basisOwed: f.BasisOwed, heads: f.Heads, pullScopeOwed: f.PullScopeOwed, recheckJoined: f.RecheckJoined}
}

var NewCheckStatesSettlerForTest = newCheckStatesSettler

var NewCommentListCacheForTest = newCommentListCache

func NewCommentRelayForTest(f CommentRelayFieldsForTest) *commentRelay {
	return &commentRelay{actor: f.Actor, comment: f.Comment, intent: f.Intent, s: f.S}
}

var NewDeliveryHubForTest = newDeliveryHub

var NewEventStreamRelayForTest = newEventStreamRelay

func NewGateReaderForTest(f GateReaderFieldsForTest) *GateReader {
	return &GateReader{s: f.S}
}

func NewHandlerRefusalForTest(f HandlerRefusalFieldsForTest) *handlerRefusal {
	return &handlerRefusal{code: f.Code, message: f.Message, status: f.Status}
}

func NewHeadStatesForTest(f HeadStatesFieldsForTest) *headStates {
	return &headStates{checks: f.Checks, head: f.Head, pullChecks: f.PullChecks, pullRequests: f.PullRequests, repo: f.Repo, states: f.States, verificationVersion: f.VerificationVersion}
}

func NewHubClockOfForTest(f HubClockOfFieldsForTest) *hubClockOf {
	return &hubClockOf{clock: f.Clock}
}

var NewListAnswerCacheForTest = newListAnswerCache

func NewMessageRelayForTest(f MessageRelayFieldsForTest) *messageRelay {
	return &messageRelay{actor: f.Actor, intent: f.Intent, message: f.Message, s: f.S}
}

func NewNodeStateWriteForTest(f NodeStateWriteFieldsForTest) *nodeStateWrite {
	return &nodeStateWrite{allowed: f.Allowed, at: f.At, issue: f.Issue, state: f.State, target: f.Target, who: f.Who}
}

func NewPlannedStepForTest(f PlannedStepFieldsForTest) *plannedStep {
	return &plannedStep{body: f.Body, path: f.Path, route: f.Route, values: f.Values}
}

func NewRelaySettleForTest(f RelaySettleFieldsForTest) *relaySettle {
	return &relaySettle{attemptState: f.AttemptState, claim: f.Claim, envelopeID: f.EnvelopeID, intentState: f.IntentState, updateAttempt: f.UpdateAttempt}
}

func NewResolvedMentionForTest(f ResolvedMentionFieldsForTest) *ResolvedMention {
	return &ResolvedMention{Delivery: f.Delivery, ResolveError: f.ResolveError, SessionID: f.SessionID, Target: f.Target, attemptSessionID: f.AttemptSessionID, redirect: f.Redirect}
}

func NewServerForTest(f core.ServerFieldsForTest) *server {
	return &server{Server: &core.Server{BroadcastResolveBudget: f.BroadcastResolveBudget, DeploysRefusal: f.DeploysRefusal, Deps: f.Deps, GoingAPI: f.GoingAPI, Lifetime: f.Lifetime, ServerSearchState: core.ServerSearchState{CutStatementBound: f.ServerSearchState.CutStatementBound, SearchBound: f.ServerSearchState.SearchBound, SearchCutKeywordBudget: f.ServerSearchState.SearchCutKeywordBudget, SearchFallbackBudget: f.ServerSearchState.SearchFallbackBudget}, Telemetry: f.Telemetry}}
}

func NewStateTargetForTest(f core.StateTargetFieldsForTest) *stateTarget {
	return &stateTarget{address: f.Address, end: f.End, kind: f.Kind}
}

func NewSuggestionScheduleForTest(f SuggestionScheduleFieldsForTest) *suggestionSchedule {
	return &suggestionSchedule{minGap: f.MinGap, page: f.Page}
}

func NewSweepCutoffForTest(f SweepCutoffFieldsForTest) *sweepCutoff {
	return &sweepCutoff{at: f.At, clock: f.Clock}
}

func NewTaskGateResultForTest(f TaskGateResultFieldsForTest) *taskGateResult {
	return &taskGateResult{basis: f.Basis, carried: f.Carried, snapshot: f.Snapshot, sourceTask: f.SourceTask}
}

func NewTaskNoticeMessageForTest(f TaskNoticeMessageFieldsForTest) *taskNoticeMessage {
	return &taskNoticeMessage{body: f.Body, session: f.Session}
}

type NodeLensesForTest = nodeLenses

type NodeStateWriteFieldsForTest struct {
	Allowed func(stored graphstore.Node) error
	At      time.Time
	Issue   string
	State   string
	Target  stateTarget
	Who     model.Actor
}

type NodeStateWrittenForTest = nodeStateWritten

var OpenAPIDocumentPathOfForTest = openAPIDocumentPathOf

func OpenAPIEmitterFailuresForTest(v *openAPIEmitter) []string { return v.failures }

var ParsePremortemForTest = parsePremortem

var ParseSpecRootsForTest = parseSpecRoots

func PlannedStepBodyForTest(v *plannedStep) *[]byte { return &v.body }

func PlannedStepCallForTest(v *plannedStep) *commandCall { return &v.call }

type PlannedStepFieldsForTest struct {
	Body   []byte
	Path   string
	Route  *core.ApiRoute
	Values core.StepPath
}

type PlannedStepForTest = plannedStep

func PlannedStepPathForTest(v *plannedStep) *string { return &v.path }

func PlannedStepRouteForTest(v *plannedStep) *core.ApiRoute { return v.route }

type PointerWrittenForTest = pointerWritten

type PostHistoryReadForTest = postHistoryRead

type PreparedPullForTest = preparedPull

type PriorityReadAnswerForTest = priorityReadAnswer

var PriorityReadBatchForTest = priorityReadBatch

var PriorityReadQueryForTest = priorityReadQuery

const PriorityReadStatementTimeoutForTest = priorityReadStatementTimeout

type ProjectDefaultRepositoryForTest = projectDefaultRepository

type ProjectRankOrderAnswerForTest = projectRankOrderAnswer

var ReadClassRefusalsForTest = readClassRefusals

var ReadKeyedBodyForTest = readKeyedBody

var ReadsDocumentByIDForTest = readsDocumentByID

type ReferenceReadForTest = referenceRead

const ReferencesClosureBoundForTest = referencesClosureBound

var RegisterForTest = register

var RegisterWithForTest = registerWith

func RelaySettleAttemptStateForTest(v *relaySettle) *string { return &v.attemptState }

func RelaySettleDuplicateForTest(v *relaySettle) *bool { return &v.duplicate }

func RelaySettleEnvelopeIDForTest(v *relaySettle) **string { return &v.envelopeID }

func RelaySettleFailureForTest(v *relaySettle) **string { return &v.failure }

type RelaySettleFieldsForTest struct {
	AttemptState  string
	Claim         attemptClaim
	EnvelopeID    *string
	IntentState   string
	UpdateAttempt bool
}

func RelaySettleIntentStateForTest(v *relaySettle) *string { return &v.intentState }

type RelayedAttemptForTest = relayedAttempt

const RequestKeyAgentTokenForTest = requestKeyAgentToken

var RequestKeyMalformedRefusalForTest = requestKeyMalformedRefusal

type ResolvedMentionFieldsForTest struct {
	Delivery         string
	ResolveError     string
	SessionID        *string
	Target           string
	AttemptSessionID string
	Redirect         *handoffRedirect[ResolvedMention]
}

var RetryableDeliveryFailureForTest = retryableDeliveryFailure

type RiskWrittenForTest = riskWritten

const RoleHolderWaitForTest = roleHolderWait

const RoomReadIntervalForTest = roomReadInterval

var RouteContextForTest = routeContext

func RouteLayerAppliesForTest(v *routeLayer) func(core.ApiRoute) bool { return v.applies }

var RouteLayerTableForTest = routeLayerTable

var RouteMountedAtForTest = routeMountedAt

var RoutePolicyReportForTest = &routePolicyReport

var RunMaintenanceSweepOnForTest = runMaintenanceSweepOn

type RunReportReturnInputForTest = runReportReturnInput

var RunSuggestionOutcomeSweepForTest = runSuggestionOutcomeSweep

const SearchRecordsWindowMaxForTest = searchRecordsWindowMax

type SearchResultsV2ForTest = searchResultsV2

const SelectNowQueryForTest = selectNowQuery

func SendOutcomeDuplicateForTest(v *sendOutcome) bool { return v.duplicate }

func SendOutcomeEnvelopeIDForTest(v *sendOutcome) *string { return v.envelopeID }

func SendOutcomeFailureForTest(v *sendOutcome) string { return v.failure }

type SendOutcomeForTest = sendOutcome

func SendOutcomeQueuedForTest(v *sendOutcome) bool { return v.queued }

var ServedAtForTest = servedAt

func ServerAccessWakeForTest(v *server) <-chan struct{} { return v.AccessWake }

var ServerActingPersonForTest = (*server).ActingPerson

var ServerAddInvocationStepsToRefusalsForTest = (*server).addInvocationStepsToRefusals

func ServerAdviceQueryHookForTest(v *server) *func(context.Context, pgx.Tx, string) error {
	return &v.AdviceQueryHook
}

func ServerAfterDeliveryCommitForTest(v *server) *func(ctx context.Context, write core.DeliveryWrite) {
	return &v.AfterDeliveryCommit
}

func ServerAfterIssueLoadForTest(v *server) *func(ctx context.Context, key string) {
	return &v.AfterIssueLoad
}

func ServerAgentReadsForTest(v *server) *http.Handler { return &v.AgentReads }

var ServerAppendEventForTest = (*server).AppendEvent

var ServerApplyAskRewriteForTest = (*server).applyAskRewrite

var ServerAskReadsForTest = (*server).AskReads

var ServerAskRoutesForTest = (*server).askRoutes

var ServerBackgroundForTest = (*server).background

func ServerBeforeDeliveryCommitForTest(v *server) *func(ctx context.Context, tx pgx.Tx, write core.DeliveryWrite) error {
	return &v.BeforeDeliveryCommit
}

func ServerBeforeDuplicateReadForTest(v *server) *func(ctx context.Context) error {
	return &v.BeforeDuplicateRead
}

var ServerBeginForTest = (*server).Begin

func ServerBootMarkForTest(v *server) chan struct{} { return v.BootMark }

var ServerBrokerTokenActorForTest = (*server).BrokerTokenActor

func ServerBrokerTokenCheckForTest(v *server) *func(*http.Request) error { return &v.BrokerTokenCheck }

var ServerBrokerTokenStillLiveForTest = (*server).brokerTokenStillLive

func ServerBrokerTokenStillLiveFuncForTest(v *server) func(r *http.Request) error {
	return v.brokerTokenStillLive
}

var ServerCallerOfForTest = (*server).callerOf

var ServerCallerStillResolvesForTest = (*server).CallerStillResolves

func ServerCapabilityRoutesForTest(v *server) []core.ApiRoute { return v.CapabilityRoutes }

func ServerCiReadHoldForTest(v *server) *func(ctx context.Context) (context.Context, context.CancelFunc) {
	return &v.CiReadHold
}

func ServerClaimWalkBoundForTest(v *server) *time.Duration { return &v.ClaimWalkBound }

func ServerClaimWalkStatementForTest(v *server) *string { return &v.ClaimWalkStatement }

var ServerClockForTest = (*server).Clock

func ServerCommentListsForTest(v *server) **core.CommentListCache { return &v.CommentLists }

func ServerCommitPullsForTest(v *server) *delivery.CommitPullReads { return &v.CommitPulls }

func ServerCrossProjectWaitForTest(v *server) *time.Duration { return &v.CrossProjectWait }

func ServerCutStatementBoundForTest(v *server) *time.Duration { return &v.CutStatementBound }

func ServerDeliveryHubForTest(v *server) *core.DeliveryHub { return v.DeliveryHub }

func ServerDeploysRefusalForTest(v *server) *string { return &v.DeploysRefusal }

func ServerDepsForTest(v *server) *core.Deps { return &v.Deps }

func ServerDetachedForTest(v *server) *duty.Work { return &v.Detached }

var ServerDocumentSocketHandlerForTest = (*server).documentSocketHandler

func ServerDuplicateBoundForTest(v *server) *time.Duration { return &v.DuplicateBound }

var ServerEventFeedHeadForTest = (*server).eventFeedHead

func ServerEventHorizonForTest(v *server) **events.Horizon { return &v.EventHorizon }

func ServerEventRelayForTest(v *server) **events.EventStreamRelay { return &v.EventRelay }

type ServerForTest = server

func ServerEmbedBudgetForTest(v *ServerForTest) *time.Duration { return &v.EmbedBudget }

func ServerWriteSearchBudgetForTest(v *ServerForTest) *time.Duration { return &v.WriteSearchBudget }

var KeptNamesReadableQueryForTest = keptNamesReadableQuery

var PossibleDuplicateUnreadableTextForTest = possibleDuplicateUnreadableText

const NearCopyCheckUnrecordedUnreadableForTest = nearCopyCheckUnrecordedUnreadable

var KeptPlacesOfForTest = keptPlacesOf

func KeptPlaceNamesOfForTest(p keptPlace) []keptName { return p.names }

func KeptNameKindOfForTest(n keptName) string { return n.kind }

func KeptNameIdOfForTest(n keptName) string { return n.id }

var AnswerLessNamesForTest = answerLessNames

var ServerGateCallerRuleLateForTest = (*server).gateCallerRuleLate

var ServerGateCallerScopesForTest = (*server).gateCallerScopes

var ServerGoingBodiesForTest = (*server).goingBodies

func ServerGoingForTest(v *server) core.GoingCatalogue { return v.Going }

func ServerGoingReadersForTest(v *server) *core.GoingRunReaders { return &v.GoingReaders }

var ServerGoingSearchForTest = (*server).goingSearch

func ServerGoingV2ForTest(v *server) core.GoingCatalogue { return v.GoingV2 }

func ServerGraphExcerptLogsForTest(v *server) **slog.Logger { return &v.GraphExcerptLogs }

var ServerHandlerRefusalOfForTest = (*server).handlerRefusalOf

var ServerGraphReaderForTest = (*server).GraphReader

func ServerHeartbeatChecksForTest(v *server) *atomic.Int64 { return &v.HeartbeatChecks }

var ServerHeldByTheHiddenTargetCheckForTest = (*server).heldByTheHiddenTargetCheck

var ServerHorizonForTest = (*server).Horizon

func ServerHorizonOnceForTest(v *server) *sync.Once { return &v.HorizonOnce }

func ServerInboxStatementBoundForTest(v *server) *time.Duration { return &v.InboxStatementBound }

func ServerIssueMapWalkLimitForTest(v *server) *int { return &v.IssueMapWalkLimit }

var ServerJudgeLimitedTokenForTest = (*server).judgeLimitedToken

var ServerJudgeStepForTest = (*server).judgeStep

var ServerKeepGoingReviewForTest = (*server).keepGoingReview

var ServerKeyedWritesForTest = (*server).keyedWrites

func ServerLifetimeForTest(v *server) *context.Context { return &v.Lifetime }

func ServerListAnswersForTest(v *server) **core.ListAnswerCache { return &v.ListAnswers }

var ServerListenAgentAtItsDirectoryForTest = (*server).listenAgentAtItsDirectory

func ServerLiveKindsForTest(v *server) map[string]core.LiveKind { return v.LiveKinds }

var ServerLiveSocketHandlerForTest = (*server).liveSocketHandler

func ServerLiveSocketHandlerFuncForTest(v *server) func(open http.HandlerFunc) http.Handler {
	return v.liveSocketHandler
}

func ServerLiveSocketsForTest(v *server) *core.LiveSocketSet { return &v.LiveSockets }

func ServerLiveWriterBeforePickForTest(v *server) *func(socket *core.LiveSocket, takesStream bool) {
	return &v.LiveWriterBeforePick
}

var ServerLoadArtifactForTest = (*server).LoadArtifact

var ServerLoadCommentForTest = (*server).LoadComment

var ServerLoadMessageForTest = (*server).LoadMessage

var ServerLogForTest = (*server).Log

func ServerMeaningBoundForTest(v *server) *time.Duration { return &v.MeaningBound }

func ServerNatsExitForTest(v *server) *core.NatsExitWait { return &v.NatsExit }

var ServerOptionalActorForTest = (*server).OptionalActor

func ServerPrioritySideForTest(v *server) *core.PrioritySide { return &v.PrioritySide }

func ServerProcessLiveWindowForTest(v *server) *time.Duration { return &v.ProcessLiveWindow }

func ServerPublisherRefusalForTest(v *server) *string { return &v.PublisherRefusal }

func ServerQuestionBlocksCacheForTest(v *server) **refs.QuestionBlocksCache {
	return &v.QuestionBlocksCache
}

func ServerQuestionMapHooksForTest(v *server) **refs.QuestionHooks { return &v.QuestionMapHooks }

var ServerQueueIssueCommentForTest = (*server).QueueIssueComment

var ServerReadCloseChecksForTest = (*server).ReadCloseChecks

var ServerReadCommentListBasisForTest = (*server).ReadCommentListBasis

var ServerReadDecisionNodeForTest = (*server).ReadDecisionNode

var ServerReadDisplayTreesForTest = (*server).ReadDisplayTrees

var ServerReadEventsAfterIDForTest = (*server).readEventsAfterID

var ServerReadGoingStreamForTest = (*server).readGoingStream

var ServerReadIssueChecksForTest = (*server).readIssueChecks

var AnswerCompatibilityCurrencyForTest = answerCompatibilityCurrency

var ServerReadIssueWorkflowForTest = (*server).readIssueWorkflow

var ServerReadPrioritiesForTest = (*server).readPriorities

func ServerReadWorkersForTest(v *server) **duty.Work { return &v.ReadWorkers }

func ServerReceivingForTest(v *server) *core.ReceivingBodies { return &v.Receiving }

var ServerRecordGoingRequestForTest = (*server).recordGoingRequest

var ServerRecordGoingSourcesForTest = (*server).recordGoingSources

var ServerRecordedActorForTest = (*server).RecordedActor

func ServerReferencesBoundForTest(v *server) *time.Duration { return &v.ReferencesBound }

var ServerRefuseLimitedTokenForTest = (*server).RefuseLimitedToken

var ServerRelatedCheckForTest = (*server).RelatedCheck

var ServerReleaseRequestKeyForTest = (*server).releaseRequestKey

var ServerRepairIssueAsksForTest = (*server).repairIssueAsks

func ServerRepeatFoundInFlightForTest(v *server) *func() { return &v.RepeatFoundInFlight }

func ServerRequestKeyLeaseForTest(v *server) *time.Duration { return &v.RequestKeyLease }

func ServerRequestKeyRenewalForTest(v *server) *time.Duration { return &v.RequestKeyRenewal }

var ServerRequestReaderForTest = (*server).RequestReader

var ServerRequestViewerForTest = (*server).RequestViewer

var ServerResolveDeliveryTargetForTest = (*server).resolveDeliveryTarget

func ServerResultsPrefetchedForTest(v *server) *func() { return &v.ResultsPrefetched }

func ServerRoomReadsAnsweredForTest(v *server) *atomic.Int64 { return &v.RoomReadsAnswered }

func ServerRoomReadsStartedForTest(v *server) *atomic.Int64 { return &v.RoomReadsStarted }

func ServerRostersForTest(v *server) *core.RosterCache { return &v.Rosters }

var ServerRouteHandlerForTest = (*server).routeHandler

func ServerRouteIndexForTest(v *server) []core.RouteIndexEntry { return v.RouteIndex }

func ServerRouteIndexV2ForTest(v *server) []core.RouteIndexV2Entry { return v.RouteIndexV2 }

var ServerRouteRowsForTest = (*server).routeRows

var ServerRoutesForTest = (*server).routes

var ServerRunKeywordSearchForTest = (*server).RunKeywordSearch

func ServerRunRankOrdersFuncForTest(v *server) func(ctx context.Context, wake <-chan struct{}) {
	return v.runRankOrders
}

func ServerSearchBoundForTest(v *server) *time.Duration { return &v.SearchBound }

func ServerSearchFallbackBudgetForTest(v *server) *time.Duration { return &v.SearchFallbackBudget }

var ServerSeenTargetOfForTest = (*server).seenTargetOf

var ServerSettleOwedDeliveriesForTest = (*server).settleOwedDeliveries

var ServerSettleRelayIntentForTest = (*server).settleRelayIntent

var ServerSettleRequestKeyForTest = (*server).settleRequestKey

func ServerSlotWaitForTest(v *server) *time.Duration { return &v.SlotWait }

func ServerSocketAccessForTest(v *server) *store.AccessChanges { return &v.SocketAccess }

func ServerSocketCheckBoundForTest(v *server) *time.Duration { return &v.SocketCheckBound }

var ServerStartEventsSubscriptionForTest = (*server).startEventsSubscription

func ServerStatusChangeAfterStepForTest(v *server) *func(ctx context.Context, step int) {
	return &v.StatusChangeAfterStep
}

var ServerSubscribersOfForTest = (*server).SubscribersOf

func ServerSuggestionTimeoutForTest(v *server) *time.Duration { return &v.SuggestionTimeout }

var ServerTimeAuthForTest = (*server).timeAuth

var ServerUndecidableWritesForTest = (*server).undecidableWrites

var ServerVerificationDocumentForTest = (*server).VerificationDocument

var ServerViewerOfForTest = (*server).ViewerOf

var ServerWaitBackgroundForTest = (*server).waitBackground

func ServerWaitBackgroundFuncForTest(v *server) func() { return v.waitBackground }

var ServerWriteBroadcastForTest = (*server).writeBroadcast

var ServerWriteHandlerErrorForTest = (*server).WriteHandlerError

var ServerWriteNeedsASignedInPersonForTest = (*server).writeNeedsASignedInPerson

type SessionAnswersV2ForTest = sessionAnswersV2

const SessionAnswersWindowForTest = sessionAnswersWindow

type SpecFormReadForTest = specFormRead

func StateTargetAddressForTest(v *stateTarget) string { return v.address }

func StateTargetEndForTest(v *stateTarget) *core.StoredEnd { return &v.end }

type StateTargetForTest = stateTarget

func StateTargetKindForTest(v *stateTarget) string { return v.kind }

var StepAnswerOfForTest = stepAnswerOf

const StoredProblemRepresentationForTest = storedProblemRepresentation

const SuggestionOutcomePageForTest = suggestionOutcomePage

var SuggestionOutcomeScheduleForTest = suggestionOutcomeSchedule

func SuggestionScheduleClockForTest(v *suggestionSchedule) *clock.Clock { return &v.clock }

type SuggestionScheduleFieldsForTest struct {
	MinGap time.Duration
	Page   int
}

type SuggestionScheduleForTest = suggestionSchedule

func SuggestionScheduleMinGapForTest(v *suggestionSchedule) time.Duration { return v.minGap }

func SuggestionScheduleWaitingForTest(v *suggestionSchedule) *func(at time.Time, ok bool) {
	return &v.waiting
}

var SweepIssueContinuationsForTest = sweepIssueContinuations

type SweepCutoffFieldsForTest struct {
	At    time.Time
	Clock clock.Clock
}

var SweepGoingRequestsForTest = sweepGoingRequests

var SweepRequestKeysForTest = sweepRequestKeys

const TaggedAnswerCacheControlForTest = core.TaggedAnswerCacheControl

type TaskGateResultFieldsForTest struct {
	Basis      workflowstore.MergeEvidenceBasis
	Carried    []string
	Snapshot   *workflowstore.TaskWorkflow
	SourceTask string
}

type TaskGateResultForTest = taskGateResult

type TaskNoticeMessageFieldsForTest struct {
	Body    string
	Session string
}

type TaskNoticeMessageForTest = taskNoticeMessage

var UndecodableRoutesForTest = undecodableRoutes

const UnguardedFileReplacementsMetricForTest = unguardedFileReplacementsMetric

const UnguardedReplacementsMetricForTest = unguardedReplacementsMetric

var UnionMemberForTest = unionMember

type UnsubscribeRequestForTest = unsubscribeRequest

var V1RouteForTest = v1Route

var WithAPIVersionForTest = withAPIVersion

var WithDecodedV2ForTest = withDecodedV2

var WithMountForTest = withMount

func WithMountedRouteForTest(route core.ApiRoute, loneCRs core.LoneCRWarner, handler http.HandlerFunc) http.HandlerFunc {
	return withMountedRoute(route, nil, loneCRs, handler)
}

var WithStepActorForTest = withStepActor

var WriteNodeStateForTest = writeNodeState

var WriteRequestFieldsForTest = writeRequestFields
