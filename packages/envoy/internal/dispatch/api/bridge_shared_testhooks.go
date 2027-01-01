//go:build testhooks

package api

import (
	"context"
	apiMoveContext "context"
	apiMoveHttp "net/http"
	apiMoveTime "time"

	"log/slog"
	"net/http"

	"sync"
	"sync/atomic"
	"time"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveCore "github.com/sjawhar/envoy/internal/dispatch/api/core"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	apiMoveModel "github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/searchorigin"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type AgentListenerFieldsForTest struct {
	Cancel       context.CancelFunc
	Closed       chan struct{}
	Ctx          context.Context
	DecisionTime time.Duration
	Plans        bool
	S            *server
	Slots        chan struct{}
}

var AllowedStepForTest = allowedStep

type AskRewriteRunForTest = askRewriteRun

const AuthSecondsMetricForTest = authSecondsMetric

const BodyNoneForTest = bodyNone

var BuildGoingCatalogueForTest = buildGoingCatalogue

var CallerHeaderValueForTest = callerHeaderValue

var CallerRuleAuthForTest = callerRuleAuth

var CallerRuleScopesForTest = callerRuleScopes

type CapabilityCheckAnswerForTest = capabilityCheckAnswer

func CommandCallStandInsForTest(v *commandCall) []core.StandIn { return v.standIns }

type CommentRelayFieldsForTest struct {
	Actor   model.Actor
	Comment model.Comment
	Intent  model.DeliveryIntent
	S       *server
}

var DecodeV2RequestForTest = decodeV2Request

func DeliveryHubServerForTest(v *core.DeliveryHub) *server {
	return func(state *core.Server) *server {
		if state == nil {
			return nil
		}
		return &server{Server: state}
	}(v.Server)
}

var DocumentRowOfForTest = documentRowOf

var DocumentSocketPathForTest = documentSocketPath

const GapInputNotDeclaredForTest = gapInputNotDeclared

type GateReaderFieldsForTest struct {
	S *server
}

func GateReaderSForTest(v *apidelivery.GateReader) *server {
	return func(state *apiMoveCore.Server) *server {
		if state == nil {
			return nil
		}
		return &server{Server: state}
	}(v.S)
}

var GoingStepsForTest = goingSteps

func HandlerRefusalCodeForTest(v *handlerRefusal) string { return v.code }

type HandlerRefusalFieldsForTest struct {
	Code    string
	Message string
	Status  int
}

type HandlerRefusalForTest = handlerRefusal

func HandlerRefusalStatusForTest(v *handlerRefusal) int { return v.status }

var HeldV2AnswersForTest = &heldV2Answers

var HoldsForForTest = holdsFor

type HubClockOfFieldsForTest struct {
	Clock clock.Clock
}

const KeyedBodyInMemoryForTest = keyedBodyInMemory

type LayerJudgementForTest = layerJudgement

func LayerJudgementInputRefusalForTest(v *layerJudgement) error { return v.inputRefusal }

func LayerJudgementRefusalForTest(v *layerJudgement) error { return v.refusal }

const ListAnswerCacheBytesForTest = listAnswerCacheBytes

const SocketAccessRefreshIntervalForTest = socketAccessRefreshInterval

const MaintenanceLeaseForTest = maintenanceLease

var MaintenancePassForTest = maintenancePass

type MessageRelayFieldsForTest struct {
	Actor   model.Actor
	Intent  model.DeliveryIntent
	Message model.Message
	S       *server
}

var MountRowForTest = mountRow

var MountedPolicyForTest = mountedPolicy

var MustV2DecoderForTest = mustV2Decoder

func NewAgentListenerForTest(f AgentListenerFieldsForTest) *core.AgentListener {
	return &core.AgentListener{Cancel: f.Cancel, Closed: f.Closed, Ctx: f.Ctx, DecisionTime: f.DecisionTime, Plans: f.Plans, S: f.S.Server, Slots: f.Slots}
}

func NewCommentRelayForTest(f CommentRelayFieldsForTest) *conversations.CommentRelay {
	return &conversations.CommentRelay{Actor: f.Actor, Comment: f.Comment, Intent: f.Intent, S: f.S.Server}
}

var NewDeliveryHubForTest = newDeliveryHub

var NewEventStreamRelayForTest = newEventStreamRelay

func NewGateReaderForTest(f GateReaderFieldsForTest) *apidelivery.GateReader {
	return &apidelivery.GateReader{S: f.S.Server}
}

func NewHandlerRefusalForTest(f HandlerRefusalFieldsForTest) *handlerRefusal {
	return &handlerRefusal{code: f.Code, message: f.Message, status: f.Status}
}

func NewHubClockOfForTest(f HubClockOfFieldsForTest) *hubClockOf {
	return &hubClockOf{clock: f.Clock}
}

var NewListAnswerCacheForTest = newListAnswerCache

func NewMessageRelayForTest(f MessageRelayFieldsForTest) *conversations.MessageRelay {
	return &conversations.MessageRelay{Actor: f.Actor, Intent: f.Intent, Message: f.Message, S: f.S.Server}
}

func NewPlannedStepForTest(f PlannedStepFieldsForTest) *plannedStep {
	return &plannedStep{body: f.Body, path: f.Path, route: f.Route, values: f.Values}
}

func NewServerForTest(f core.ServerFieldsForTest) *server {
	return &server{Server: &core.Server{BroadcastResolveBudget: f.BroadcastResolveBudget, DeploysRefusal: f.DeploysRefusal, Deps: f.Deps, GoingAPI: f.GoingAPI, Lifetime: f.Lifetime, ServerQuestionsState: core.ServerQuestionsState{QuestionMapSeal: f.ServerQuestionsState.QuestionMapSeal}, ServerSearchState: core.ServerSearchState{CutStatementBound: f.ServerSearchState.CutStatementBound, SearchBound: f.ServerSearchState.SearchBound, SearchCutKeywordBudget: f.ServerSearchState.SearchCutKeywordBudget, SearchFallbackBudget: f.ServerSearchState.SearchFallbackBudget}, Telemetry: f.Telemetry}}
}

func NewSuggestionScheduleForTest(f SuggestionScheduleFieldsForTest) *suggestionSchedule {
	return &suggestionSchedule{minGap: f.MinGap, page: f.Page}
}

var OpenAPIDocumentPathOfForTest = openAPIDocumentPathOf

func OpenAPIEmitterFailuresForTest(v *openAPIEmitter) []string { return v.failures }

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

var ReadClassRefusalsForTest = readClassRefusals

var ReadKeyedBodyForTest = readKeyedBody

var ReadsDocumentByIDForTest = readsDocumentByID

var RegisterForTest = register

var RegisterWithForTest = registerWith

const RoomReadIntervalForTest = roomReadInterval

const DefaultSocketCheckBoundForTest = defaultSocketCheckBound

var RouteContextForTest = routeContext

var RouteFactsOfForTest = routeFactsOf

func RouteLayerAppliesForTest(v *routeLayer) func(core.ApiRoute) bool { return v.applies }

var RouteLayerTableForTest = routeLayerTable

var RouteMountedAtForTest = routeMountedAt

var RoutePolicyReportForTest = &routePolicyReport

var RunMaintenanceSweepOnForTest = runMaintenanceSweepOn

var RunSuggestionOutcomeSweepForTest = runSuggestionOutcomeSweep

var ServedAtForTest = servedAt

func ServerAccessWakeForTest(v *server) <-chan struct{} { return v.AccessWake }

var ServerActingPersonForTest = (*server).ActingPerson

var ServerAddInvocationStepsToRefusalsForTest = (*server).addInvocationStepsToRefusals

func ServerAdviceQueryHookForTest(v *server) *func(context.Context, pgx.Tx, string) error {
	return &v.Hooks.AdviceQueryHook
}

func ServerAfterDeliveryCommitForTest(v *server) *func(ctx context.Context, write core.DeliveryWrite) {
	return &v.Hooks.AfterDeliveryCommit
}

func ServerAfterIssueLoadForTest(v *server) *func(ctx context.Context, key string) {
	return &v.Hooks.AfterIssueLoad
}

func ServerAgentReadsForTest(v *server) *http.Handler { return &v.AgentReads }

var ServerAppendEventForTest = (*server).AppendEvent

var ServerApplyAskRewriteForTest = (*server).applyAskRewrite

var ServerAskReadsForTest = (*server).AskReads

var ServerAskRoutesForTest = (*server).askRoutes

func ServerAuthSecondsForTest(v *server) **metrics.Histogram { return &v.AuthSeconds }

var ServerBackgroundForTest = (*server).background

func ServerBeforeDeliveryCommitForTest(v *server) *func(ctx context.Context, tx pgx.Tx, write core.DeliveryWrite) error {
	return &v.Hooks.BeforeDeliveryCommit
}

func ServerBeforeDuplicateReadForTest(v *server) *func(ctx context.Context) error {
	return &v.Hooks.BeforeDuplicateRead
}

var ServerBeginForTest = (*server).Begin

func ServerBootMarkForTest(v *server) chan struct{} { return v.BootMark }

var ServerBrokerTokenActorForTest = (*server).BrokerTokenActor

func ServerBrokerTokenCheckForTest(v *server) *func(*http.Request) error { return &v.BrokerTokenCheck }

var ServerBrokerTokenStillLiveForTest = func(apiMoveServer *server, arg0 *apiMoveHttp.Request) error {
	return (&apiaccess.Server{Server: apiMoveServer.Server}).BrokerTokenStillLive(arg0)
}

func ServerBrokerTokenStillLiveFuncForTest(v *server) func(r *http.Request) error {
	return (&apiaccess.Server{Server: v.Server}).BrokerTokenStillLive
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

func ServerDecodedWriteSteppedForTest(v *server) *func() { return &v.DecodedWriteStepped }

func ServerDeliveryChangesForTest(v *server) **delivery.ChangeMover { return &v.DeliveryChanges }

func ServerDeliveryHubForTest(v *server) *core.DeliveryHub { return v.DeliveryHub }

func ServerDeploysRefusalForTest(v *server) *string { return &v.DeploysRefusal }

func ServerDepsForTest(v *server) *core.Deps { return &v.Deps }

func ServerDetachedForTest(v *server) *duty.Work { return &v.Detached }

var ServerDocumentSocketHandlerForTest = (*server).documentSocketHandler

func ServerDuplicateBoundForTest(v *server) *time.Duration { return &v.DuplicateBound }

var ServerEventFeedHeadForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context) (int64, error) {
	return (&apiaccess.Server{Server: apiMoveServer.Server}).EventFeedHead(arg0)
}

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

var ServerGoingBodiesForTest = func(apiMoveServer *server, arg0 string, arg1 apiMoveModel.Actor) func(apiMoveContext.Context, []going.Hit) (map[string]going.Body, error) {
	return (&apigoing.Server{Server: apiMoveServer.Server}).GoingBodies(arg0, arg1)
}

func ServerGoingForTest(v *server) core.GoingCatalogue { return v.Going }

func ServerGoingReadersForTest(v *server) *core.GoingRunReaders { return &v.GoingReaders }

var ServerGoingSearchForTest = func(apiMoveServer *server, arg0 searchorigin.Origin, arg1 string, arg2 apiMoveModel.Actor, arg3 apiMoveModel.Actor) func(apiMoveContext.Context, string) (going.Found, error) {
	return (&apigoing.Server{Server: apiMoveServer.Server}).GoingSearch(arg0, arg1, arg2, arg3)
}

func ServerGoingV2ForTest(v *server) core.GoingCatalogue { return v.GoingV2 }

func ServerGraphExcerptLogsForTest(v *server) **slog.Logger { return &v.GraphExcerptLogs }

var ServerHandlerRefusalOfForTest = (*server).handlerRefusalOf

var ServerGraphReaderForTest = (*server).GraphReader

func ServerHeartbeatChecksForTest(v *server) *atomic.Int64 { return &v.Hooks.HeartbeatChecks }

var ServerHeldByTheHiddenTargetCheckForTest = func(apiMoveServer *server, arg0 apiMoveCore.ApiRoute) bool {
	return (&apiaccess.Server{Server: apiMoveServer.Server}).HeldByTheHiddenTargetCheck(arg0)
}

var ServerHideAgentOriginsForTest = (*server).hideAgentOrigins

var ServerHorizonForTest = (*server).Horizon

func ServerHorizonOnceForTest(v *server) *sync.Once { return &v.HorizonOnce }

func ServerInboxStatementBoundForTest(v *server) *time.Duration { return &v.InboxStatementBound }

func ServerIssueMapWalkLimitForTest(v *server) *int { return &v.IssueMapWalkLimit }

var ServerJudgeLimitedTokenForTest = (*server).judgeLimitedToken

var ServerJudgeStepForTest = (*server).judgeStep

var ServerKeepGoingReviewForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 apiMoveTime.Duration, arg2 string, arg3 apiMoveModel.Actor, arg4 apiMoveCore.GoingGrant, arg5 apigoing.GoingReviewInput, arg6 bool) (*goingplan.Plan, error) {
	return (&apigoing.Server{Server: apiMoveServer.Server}).KeepGoingReview(arg0, arg1, arg2, arg3, arg4, arg5, arg6)
}

var ServerKeyedWritesForTest = (*server).keyedWrites

func ServerLifetimeForTest(v *server) *context.Context { return &v.Lifetime }

func ServerListAnswersForTest(v *server) **core.ListAnswerCache { return &v.ListAnswers }

var ServerListenAgentAtItsDirectoryForTest = func(apiMoveServer *server, arg0 string) (*apiMoveCore.AgentListener, error) {
	return (&apigoing.Server{Server: apiMoveServer.Server}).ListenAgentAtItsDirectory(arg0)
}

func ServerLiveKindsForTest(v *server) map[string]core.LiveKind { return v.LiveKinds }

var ServerLiveSocketHandlerForTest = (*server).liveSocketHandler

func ServerLiveSocketHandlerFuncForTest(v *server) func(open http.HandlerFunc) http.Handler {
	return v.liveSocketHandler
}

func ServerLiveSocketsForTest(v *server) *core.LiveSocketSet { return &v.LiveSockets }

func ServerLiveWriterBeforePickForTest(v *server) *func(socket *core.LiveSocket, takesStream bool) {
	return &v.LiveSocketHooks.BeforePick
}

var ServerLoadArtifactForTest = (*server).LoadArtifact

var ServerLoadCommentForTest = (*server).LoadComment

var ServerLoadMessageForTest = (*server).LoadMessage

var ServerLogForTest = (*server).Log

func ServerMeaningBoundForTest(v *server) *time.Duration { return &v.MeaningBound }

func ServerNatsExitForTest(v *server) *core.NatsExitWait { return &v.NatsExit }

var ServerOptionalActorForTest = (*server).OptionalActor

func ServerPrioritySideForTest(v *server) *core.PrioritySide { return &v.Hooks.PrioritySide }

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

var ServerReadEventsAfterIDForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 apiMoveModel.Actor, arg2 int64, arg3 int64, arg4 int) ([]apiMoveModel.Event, error) {
	return (&apiaccess.Server{Server: apiMoveServer.Server}).ReadEventsAfterID(arg0, arg1, arg2, arg3, arg4)
}

var ServerReadGoingStreamForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 string, arg2 int) ([]apiMoveCore.GoingEvent, apigoing.GoingRunState, error) {
	return (&apigoing.Server{Server: apiMoveServer.Server}).ReadGoingStream(arg0, arg1, arg2)
}

var ServerReadIssueChecksForTest = (*server).ReadIssueChecks

var ServerReadIssueWorkflowForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 string) (apiMoveCore.IssueWorkflowSnapshot, error) {
	return (&apidelivery.Server{Server: apiMoveServer.Server}).ReadIssueWorkflow(arg0, arg1)
}

var ServerReadPrioritiesForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 []string, arg2 bool) (displaymodel.Priorities, int, error) {
	return (&apiissues.Server{Server: apiMoveServer.Server}).ReadPriorities(arg0, arg1, arg2)
}

func ServerReadWorkersForTest(v *server) *duty.Work { return &v.ReadWorkers }

func ServerReceivingForTest(v *server) *core.ReceivingBodies { return &v.Receiving }

var ServerRecordGoingRequestForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 apiMoveModel.Actor, arg2 string, arg3 string) (apigoing.GoingRequest, error) {
	return (&apigoing.Server{Server: apiMoveServer.Server}).RecordGoingRequest(arg0, arg1, arg2, arg3)
}

var ServerRecordGoingSourcesForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 string, arg2 []going.Hit, arg3 map[string]going.Body, arg4 []string) error {
	return (&apigoing.Server{Server: apiMoveServer.Server}).RecordGoingSources(arg0, arg1, arg2, arg3, arg4)
}

var ServerRecordedActorForTest = (*server).RecordedActor

func ServerReferencesBoundForTest(v *server) *time.Duration { return &v.ReferencesBound }

var ServerRefuseLimitedTokenForTest = (*server).RefuseLimitedToken

var ServerRelatedCheckForTest = (*server).RelatedCheck

var ServerReleaseRequestKeyForTest = (*server).releaseRequestKey

var ServerRepairIssueAsksForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 *apiMoveTime.Time, arg2 []string) (apiMoveCore.IssueAskRepair, apiMoveTime.Time, []string, error) {
	return (&usecases.Server{Server: apiMoveServer.Server}).RepairIssueAsks(arg0, arg1, arg2)
}

func ServerRepeatFoundInFlightForTest(v *server) *func() { return &v.Hooks.RepeatFoundInFlight }

func ServerRequestKeyLeaseForTest(v *server) *time.Duration { return &v.RequestKeyLease }

func ServerRequestKeyRenewalForTest(v *server) *time.Duration { return &v.RequestKeyRenewal }

var ServerRequestReaderForTest = (*server).RequestReader

var ServerRequestViewerForTest = (*server).RequestViewer

var ServerResolveDeliveryTargetForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 apiMoveModel.Route, arg2 string) conversations.DeliveryTarget {
	return (&conversations.Server{Server: apiMoveServer.Server}).ResolveDeliveryTarget(arg0, arg1, arg2)
}

func ServerResultsPrefetchedForTest(v *server) *func() { return &v.Hooks.ResultsPrefetched }

func ServerRoomReadsAnsweredForTest(v *server) *atomic.Int64 { return &v.Hooks.RoomReadsAnswered }

func ServerRoomReadsStartedForTest(v *server) *atomic.Int64 { return &v.Hooks.RoomReadsStarted }

func ServerRostersForTest(v *server) *core.RosterCache { return &v.Rosters }

var ServerRouteHandlerForTest = (*server).routeHandler

func ServerRouteIndexForTest(v *server) []core.RouteIndexEntry { return v.RouteIndex }

func ServerRouteIndexV2ForTest(v *server) []core.RouteIndexV2Entry { return v.RouteIndexV2 }

var ServerRouteRowsForTest = (*server).routeRows

var ServerRoutesForTest = (*server).routes

var ServerRunKeywordSearchForTest = (*server).RunKeywordSearch

func ServerRunRankOrdersFuncForTest(v *server) func(ctx context.Context, wake <-chan struct{}) {
	return (&apiissues.Server{Server: v.Server}).RunRankOrders
}

func ServerSearchBoundForTest(v *server) *time.Duration { return &v.SearchBound }

func ServerSearchFallbackBudgetForTest(v *server) *time.Duration { return &v.SearchFallbackBudget }

var ServerSeenTargetOfForTest = func(apiMoveServer *server, arg0 apiMoveCore.ApiRoute, arg1 apiMoveHttp.HandlerFunc) (apiaccess.HidingResolver, apiMoveHttp.HandlerFunc) {
	return (&apiaccess.Server{Server: apiMoveServer.Server}).SeenTargetOf(arg0, arg1)
}

var ServerSettleOwedDeliveriesForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context) error {
	return (&conversations.Server{Server: apiMoveServer.Server}).SettleOwedDeliveries(arg0)
}

var ServerSettleRelayIntentForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 apiMoveModel.DeliveryIntent, arg2 conversations.RelayedAttempt, arg3 conversations.RelaySettle, arg4 apiMoveModel.Fence) (apiMoveModel.IntentOutcome, error) {
	return (&conversations.Server{Server: apiMoveServer.Server}).SettleRelayIntent(arg0, arg1, arg2, arg3, arg4)
}

var ServerSettleRequestKeyForTest = (*server).settleRequestKey

type KeySettlementForTest = keySettlement

func ServerSlotWaitForTest(v *server) *time.Duration { return &v.SlotWait }

func ServerSocketAccessForTest(v *server) *store.AccessChanges { return &v.SocketAccess }

func ServerSocketCheckBoundForTest(v *server) *time.Duration { return &v.SocketCheckBound }

func ServerStartEventsSubscriptionForTest(v *server, ctx context.Context, stream core.LiveStreamer, sub string, since *int64) core.LiveSubscription {
	return (&apiaccess.Server{Server: v.Server}).StartEventsSubscription(model.WithSocketReader(ctx, model.ServerReader), stream, sub, since)
}

func ServerStatusChangeAfterStepForTest(v *server) *func(ctx context.Context, step int) {
	return &v.Hooks.StatusChangeAfterStep
}

var ServerSubscribersOfForTest = (*server).SubscribersOf

func ServerSuggestionTimeoutForTest(v *server) *time.Duration { return &v.SuggestionTimeout }

var ServerTimeAuthForTest = (*server).timeAuth

var ServerUndecidableWritesForTest = (*server).undecidableWrites

var ServerVerificationDocumentForTest = (*server).VerificationDocument

var ServerViewerOfForTest = (*server).ViewerOf

var ServerWaitBackgroundForTest = (*server).waitBackground

func ServerWaitBackgroundFuncForTest(v *server) func() { return v.waitBackground }

var ServerWriteBroadcastForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 apiMoveModel.Actor, arg2 string, arg3 string, arg4 []conversations.BroadcastTarget, arg5 []apiMoveCore.BroadcastExclusion) (conversations.BroadcastRead, []apiMoveModel.Event, error) {
	return (&conversations.Server{Server: apiMoveServer.Server}).WriteBroadcast(arg0, arg1, arg2, arg3, arg4, arg5)
}

var ServerWriteHandlerErrorForTest = (*server).WriteHandlerError

var ServerWriteNeedsASignedInPersonForTest = (*server).writeNeedsASignedInPerson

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
	return &v.hooks.Waiting
}

const TaggedAnswerCacheControlForTest = core.TaggedAnswerCacheControl

var UndecodableRoutesForTest = undecodableRoutes

var UnionMemberForTest = unionMember

var V1RouteForTest = func(apiMoveServer *server, arg0 apiMoveCore.RouteDecl) apiMoveCore.ApiRoute {
	return apiMoveCore.V1Route(func() *apiMoveCore.Server {
		if apiMoveServer == nil {
			return nil
		}
		return apiMoveServer.Server
	}(), arg0)
}

var WithAPIVersionForTest = withAPIVersion

var WithDecodedV2ForTest = withDecodedV2

var WithMountForTest = withMount

func WithMountedRouteForTest(route core.ApiRoute, loneCRs core.LoneCRWarner, handler http.HandlerFunc) http.HandlerFunc {
	return withMountedRoute(route, nil, loneCRs, handler)
}

var WithStepActorForTest = withStepActor

var WriteRequestFieldsForTest = writeRequestFields
