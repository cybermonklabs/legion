//go:build testhooks

package api

import (
	"context"
	apicontext "context"
	"net/http"
	apihttp "net/http"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/asks"
	apiasks "github.com/sjawhar/envoy/internal/dispatch/api/asks"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/results"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modelrun"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

type AskKitFieldsForTest struct {
	Server *server
}

var BoundedTransactionForTest = core.BoundedTransaction

var EncodeOpenAPIForTest = encodeOpenAPI

var LiveSocketPathForTest = liveSocketPath

func NewAskKitForTest(f AskKitFieldsForTest) *asks.AskKit {
	return &asks.AskKit{Server: f.Server.Server}
}

func NewTestHookFanoutForTest(f TestHookFanoutFieldsForTest) *core.TestHookFanout {
	return &core.TestHookFanout{Lifetime: f.Lifetime, Partial: f.Partial, Server: f.Server.Server, Waiting: f.Waiting}
}

var OpenAPIDocumentForForTest = openAPIDocumentFor

func RouteLayerJudgeForTest(v *routeLayer) layerJudge { return v.judge }

func RouteLayerWrapForTest(v *routeLayer) func(*server, core.ApiRoute, http.HandlerFunc) http.HandlerFunc {
	return v.wrap
}

var ServerAdmitsDirectPostReadForTest = func(s *server, arg0 apihttp.ResponseWriter, arg1 *apihttp.Request) bool {
	return (&conversations.Server{Server: s.Server}).AdmitsDirectPostRead(arg0, arg1)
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

var ServerGateDeliveryAnswerForTest = func(s *server, arg0 apicore.ApiRoute, arg1 apihttp.HandlerFunc) apihttp.HandlerFunc {
	return (&conversations.Server{Server: s.Server}).GateDeliveryAnswer(arg0, arg1)
}

var ServerGoingGrantOfForTest = (*server).GoingGrantOf

func ServerGoingRunEventsForTest(v *server) *core.GoingRunEventSignal { return v.GoingRunEvents }

var ServerHoldToSightClassForTest = func(s *server, arg0 apicore.ApiRoute, arg1 apihttp.HandlerFunc) apihttp.HandlerFunc {
	return (&apiaccess.Server{Server: s.Server}).HoldToSightClass(arg0, arg1)
}

var ServerHoldToSightForTest = (*server).holdToSight

var ServerIssueEventBasisForTest = func(s *server, arg0 apicontext.Context, arg1 string, arg2 []any) (apiissues.EventFeedBasis, error) {
	return (&apiissues.Server{Server: s.Server}).IssueEventBasis(arg0, arg1, arg2)
}

var ServerJudgeDeliveryAnswerForTest = func(s *server, arg0 apicontext.Context, arg1 apicore.Queryer, arg2 apicore.RuleCaller, arg3 *apicore.RuleStep, arg4 []byte) (apirequestkit.LayerJudgement, error) {
	return (&conversations.Server{Server: s.Server}).JudgeDeliveryAnswer(arg0, arg1, arg2, arg3, arg4)
}

var ServerJudgeSightForTest = func(s *server, ctx apicontext.Context, q apicore.Queryer, caller apicore.RuleCaller, step *apicore.RuleStep, arg4 []byte) (apirequestkit.LayerJudgement, error) {
	return usecases.Of(s.Server).JudgeSight(ctx, q, caller, step, arg4)
}

var ServerJudgeStepTargetsForTest = func(s *server, ctx apicontext.Context, q apicore.Queryer, caller apicore.RuleCaller, step *apicore.RuleStep, arg4 []byte) (apirequestkit.LayerJudgement, error) {
	return usecases.Of(s.Server).JudgeStepTargets(ctx, q, caller, step, arg4)
}

var ServerKeptRoleHolderForTest = func(s *server, arg0 apicontext.Context, arg1 string) (conversations.KeptRoleReplier, error) {
	return (&conversations.Server{Server: s.Server}).KeptRoleHolder(arg0, arg1)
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

var ServerModelAidRecordForTest = func(s *server, aid string, run string, started time.Time, calls []reviewer.Call) modelrun.Record {
	return conversationkit.Of(s.Server).ModelAidRecord(aid, run, started, calls)
}

<<<<<<< HEAD
var ServerQueueForUnknownSessionForTest = func(s *server, arg0 apicontext.Context, arg1 model.Message, arg2 conversations.PendingMessageDelivery, arg3 string, arg4 contracts.ExpectsReply, arg5 string, arg6 time.Time, arg7 func(apicontext.Context) error, arg8 string) (conversations.SendOutcome, error) {
	return (&conversations.Server{Server: s.Server}).QueueForUnknownSession(arg0, arg1, arg2, arg3, arg4, arg5, arg6, arg7, arg8)
=======
var ServerQueueForUnknownSessionForTest = func(s *server, arg0 apicontext.Context, arg1 conversations.QueuedSend, arg2 string, arg3 contracts.ExpectsReply, arg4 string, arg5 time.Time) (conversations.SendOutcome, error) {
	return (&conversations.Server{Server: s.Server}).QueueForUnknownSession(arg0, arg1, arg2, arg3, arg4, arg5)
>>>>>>> 0db96eb6b7ed7064f11f4664698cc65ca2ea9993
}

var ServerReadIssuePartsForTest = func(s *server, arg0 apicontext.Context, arg1 model.Actor, arg2 string, arg3 apiissues.IssueReadParts) (apiissues.IssueRead, error) {
	return (&apiissues.Server{Server: s.Server}).ReadIssueParts(arg0, arg1, arg2, arg3)
}

var ServerRefuseKeyedForTest = (*server).RefuseKeyed

var ServerRefuseStatusChangeKeyForTest = func(s *server, arg0 apihttp.ResponseWriter, arg1 *apihttp.Request, arg2 error, arg3 *apicore.StatusChangeRecovery) {
	(&apiissues.Server{Server: s.Server}).RefuseStatusChangeKey(arg0, arg1, arg2, arg3)
}

var ServerRefusesSessionOtherThanProvedForTest = func(s *server, w apihttp.ResponseWriter, r *apihttp.Request, method string, pattern string, addressed string) bool {
	return apirequestkit.Of(s.Server).RefusesSessionOtherThanProved(w, r, method, pattern, addressed)
}

var ServerRequireCIAbsenceForTest = func(s *server, arg0 apicontext.Context, arg1 results.ResolvedCheck, arg2 checkkit.CheckStateSubject) error {
	return results.Of(s.Server).RequireCIAbsence(arg0, arg1, arg2)
}

var ServerResolveIDPrefixesForTest = func(s *server, route apicore.ApiRoute, handler apihttp.HandlerFunc) apihttp.HandlerFunc {
	return usecases.Of(s.Server).ResolveIDPrefixes(route, handler)
}

var ServerResolverOfForTest = func(s *server, of routing.ProjectPath) (apicore.ProjectResolver, bool) {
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

var ServerSettleLapsedSideQuestionsForTest = func(s *server, arg0 apicontext.Context) error {
	return (&graph.Server{Server: s.Server}).SettleLapsedSideQuestions(arg0)
}

var ServerSettleSideQuestionForTest = func(s *server, claim graphkit.SideQuestionClaim, sent bool) error {
	return graphkit.Of(s.Server).SettleSideQuestion(claim, sent)
}

func ServerSignInRequiredFuncForTest(v *server) func(r *http.Request) (string, bool, error) {
	return apiaccess.Of(v.Server).SignInRequired
}

var ServerSocketCheckRefusalForTest = func(s *server, arg0 *apihttp.Request, arg1 error) error {
	return (&apiaccess.Server{Server: s.Server}).SocketCheckRefusal(arg0, arg1)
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

var ServerWithinReviewLimitForTest = func(s *server, arg0 apicontext.Context, arg1 time.Duration, arg2 func(apicontext.Context) error) error {
	return (&apigoing.Server{Server: s.Server}).WithinReviewLimit(arg0, arg1, arg2)
}

var ServerWriteAuthenticationErrorForTest = (*server).WriteAuthenticationError

var ServerWriteBrokerLookupErrorForTest = func(s *server, arg0 apihttp.ResponseWriter, arg1 *apihttp.Request, arg2 error) {
	(&apiaccess.Server{Server: s.Server}).WriteBrokerLookupError(arg0, arg1, arg2)
}

var ServerWriteRoundTripForTest = func(s *server, w http.ResponseWriter, r *http.Request, stored string, err error) {
	graph.Of(s.Server).WriteRoundTrip(w, r, stored, err)
}

var ServerWriteStatusChangeRefusalForTest = func(s *server, arg0 apihttp.ResponseWriter, arg1 *apihttp.Request, arg2 error, arg3 []apicore.StatusChangeEntry) {
	(&apiissues.Server{Server: s.Server}).WriteStatusChangeRefusal(arg0, arg1, arg2, arg3)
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
