//go:build testhooks

package api

import (
	"context"
	apiMoveContext "context"
	apicontext "context"
	"encoding/json"
	"net/http"
	apiMoveHttp "net/http"
	apihttp "net/http"
	"time"
	apiMoveTime "time"

	"github.com/sjawhar/envoy/internal/contracts"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/asks"
	apiasks "github.com/sjawhar/envoy/internal/dispatch/api/asks"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	apiconversations "github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveCore "github.com/sjawhar/envoy/internal/dispatch/api/core"
	apicore "github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	apirequestkit "github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modelrun"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type AskKitFieldsForTest struct {
	Server *server
}

var BoundedTransactionForTest = core.BoundedTransaction

var EncodeOpenAPISpecForTest = encodeOpenAPISpec

var LiveSocketPathForTest = liveSocketPath

func NewAskKitForTest(f AskKitFieldsForTest) *asks.AskKit {
	return &asks.AskKit{Server: f.Server.Server}
}

func NewTestHookFanoutForTest(f TestHookFanoutFieldsForTest) *core.TestHookFanout {
	return &core.TestHookFanout{Lifetime: f.Lifetime, Partial: f.Partial, Server: f.Server.Server, Waiting: f.Waiting}
}

var OpenAPIDocumentForForTest = openAPIDocumentFor

type RequestPartForTest = core.RequestPart

func RouteLayerJudgeForTest(v *routeLayer) layerJudge { return v.judge }

func RouteLayerWrapForTest(v *routeLayer) func(*server, core.ApiRoute, http.HandlerFunc) http.HandlerFunc {
	return v.wrap
}

var ServerAdmitsDirectPostReadForTest = func(apiMoveServer *server, arg0 apiMoveHttp.ResponseWriter, arg1 *apiMoveHttp.Request) bool {
	return (&conversations.Server{Server: apiMoveServer.Server}).AdmitsDirectPostRead(arg0, arg1)
}

var ServerAsOfGateForTest = (*server).asOfGate

var ServerAskRewriteRefusalForTest = func(s *server, err error) string { return apiasks.Of(s.Server).AskRewriteRefusal(err) }

var ServerBearerSessionActorForTest = (*server).BearerSessionActor

var ServerCallerPrincipalForTest = (*server).CallerPrincipal

func ServerCallerProjectFuncForTest(v *server) func(r *http.Request) (string, bool, error) {
	return func(r *http.Request) (string, bool, error) {
		tie, err := v.CallerProject(r)
		return tie.Key(), tie.Tied(), err
	}
}

func ServerCallerSessionFuncForTest(v *server) func(r *http.Request) (string, bool, error) {
	return v.CallerSession
}

var ServerClaimSideQuestionForTest = func(s *server, ctx context.Context, id string) (graphkit.SideQuestionClaim, error) {
	return graphkit.Of(s.Server).ClaimSideQuestion(ctx, id)
}

var ServerGateApproveOnlyAskAnswerForTest = func(s *server, route apicore.ApiRoute, next apihttp.HandlerFunc) apihttp.HandlerFunc {
	return apirequestkit.Of(s.Server).GateApproveOnlyAskAnswer(route, next)
}

var ServerGateApproveOnlyStatesForTest = func(s *server, route apicore.ApiRoute, next apihttp.HandlerFunc) apihttp.HandlerFunc {
	return apirequestkit.Of(s.Server).GateApproveOnlyStates(route, next)
}

var ServerGateCredentialCreationStatesForTest = func(s *server, route apicore.ApiRoute, next apihttp.HandlerFunc) apihttp.HandlerFunc {
	return apirequestkit.Of(s.Server).GateCredentialCreationStates(route, next)
}

var ServerGateDelegatedWriteForTest = func(s *server, route apicore.ApiRoute, decoder *usecases.V2Decoder, next apihttp.HandlerFunc) apihttp.HandlerFunc {
	return usecases.Of(s.Server).GateDelegatedWrite(route, decoder, next)
}

var ServerGateDeliveryAnswerForTest = func(apiMoveServer *server, arg0 apiMoveCore.ApiRoute, arg1 apiMoveHttp.HandlerFunc) apiMoveHttp.HandlerFunc {
	return (&conversations.Server{Server: apiMoveServer.Server}).GateDeliveryAnswer(arg0, arg1)
}

var ServerGoingGrantOfForTest = (*server).GoingGrantOf

func ServerGoingRunEventsForTest(v *server) *core.GoingRunEventSignal { return v.GoingRunEvents }

var ServerHoldToSightClassForTest = func(apiMoveServer *server, arg0 apiMoveCore.ApiRoute, arg1 apiMoveHttp.HandlerFunc) apiMoveHttp.HandlerFunc {
	return (&apiaccess.Server{Server: apiMoveServer.Server}).HoldToSightClass(arg0, arg1)
}

var ServerHoldToSightForTest = (*server).holdToSight

var ServerIssueEventBasisForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 string, arg2 []any) (apiissues.EventFeedBasis, error) {
	return (&apiissues.Server{Server: apiMoveServer.Server}).IssueEventBasis(arg0, arg1, arg2)
}

var ServerJudgeDeliveryAnswerForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 apiMoveCore.Queryer, arg2 apiMoveCore.RuleCaller, arg3 *apiMoveCore.RuleStep, arg4 []byte) (conversations.LayerJudgement, error) {
	return (&conversations.Server{Server: apiMoveServer.Server}).JudgeDeliveryAnswer(arg0, arg1, arg2, arg3, arg4)
}

var ServerJudgeSightForTest = func(s *server, ctx apicontext.Context, q apicore.Queryer, caller apicore.RuleCaller, step *apicore.RuleStep, arg4 []byte) (apiconversations.LayerJudgement, error) {
	return usecases.Of(s.Server).JudgeSight(ctx, q, caller, step, arg4)
}

var ServerKeptRoleHolderForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 string) (conversations.KeptRoleReplier, error) {
	return (&conversations.Server{Server: apiMoveServer.Server}).KeptRoleHolder(arg0, arg1)
}

var ServerKeyLeaseForTest = func(s *server) time.Duration { return apirequestkit.Of(s.Server).KeyLease() }

var ServerLateBodyAskForTest = func(s *server, r *apihttp.Request) func() error { return apirequestkit.Of(s.Server).LateBodyAsk(r) }

func ServerListAgentCommentsFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) {
	return (&conversations.Server{Server: v.Server}).ListAgentComments
}

func ServerListAgentMessagesFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) {
	return (&conversations.Server{Server: v.Server}).ListAgentMessages
}

var ServerLookUpRoleHolderReplyForTest = (*server).LookUpRoleHolderReply

var ServerModelAidRecordForTest = func(s *server, aid string, run string, started apiMoveTime.Time, calls []reviewer.Call) modelrun.Record {
	return conversationkit.Of(s.Server).ModelAidRecord(aid, run, started, calls)
}

var ServerQueueForUnknownSessionForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 conversations.QueuedSend, arg2 string, arg3 contracts.ExpectsReply, arg4 string, arg5 apiMoveTime.Time) (conversations.SendOutcome, error) {
	return (&conversations.Server{Server: apiMoveServer.Server}).QueueForUnknownSession(arg0, arg1, arg2, arg3, arg4, arg5)
}

var ServerReadIssuePartsForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 model.Actor, arg2 string, arg3 apiissues.IssueReadParts) (apiissues.IssueRead, error) {
	return (&apiissues.Server{Server: apiMoveServer.Server}).ReadIssueParts(arg0, arg1, arg2, arg3)
}

var ServerRefuseKeyedForTest = (*server).RefuseKeyed

var ServerRefuseStatusChangeKeyForTest = func(apiMoveServer *server, arg0 apiMoveHttp.ResponseWriter, arg1 *apiMoveHttp.Request, arg2 error, arg3 json.RawMessage) {
	(&apiissues.Server{Server: apiMoveServer.Server}).RefuseStatusChangeKey(arg0, arg1, arg2, arg3)
}

var ServerRefusesSessionOtherThanProvedForTest = func(s *server, w apihttp.ResponseWriter, r *apihttp.Request, method string, pattern string, addressed string) bool {
	return apirequestkit.Of(s.Server).RefusesSessionOtherThanProved(w, r, method, pattern, addressed)
}

var ServerRequireCIAbsenceForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 apiissues.ResolvedCheck, arg2 checkkit.CheckStateSubject) error {
	return (&apiissues.Server{Server: apiMoveServer.Server}).RequireCIAbsence(arg0, arg1, arg2)
}

var ServerResolveIDPrefixesForTest = func(s *server, route apicore.ApiRoute, handler apihttp.HandlerFunc) apihttp.HandlerFunc {
	return usecases.Of(s.Server).ResolveIDPrefixes(route, handler)
}

var ServerResolverOfForTest = func(s *server, of apicore.ProjectPathForAPI) (apicore.ProjectResolver, bool) {
	return usecases.Of(s.Server).ResolverOf(of)
}

var ServerResumeDefinitionForTest = func(s *server, ctx context.Context, id string, person string) error {
	return graphkit.Of(s.Server).ResumeDefinition(ctx, id, person)
}

var ServerResumeSideQuestionForTest = func(s *server, ctx context.Context, sending context.Context, id string) error {
	return graphkit.Of(s.Server).ResumeSideQuestion(ctx, sending, id)
}

var ServerSecondProjectResolverForForTest = func(s *server, route apicore.ApiRoute) apicore.ProjectResolver {
	return usecases.Of(s.Server).SecondProjectResolverFor(route)
}

var ServerSettleLapsedSideQuestionsForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context) error {
	return (&graph.Server{Server: apiMoveServer.Server}).SettleLapsedSideQuestions(arg0)
}

var ServerSettleSideQuestionForTest = func(s *server, claim graphkit.SideQuestionClaim, sent bool) error {
	return graphkit.Of(s.Server).SettleSideQuestion(claim, sent)
}

func ServerSignInRequiredFuncForTest(v *server) func(r *http.Request) (string, bool, error) {
	return apiaccess.Of(v.Server).SignInRequired
}

var ServerSocketCheckRefusalForTest = func(apiMoveServer *server, arg0 *apiMoveHttp.Request, arg1 error) error {
	return (&apiaccess.Server{Server: apiMoveServer.Server}).SocketCheckRefusal(arg0, arg1)
}

var ServerStatusChangeKeyedRouteForTest = func(apiMoveServer *server) apiMoveCore.KeyedRoute {
	return (&apiissues.Server{Server: apiMoveServer.Server}).StatusChangeKeyedRoute()
}

func ServerTestHooksForTest(v *server) **core.TestHookFanout { return &v.Hooks.Fanout }

var ServerTrackWriteCredentialForTest = func(s *server, next apihttp.HandlerFunc) apihttp.HandlerFunc {
	return usecases.Of(s.Server).TrackWriteCredential(next)
}

var ServerVerifyRefusalForTest = (*server).VerifyRefusal

var ServerWithDocumentWriterForTest = func(s *server, w http.ResponseWriter, r *http.Request) (*http.Request, bool) {
	return documentkit.Of(s.Server).WithDocumentWriter(w, r)
}

var ServerWithResolvedCallerForTest = (*server).WithResolvedCaller

var ServerWithWriteCredentialCheckForTest = func(s *server, next apihttp.HandlerFunc) apihttp.HandlerFunc {
	return usecases.Of(s.Server).WithWriteCredentialCheck(next)
}

var ServerWithinProjectScopeForTest = func(s *server, route apicore.ApiRoute, handler apihttp.HandlerFunc) apihttp.HandlerFunc {
	return usecases.Of(s.Server).WithinProjectScope(route, handler)
}

var ServerWithinReviewLimitForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 apiMoveTime.Duration, arg2 func(apiMoveContext.Context) error) error {
	return (&apigoing.Server{Server: apiMoveServer.Server}).WithinReviewLimit(arg0, arg1, arg2)
}

var ServerWriteAuthenticationErrorForTest = (*server).WriteAuthenticationError

var ServerWriteBrokerLookupErrorForTest = func(apiMoveServer *server, arg0 apiMoveHttp.ResponseWriter, arg1 *apiMoveHttp.Request, arg2 error) {
	(&apiaccess.Server{Server: apiMoveServer.Server}).WriteBrokerLookupError(arg0, arg1, arg2)
}

var ServerWriteRoundTripForTest = func(s *server, w http.ResponseWriter, r *http.Request, stored string, err error) {
	graph.Of(s.Server).WriteRoundTrip(w, r, stored, err)
}

var ServerWriteStatusChangeRefusalForTest = func(apiMoveServer *server, arg0 apiMoveHttp.ResponseWriter, arg1 *apiMoveHttp.Request, arg2 error, arg3 []apiMoveCore.StatusChangeEntry) {
	(&apiissues.Server{Server: apiMoveServer.Server}).WriteStatusChangeRefusal(arg0, arg1, arg2, arg3)
}

var ServerWriteTextRefusalForTest = func(s *server, w http.ResponseWriter, r *http.Request, refusal error) {
	graph.Of(s.Server).WriteTextRefusal(w, r, refusal)
}

var ServerWriteV2DecodeErrorForTest = func(s *server, w apihttp.ResponseWriter, r *apihttp.Request, err error) {
	apirequestkit.Of(s.Server).WriteV2DecodeError(w, r, err)
}

type TestHookFanoutFieldsForTest struct {
	Lifetime context.Context
	Partial  map[string]*core.TestHookParts
	Server   *server
	Waiting  map[string]*core.TestHookWait
}

func TestHookRoutesForTest(s *server, hook core.RouteDecl) []core.ApiRoute {
	return requestkit.TestHookRoutes(hook, requestkit.V1Route(s.Server, hook))
}

var ValidateCLIMetadataForTest = validateCLIMetadata
