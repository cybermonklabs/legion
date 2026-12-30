//go:build testhooks

package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/bytelru"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AcceptedAsUserTurnForTest = acceptedAsUserTurn

var AdmitCallerForTest = admitCaller

type AdmittedCallerKeyForTest = admittedCallerKey

const AdviceBoundForTest = adviceBound

type AdviceDeclinedAskForTest = adviceDeclinedAsk

type AgentConversationReadForTest = agentConversationRead

const AgentEventResponderForTest = agentEventResponder

type AgentInterruptInputForTest = agentInterruptInput

type AgentMessageV2ForTest = agentMessageV2

const AgentStreamReplayTimeoutForTest = agentStreamReplayTimeout

const AgentStreamWatchIntervalForTest = agentStreamWatchInterval

const AgentTokenPrefixLengthForTest = agentTokenPrefixLength

type AmbiguousIDErrorForTest = ambiguousIDError

var AnchorNamesNoBlockForTest = anchorNamesNoBlock

var AnswerEventsQueryForTest = answerEventsQuery

const AnyAdvancesFilterForTest = anyAdvancesFilter

func ApiErrorCodeForTest(v *apiError) apicode.Code { return v.code }

type ApiErrorForTest = apiError

func ApiErrorMessageForTest(v *apiError) string { return v.message }

var ApiRegistryForTest = apiRegistry

func ApiRouteColumnsForTest(v *apiRoute) bool { return v.columns }

var ApiRouteDecodedForTest = apiRoute.decoded

type ApiRouteFieldsForTest struct {
	ApproveApprovalAsks bool
	ApproveStates       []string
	Delegation          delegationWrite
	Successor           successor
	Version             apiVersion
	Columns             bool
	RouteRow            routeRow
}

type ApiRouteForTest = apiRoute

var ApiRoutePolicyForTest = apiRoute.policy

func ApiRouteRefForTest(v *apiRoute) *RouteRef { return &v.ref }

func ApiRouteRouteRowForTest(v *apiRoute) routeRow { return v.routeRow }

var ApiRouteShapeForTest = apiRoute.shape

var ApiRouteV2BoundForTest = apiRoute.v2Bound

const ApiV1ForTest = apiV1

const ApiV2ForTest = apiV2

type ApiVersionForTest = apiVersion

type AppInstallationResponseForTest = appInstallationResponse

var AppendGoingEventForTest = appendGoingEvent

var AppendSearchOriginsForTest = appendSearchOrigins

var AppendTaskNoticeMessagesForTest = appendTaskNoticeMessages

const ArtifactByIDStatementForTest = artifactByIDStatement

type ArtifactReadForTest = artifactRead

type ArtifactTextForTest = artifactText

type ArtifactUploadResponseForTest = artifactUploadResponse

type ArtifactV2ForTest = artifactV2

type ArtifactVersionTextForTest = artifactVersionText

const AsOfAnswersForTest = asOfAnswers

const AsOfNoHistoryForTest = asOfNoHistory

const AsOfParameterForTest = asOfParameter

var AsServerForTest = asServer

var AskAnswersStatementForTest = askAnswersStatement

const AskBlockNodeSQLForTest = askBlockNodeSQL

var AskEditsAndRewriteStatementForTest = askEditsAndRewriteStatement

type AskFollowersReadForTest = askFollowersRead

var AskListOrderForTest = askListOrder

type AskListV2ForTest = askListV2

type AskReadForTest = askRead

type AskRewriteAnswerForTest = askRewriteAnswer

var AskRewriteBoundForTest = askRewriteBound

type AskRewriteRunFieldsForTest struct {
	AskID  string
	Person model.Actor
	Run    string
}

func AskRewriteRunRunForTest(v *askRewriteRun) string { return v.run }

const AskRewriteStoppedForTest = askRewriteStopped

var AskRowStatementForTest = askRowStatement

const AskSnapshotV2QueryForTest = askSnapshotV2Query

var AskStateConditionForTest = askStateCondition

type AskThreadForTest = askThread

var AskThreadPageQueryAllForTest = askThreadPageQueryAll

var AskThreadRowsQueryForTest = askThreadRowsQuery

var AskV2ReadArgumentForTest = (*askV2Read).argument

var AskV2ReadCountsQueryForTest = askV2Read.countsQuery

type AskV2ReadFieldsForTest struct {
	Arguments  []any
	Conditions []string
	Order      string
	ScopeFor   *model.Actor
}

var AskV2ReadOwnerCountQueryForTest = askV2Read.ownerCountQuery

var AskV2ReadWhereForTest = (*askV2Read).where

var AskV2RowsQueryForTest = askV2RowsQuery

var AskWordingReadForTest = askWordingRead

type AsksWaitingCountForTest = asksWaitingCount

type AttemptClaimFieldsForTest struct {
	Attempt   int
	ClaimedAt time.Time
}

type AuthorityRuleForTest = authorityRule

type AuthorityWhereForTest = authorityWhere

type BlockSchemaReadForTest = blockSchemaRead

const BodyJSONForTest = bodyJSON

const BodyKindUnionForTest = bodyKindUnion

const BodyStateUnionForTest = bodyStateUnion

type BroadcastExclusionForTest = broadcastExclusion

type BroadcastReadForTest = broadcastRead

type BroadcastTargetFieldsForTest struct {
	SessionID string
	Title     string
}

type BroadcastTargetForTest = broadcastTarget

var BuildGoingCatalogueForTest = buildGoingCatalogue

var BuiltDisplayTreesForTest = builtDisplayTrees

const CallerAccessAccountForTest = callerAccessAccount

const CallerAdminApproveForTest = callerAdminApprove

const CallerAdminForTest = callerAdmin

const CallerBearerForTest = callerBearer

const CallerBoxSessionForTest = callerBoxSession

const CallerBrowserForTest = callerBrowser

const CallerBrowserSignInForTest = callerBrowserSignIn

const CallerExclusionRosterReaderForTest = callerExclusionRosterReader

const CallerFollowerForTest = callerFollower

const CallerIssuePlanForTest = callerIssuePlan

var CallerKindFactsOfForTest = callerKindFactsOf

func CallerKindFactsRefusesForTest(v *callerKindFacts) callerRefusal { return v.refuses }

func CallerKindFactsRefusesUnlistedForTest(v *callerKindFacts) bool { return v.refusesUnlisted }

type CallerKindForTest = callerKind

const CallerLegionDaemonForTest = callerLegionDaemon

const CallerNamedSessionForTest = callerNamedSession

const CallerNoneForTest = callerNone

const CallerNoticeDaemonForTest = callerNoticeDaemon

const CallerOwnSessionForTest = callerOwnSession

const CallerPersonApproveForTest = callerPersonApprove

const CallerPersonForTest = callerPerson

const CallerPersonalCredentialForTest = callerPersonalCredential

const CallerPrivacyStoreForTest = callerPrivacyStore

const CallerProjectDaemonForTest = callerProjectDaemon

const CallerProjectRepositoryReaderForTest = callerProjectRepositoryReader

const CallerProvenSessionForTest = callerProvenSession

const CallerReportDaemonForTest = callerReportDaemon

const CallerReportSessionForTest = callerReportSession

const CallerResultsTokenForTest = callerResultsToken

const CallerRoleHolderDaemonForTest = callerRoleHolderDaemon

var CallerRuleAuthForTest = callerRuleAuth

type CallerRuleForTest = callerRule

var CallerRuleRefusalCodeForTest = callerRuleRefusalCode

var CallerRuleScopesForTest = callerRuleScopes

const CallerServiceAloneForTest = callerServiceAlone

const CallerSessionMoveConsumerForTest = callerSessionMoveConsumer

const CallerSettingsOrControllerForTest = callerSettingsOrController

const CallerSignedInForTest = callerSignedIn

const CallerStepWriterForTest = callerStepWriter

const CallerUnscopedForTest = callerUnscoped

const CallerWorkflowWaitSessionForTest = callerWorkflowWaitSession

type CheckBlockRefForTest = checkBlockRef

type CheckResultDryRunForTest = checkResultDryRun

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

type CheckStatePullRequestFieldsForTest struct {
	IsFormer  bool
	Number    int
	RowRepo   string
	WholeRead string
}

type CheckStatePullRequestForTest = checkStatePullRequest

type CheckStatesComputedFieldsForTest struct {
	Artifact      *string
	BasisOwed     *string
	Heads         []headStates
	PullScopeOwed []string
	RecheckJoined bool
}

func CheckStatesComputedHeadsForTest(v *checkStatesComputed) []headStates { return v.heads }

func CheckStatesHooksAfterComputeForTest(v *checkStatesHooks) *func(issue string) {
	return &v.afterCompute
}

type CheckStatesHooksForTest = checkStatesHooks

func CheckStatesHooksWaitingForTest(v *checkStatesHooks) *func(at time.Time, ok bool) {
	return &v.waiting
}

var CheckStatesProductionForTest = checkStatesProduction

type CheckStatesScheduleFieldsForTest struct {
	Batch    int
	MinGap   time.Duration
	Part     int
	Retry    time.Duration
	RetryMax time.Duration
	Rounds   int
}

func CheckStatesSchedulePartForTest(v *checkStatesSchedule) *int { return &v.part }

func CheckStatesScheduleRetryForTest(v *checkStatesSchedule) *time.Duration { return &v.retry }

func CheckStatesScheduleRoundsForTest(v *checkStatesSchedule) *int { return &v.rounds }

var CheckStatesSerialForTest = checkStatesSerial

func CheckStatesSettledEventsForTest(v *checkStatesSettled) int { return v.events }

func CheckStatesSettledPartsForTest(v *checkStatesSettled) int { return v.parts }

func CheckStatesSettlerCiRecordsForTest(v *checkStatesSettler) *delivery.CIRecords {
	return &v.ciRecords
}

var CheckStatesSettlerComputeForTest = (*checkStatesSettler).compute

type CheckStatesSettlerForTest = checkStatesSettler

func CheckStatesSettlerHooksForTest(v *checkStatesSettler) *checkStatesHooks { return &v.hooks }

var CheckStatesSettlerPassForTest = (*checkStatesSettler).pass

var CheckStatesSettlerPublishForTest = (*checkStatesSettler).publish

var CheckStatesSettlerSettleForTest = (*checkStatesSettler).settle

var CheckStatesSettlerSettleRoundForTest = (*checkStatesSettler).settleRound

const CiCaseNotCompletedForTest = ciCaseNotCompleted

const CiPassAbandonedForTest = ciPassAbandoned

const CiPassRunningForTest = ciPassRunning

const CiReconcileLeaseForTest = ciReconcileLease

const CiSupersededFailureForTest = ciSupersededFailure

const CloseOutcomeClosedForTest = closeOutcomeClosed

const CloseOutcomeRefusedForTest = closeOutcomeRefused

var ClosureBoundHitForTest = closureBoundHit

const CodeNodeGoneForTest = codeNodeGone

var CodePairForTest = codePair

const CodeStateNotPermittedForTest = codeStateNotPermitted

const CodeVisibilityWiderThanParentForTest = codeVisibilityWiderThanParent

var CommentBodyV2EtagForTest = commentBodyV2.etag

type CommentBodyV2ForTest = commentBodyV2

func CommentBodyV2RevisionForTest(v *commentBodyV2) *int { return &v.revision }

type CommentInputForTest = commentInput

const CommentListCacheBytesForTest = commentListCacheBytes

var CommentListCacheGetForTest = (*commentListCache).get

type CommentListKeyFieldsForTest struct {
	Filter string
	Owner  string
	Trees  bool
}

type CommentListWarmPlanFieldsForTest struct {
	Active      time.Duration
	Lists       int
	MinComments int
}

type CommentReadForTest = commentRead

type CommentRelayFieldsForTest struct {
	Actor   model.Actor
	Comment model.Comment
	Intent  model.DeliveryIntent
	S       *server
}

const CommentRowQueryForTest = commentRowQuery

func CommentStoreWriteWrittenForTest(v *commentStoreWrite) graphstore.Uncaused { return v.written }

var CommentStoredForTest = commentStored

type CommentThreadFollowerForTest = commentThreadFollower

type CommentThreadFollowersForTest = commentThreadFollowers

const CommentThreadRepliesQueryForTest = commentThreadRepliesQuery

type ComponentsInputForTest = componentsInput

var CompressAnswersForTest = compressAnswers

const CompressedEncodingForTest = compressedEncoding

const CompressibleMinimumForTest = compressibleMinimum

type ConstraintReadForTest = constraintRead

const ControllerRuleForTest = controllerRule

var CountBM25ForTest = countBM25

var CutTextForTest = cutText

var DecisionEntriesReadForTest = decisionEntriesRead

type DecisionEntryForTest = decisionEntry

var DeclaredRouteForTest = declaredRoute

var DecodeNodeAddressForTest = decodeNodeAddress

var DecodeV2RequestForTest = decodeV2Request

const DefaultListLimitForTest = defaultListLimit

const DefaultStreamHeartbeatForTest = defaultStreamHeartbeat

type DefinitionAgentForTest = definitionAgent

const DefinitionAgentNoneForTest = definitionAgentNone

const DefinitionAgentWaitingForTest = definitionAgentWaiting

const DefinitionDefiningForTest = definitionDefining

type DefinitionReadForTest = definitionRead

var DelegationRefusalForTest = delegationRefusal

const DeliveryCauseChangeForTest = deliveryCauseChange

type DeliveryFreshnessHeardForTest = deliveryFreshnessHeard

func DeliveryFreshnessHeardLastErrorForTest(v *deliveryFreshnessHeard) *string { return v.lastError }

func DeliveryFreshnessHeardLastEventAtForTest(v *deliveryFreshnessHeard) *time.Time {
	return v.lastEventAt
}

func DeliveryFreshnessHeardLastReconcileAtForTest(v *deliveryFreshnessHeard) *time.Time {
	return v.lastReconcileAt
}

func DeliveryFreshnessHeardUnfetchableForTest(v *deliveryFreshnessHeard) int { return v.unfetchable }

func DeliveryHubBackoffForTest(v *deliveryHub) *func(attempt int) time.Duration { return &v.backoff }

var DeliveryHubCatchUpNowForTest = (*deliveryHub).catchUpNow

func DeliveryHubClockForTest(v *deliveryHub) *hubClock { return &v.clock }

func DeliveryHubDialForTest(v *deliveryHub) *func(ctx context.Context) (*pgx.Conn, error) {
	return &v.dial
}

type DeliveryHubForTest = deliveryHub

func DeliveryHubGenerationForTest(v *deliveryHub) *hubGeneration { return v.generation }

func DeliveryHubLifetimeForTest(v *deliveryHub) context.Context { return v.lifetime }

func DeliveryHubMuForTest(v *deliveryHub) *sync.Mutex { return &v.mu }

func DeliveryHubNoteCauseForTest(v *deliveryHubNote) string { return v.cause }

func DeliveryHubNoteEventIDForTest(v *deliveryHubNote) int64 { return v.eventID }

type DeliveryHubNoteForTest = deliveryHubNote

func DeliveryHubNoteViewForTest(v *deliveryHubNote) string { return v.view }

func DeliveryHubNoteWhatForTest(v *deliveryHubNote) string { return v.what }

func DeliveryHubObserveForTest(v *deliveryHub) *func(deliveryHubNote) { return &v.observe }

func DeliveryHubServerForTest(v *deliveryHub) *server { return v.server }

func DeliveryHubWaitFuncForTest(v *deliveryHub) func() { return v.wait }

func DeliveryLiveClassesListsForTest(v *deliveryLiveClasses) []string { return v.lists }

func DeliveryLiveClassesOutForTest(v *deliveryLiveClasses) []string { return v.out }

func DeliveryLiveClassesReadOfForTest(v deliveryLiveClasses) func(h *deliveryHub, ctx context.Context, spec deliveryLiveSpec, now time.Time, into *deliveryViewRead) (any, error) {
	return v.read
}

func DeliveryLiveClassesWholeForTest(v *deliveryLiveClasses) map[string][]string { return v.whole }

func DeliveryLiveEncodedBodyForTest(v *deliveryLiveEncoded) json.RawMessage { return v.body }

type DeliveryLiveEncodedForTest = deliveryLiveEncoded

func DeliveryLiveEncodedKindForTest(v *deliveryLiveEncoded) string { return v.kind }

var DeliveryLiveItemIDForTest = deliveryLiveItemID

var DeliveryLiveKindsForTest = deliveryLiveKinds

const DeliveryLiveMeasuresForTest = deliveryLiveMeasures

const DeliveryLivePipelineForTest = deliveryLivePipeline

func DeliveryLiveSpecAtForTest(v *deliveryLiveSpec) **time.Time { return &v.at }

var DeliveryLiveSpecClassesForTest = deliveryLiveSpec.classes

type DeliveryLiveSpecFieldsForTest struct {
	At      *time.Time
	From    time.Time
	Issue   string
	Kind    string
	Preset  int
	Project string
	Query   url.Values
	Reader  *model.Actor
	To      time.Time
	Visible []string
}

func DeliveryLiveSpecFromForTest(v *deliveryLiveSpec) *time.Time { return &v.from }

func DeliveryLiveSpecKeyForTest(v *deliveryLiveSpec) string { return v.key }

func DeliveryLiveSpecKindForTest(v *deliveryLiveSpec) string { return v.kind }

func DeliveryLiveSpecProjectForTest(v *deliveryLiveSpec) string { return v.project }

var DeliveryLiveSpecSeenByForTest = (*deliveryLiveSpec).seenBy

func DeliveryLiveSpecToForTest(v *deliveryLiveSpec) *time.Time { return &v.to }

const DeliveryLiveTimelineForTest = deliveryLiveTimeline

var DeliveryOutcomeForTest = deliveryOutcome

type DeliveryRankDecisionForTest = deliveryRankDecision

type DeliveryRankOrderRequestForTest = deliveryRankOrderRequest

type DeliveryRankRequestForTest = deliveryRankRequest

type DeliveryRankUnreadForTest = deliveryRankUnread

type DeliverySubscriptionForTest = deliverySubscription

func DeliveryTargetResolveErrorForTest(v *deliveryTarget) string { return v.resolveError }

func DeliveryTargetSessionIDForTest(v *deliveryTarget) string { return v.sessionID }

func DeliveryViewComputingForTest(v *deliveryView) bool { return v.computing }

func DeliveryViewDirtyForTest(v *deliveryView) bool { return v.dirty }

var DeliveryViewDueAtForTest = (*deliveryView).dueAt

type DeliveryViewForTest = deliveryView

type DeliveryViewReadForTest = deliveryViewRead

type DeliveryWriteForTest = deliveryWrite

type DeploysResponseForTest = deploysResponse

var DepsCiEvidenceForTest = Deps.ciEvidence

var DepsSystemWorkForTest = Deps.systemWork

var DerefForTest = deref

var DisplayTreeReaderResolveForTest = (*displayTreeReader).resolve

const DisplayTreesHeaderForTest = displayTreesHeader

var DocumentOwnerForTest = documentOwner

var DocumentRowOfForTest = documentRowOf

var DocumentSocketPathForTest = documentSocketPath

var DocumentSubscriberBaseForTest = documentSubscriberBase

var DueMarksOfForTest = dueMarksOf

var DuplicateEqualLexemesQueryForTest = duplicateEqualLexemesQuery

var DuplicateGateTextForTest = duplicateGateText

const DuplicateNudgeScoreForTest = duplicateNudgeScore

const DuplicateRefuseScoreForTest = duplicateRefuseScore

type EditArtifactResponseForTest = editArtifactResponse

var EncodeDeliveryBodyForTest = encodeDeliveryBody

var EncodeJSONForTest = encodeJSON

var EncodeListAnswerForTest = encodeListAnswer

var EncodeLiveEventForTest = encodeLiveEvent

var EndGoingRunForTest = endGoingRun

var EntryFactKindsForTest = entryFactKinds

var ErrClosureBudgetSpentForTest = errClosureBudgetSpent

var ErrQueuedPublishNotStartedAtExitForTest = errQueuedPublishNotStartedAtExit

var ErrQueuedPublishWaitAtExitForTest = errQueuedPublishWaitAtExit

var ErrReportStaleForTest = errReportStale

var ErrRequestKeyTakenOverForTest = errRequestKeyTakenOver

type ErrorBodyForTest = errorBody

var ErrorfForTest = errorf

var EventDisplayTreesForTest = eventDisplayTrees

const EventSelectForTest = eventSelect

func EventStreamRelayAroundReadForTest(v *eventStreamRelay) *func() (ended func()) {
	return &v.aroundRead
}

func EventStreamRelayDialForTest(v *eventStreamRelay) *func(ctx context.Context) (*pgx.Conn, error) {
	return &v.dial
}

type EventStreamRelayForTest = eventStreamRelay

func EventStreamRelayGenerationForTest(v *eventStreamRelay) *relayGeneration { return v.generation }

func EventStreamRelayMuForTest(v *eventStreamRelay) *sync.Mutex { return &v.mu }

func EventStreamRelayRunningForTest(v *eventStreamRelay) *duty.Work { return &v.running }

var EventStreamRelaySubscribeForTest = (*eventStreamRelay).subscribe

func EventStreamRelayWaitFuncForTest(v *eventStreamRelay) func() { return v.wait }

var EveryIssueReadPartForTest = everyIssueReadPart

var EveryReaderForTest = everyReader

var EveryRouteOwnerRulesForTest = everyRouteOwnerRules

var FailedAttemptTimesSQLForTest = failedAttemptTimesSQL

var FirstTermForTest = firstTerm

var FixedRelatedViewerForTest = fixedRelatedViewer

var FootnoteParseOfForTest = footnoteParseOf

type ForeignChildOpenErrorForTest = foreignChildOpenError

var GateReaderRecordTaskCarryForTest = (*GateReader).recordTaskCarry

func GateReaderSForTest(v *GateReader) *server { return v.s }

type GitHubSnippetAnswerForTest = gitHubSnippetAnswer

func GitHubSnippetFilesComparedForTest(v *gitHubSnippetFiles) *func() { return &v.compared }

func GitHubSnippetFilesFilesForTest(v *gitHubSnippetFiles) *bytelru.Cache[string, string] {
	return v.files
}

func GitHubSnippetFilesGenerationsForTest(v *gitHubSnippetFiles) map[string]int64 {
	return v.generations
}

func GitHubSnippetFilesMuForTest(v *gitHubSnippetFiles) *sync.Mutex { return &v.mu }

var GoRunGoneForTest = goRunGone

type GoingActionV2ForTest = goingActionV2

const GoingActionsPathForTest = goingActionsPath

const GoingCataloguePathForTest = goingCataloguePath

type GoingEventForTest = goingEvent

const GoingGoneBatchForTest = goingGoneBatch

type GoingGrantFieldsForTest struct {
	Expires    *time.Time
	Generation *int64
	Kind       string
	Login      string
}

const GoingGrantSignInForTest = goingGrantSignIn

var GoingItemTextForTest = goingItemText

var GoingNextFrameForTest = goingNextFrame

type GoingRequestForTest = goingRequest

type GoingReviewInputForTest = goingReviewInput

func GoingRunGoneRemovedForTest(v *goingRunGone) bool { return v.removed }

func GoingRunGoneStatedForTest(v *goingRunGone) bool { return v.stated }

type GoingRunInputForTest = goingRunInput

type GraphExcerptReadForTest = graphExcerptRead

type GraphReferencesReadForTest = graphReferencesRead

var HandoffPointerTokenForTest = handoffPointerToken

const HandoffProofFieldForTest = handoffProofField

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

const HeadlineOptionsForTest = headlineOptions

type HeldRequestKeyFieldsForTest struct {
	Kept     bool
	Recovery json.RawMessage
	Response []byte
	Status   *int
}

var HoldListedProjectForTest = holdListedProject

var HoldsForForTest = holdsFor

var HoldsSegmentsForTest = holdsSegments

type HubClockOfFieldsForTest struct {
	Clock clock.Clock
}

func HubGenerationChangeForTest(v *hubGeneration) *delivery.ChangeCursor { return &v.change }

func HubGenerationConnectedForTest(v *hubGeneration) chan struct{} { return v.connected }

func HubGenerationFreshForTest(v *hubGeneration) deliveryFreshnessHeard { return v.fresh }

func HubGenerationP0ForTest(v *hubGeneration) map[string]struct{} { return v.p0 }

func HubGenerationViewsForTest(v *hubGeneration) map[string]*deliveryView { return v.views }

func HubGenerationWakeChangesForTest(v *hubGeneration) chan struct{} { return v.wakeChanges }

type HubTimerForTest = hubTimer

type InboxAskForTest = inboxAsk

type InboxCountRowForTest = inboxCountRow

const InboxDismissAgentPrefixForTest = inboxDismissAgentPrefix

const InboxDismissReplyPrefixForTest = inboxDismissReplyPrefix

const InboxReadLockThreadsForTest = inboxReadLockThreads

var InboxRowsQueryForTest = inboxRowsQuery

var IndexedCheckBlockForTest = indexedCheckBlock

var InsufficientScopeChallengeForTest = insufficientScopeChallenge

var IntPointersEqualForTest = intPointersEqual

var IntentStateForOutcomeForTest = intentStateForOutcome

var IntervalOfForTest = intervalOf

func IssueActorRoleRoleForTest(v *issueActorRole) string { return v.role }

type IssueAskRowForTest = issueAskRow

type IssueCheckResultsForTest = issueCheckResults

type IssueCloseBlockerForTest = issueCloseBlocker

type IssueCloseRecordForTest = issueCloseRecord

type IssueCloseRefusalBodyForTest = issueCloseRefusalBody

type IssueCloseStateForTest = issueCloseState

type IssueConstraintsForTest = issueConstraints

type IssueDecisionsForTest = issueDecisions

type IssueDesignGateForTest = issueDesignGate

type IssueDesignGatesForTest = issueDesignGates

const IssueHeldQueryForTest = issueHeldQuery

type IssueListPageV2ForTest = issueListPageV2

var IssueOwnerForTest = issueOwner

type IssueProposedForTest = issueProposed

type IssueRefResolvedForTest = issueRefResolved

type IssueRoleHolderForTest = issueRoleHolder

type IssueRoleHolderRecordForTest = issueRoleHolderRecord

type IssueRoleHolderSetEntryForTest = issueRoleHolderSetEntry

type IssueRoleHolderSetForTest = issueRoleHolderSet

type IssueRoleHolderSetRecordForTest = issueRoleHolderSetRecord

type IssueRoleHoldersChangeForTest = issueRoleHoldersChange

type IssueRoleHoldersForTest = issueRoleHolders

var IssueSubscriberBaseForTest = issueSubscriberBase

type IssueWorkflowSnapshotForTest = issueWorkflowSnapshot

var ItemBlockRowsQueriesForTest = itemBlockRowsQueries

var ItemBodyBlockForTest = itemBodyBlock

type JsonArtifactUploadForTest = jsonArtifactUpload

var JsonBodyLimitForTest = jsonBodyLimit

const KeptRefusalWithheldForTest = keptRefusalWithheld

var KeyedBodyCloseForTest = (*keyedBody).close

const KeyedBodyInMemoryForTest = keyedBodyInMemory

var KeyedMethodForTest = keyedMethod

type KeyedRouteForTest = keyedRoute

const KindCollectionForTest = kindCollection

const KindComputationForTest = kindComputation

const KindItemForTest = kindItem

const KindStateForTest = kindState

type KnownSessionForTest = knownSession

const KnownSessionIDMaxForTest = knownSessionIDMax

type KnownSessionsForTest = knownSessions

type LazyViewerForTest = lazyViewer

type LegionBoardCardForTest = legionBoardCard

type LegionBoardResponseForTest = legionBoardResponse

const LegionBoardTelemetryDaysForTest = legionBoardTelemetryDays

type LegionBoardTelemetryForTest = legionBoardTelemetry

const LegionBoardViewForTest = legionBoardView

var LegionDaemonSessionOfForTest = legionDaemonSessionOf

const LegionDaemonSessionPrefixForTest = legionDaemonSessionPrefix

const LegionIssueViewForTest = legionIssueView

var LegionManagedStatusForTest = legionManagedStatus

type LegionOutageRecordForTest = legionOutageRecord

var LegionProjectOfForTest = legionProjectOf

var LegionRoleTokenOfForTest = legionRoleTokenOf

type LensFindingForTest = lensFinding

type LensFindingReadForTest = lensFindingRead

type LensInvokedForTest = lensInvoked

type LensKindSourceReadForTest = lensKindSourceRead

type LensReadForTest = lensRead

var LineWordsDropsForTest = lineWords.drops

var LineWordsForForTest = lineWordsFor

var LineWordsKeepForTest = lineWords.keep

type ListAnswerBytesForTest = listAnswerBytes

var ListAnswerCacheAnsweredForTest = (*listAnswerCache).answered

const ListAnswerCacheBytesForTest = listAnswerCacheBytes

type ListBoundsForTest = listBounds

const ListenerTakeoverWindowForTest = listenerTakeoverWindow

const LiveAgentViewForTest = liveAgentView

const LiveEndedBehindForTest = liveEndedBehind

var LiveEventFrameForTest = liveEventFrame

const LiveEventsBufferForTest = liveEventsBuffer

var LiveEventsStartForTest = liveEventsStart

const LiveEventsViewForTest = liveEventsView

type LiveKindFieldsForTest struct {
	Resumes bool
	Start   func(ctx context.Context, stream liveStreamer, sub string, view LiveView, resume *EventsLiveResume) (liveSubscription, *LiveError)
}

type LiveKindForTest = liveKind

func LiveSocketCtxForTest(v *liveSocket) context.Context { return v.ctx }

type LiveSocketForTest = liveSocket

const LiveSocketPatternForTest = liveSocketPattern

func LiveSocketQueueForTest(v *liveSocket) chan any { return v.queue }

var LiveSocketSetAllForTest = (*liveSocketSet).all

func LiveSocketStreamForTest(v *liveSocket) *chan liveStreamFrame { return &v.stream }

type LiveStreamerForTest = liveStreamer

type LiveSubscriptionForTest = liveSubscription

type LiveSubscriptionStreamFieldsForTest struct {
	Socket *liveSocket
}

var LoadArtifactRowByIDForTest = loadArtifactRowByID

var LoadMessageDeliveryAttemptForTest = loadMessageDeliveryAttempt

const LocalSettingSQLForTest = localSettingSQL

var LockAgentArtifactsForTest = lockAgentArtifacts

var LockDeploymentIssueDependenciesForTest = lockDeploymentIssueDependencies

var LockGitHubIssueLinksForTest = lockGitHubIssueLinks

var LockIssueOwnersForTest = lockIssueOwners

var LockPatchOwnersForTest = lockPatchOwners

var LockPersonMarksForTest = lockPersonMarks

var LockProjectIssueDependenciesForTest = lockProjectIssueDependencies

var LockProvenSessionsForTest = lockProvenSessions

type LoneCRWarnerForTest = loneCRWarner

var LostReaderObserverForTest = &lostReaderObserver

const MaintenanceLeaseForTest = maintenanceLease

var MaintenancePassForTest = maintenancePass

type MarkUpdatesV2ForTest = markUpdatesV2

type MarkV2ForTest = markV2

const MarkdownRoundTripLimitForTest = markdownRoundTripLimit

type MarkdownRoundTripResponseForTest = markdownRoundTripResponse

const MarksAloneForTest = marksAlone

const MaxAskInputUnitsForTest = maxAskInputUnits

const MaxDocumentMarkdownBytesForTest = maxDocumentMarkdownBytes

const MaxEventReplayForTest = maxEventReplay

const MaxIntegerColumnForTest = maxIntegerColumn

const MaxJSONRequestBytesForTest = maxJSONRequestBytes

const MaxLiveReplayForTest = maxLiveReplay

const MaxNewArtifactKeyBytesForTest = maxNewArtifactKeyBytes

type MeInboxForTest = meInbox

type MeV2ForTest = meV2

const MeaningEveryProjectForTest = meaningEveryProject

const MeaningOneProjectForTest = meaningOneProject

const MeaningOneProjectJoinedForTest = meaningOneProjectJoined

type MeaningProjectScopeForTest = meaningProjectScope

var MembersDeclaredByForTest = membersDeclaredBy

const MessageDeliveryColumnsForTest = messageDeliveryColumns

type MessageReadForTest = messageRead

type MessageRecoveryForTest = messageRecovery

type MessageRelayFieldsForTest struct {
	Actor   model.Actor
	Intent  model.DeliveryIntent
	Message model.Message
	S       *server
}

type MountFieldsForTest struct {
	Route *apiRoute
}

type MountForTest = mount

type MountKeyForTest = mountKey

var MountRowForTest = mountRow

type MovedApprovalRequestForTest = movedApprovalRequest

var MustV2DecoderForTest = mustV2Decoder

var MyAgentDismissedRowsQueryForTest = myAgentDismissedRowsQuery

var MyAgentPageQueryForTest = myAgentPageQuery

var MyRepliesCountQueryForTest = myRepliesCountQuery

const MyRepliesDismissedPageForTest = myRepliesDismissedPage

var MyRepliesDismissedPageQueryForTest = myRepliesDismissedPageQuery

var MyRepliesPageQueryForTest = myRepliesPageQuery

const MyRepliesStateInboxForTest = myRepliesStateInbox

const MyRepliesStateUnreadForTest = myRepliesStateUnread

type MyReviewsReadForTest = myReviewsRead

var NatsExitWaitArmForTest = (*natsExitWait).arm

var NearCopyCheckUnrecordedForTest = nearCopyCheckUnrecorded

const NearCopyNotMadeBoundForTest = nearCopyNotMadeBound

var NearCopyScoreTermsForTest = nearCopyScoreTerms

var NewAgentTokenForTest = newAgentToken

func NewApiRouteForTest(f ApiRouteFieldsForTest) *apiRoute {
	return &apiRoute{ApproveApprovalAsks: f.ApproveApprovalAsks, ApproveStates: f.ApproveStates, Delegation: f.Delegation, Successor: f.Successor, Version: f.Version, columns: f.Columns, routeRow: f.RouteRow}
}

func NewAskRewriteRunForTest(f AskRewriteRunFieldsForTest) *askRewriteRun {
	return &askRewriteRun{askID: f.AskID, person: f.Person, run: f.Run}
}

func NewAskV2ReadForTest(f AskV2ReadFieldsForTest) *askV2Read {
	return &askV2Read{arguments: f.Arguments, conditions: f.Conditions, order: f.Order, scopeFor: f.ScopeFor}
}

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

func NewCheckStatePullRequestForTest(f CheckStatePullRequestFieldsForTest) *checkStatePullRequest {
	return &checkStatePullRequest{isFormer: f.IsFormer, number: f.Number, rowRepo: f.RowRepo, wholeRead: f.WholeRead}
}

func NewCheckStatesComputedForTest(f CheckStatesComputedFieldsForTest) *checkStatesComputed {
	return &checkStatesComputed{artifact: f.Artifact, basisOwed: f.BasisOwed, heads: f.Heads, pullScopeOwed: f.PullScopeOwed, recheckJoined: f.RecheckJoined}
}

func NewCheckStatesScheduleForTest(f CheckStatesScheduleFieldsForTest) *checkStatesSchedule {
	return &checkStatesSchedule{batch: f.Batch, minGap: f.MinGap, part: f.Part, retry: f.Retry, retryMax: f.RetryMax, rounds: f.Rounds}
}

var NewCheckStatesSettlerForTest = newCheckStatesSettler

var NewCommentListCacheForTest = newCommentListCache

func NewCommentListKeyForTest(f CommentListKeyFieldsForTest) *commentListKey {
	return &commentListKey{filter: f.Filter, owner: f.Owner, trees: f.Trees}
}

func NewCommentListWarmPlanForTest(f CommentListWarmPlanFieldsForTest) *commentListWarmPlan {
	return &commentListWarmPlan{active: f.Active, lists: f.Lists, minComments: f.MinComments}
}

func NewCommentRelayForTest(f CommentRelayFieldsForTest) *commentRelay {
	return &commentRelay{actor: f.Actor, comment: f.Comment, intent: f.Intent, s: f.S}
}

var NewDeliveryHubForTest = newDeliveryHub

func NewDeliveryLiveSpecForTest(f DeliveryLiveSpecFieldsForTest) *deliveryLiveSpec {
	return &deliveryLiveSpec{at: f.At, from: f.From, issue: f.Issue, kind: f.Kind, preset: f.Preset, project: f.Project, query: f.Query, reader: f.Reader, to: f.To, visible: f.Visible}
}

var NewEventStreamRelayForTest = newEventStreamRelay

func NewGoingGrantForTest(f GoingGrantFieldsForTest) *goingGrant {
	return &goingGrant{expires: f.Expires, generation: f.Generation, kind: f.Kind, login: f.Login}
}

func NewHeadStatesForTest(f HeadStatesFieldsForTest) *headStates {
	return &headStates{checks: f.Checks, head: f.Head, pullChecks: f.PullChecks, pullRequests: f.PullRequests, repo: f.Repo, states: f.States, verificationVersion: f.VerificationVersion}
}

func NewHeldRequestKeyForTest(f HeldRequestKeyFieldsForTest) *heldRequestKey {
	return &heldRequestKey{kept: f.Kept, recovery: f.Recovery, response: f.Response, status: f.Status}
}

func NewHubClockOfForTest(f HubClockOfFieldsForTest) *hubClockOf {
	return &hubClockOf{clock: f.Clock}
}

var NewListAnswerCacheForTest = newListAnswerCache

func NewLiveKindForTest(f LiveKindFieldsForTest) *liveKind {
	return &liveKind{resumes: f.Resumes, start: f.Start}
}

func NewLiveSubscriptionStreamForTest(f LiveSubscriptionStreamFieldsForTest) *liveSubscriptionStream {
	return &liveSubscriptionStream{socket: f.Socket}
}

func NewMessageRelayForTest(f MessageRelayFieldsForTest) *messageRelay {
	return &messageRelay{actor: f.Actor, intent: f.Intent, message: f.Message, s: f.S}
}

func NewMountForTest(f MountFieldsForTest) *mount {
	return &mount{route: f.Route}
}

func NewNodeStateWriteForTest(f NodeStateWriteFieldsForTest) *nodeStateWrite {
	return &nodeStateWrite{allowed: f.Allowed, at: f.At, issue: f.Issue, state: f.State, target: f.Target, who: f.Who}
}

func NewPageForTest[T any](items []T, total int, query pageQuery) page[T] {
	return newPage[T](items, total, query)
}

func NewParentChangeForTest(f ParentChangeFieldsForTest) *parentChange {
	return &parentChange{event: f.Event, parent: f.Parent}
}

func NewParentStatusRuleForTest(f ParentStatusRuleFieldsForTest) *ParentStatusRule {
	return &ParentStatusRule{projects: f.Projects}
}

func NewPastAnswerForTest(f PastAnswerFieldsForTest) *pastAnswer {
	return &pastAnswer{ResponseWriter: f.ResponseWriter, absent: f.Absent, cut: f.Cut, misnamed: f.Misnamed, route: f.Route}
}

func NewReadAttemptForTest(f ReadAttemptFieldsForTest) *readAttempt {
	return &readAttempt{began: f.Began}
}

func NewReasoningCallerForTest(f ReasoningCallerFieldsForTest) *reasoningCaller {
	return &reasoningCaller{proving: f.Proving, recorded: f.Recorded}
}

func NewReasoningNodeForTest(f ReasoningNodeFieldsForTest) *reasoningNode {
	return &reasoningNode{attributes: f.Attributes, id: f.Id, kind: f.Kind, parentID: f.ParentID, parentKind: f.ParentKind, tuples: f.Tuples, visibility: f.Visibility}
}

func NewReasoningWriteForTest(f ReasoningWriteFieldsForTest) *reasoningWrite {
	return &reasoningWrite{at: f.At, issue: f.Issue, nodes: f.Nodes, reasoningCaller: f.ReasoningCaller}
}

func NewRelatedInputForTest(f RelatedInputFieldsForTest) *relatedInput {
	return &relatedInput{excludeIssues: f.ExcludeIssues, keywordsOnly: f.KeywordsOnly, project: f.Project, question: f.Question, record: f.Record, source: f.Source, text: f.Text, title: f.Title, viewer: f.Viewer}
}

func NewRelaySettleForTest(f RelaySettleFieldsForTest) *relaySettle {
	return &relaySettle{attemptState: f.AttemptState, claim: f.Claim, envelopeID: f.EnvelopeID, intentState: f.IntentState, updateAttempt: f.UpdateAttempt}
}

func NewRequestKeyClaimForTest(f RequestKeyClaimFieldsForTest) *requestKeyClaim {
	return &requestKeyClaim{attempt: f.Attempt, createdAt: f.CreatedAt, key: f.Key, login: f.Login}
}

func NewResolvedCallerForTest(f ResolvedCallerFieldsForTest) *resolvedCaller {
	return &resolvedCaller{actor: f.Actor, err: f.Err, human: f.Human}
}

func NewResolvedMentionForTest(f ResolvedMentionFieldsForTest) *ResolvedMention {
	return &ResolvedMention{Delivery: f.Delivery, ResolveError: f.ResolveError, SessionID: f.SessionID, Target: f.Target, attemptSessionID: f.AttemptSessionID, redirect: f.Redirect}
}

func NewRouteRegistriesForTest(f RouteRegistriesFieldsForTest) *routeRegistries {
	return &routeRegistries{api: f.Api, v1Legacy: f.V1Legacy}
}

func NewRouteRegistryForTest(f RouteRegistryFieldsForTest) *routeRegistry {
	return &routeRegistry{defaults: f.Defaults, module: f.Module, rows: f.Rows}
}

func NewSearchParametersForTest(f SearchParametersFieldsForTest) *searchParameters {
	return &searchParameters{author: f.Author, clock: f.Clock, deadline: f.Deadline, display: f.Display, keywordsOnly: f.KeywordsOnly, kinds: f.Kinds, limit: f.Limit, missingIndexes: f.MissingIndexes, numberProject: f.NumberProject, offset: f.Offset, ownKeys: f.OwnKeys, project: f.Project, projects: f.Projects, reading: f.Reading, since: f.Since, status: f.Status, text: f.Text, trees: f.Trees, until: f.Until, versions: f.Versions, viewer: f.Viewer, waitForMeaning: f.WaitForMeaning, who: f.Who}
}

func NewServerForTest(f ServerFieldsForTest) *server {
	return &server{broadcastResolveBudget: f.BroadcastResolveBudget, deploysRefusal: f.DeploysRefusal, deps: f.Deps, lifetime: f.Lifetime, serverSearchState: serverSearchState{cutStatementBound: f.ServerSearchState.CutStatementBound, searchBound: f.ServerSearchState.SearchBound, searchCutKeywordBudget: f.ServerSearchState.SearchCutKeywordBudget, searchFallbackBudget: f.ServerSearchState.SearchFallbackBudget}, telemetry: f.Telemetry}
}

func NewSpecFormDocumentForTest(f SpecFormDocumentFieldsForTest) *specFormDocument {
	return &specFormDocument{artifact: f.Artifact, findings: f.Findings, specScope: f.SpecScope, version: f.Version}
}

func NewSpecFormResultForTest(f SpecFormResultFieldsForTest) *specFormResult {
	return &specFormResult{documents: f.Documents}
}

func NewSpecScopeForTest(f SpecScopeFieldsForTest) *specScope {
	return &specScope{root: f.Root, scope: f.Scope}
}

func NewStateTargetForTest(f StateTargetFieldsForTest) *stateTarget {
	return &stateTarget{address: f.Address, end: f.End, kind: f.Kind}
}

func NewStoredEndForTest(f StoredEndFieldsForTest) *storedEnd {
	return &storedEnd{id: f.Id, kind: f.Kind}
}

func NewSuggestionScheduleForTest(f SuggestionScheduleFieldsForTest) *suggestionSchedule {
	return &suggestionSchedule{minGap: f.MinGap, page: f.Page}
}

func NewSuggestionSourceForTest(f SuggestionSourceFieldsForTest) *suggestionSource {
	return &suggestionSource{actor: f.Actor, artifactID: f.ArtifactID, askID: f.AskID, issueKey: f.IssueKey, kind: f.Kind}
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

func NewV2IssueListTextKeyForTest(f V2IssueListTextKeyFieldsForTest) *v2IssueListTextKey {
	return &v2IssueListTextKey{examined: f.Examined, filters: f.Filters, routes: f.Routes}
}

func NewV2RequestForTest(f V2RequestFieldsForTest) *v2Request {
	return &v2Request{body: f.Body, bodyRead: f.BodyRead, members: f.Members}
}

var NextUTCMidnightForTest = nextUTCMidnight

const NoAdvancesFilterForTest = noAdvancesFilter

const NoCommitNamedForTest = noCommitNamed

const NoPlanTaskReasonForTest = noPlanTaskReason

type NodeLensesForTest = nodeLenses

var NodeNotFoundForTest = nodeNotFound

type NodeStateWriteFieldsForTest struct {
	Allowed func(stored graphstore.Node) error
	At      time.Time
	Issue   string
	State   string
	Target  stateTarget
	Who     model.Actor
}

type NodeStateWrittenForTest = nodeStateWritten

var NullableTextForTest = nullableText

var ObserveSnapshotOnceBeganForTest = &observeSnapshotOnceBegan

const OnlyV2ForTest = onlyV2

var OpenAPIDocumentPathOfForTest = openAPIDocumentPathOf

func OpenAPIEmitterFailuresForTest(v *openAPIEmitter) []string { return v.failures }

type OpenAskForTest = openAsk

type OpenAskOwnerForTest = openAskOwner

type OpenAsksResponseForTest = openAsksResponse

var OpenAsksStatementForTest = openAsksStatement

const OptionIncludeChildrenForTest = optionIncludeChildren

const OptionUnlinkChildrenForTest = optionUnlinkChildren

var OutsideProjectScopeErrorForTest = outsideProjectScopeError

var OwnerEventForTest = owner.event

type OwnerForTest = owner

var OwnerOfForTest = ownerOf

var PackageRegistriesForTest = packageRegistries

type PageForTest[T any] = page[T]

type PageQueryForTest = pageQuery

type ParentChangeFieldsForTest struct {
	Event  int64
	Parent string
}

const ParentDepthCapForTest = parentDepthCap

var ParentHistoryArrivalForTest = parentHistory.arrival

type ParentHistoryForTest = parentHistory

var ParentStatusRuleActorForTest = parentStatusRuleActor

type ParentStatusRuleFieldsForTest struct {
	Projects []string
}

var ParseDeliveryLiveViewForTest = parseDeliveryLiveView

var ParseDeliveryWindowForTest = parseDeliveryWindow

var ParseIssuePriorityForTest = parseIssuePriority

var ParseIssueRepoForTest = parseIssueRepo

var ParseMyAnswersPageForTest = parseMyAnswersPage

var ParseOptionalRFC3339ForTest = parseOptionalRFC3339

var ParsePremortemForTest = parsePremortem

var ParseSpecRootsForTest = parseSpecRoots

const PartBodyForTest = partBody

const PartQueryForTest = partQuery

type PastAnswerFieldsForTest struct {
	ResponseWriter http.ResponseWriter
	Absent         []asof.AbsentField
	Cut            asof.Cut
	Misnamed       func(route string, problem string)
	Route          string
}

var PastWaitingOnStatementForTest = pastWaitingOnStatement

var PersonCredentialForTest = personCredential

type PersonNodeForTest = personNode

const PersonNodeTitleRunesForTest = personNodeTitleRunes

type PersonNodesForTest = personNodes

const PointerAppendForTest = pointerAppend

const PointerRetargetForTest = pointerRetarget

type PointerWrittenForTest = pointerWritten

type PostHistoryReadForTest = postHistoryRead

const PremortemConvertRouteForTest = premortemConvertRoute

var PremortemLensVerdictForTest = premortem.lensVerdict

func PremortemRiskEarlyWarningForTest(v *premortemRisk) string { return v.earlyWarning }

func PremortemRiskHeadingForTest(v *premortemRisk) string { return v.heading }

func PremortemRiskPreventionForTest(v *premortemRisk) string { return v.prevention }

func PremortemRisksForTest(v *premortem) []premortemRisk { return v.risks }

type PreparedPullForTest = preparedPull

const PriceUnheldTermsForTest = priceUnheldTerms

type PriorityReadAnswerForTest = priorityReadAnswer

var PriorityReadBatchForTest = priorityReadBatch

var PriorityReadQueryForTest = priorityReadQuery

const PriorityReadStatementTimeoutForTest = priorityReadStatementTimeout

const PrioritySideDropForTest = prioritySideDrop

type PrioritySideForTest = prioritySide

const PrioritySideKeepForTest = prioritySideKeep

const PrioritySideOfStatisticsForTest = prioritySideOfStatistics

type ProjectDefaultRepositoryForTest = projectDefaultRepository

var ProjectKeptIssueKeysForTest = projectKeptIssueKeys

const ProjectPathArtifactForTest = projectPathArtifact

const ProjectPathAskForTest = projectPathAsk

const ProjectPathCommentForTest = projectPathComment

type ProjectPathForTest = projectPath

const ProjectPathIssueForTest = projectPathIssue

const ProjectPathMessageForTest = projectPathMessage

const ProjectPathNoneForTest = projectPathNone

const ProjectPathProjectForTest = projectPathProject

const ProjectPathResultForTest = projectPathResult

const ProjectPrivacyAckPatternForTest = projectPrivacyAckPattern

const ProjectPrivacyStatePatternForTest = projectPrivacyStatePattern

type ProjectRankOrderAnswerForTest = projectRankOrderAnswer

type QueryKeyUnknownErrorForTest = queryKeyUnknownError

type QueryerForTest = queryer

type QuestionMapReadHooksForTest = questionMapReadHooks

type QueuedLiveEventForTest = queuedLiveEvent

func QueuedLiveEventWireForTest(v *queuedLiveEvent) LiveEventFrame { return v.wire }

type ReadAttemptFieldsForTest struct {
	Began bool
}

type ReadAttemptKeyForTest = readAttemptKey

var ReadBM25ForTest = readBM25

var ReadClassRefusalsForTest = readClassRefusals

type ReadEntryForTest = readEntry

var ReadIssueActorRoleForTest = readIssueActorRole

var ReadKeyedBodyForTest = readKeyedBody

var ReadSearchEngineForTest = readSearchEngine

var ReadVerificationApprovalForTest = readVerificationApproval

const ReadWritesNothingForTest = readWritesNothing

const ReadWritesStateForTest = readWritesState

var ReaderArtifactAsksQueryAllForTest = readerArtifactAsksQueryAll

var ReaderIssueAsksQueryAllForTest = readerIssueAsksQueryAll

var ReadsDocumentByIDForTest = readsDocumentByID

type ReasoningCallerFieldsForTest struct {
	Proving  model.Actor
	Recorded model.Actor
}

type ReasoningNodeFieldsForTest struct {
	Attributes graphstore.Attributes
	Id         string
	Kind       string
	ParentID   string
	ParentKind string
	Tuples     []graphstore.Tuple
	Visibility string
}

type ReasoningNodeForTest = reasoningNode

type ReasoningWriteFieldsForTest struct {
	At              time.Time
	Issue           string
	Nodes           []reasoningNode
	ReasoningCaller reasoningCaller
}

var ReceivingBodiesStartForTest = (*receivingBodies).start

type ReferenceLinkReadForTest = referenceLinkRead

type ReferenceQuestionsForTest = referenceQuestions

type ReferenceReadForTest = referenceRead

const ReferenceTargetsMaxForTest = referenceTargetsMax

const ReferencesClosureBoundForTest = referencesClosureBound

var RefreshSearchTermStatsForTest = refreshSearchTermStats

var RegisterForTest = register

var RegisterWithForTest = registerWith

const RelatedCheckAllowanceForTest = relatedCheckAllowance

type RelatedExclusionForTest = relatedExclusion

const RelatedFoundForTest = relatedFound

type RelatedInputFieldsForTest struct {
	ExcludeIssues []string
	KeywordsOnly  bool
	Project       string
	Question      bool
	Record        bool
	Source        suggestionSource
	Text          string
	Title         string
	Viewer        func(context.Context) (model.Viewer, error)
}

type RelatedInputForTest = relatedInput

var RelatedKeywordMatchesQueryForTest = relatedKeywordMatchesQuery

var RelatedKeywordQueryForTest = relatedKeywordQuery

var RelatedMatchArgumentsForTest = relatedMatchArguments

var RelatedMatchKeywordsForTest = relatedMatchKeywords

var RelatedMatchesArgumentsForTest = relatedMatches.arguments

type RelatedMatchesForTest = relatedMatches

const RelatedMeaningAllowanceForTest = relatedMeaningAllowance

const RelatedMeaningAndKeywordsForTest = relatedMeaningAndKeywords

var RelatedMeaningScopedStatementForTest = relatedMeaningScopedStatement

const RelatedNoneForTest = relatedNone

const RelatedNotMadeForTest = relatedNotMade

var RelatedOtherProjectsSQLForTest = relatedOtherProjectsSQL

func RelatedStatementPlainForTest(v *relatedStatement) string { return v.plain }

type RelatedTermForTest = relatedTerm

const RelatedTermLimitForTest = relatedTermLimit

var RelatedTermSetSQLForTest = relatedTermSetSQL

type RelatedTermsForTest = relatedTerms

func RelayGenerationCursorForTest(v *relayGeneration) int64 { return v.cursor }

func RelayGenerationStreamForTest(v *relayGeneration) *events.Stream[relayedEvent] { return v.stream }

const RelayOutcomeBoundForTest = relayOutcomeBound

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

func RelaySubscriptionCancelForTest(v *relaySubscription) func() { return v.cancel }

func RelaySubscriptionEventsForTest(v *relaySubscription) <-chan relayedEvent { return v.events }

func RelaySubscriptionHeadForTest(v *relaySubscription) int64 { return v.head }

type RelayedAttemptForTest = relayedAttempt

type RelayedEventForTest = relayedEvent

var RenderCodeForTest = renderCode

var ReplayKeptMembersForTest = replayKeptMembers

var ReplyBlockOwnerForTest = replyBlockOwner

const ReplyChainQueryForTest = replyChainQuery

type RequestBodyForTest = requestBody

const RequestKeyAgentTokenForTest = requestKeyAgentToken

func RequestKeyClaimCreatedAtForTest(v *requestKeyClaim) *time.Time { return &v.createdAt }

type RequestKeyClaimFieldsForTest struct {
	Attempt   int
	CreatedAt time.Time
	Key       string
	Login     string
}

type RequestKeyClaimForTest = requestKeyClaim

type RequestKeyClaimKeyForTest = requestKeyClaimKey

type RequestViewerKeyForTest = requestViewerKey

const ResolutionAttemptsForTest = resolutionAttempts

func ResolvedCallerActorForTest(v *resolvedCaller) *model.Actor { return &v.actor }

type ResolvedCallerFieldsForTest struct {
	Actor model.Actor
	Err   error
	Human bool
}

type ResolvedCallerForTest = resolvedCaller

type ResolvedCallerKeyForTest = resolvedCallerKey

type ResolvedMentionFieldsForTest struct {
	Delivery         string
	ResolveError     string
	SessionID        *string
	Target           string
	AttemptSessionID string
	Redirect         *handoffRedirect[ResolvedMention]
}

var RetryableDeliveryFailureForTest = retryableDeliveryFailure

type ReviewerCallForTest = reviewerCall

type RiskWrittenForTest = riskWritten

const RoleHolderWaitForTest = roleHolderWait

const RoomReadIntervalForTest = roomReadInterval

func RosterCacheMuForTest(v *rosterCache) *sync.Mutex { return &v.mu }

func RosterCacheSilenceTTLForTest(v *rosterCache) *time.Duration { return &v.silenceTTL }

func RosterCacheTimeoutForTest(v *rosterCache) *time.Duration { return &v.timeout }

func RosterCacheTtlForTest(v *rosterCache) *time.Duration { return &v.ttl }

type RouteAnswerForTest = routeAnswer

var RouteDeclBodyLimitForTest = routeDecl.bodyLimit

type RouteDeclForTest = routeDecl

var RouteNameForTest = routeName

func RouteRegistriesApiForTest(v *routeRegistries) *routeRegistry { return v.api }

var RouteRegistriesDeclarationsForTest = routeRegistries.declarations

type RouteRegistriesFieldsForTest struct {
	Api      *routeRegistry
	V1Legacy *routeRegistry
}

type RouteRegistriesForTest = routeRegistries

func RouteRegistriesV1LegacyForTest(v *routeRegistries) *routeRegistry { return v.v1Legacy }

func RouteRegistryDeclsForTest(v *routeRegistry) *[]routeDecl { return &v.decls }

func RouteRegistryDefaultsForTest(v *routeRegistry) *Policy { return &v.defaults }

type RouteRegistryFieldsForTest struct {
	Defaults Policy
	Module   string
	Rows     []func(*server) routeRow
}

func RouteRegistryModuleForTest(v *routeRegistry) string { return v.module }

var RouteRegistryRowBuildersForTest = (*routeRegistry).rowBuilders

const RouteRosterQueryForTest = routeRosterQuery

func RouteRouteForTest(v *Route) *apiRoute { return &v.route }

type RouteRowForTest = routeRow

type RouteScopeSetForTest = routeScopeSet

type RouteShapeForTest = routeShape

const RunHeartbeatLapseForTest = runHeartbeatLapse

var RunMaintenanceSweepOnForTest = runMaintenanceSweepOn

type RunReportReturnInputForTest = runReportReturnInput

var RunSuggestionOutcomeSweepForTest = runSuggestionOutcomeSweep

var ScanCommentDeliveryForTest = scanCommentDelivery

var ScanMessageDeliveryForTest = scanMessageDelivery

var ScanSearchRowsForTest = scanSearchRows

const ScopeDeploymentForTest = scopeDeployment

const ScopeProjectForTest = scopeProject

const ScopeSessionForTest = scopeSession

var ScopedCommentSideTablesQueryForTest = scopedCommentSideTablesQuery

var ScopelessCredentialForTest = scopelessCredential

var SearchBM25AnyWordForTest = searchBM25AnyWord

const SearchBM25CountIndexForTest = searchBM25CountIndex

const SearchBM25NarrowForTest = searchBM25Narrow

var SearchBM25ReadArgumentsForTest = searchBM25ReadArguments

type SearchBM25ReadForTest = searchBM25Read

var SearchBM25StatementArgumentsForTest = searchBM25StatementArguments

const SearchDefaultLimitForTest = searchDefaultLimit

func SearchEngineConditionsForTest(v *searchEngine) string { return v.conditions }

func SearchEngineRankedForTest(v *searchEngine) string { return v.ranked }

var SearchFusedSQLForTest = searchFusedSQL

const SearchFusionKForTest = searchFusionK

var SearchIndexedKindsForTest = searchIndexedKinds

var SearchKeywordRankForTest = searchKeywordRank

var SearchKeywordScanForTest = &searchKeywordScan

var SearchKindsCandidateKindsForTest = searchKinds.candidateKinds

type SearchKindsForTest = searchKinds

var SearchKindsStatementsForTest = searchKinds.statements

const SearchMeaningFloorForTest = searchMeaningFloor

var SearchMeaningQueryArgumentsForTest = searchMeaningQueryArguments

var SearchMeaningRankedPageForTest = searchMeaningRankedPage

var SearchMeaningScanForTest = &searchMeaningScan

const SearchMeaningSeenParamForTest = searchMeaningSeenParam

const SearchOneProjectForTest = searchOneProject

var SearchParametersBm25ReadForTest = searchParameters.bm25Read

func SearchParametersBuiltinForTest(v *searchParameters) *bool { return &v.builtin }

type SearchParametersFieldsForTest struct {
	Author         string
	Clock          clock.Clock
	Deadline       time.Time
	Display        bool
	KeywordsOnly   bool
	Kinds          searchKinds
	Limit          int
	MissingIndexes store.SearchIndexSet
	NumberProject  string
	Offset         int
	OwnKeys        []string
	Project        string
	Projects       []string
	Reading        *searchReading
	Since          *time.Time
	Status         string
	Text           string
	Trees          bool
	Until          *time.Time
	Versions       *store.TextVersions
	Viewer         model.Viewer
	WaitForMeaning bool
	Who            model.Actor
}

type SearchParametersForTest = searchParameters

func SearchParametersKindsForTest(v *searchParameters) *searchKinds { return &v.kinds }

func SearchParametersLimitForTest(v *searchParameters) *int { return &v.limit }

func SearchParametersOffsetForTest(v *searchParameters) *int { return &v.offset }

func SearchParametersProjectForTest(v *searchParameters) *string { return &v.project }

var SearchParametersReadScanForTest = searchParameters.readScan

var SearchParametersStatementsForTest = searchParameters.statements

func SearchParametersTextForTest(v *searchParameters) *string { return &v.text }

var SearchProjectScopeOfOwnedReadableForTest = searchProjectScope.ofOwnedReadable

var SearchProjectScopeOfReadableForTest = searchProjectScope.ofReadable

var SearchQOpenerForTest = searchQOpener

var SearchQueryArgumentsForTest = searchQueryArguments

var SearchQueryBodyForTest = searchQueryBody

type SearchRecordFiltersForTest = searchRecordFilters

const SearchRecordsWindowMaxForTest = searchRecordsWindowMax

type SearchResultsV2ForTest = searchResultsV2

var SearchRowFiltersForTest = searchRowFilters

var SearchScanSettingsForTest = searchScanSettings

const SearchSeenParamForTest = searchSeenParam

const SearchSinceForTest = searchSince

const SearchStatementBoundForTest = searchStatementBound

var SearchStatementEndedForTest = searchStatementEnded

func SearchStatementsKeywordForTest(v *searchStatements) string { return v.keyword }

func SearchStatementsMeaningEveryForTest(v *searchStatements) string { return v.meaningEvery }

func SearchStatementsMeaningScopedForTest(v *searchStatements) string { return v.meaningScoped }

var SearchStatusCommentVectorSQLForTest = searchStatusCommentVectorSQL

type SearchStepForTest = searchStep

type SearchTermRefreshForTest = searchTermRefresh

const SearchTotalCapForTest = searchTotalCap

const SearchViewerForTest = searchViewer

const SearchWebsearchTextForTest = searchWebsearchText

var SeenAskStatementForTest = seenAskStatement

const SelectNowQueryForTest = selectNowQuery

func SendOutcomeDuplicateForTest(v *sendOutcome) bool { return v.duplicate }

func SendOutcomeEnvelopeIDForTest(v *sendOutcome) *string { return v.envelopeID }

func SendOutcomeFailureForTest(v *sendOutcome) string { return v.failure }

type SendOutcomeForTest = sendOutcome

func SendOutcomeQueuedForTest(v *sendOutcome) bool { return v.queued }

var ServedAtForTest = servedAt

var ServerActingPersonForTest = (*server).actingPerson

func ServerAdviceQueryHookForTest(v *server) *func(context.Context, pgx.Tx, string) error {
	return &v.adviceQueryHook
}

func ServerAfterDeliveryCommitForTest(v *server) *func(ctx context.Context, write deliveryWrite) {
	return &v.afterDeliveryCommit
}

func ServerAfterIssueLoadForTest(v *server) *func(ctx context.Context, key string) {
	return &v.afterIssueLoad
}

var ServerAppendEventForTest = (*server).appendEvent

var ServerApplyAskRewriteForTest = (*server).applyAskRewrite

var ServerBackgroundForTest = (*server).background

func ServerBeforeDeliveryCommitForTest(v *server) *func(ctx context.Context, tx pgx.Tx, write deliveryWrite) error {
	return &v.beforeDeliveryCommit
}

func ServerBeforeDuplicateReadForTest(v *server) *func(ctx context.Context) error {
	return &v.beforeDuplicateRead
}

var ServerBeginForTest = (*server).begin

func ServerBootMarkForTest(v *server) chan struct{} { return v.bootMark }

var ServerBrokerTokenActorForTest = (*server).brokerTokenActor

func ServerBrokerTokenCheckForTest(v *server) *func(*http.Request) error { return &v.brokerTokenCheck }

var ServerBrokerTokenStillLiveForTest = (*server).brokerTokenStillLive

func ServerBrokerTokenStillLiveFuncForTest(v *server) func(r *http.Request) error {
	return v.brokerTokenStillLive
}

var ServerCallerStillResolvesForTest = (*server).callerStillResolves

func ServerCheckStatesHooksForTest(v *server) *checkStatesHooks { return &v.checkStatesHooks }

func ServerCiReadHoldForTest(v *server) *func(ctx context.Context) (context.Context, context.CancelFunc) {
	return &v.ciReadHold
}

func ServerClaimWalkBoundForTest(v *server) *time.Duration { return &v.claimWalkBound }

func ServerClaimWalkStatementForTest(v *server) *string { return &v.claimWalkStatement }

var ServerClockForTest = (*server).clock

func ServerCommentListsForTest(v *server) **commentListCache { return &v.commentLists }

func ServerCommitPullsForTest(v *server) *delivery.CommitPullReads { return &v.commitPulls }

func ServerCrossProjectWaitForTest(v *server) *time.Duration { return &v.crossProjectWait }

func ServerCutStatementBoundForTest(v *server) *time.Duration { return &v.cutStatementBound }

func ServerDeliveryHubForTest(v *server) *deliveryHub { return v.deliveryHub }

func ServerDepsForTest(v *server) *Deps { return &v.deps }

func ServerDetachedForTest(v *server) *duty.Work { return &v.detached }

var ServerDocumentSocketHandlerForTest = (*server).documentSocketHandler

func ServerDuplicateBoundForTest(v *server) *time.Duration { return &v.duplicateBound }

func ServerEmbedBudgetForTest(v *server) *time.Duration { return &v.embedBudget }

var ServerEventFeedHeadForTest = (*server).eventFeedHead

func ServerEventHorizonForTest(v *server) **events.Horizon { return &v.eventHorizon }

func ServerEventRelayForTest(v *server) **eventStreamRelay { return &v.eventRelay }

type ServerFieldsForTest struct {
	BroadcastResolveBudget time.Duration
	DeploysRefusal         string
	Deps                   Deps
	Lifetime               context.Context
	ServerSearchState      ServerSearchStateFieldsForTest
	Telemetry              *telemetry.Reader
}

type ServerForTest = server

var ServerGateCallerRuleLateForTest = (*server).gateCallerRuleLate

var ServerGateCallerScopesForTest = (*server).gateCallerScopes

func ServerGithubSnippetsForTest(v *server) *gitHubSnippetFiles { return &v.githubSnippets }

var ServerGoingBodiesForTest = (*server).goingBodies

var ServerGoingSearchForTest = (*server).goingSearch

func ServerGraphExcerptLogsForTest(v *server) **slog.Logger { return &v.graphExcerptLogs }

var ServerGraphReaderForTest = (*server).graphReader

func ServerHeartbeatChecksForTest(v *server) *atomic.Int64 { return &v.heartbeatChecks }

var ServerHeldByTheHiddenTargetCheckForTest = (*server).heldByTheHiddenTargetCheck

var ServerHoldToSightForTest = (*server).holdToSight

var ServerHorizonForTest = (*server).horizon

func ServerHorizonOnceForTest(v *server) *sync.Once { return &v.horizonOnce }

func ServerInboxStatementBoundForTest(v *server) *time.Duration { return &v.inboxStatementBound }

func ServerIssueMapWalkLimitForTest(v *server) *int { return &v.issueMapWalkLimit }

var ServerKeepGoingReviewForTest = (*server).keepGoingReview

var ServerKeyedWritesForTest = (*server).keyedWrites

func ServerLifetimeForTest(v *server) *context.Context { return &v.lifetime }

func ServerListAnswersForTest(v *server) **listAnswerCache { return &v.listAnswers }

var ServerListenAgentAtItsDirectoryForTest = (*server).listenAgentAtItsDirectory

func ServerLiveKindsForTest(v *server) map[string]liveKind { return v.liveKinds }

var ServerLiveSocketHandlerForTest = (*server).liveSocketHandler

func ServerLiveSocketHandlerFuncForTest(v *server) func(serve http.HandlerFunc) http.Handler {
	return v.liveSocketHandler
}

func ServerLiveSocketsForTest(v *server) *liveSocketSet { return &v.liveSockets }

func ServerLiveWriterBeforePickForTest(v *server) *func(socket *liveSocket, takesStream bool) {
	return &v.liveWriterBeforePick
}

var ServerLoadArtifactForTest = (*server).loadArtifact

var ServerLoadAskForTest = (*server).loadAsk

var ServerLoadCommentForTest = (*server).loadComment

var ServerLoadMessageForTest = (*server).loadMessage

func ServerMeaningBoundForTest(v *server) *time.Duration { return &v.meaningBound }

func ServerNatsExitForTest(v *server) *natsExitWait { return &v.natsExit }

var ServerOptionalActorForTest = (*server).optionalActor

var ServerPickRelatedTermsForTest = (*server).pickRelatedTerms

func ServerPrioritySideForTest(v *server) *prioritySide { return &v.prioritySide }

func ServerProcessLiveWindowForTest(v *server) *time.Duration { return &v.processLiveWindow }

func ServerQuestionBlocksCacheForTest(v *server) **refs.QuestionBlocksCache {
	return &v.questionBlocksCache
}

func ServerQuestionMapHooksForTest(v *server) **questionMapReadHooks { return &v.questionMapHooks }

var ServerQueueIssueCommentForTest = (*server).queueIssueComment

var ServerReadCloseChecksForTest = (*server).readCloseChecks

var ServerReadCommentListBasisForTest = (*server).readCommentListBasis

var ServerReadDecisionNodeForTest = (*server).readDecisionNode

var ServerReadDisplayTreesForTest = (*server).readDisplayTrees

var ServerReadEventsAfterIDForTest = (*server).readEventsAfterID

var ServerReadGoingStreamForTest = (*server).readGoingStream

var ServerReadIssueChecksForTest = (*server).readIssueChecks

var ServerReadIssueWorkflowForTest = (*server).readIssueWorkflow

var ServerReadPrioritiesForTest = (*server).readPriorities

func ServerReadWorkersForTest(v *server) **duty.Work { return &v.readWorkers }

func ServerReceivingForTest(v *server) *receivingBodies { return &v.receiving }

var ServerRecordGoingRequestForTest = (*server).recordGoingRequest

var ServerRecordedActorForTest = (*server).recordedActor

func ServerReferencesBoundForTest(v *server) *time.Duration { return &v.referencesBound }

var ServerRelatedCheckForTest = (*server).relatedCheck

var ServerReleaseRequestKeyForTest = (*server).releaseRequestKey

var ServerRepairIssueAsksForTest = (*server).repairIssueAsks

func ServerRepeatFoundInFlightForTest(v *server) *func() { return &v.repeatFoundInFlight }

var ServerRequestContextForTest = (*server).requestContext

func ServerRequestKeyLeaseForTest(v *server) *time.Duration { return &v.requestKeyLease }

func ServerRequestKeyRenewalForTest(v *server) *time.Duration { return &v.requestKeyRenewal }

var ServerRequestReaderForTest = (*server).requestReader

var ServerRequestViewerForTest = (*server).requestViewer

var ServerResolveDeliveryTargetForTest = (*server).resolveDeliveryTarget

func ServerResultsPrefetchedForTest(v *server) *func() { return &v.resultsPrefetched }

func ServerRoomReadsAnsweredForTest(v *server) *atomic.Int64 { return &v.roomReadsAnswered }

func ServerRoomReadsStartedForTest(v *server) *atomic.Int64 { return &v.roomReadsStarted }

func ServerRostersForTest(v *server) *rosterCache { return &v.rosters }

var ServerRouteContextForTest = (*server).routeContext

var ServerRouteHandlerForTest = (*server).routeHandler

func ServerRouteIndexForTest(v *server) []routeIndexEntry { return v.routeIndex }

func ServerRouteIndexV2ForTest(v *server) []routeIndexV2Entry { return v.routeIndexV2 }

var ServerRouteRowsForTest = (*server).routeRows

var ServerRoutesForTest = (*server).routes

var ServerRunKeywordSearchForTest = (*server).runKeywordSearch

var ServerRunRankOrdersForTest = (*server).runRankOrders

func ServerSearchBoundForTest(v *server) *time.Duration { return &v.searchBound }

func ServerSearchFallbackBudgetForTest(v *server) *time.Duration { return &v.searchFallbackBudget }

var ServerSeenTargetOfForTest = (*server).seenTargetOf

var ServerSettleOwedDeliveriesForTest = (*server).settleOwedDeliveries

var ServerSettleRelayIntentForTest = (*server).settleRelayIntent

func ServerSlotWaitForTest(v *server) *time.Duration { return &v.slotWait }

func ServerSocketAccessForTest(v *server) *store.AccessChanges { return &v.socketAccess }

func ServerSocketCheckBoundForTest(v *server) *time.Duration { return &v.socketCheckBound }

var ServerStartEventsSubscriptionForTest = (*server).startEventsSubscription

var ServerSubscribersOfForTest = (*server).subscribersOf

func ServerSuggestionTimeoutForTest(v *server) *time.Duration { return &v.suggestionTimeout }

var ServerUndecidableWritesForTest = (*server).undecidableWrites

var ServerVerificationDocumentForTest = (*server).verificationDocument

var ServerViewRequestForTest = (*server).viewRequest

var ServerViewerOfForTest = (*server).viewerOf

var ServerWaitBackgroundForTest = (*server).waitBackground

func ServerWaitBackgroundFuncForTest(v *server) func() { return v.waitBackground }

var ServerWarmCommentListsForTest = (*server).warmCommentLists

var ServerWriteBroadcastForTest = (*server).writeBroadcast

var ServerWriteHandlerErrorForTest = (*server).writeHandlerError

var ServerWriteNeedsASignedInPersonForTest = (*server).writeNeedsASignedInPerson

func ServerWriteSearchBudgetForTest(v *server) *time.Duration { return &v.writeSearchBudget }

var ServiceAccountCredentialForTest = serviceAccountCredential

const ServiceLoginPrefixForTest = serviceLoginPrefix

type SessionAnswersV2ForTest = sessionAnswersV2

const SessionAnswersWindowForTest = sessionAnswersWindow

type ShapedCommentForTest = shapedComment

var ShapedCommentsForTest = shapedComments

const SideQuestionWaitForTest = sideQuestionWait

const SightFilteredForTest = sightFiltered

var SightIssueStatementForTest = sightIssueStatement

var SightNotFoundForTest = sightNotFound

const SightOpenOnlyForTest = sightOpenOnly

const SightPathForTest = sightPath

const SightProjectSettingsForTest = sightProjectSettings

func SightRowKindForTest(v *sightRow) string { return v.kind }

func SightRowValueOfForTest(v sightRow) string { return v.value }

var SightStatementsForTest = sightStatements

var SignalForTest = signal

var SnapshotViewerOfForTest = snapshotViewerOf

type SpecFormDocumentFieldsForTest struct {
	Artifact  model.Artifact
	Findings  []specFormFinding
	SpecScope specScope
	Version   int
}

type SpecFormDocumentForTest = specFormDocument

type SpecFormErrorForTest = specFormError

type SpecFormFindingForTest = specFormFinding

const SpecFormFindingsHeldForTest = specFormFindingsHeld

type SpecFormReadForTest = specFormRead

var SpecFormRefusalBodyForTest = (*specFormRefusal).body

func SpecFormRefusalFindingsForTest(v *specFormRefusal) []specFormFinding { return v.findings }

type SpecFormResultFieldsForTest struct {
	Documents []specFormDocument
}

var SpecFormResultRefusalForTest = specFormResult.refusal

var SpecFormSpecFormOfForTest = SpecForm.specFormOf

type SpecFormSummaryForTest = specFormSummary

type SpecFormTermForTest = specFormTerm

type SpecFormUnreadForTest = specFormUnread

const SpecScopeCoveredForTest = specScopeCovered

type SpecScopeFieldsForTest struct {
	Root  *string
	Scope string
}

func StateTargetAddressForTest(v *stateTarget) string { return v.address }

func StateTargetEndForTest(v *stateTarget) *storedEnd { return &v.end }

type StateTargetFieldsForTest struct {
	Address string
	End     storedEnd
	Kind    string
}

type StateTargetForTest = stateTarget

func StateTargetKindForTest(v *stateTarget) string { return v.kind }

type StatusChangeAnswerForTest = statusChangeAnswer

type StoredEndFieldsForTest struct {
	Id   string
	Kind string
}

func StoredEndIdForTest(v *storedEnd) string { return v.id }

func StoredEndKindForTest(v *storedEnd) string { return v.kind }

var StoredMarkdownForTest = storedMarkdown

var StringPointersEqualForTest = stringPointersEqual

var SuccessorIsForTest = successorIs

const SuggestionOutcomePageForTest = suggestionOutcomePage

var SuggestionOutcomeScheduleForTest = suggestionOutcomeSchedule

const SuggestionRelatedCountForTest = suggestionRelatedCount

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

const SuggestionSearchDepthForTest = suggestionSearchDepth

type SuggestionSourceFieldsForTest struct {
	Actor      model.Actor
	ArtifactID string
	AskID      string
	IssueKey   string
	Kind       string
}

type SupersededApprovalForTest = supersededApproval

type SweepCutoffFieldsForTest struct {
	At    time.Time
	Clock clock.Clock
}

var SweepGoingRequestsForTest = sweepGoingRequests

var SweepRequestKeysForTest = sweepRequestKeys

const TaggedAnswerCacheControlForTest = taggedAnswerCacheControl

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

const TelemetryConfiguredForTest = telemetryConfigured

var TestHookV2PatternForTest = testHookV2Pattern

var ThreadPageArgsForTest = threadPage.args

var TimestampValueForTest = timestampValue

const TokenExpiresHeaderForTest = tokenExpiresHeader

var TransactionNowForTest = transactionNow

var UndecodableRoutesForTest = undecodableRoutes

const UnguardedFileReplacementsMetricForTest = unguardedFileReplacementsMetric

const UnguardedReplacementsMetricForTest = unguardedReplacementsMetric

var UnionMemberForTest = unionMember

var UnreadDirectRepliesArgsForTest = unreadDirectRepliesArgs

type UserAgentStateForTest = userAgentState

type UserAskSnoozeForTest = userAskSnooze

var V1LegacyRegistryForTest = v1LegacyRegistry

var V1RouteForTest = v1Route

type V2IssueFilterSetForTest = v2IssueFilterSet

var V2IssueListBuiltByKeyForTest = v2IssueListBuiltByKey

type V2IssueListTextKeyFieldsForTest struct {
	Examined bool
	Filters  v2IssueFilterSet
	Routes   bool
}

var V2IssueListTextKeyNameForTest = v2IssueListTextKey.name

func V2IssueListTextKeyRoutesForTest(v *v2IssueListTextKey) bool { return v.routes }

func V2QueryForTest[T any](r *http.Request) T { return v2Query[T](r) }

var V2ReaderCutsForTest = v2ReaderCuts

type V2RequestFieldsForTest struct {
	Body     any
	BodyRead bool
	Members  map[string]json.RawMessage
}

type V2RequestForTest = v2Request

var VersionPrefixForTest = versionPrefix

const ViewQuietForTest = viewQuiet

var ViewerFromForTest = viewerFrom

var ViewerHidesRowsForTest = viewerHidesRows

var ViewerReadsForTest = viewerReads

var WantsDisplayTreesForTest = wantsDisplayTrees

var WithAPIVersionForTest = withAPIVersion

var WithDecodedV2ForTest = withDecodedV2

var WithHeldViewerForTest = withHeldViewer

var WithMountedRouteForTest = withMountedRoute

var WithRequestViewerForTest = withRequestViewer

type WithheldRefusalForTest = withheldRefusal

var WorkflowRecordVisibleSQLForTest = workflowRecordVisibleSQL

type WorkflowWaitAcknowledgementForTest = workflowWaitAcknowledgement

var WriteNodeStateForTest = writeNodeState

var WriteReasoningNodesForTest = writeReasoningNodes

type WriteRecipientFieldsForTest = writeRecipientFields

var WriteRequestFieldsForTest = writeRequestFields
