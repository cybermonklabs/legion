//go:build testhooks

package api

import (
	"context"
	apicontext "context"
	apihttp "net/http"

	"log/slog"
	"net/http"
	"reflect"
	"slices"

	"sync"
	"sync/atomic"
	"time"

	pgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	apiasks "github.com/sjawhar/envoy/internal/dispatch/api/asks"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apicore "github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	apirequestkit "github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	apidelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	apidocuments "github.com/sjawhar/envoy/internal/dispatch/api/documents"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	apiusecases "github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	apiroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	apievents "github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	apimodel "github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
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

const BackgroundExitWarningForTest = backgroundExitWarning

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

var DocumentSocketPathForTest = documentSocketPath

type GateReaderFieldsForTest struct {
	S *server
}

func GateReaderSForTest(v *apidelivery.GateReader) *server {
	return func(state *apicore.Server) *server {
		if state == nil {
			return nil
		}
		return &server{Server: state}
	}(v.S)
}

var HeldV2AnswersForTest = &heldV2Answers

type MessageRelayFieldsForTest struct {
	Actor   model.Actor
	Intent  model.DeliveryIntent
	Message model.Message
	S       *server
}

var MountedPolicyForTest = mountedPolicy

func NewAgentListenerForTest(f AgentListenerFieldsForTest) *apigoing.AgentListener {
	return &apigoing.AgentListener{Cancel: f.Cancel, Closed: f.Closed, Ctx: f.Ctx, DecisionTime: f.DecisionTime, Plans: f.Plans, S: f.S.Server, Slots: f.Slots}
}

func NewCommentRelayForTest(f CommentRelayFieldsForTest) *conversations.CommentRelay {
	return &conversations.CommentRelay{Actor: f.Actor, Comment: f.Comment, Intent: f.Intent, S: f.S.Server}
}

var NewDeliveryHubForTest = func(s *server, lifetime apicontext.Context, clock apicore.HubClock) *apicore.DeliveryHub {
	return apirequestkit.NewDeliveryHub(func() *apicore.Server {
		if s == nil {
			return nil
		}
		return s.Server
	}(), lifetime, clock)
}

var NewEventStreamRelayForTest = func(s *server, lifetime apicontext.Context) *apievents.EventStreamRelay {
	return apirequestkit.NewEventStreamRelay(func() *apicore.Server {
		if s == nil {
			return nil
		}
		return s.Server
	}(), lifetime)
}

func NewGateReaderForTest(f GateReaderFieldsForTest) *apidelivery.GateReader {
	return &apidelivery.GateReader{S: f.S.Server}
}

func NewMessageRelayForTest(f MessageRelayFieldsForTest) *conversations.MessageRelay {
	return &conversations.MessageRelay{Actor: f.Actor, Intent: f.Intent, Message: f.Message, S: f.S.Server}
}

func NewServerForTest(f core.ServerFieldsForTest) *server {
	return &server{Server: &core.Server{BroadcastResolveBudget: f.BroadcastResolveBudget, DeploysRefusal: f.DeploysRefusal, Deps: f.Deps, GoingAPI: f.GoingAPI, Lifetime: f.Lifetime, ServerQuestionsState: core.ServerQuestionsState{QuestionMapSeal: f.ServerQuestionsState.QuestionMapSeal}, ServerSearchState: core.ServerSearchState{CutStatementBound: f.ServerSearchState.CutStatementBound, SearchBound: f.ServerSearchState.SearchBound, SearchCutKeywordBudget: f.ServerSearchState.SearchCutKeywordBudget, SearchFallbackBudget: f.ServerSearchState.SearchFallbackBudget}, Telemetry: f.Telemetry}}
}

var OpenAPIDocumentPathOfForTest = openAPIDocumentPathOf

func OpenAPIEmitterFailuresForTest(v *openAPIEmitter) []string { return v.failures }

// RawFieldGoTypeForTest gives the Go type that rawFieldSchemas names for the member name of owner,
// where a row names one.
func RawFieldGoTypeForTest(owner reflect.Type, name string) (reflect.Type, bool) {
	row, named := rawFieldSchemas[rawFieldKeyOf{Owner: owner, Field: name}]
	if !named || row.GoType == nil {
		return nil, false
	}
	return reflect.TypeOf(row.GoType), true
}

var ReadClassRefusalsForTest = readClassRefusals

// RegisterForTest is register, over the routes that the package declares.
func RegisterForTest(mux RouteMux, lifetime context.Context, deps core.Deps) *ServerForTest {
	return RegisterWithForTest(mux, lifetime, deps, core.PackageRegistries())
}

// RegisterWithForTest is registerWith. The relay of a server with no Deps.Notices, whose hub wakes it
// in a process, is woken by an events.LogWaker of its own while it runs.
func RegisterWithForTest(mux RouteMux, lifetime context.Context, deps core.Deps, registries core.RouteRegistries) *ServerForTest {
	served := registerWith(mux, lifetime, deps, registries)
	if deps.Notices != nil {
		return served
	}
	relay := served.EventRelay
	relay.WakesForTest(func(ctx context.Context) {
		pool, err := deps.Store.Pool.EventWakes()
		if err != nil {
			slog.Error("dispatch: open the pool that wakes a test server's event stream relay", "error", err)
			return
		}
		waker := events.NewLogWaker(pool)
		waker.Readers = relay.Wake
		waker.Run(ctx)
	})
	return served
}

var RegistryRoutesForTest = registryRoutes

var RouteContextForTest = routeContext

var RouteFactsOfForTest = routeFactsOf

func RouteLayerAppliesForTest(v *routeLayer) func(core.ApiRoute) bool { return v.applies }

var RouteLayerTableForTest = routeLayerTable

var RouteMountedAtForTest = routeMountedAt

var RoutePolicyReportForTest = &routePolicyReport

func ServerAccessWakeForTest(v *server) <-chan struct{} { return v.AccessWake }

var ServerActingPersonForTest = (*server).ActingPerson

var ServerAddInvocationStepsToRefusalsForTest = func(s *server, route apicore.ApiRoute, handler apihttp.HandlerFunc) apihttp.HandlerFunc {
	return apiusecases.Of(s.Server).AddInvocationStepsToRefusals(route, handler)
}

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

var ServerApplyAskRewriteForTest = func(s *server, ctx apicontext.Context, run apiasks.AskRewriteRun, read reviewer.Text, rewrite reviewer.Text, record apimodel.AskRewriteEdit) (apiasks.AskRewriteWrite, string, error) {
	return apiasks.Of(s.Server).ApplyAskRewrite(ctx, run, read, rewrite, record)
}

var ServerAskReadsForTest = (*server).AskReads

var ServerAskRoutesForTest = func(s *server) *apiroutes.Routes { return apiasks.Of(s.Server).AskRoutes() }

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

var ServerBrokerTokenStillLiveForTest = func(s *server, arg0 *apihttp.Request) error {
	return (&apiaccess.Server{Server: s.Server}).BrokerTokenStillLive(arg0)
}

func ServerBrokerTokenStillLiveFuncForTest(v *server) func(r *http.Request) error {
	return (&apiaccess.Server{Server: v.Server}).BrokerTokenStillLive
}

var ServerCallerOfForTest = func(s *server, r *apihttp.Request) (apicore.RuleCaller, error) {
	return apirequestkit.Of(s.Server).CallerOf(r)
}

var ServerCallerStillResolvesForTest = (*server).CallerStillResolves

func ServerV2RoutesForTest(v *server) []core.ApiRoute { return v.V2Routes }

func ServerCiReadHoldForTest(v *server) *func(ctx context.Context) (context.Context, context.CancelFunc) {
	return &v.CiReadHold
}

func ServerClaimWalkBoundForTest(v *server) *time.Duration { return &v.ClaimWalkBound }

func ServerClaimWalkStatementForTest(v *server) *string { return &v.ClaimWalkStatement }

var ServerClockForTest = (*server).Clock

func ServerCommentListsForTest(v *server) **core.CommentListCache { return &v.CommentLists }

func ServerCommitPullsForTest(v *server) *delivery.CommitPullReads { return &v.CommitPulls }

func ServerConflictHookForTest(v *server) **core.WriteConflictHook { return &v.Hooks.ConflictHook }

func ServerCrossProjectWaitForTest(v *server) *time.Duration { return &v.CrossProjectWait }

func ServerCutStatementBoundForTest(v *server) *time.Duration { return &v.CutStatementBound }

func ServerDecodedWriteSteppedForTest(v *server) *func() { return &v.Hooks.DecodedWriteStepped }

func ServerDeliveryHubForTest(v *server) *core.DeliveryHub { return v.DeliveryHub }

func ServerDeploysRefusalForTest(v *server) *string { return &v.DeploysRefusal }

func ServerDepsForTest(v *server) *core.Deps { return &v.Deps }

func ServerDetachedForTest(v *server) *duty.Work { return &v.Detached }

var ServerDocumentSocketHandlerForTest = func(s *server, socket apidocuments.DocumentSocket) apihttp.Handler {
	return apiusecases.Of(s.Server).DocumentSocketHandler(socket)
}

func ServerDuplicateBoundForTest(v *server) *time.Duration { return &v.DuplicateBound }

var ServerEventFeedHeadForTest = func(s *server, arg0 apicontext.Context) (int64, error) {
	return (&apiaccess.Server{Server: s.Server}).EventFeedHead(arg0)
}

func ServerEventHorizonForTest(v *server) **events.Horizon { return &v.EventHorizon }

func ServerEventRelayForTest(v *server) **events.EventStreamRelay { return &v.EventRelay }

type ServerForTest = server

func ServerEmbedBudgetForTest(v *ServerForTest) *time.Duration { return &v.EmbedBudget }

func ServerWriteSearchBudgetForTest(v *ServerForTest) *time.Duration { return &v.WriteSearchBudget }

var ServerGateCallerRuleLateForTest = func(s *server, route apicore.ApiRoute, next apihttp.HandlerFunc) apihttp.HandlerFunc {
	return apiusecases.Of(s.Server).GateCallerRuleLate(route, next)
}

var ServerGateCallerScopesForTest = func(s *server, route apicore.ApiRoute, next apihttp.HandlerFunc) apihttp.HandlerFunc {
	return apirequestkit.Of(s.Server).GateCallerScopes(route, next)
}

var ServerGoingBodiesForTest = func(s *server, arg0 string, arg1 apimodel.Actor) func(apicontext.Context, []going.Hit) (map[string]going.Body, error) {
	return (&apigoing.Server{Server: s.Server}).GoingBodies(arg0, arg1)
}

func ServerGoingReadersForTest(v *server) *core.GoingRunReaders { return &v.GoingReaders }

var ServerGoingSearchForTest = func(s *server, arg0 searchorigin.Origin, arg1 string, arg2 apimodel.Actor, arg3 apimodel.Actor) func(apicontext.Context, string) (going.Found, error) {
	return (&apigoing.Server{Server: s.Server}).GoingSearch(arg0, arg1, arg2, arg3)
}

func ServerGoingV2ForTest(v *server) core.GoingCatalogue { return v.GoingV2 }

func ServerGraphExcerptLogsForTest(v *server) **slog.Logger { return &v.GraphExcerptLogs }

var ServerHandlerRefusalOfForTest = func(s *server, r *apihttp.Request, err error) apirequestkit.HandlerRefusal {
	return apirequestkit.Of(s.Server).HandlerRefusalOf(r, err)
}

var ServerGraphReaderForTest = (*server).GraphReader

func ServerHeartbeatChecksForTest(v *server) *atomic.Int64 { return &v.Hooks.HeartbeatChecks }

var ServerHeldByTheHiddenTargetCheckForTest = func(s *server, arg0 apicore.ApiRoute) bool {
	return (&apiaccess.Server{Server: s.Server}).HeldByTheHiddenTargetCheck(arg0)
}

var ServerHideAgentOriginsForTest = (*server).hideAgentOrigins

var ServerHorizonForTest = (*server).Horizon

func ServerHorizonOnceForTest(v *server) *sync.Once { return &v.HorizonOnce }

func ServerInboxStatementBoundForTest(v *server) *time.Duration { return &v.InboxStatementBound }

func ServerIssueMapWalkLimitForTest(v *server) *int { return &v.IssueMapWalkLimit }

var ServerJudgeLimitedTokenForTest = func(s *server, arg0 apicontext.Context, arg1 apicore.Queryer, caller apicore.RuleCaller, step *apicore.RuleStep, arg4 []byte) (apirequestkit.LayerJudgement, error) {
	return apirequestkit.Of(s.Server).JudgeLimitedToken(arg0, arg1, caller, step, arg4)
}

var ServerKeepGoingReviewForTest = func(s *server, arg0 apicontext.Context, arg1 time.Duration, arg2 string, arg3 apimodel.Actor, arg4 apicore.GoingGrant, arg5 apigoing.GoingReviewInput, arg6 bool) (*goingplan.Plan, error) {
	return (&apigoing.Server{Server: s.Server}).KeepGoingReview(arg0, arg1, arg2, arg3, arg4, arg5, arg6)
}

func ServerKeptSuccessWithheldForTest(v *server) *func(*http.Request) {
	return &v.Hooks.KeptSuccessWithheld
}

var ServerKeyedWritesForTest = func(s *server, mounted apicore.ApiRoute, handler apihttp.HandlerFunc) apihttp.HandlerFunc {
	return apiusecases.Of(s.Server).KeyedWrites(mounted, handler)
}

func ServerLifetimeForTest(v *server) *context.Context { return &v.Lifetime }

func ServerListAnswersForTest(v *server) **core.ListAnswerCache { return &v.ListAnswers }

var ServerListenAgentAtItsDirectoryForTest = func(s *server, arg0 string) (*apigoing.AgentListener, error) {
	return (&apigoing.Server{Server: s.Server}).ListenAgentAtItsDirectory(arg0)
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

var ServerLoadCommentForTest = func(s *server, ctx context.Context, q core.Queryer, id string) (apimodel.Comment, error) {
	return conversationkit.Of(s.Server).LoadComment(ctx, q, id)
}

var ServerLoadMessageForTest = func(s *server, ctx context.Context, q core.Queryer, issueKey string, id string) (apimodel.Message, error) {
	return conversationkit.Of(s.Server).LoadMessage(ctx, q, issueKey, id)
}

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

var ServerQueueIssueCommentForTest = func(s *server, ctx context.Context, tx pgx.Tx, queue core.WriteQueue, owner core.Owner, author apimodel.Actor, body string) (*apimodel.Event, string, error) {
	return conversationkit.Of(s.Server).QueueIssueComment(ctx, tx, queue, owner, author, body)
}

var ServerReadCloseChecksForTest = func(s *server, ctx context.Context, key string, edit *core.CloseBasisEdit, readOnly bool) (*core.CloseCheckRead, error) {
	return issuekit.Of(s.Server).ReadCloseChecks(ctx, key, edit, readOnly)
}

var ServerReadCommentListBasisForTest = func(s *server, ctx context.Context, owner core.Owner) (conversationkit.CommentListBasis, error) {
	return conversationkit.Of(s.Server).ReadCommentListBasis(ctx, owner)
}

var ServerReadDecisionNodeForTest = func(s *server, ctx context.Context, q core.Queryer, who apimodel.Actor, document apimodel.Artifact, blockID string) (displaymodel.Decision, bool, error) {
	return issuekit.Of(s.Server).ReadDecisionNode(ctx, q, who, document, blockID)
}

var ServerReadDisplayTreesForTest = (*server).ReadDisplayTrees

var ServerReadEventsAfterIDForTest = func(s *server, arg0 apicontext.Context, arg1 apimodel.Actor, arg2 int64, arg3 int64, arg4 int) ([]apimodel.Event, error) {
	return (&apiaccess.Server{Server: s.Server}).ReadEventsAfterID(arg0, arg1, arg2, arg3, arg4)
}

var ServerReadGoingStreamForTest = func(s *server, arg0 apicontext.Context, arg1 string, arg2 int) ([]apicore.GoingEvent, apigoing.GoingRunState, error) {
	return (&apigoing.Server{Server: s.Server}).ReadGoingStream(arg0, arg1, arg2)
}

var ServerReadIssueChecksForTest = func(s *server, ctx context.Context, issueKey string, at string, gate *checkkit.CiGate) (checkkit.IssueCheckResults, *checkkit.ComparisonReader, error) {
	return apidelivery.Of(s.Server).ReadIssueChecks(ctx, issueKey, at, gate)
}

var ServerReadIssueWorkflowForTest = func(s *server, arg0 apicontext.Context, arg1 string) (legionkit.IssueWorkflowSnapshot, error) {
	return (&apidelivery.Server{Server: s.Server}).ReadIssueWorkflow(arg0, arg1)
}

var ServerReadPrioritiesForTest = func(s *server, arg0 apicontext.Context, arg1 apihttp.ResponseWriter, arg2 []string, arg3 bool) (displaymodel.Priorities, int, error) {
	return (&apiissues.Server{Server: s.Server}).ReadPriorities(arg0, arg1, arg2, arg3)
}

func ServerReadWorkersForTest(v *server) *duty.Work { return &v.Hooks.ReadWorkers }

func ServerReceivingForTest(v *server) *core.ReceivingBodies { return &v.Receiving }

var ServerRecordGoingRequestForTest = func(s *server, arg0 apicontext.Context, arg1 apimodel.Actor, arg2 string, arg3 string) (apigoing.GoingRequest, error) {
	return (&apigoing.Server{Server: s.Server}).RecordGoingRequest(arg0, arg1, arg2, arg3)
}

var ServerRecordGoingSourcesForTest = func(s *server, arg0 apicontext.Context, arg1 string, arg2 []going.Hit, arg3 map[string]going.Body, arg4 []string) error {
	return (&apigoing.Server{Server: s.Server}).RecordGoingSources(arg0, arg1, arg2, arg3, arg4)
}

var ServerRecordedActorForTest = (*server).RecordedActor

func ServerReferencesBoundForTest(v *server) *time.Duration { return &v.ReferencesBound }

var ServerRefuseLimitedTokenForTest = (*server).RefuseLimitedToken

var ServerRelatedCheckForTest = func(s *server, ctx context.Context, input searchkit.RelatedInput) *displaymodel.Suggestions {
	return searchkit.Of(s.Server).RelatedCheck(ctx, input)
}

var ServerReleaseRequestKeyForTest = func(s *server, ctx apicontext.Context, claim apicore.RequestKeyClaim) {
	apirequestkit.Of(s.Server).ReleaseRequestKey(ctx, claim)
}

var ServerRepairIssueAsksForTest = func(s *server, arg0 apicontext.Context, arg1 *time.Time, arg2 []string) (issuekit.IssueAskRepair, time.Time, []string, error) {
	return (&usecases.Server{Server: s.Server}).RepairIssueAsks(arg0, arg1, arg2)
}

func ServerRepeatFoundInFlightForTest(v *server) *func() { return &v.Hooks.RepeatFoundInFlight }

func ServerRequestKeyLeaseForTest(v *server) *time.Duration { return &v.RequestKeyLease }

func ServerRequestKeyRenewalForTest(v *server) *time.Duration { return &v.RequestKeyRenewal }

var ServerReplayThroughForTest = func(s *server, arg0 apicontext.Context, arg1 int64, arg2 int64, arg3 time.Time, arg4 bool, arg5 int) ([]int64, int64, bool, error) {
	return apiaccess.ReplayThroughForTest(&apiaccess.Server{Server: s.Server}, model.WithSocketReader(arg0, model.ServerReader), arg1, arg2, arg3, arg4, arg5)
}

var ServerRequestReaderForTest = (*server).RequestReader

var ServerRequestViewerForTest = (*server).RequestViewer

var ServerResolveDeliveryTargetForTest = func(s *server, arg0 apicontext.Context, arg1 apimodel.Route, arg2 string) conversations.DeliveryTarget {
	return (&conversations.Server{Server: s.Server}).ResolveDeliveryTarget(arg0, arg1, arg2)
}

func ServerResultsPrefetchedForTest(v *server) *func() { return &v.Hooks.ResultsPrefetched }

func ServerRoomReadsAnsweredForTest(v *server) *atomic.Int64 { return &v.Hooks.RoomReadsAnswered }

func ServerRoomReadsStartedForTest(v *server) *atomic.Int64 { return &v.Hooks.RoomReadsStarted }

func ServerRostersForTest(v *server) *core.RosterCache { return &v.Rosters }

// ServerRouteHandlerForTest is the chain of route. A handler that a test puts in the place of a
// route's own runs in each case of a route with cases, which has none of its own.
var ServerRouteHandlerForTest = func(s *server, route core.ApiRoute) http.HandlerFunc {
	if route.HasCases() && route.Handler != nil {
		route.Entries = slices.Clone(route.Entries)
		for index := range route.Entries {
			route.Entries[index].Route.Handler = route.Handler
		}
	}
	return s.routeHandler(route)
}

var ServerWithRequestValueForTest = (*server).withRequestValue

func ServerRouteIndexForTest(v *server) []core.RouteIndexEntry { return v.RouteIndex }

func ServerRouteIndexV2ForTest(v *server) []core.RouteIndexV2Entry { return v.RouteIndexV2 }

func ServerMountedRoutesForTest(v *server) int {
	return len(v.RouteIndex) + len(v.RouteIndexV2) + len(requestkit.ServedInternally(v.routes()))
}

var ServerRouteRowsForTest = (*server).routeRows

var ServerRoutesForTest = (*server).routes

var ServerRunKeywordSearchForTest = func(s *server, ctx context.Context, parameters searchkit.SearchParameters, bound time.Duration) (searchkit.SearchPageForTest, error) {
	return searchkit.Of(s.Server).RunKeywordSearch(ctx, parameters, bound)
}

func ServerRunRankOrdersFuncForTest(v *server) func(ctx context.Context, wake <-chan struct{}) {
	return (&apiissues.Server{Server: v.Server}).RunRankOrders
}

func ServerSearchBoundForTest(v *server) *time.Duration { return &v.SearchBound }

func ServerSearchFallbackBudgetForTest(v *server) *time.Duration { return &v.SearchFallbackBudget }

var ServerSeenTargetOfForTest = func(s *server, arg0 apicore.ApiRoute, arg1 apihttp.HandlerFunc) (apiaccess.HidingResolver, apihttp.HandlerFunc) {
	return (&apiaccess.Server{Server: s.Server}).SeenTargetOf(arg0, arg1)
}

var ServerSettleOwedDeliveriesForTest = func(s *server, arg0 apicontext.Context) error {
	return (&conversations.Server{Server: s.Server}).SettleOwedDeliveries(arg0)
}

var ServerSettleRelayIntentForTest = func(s *server, arg0 apicontext.Context, arg1 apimodel.DeliveryIntent, arg2 conversations.RelayedAttempt, arg3 conversations.RelaySettle, arg4 apimodel.Fence) (apimodel.IntentOutcome, error) {
	return (&conversations.Server{Server: s.Server}).SettleRelayIntent(arg0, arg1, arg2, arg3, arg4)
}

var ServerSettleRequestKeyForTest = func(s *server, ctx apicontext.Context, r *apihttp.Request, claim apicore.RequestKeyClaim, answer *apicore.KeyedAnswer, settlement apicore.KeySettlement) {
	apirequestkit.Of(s.Server).SettleRequestKey(ctx, r, claim, answer, settlement)
}

func ServerLargeBodiesForTest(v *server) *core.LargeBodies { return &v.LargeBodies }

var ServerSinceHorizonForTest = (*server).SinceHorizon

func ServerSlotWaitForTest(v *server) *time.Duration { return &v.SlotWait }

func ServerSocketAccessForTest(v *server) *store.AccessChanges { return &v.SocketAccess }

func ServerSocketCheckBoundForTest(v *server) *time.Duration { return &v.SocketCheckBound }

func ServerSocketHandlersForTest(v *server) *duty.Work { return &v.SocketHandlers }

func ServerStartEventsSubscriptionForTest(v *server, ctx context.Context, stream core.LiveStreamer, sub string, since *int64) core.LiveSubscription {
	return (&apiaccess.Server{Server: v.Server}).StartEventsSubscription(model.WithSocketReader(ctx, model.ServerReader), stream, sub, since)
}

func ServerStatusChangeAfterStepForTest(v *server) *func(ctx context.Context, step int) {
	return &v.Hooks.StatusChangeAfterStep
}

var ServerSubscribersOfForTest = func(s *server, w apihttp.ResponseWriter, r *apihttp.Request, subjects ...conversationkit.EventSubject) ([]conversationkit.Subscriber, bool) {
	return conversationkit.Of(s.Server).SubscribersOf(w, r, subjects...)
}

func ServerSuggestionTimeoutForTest(v *server) *time.Duration { return &v.SuggestionTimeout }

var ServerTimeAuthForTest = func(s *server, next apihttp.HandlerFunc) apihttp.HandlerFunc {
	return apirequestkit.Of(s.Server).TimeAuth(next)
}

var ServerUndecidableWritesForTest = func(s *server, routes []apicore.ApiRoute) []string {
	return apiusecases.Of(s.Server).UndecidableWrites(routes)
}

var ServerVerificationDocumentForTest = func(s *server, ctx context.Context, q core.Queryer, issueKey string, slug string) (apimodel.Artifact, bool, error) {
	return checkkit.Of(s.Server).VerificationDocument(ctx, q, issueKey, slug)
}

var ServerViewerOfForTest = (*server).ViewerOf

var ServerWaitBackgroundForTest = (*server).waitBackground

func ServerWaitBackgroundFuncForTest(v *server) func() { return v.waitBackground }

func SetServerWriteAttemptWaitForTest(v *server, wait func() time.Duration) {
	v.Hooks.SetWriteAttemptWait(wait)
}

var ServerWriteAttemptsForTest = (*server).writeAttempts

var ServerWriteBroadcastForTest = func(s *server, arg0 apicontext.Context, arg1 apimodel.Actor, arg2 string, arg3 string, arg4 []conversations.BroadcastTarget, arg5 []apicore.BroadcastExclusion, arg6 apicore.RecoveryHandle[apicore.BroadcastRecovery]) (conversations.BroadcastRead, []apimodel.Event, time.Time, error) {
	return (&conversations.Server{Server: s.Server}).WriteBroadcast(arg0, arg1, arg2, arg3, arg4, arg5, arg6)
}

func ServerWriteConflictedForTest(v *server) *func(route string, err error) {
	return &v.Hooks.WriteConflicted
}

var ServerWriteHandlerErrorForTest = (*server).WriteHandlerError

var ServerWriteNeedsASignedInPersonForTest = func(s *server, route apicore.ApiRoute, handler apihttp.HandlerFunc) apihttp.HandlerFunc {
	return apirequestkit.Of(s.Server).WriteNeedsASignedInPerson(route, handler)
}

const TaggedAnswerCacheControlForTest = documentkit.TaggedAnswerCacheControl

var V1RouteForTest = func(s *server, arg0 apicore.RouteDecl) apicore.ApiRoute {
	return requestkit.V1Route(func() *apicore.Server {
		if s == nil {
			return nil
		}
		return s.Server
	}(), arg0)
}

var WithAPIVersionForTest = withAPIVersion

func WithMountedRouteForTest(route core.ApiRoute, loneCRs core.LoneCRWarner, handler http.HandlerFunc) http.HandlerFunc {
	return withMountedRoute(route, nil, loneCRs, handler)
}

type WriteAttemptsAnswerForTest = writeAttemptsAnswer
