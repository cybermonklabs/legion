//go:build testhooks

package api

import (
	"context"
	apicontext "context"
	apihttp "net/http"

	"net/http"
	"time"

	"github.com/swaggest/openapi-go/openapi31"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apicore "github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/github"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	apilegion "github.com/sjawhar/envoy/internal/dispatch/api/legion"
	apilegion2 "github.com/sjawhar/envoy/internal/dispatch/api/legion"
	"github.com/sjawhar/envoy/internal/dispatch/api/usecases"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/metrics"
)

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var AnswerSetOfForTest = answerSetOf

var ComposedRoutesForTest = composedRoutes

type LayerJudgeForTest = layerJudge

var LegionPublisherRefusalForForTest = legionPublisherRefusalFor

var NewOpenAPIEmitterForTest = newOpenAPIEmitter

func NewRouteLayerForTest(f RouteLayerFieldsForTest) *routeLayer {
	return &routeLayer{applies: f.Applies, judge: f.Judge, wrap: f.Wrap}
}

type OpenAPIEmitterForTest = openAPIEmitter

var OpenAPIEmitterRecipientAnswerForTest = (*openAPIEmitter).recipientAnswer

func OpenAPIEmitterReflectorForTest(v *openAPIEmitter) *openapi31.Reflector { return v.reflector }

var OpenAPIEmitterSchemaForTest = (*openAPIEmitter).schema

var OpenAPIHookRoutesForTest = openAPIHookRoutes

var OpenAPIRoutesForTest = openAPIRoutes

var OpenAPITimestampForTest = openAPITimestamp

type RawFieldForTest = rawField

type RawFieldKeyOfForTest = rawFieldKeyOf

var RawFieldMatchForTest = rawFieldMatch

var RenderV2OpenAPIDocumentForTest = renderV2OpenAPIDocument

var RouteIndexEntriesForTest = routeIndexEntries

type RouteIndexForTest = routeIndex

type RouteLayerFieldsForTest struct {
	Applies func(core.ApiRoute) bool
	Judge   layerJudge
	Wrap    func(*server, core.ApiRoute, http.HandlerFunc) http.HandlerFunc
}

type RouteLayerForTest = routeLayer

var RouteRefusalPolicyForTest = routeRefusalPolicy

var ServerAdmittedCallerForTest = (*server).AdmittedCaller

func ServerAfterControllerAdmittedForTest(v *server) *func(ctx context.Context) {
	return &v.Hooks.AfterControllerAdmitted
}

var ServerCaseFaultsForTest = (*server).caseFaults
var WholeNumberForTest = wholeNumber
var DigitsAsTextForTest = digitsAsText
var CaseExtensionsForTest = caseExtensions

var ServerClaimRequestKeyForTest = func(s *server, w apihttp.ResponseWriter, r *apihttp.Request, login string, key string, digest string, mounted apicore.ApiRoute, route apicore.KeyedRoute) (apicore.RequestKeyClaim, bool) {
	return usecases.Of(s.Server).ClaimRequestKey(w, r, login, key, digest, mounted, route)
}

var ServerDeleteLegionSettingForTest = func(s *server, arg0 apihttp.ResponseWriter, arg1 *apihttp.Request) {
	(&apilegion.Server{Server: s.Server}).DeleteLegionSetting(arg0, arg1)
}

var ServerGateCallerRuleForTest = func(s *server, route apicore.ApiRoute, next apihttp.HandlerFunc) apihttp.HandlerFunc {
	return usecases.Of(s.Server).GateCallerRule(route, next)
}

var ServerGateControllerRuleForTest = func(s *server, route apicore.ApiRoute, handler apihttp.HandlerFunc) apihttp.HandlerFunc {
	return usecases.Of(s.Server).GateControllerRule(route, handler)
}

func ServerGetMeV2FuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) {
	return (&apiaccess.Server{Server: v.Server}).GetMeV2
}

var ServerGoDetachedForTest = (*server).GoDetached

var ServerGoReadWorkerForTest = (*server).GoReadWorker

var ServerGoingPlanBackendForTest = func(s *server, ctx context.Context, q core.Queryer, person model.Actor) (*going.PlanBackend, error) {
	return going.Of(s.Server).GoingPlanBackend(ctx, q, person)
}

var ServerJudgeCallerRuleForTest = func(s *server, arg0 apicontext.Context, arg1 apicore.Queryer, caller apicore.RuleCaller, step *apicore.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
	return requestkit.Of(s.Server).JudgeCallerRule(arg0, arg1, caller, step, arg4)
}

var ServerJudgeCallerRuleLateForTest = func(s *server, ctx apicontext.Context, q apicore.Queryer, caller apicore.RuleCaller, step *apicore.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
	return requestkit.Of(s.Server).JudgeCallerRuleLate(ctx, q, caller, step, arg4)
}

var ServerLayersAdmitForTest = (*server).layersAdmit

var ServerJudgeCallerScopesForTest = func(s *server, arg0 apicontext.Context, arg1 apicore.Queryer, caller apicore.RuleCaller, step *apicore.RuleStep, arg4 []byte) (requestkit.LayerJudgement, error) {
	return requestkit.Of(s.Server).JudgeCallerScopes(arg0, arg1, caller, step, arg4)
}

var ServerNameWriteRecipientsForTest = (*server).NameWriteRecipients

func ServerOperationsForTest(v *server) map[string]core.ApiRoute { return v.operations }

var ServerPrepareKeyedRequestForTest = func(s *server, w apihttp.ResponseWriter, r *apihttp.Request, mounted *apicore.ApiRoute, wildcards []string, route apicore.KeyedRoute, inspect requestkit.KeyedRequestInspector) (*apihttp.Request, *requestkit.PreparedKeyedRequest, bool) {
	return requestkit.Of(s.Server).PrepareKeyedRequest(w, r, mounted, wildcards, route, inspect)
}

func ServerQuestionMapSealForTest(v *server) *core.QuestionMapETagSeal { return &v.QuestionMapSeal }

var ServerReadEventsForTest = (*server).ReadEvents

var ServerReadPressTimeForTest = func(s *server, arg0 context.Context, arg1 time.Time) (*conversations.PressTime, bool) {
	return (&conversations.Server{Server: s.Server}).ReadPressTime(arg0, arg1)
}

// CodesWithCasesForTest is each code that the document names for route, with those of its cases.
func CodesWithCasesForTest(route core.ApiRoute) []apicode.Code { return codesOf(route, operationCodes) }

// SharedLayerCodesForTest is each code that a layer before route's handler refuses with. The form of the
// answer there can send the partner of one in its place (apirefusal.CodeIn).
func SharedLayerCodesForTest(route core.ApiRoute) []apicode.Code {
	return layerCodes(mountedPolicy(route), routeFactsOf(route))
}

var ServerReadV2BodyForTest = func(s *server, decoder *usecases.V2Decoder, handler apihttp.HandlerFunc) apihttp.HandlerFunc {
	return usecases.Of(s.Server).ReadV2Body(decoder, handler)
}

var ServerReadV2QueryForTest = func(s *server, decoder *usecases.V2Decoder, handler apihttp.HandlerFunc) apihttp.HandlerFunc {
	return usecases.Of(s.Server).ReadV2Query(decoder, handler)
}

var ServerRenewRequestKeyForTest = func(s *server, claim apicore.RequestKeyClaim) bool {
	return requestkit.Of(s.Server).RenewRequestKey(claim)
}

var ServerRenewRequestKeyLeaseForTest = func(s *server, run apicontext.Context, claim apicore.RequestKeyClaim) func() {
	return requestkit.Of(s.Server).RenewRequestKeyLease(run, claim)
}

var ServerReportsContextEndForTest = func(s *server, handler apihttp.HandlerFunc) apihttp.HandlerFunc {
	return requestkit.Of(s.Server).ReportsContextEnd(handler)
}

func ServerRouteStatusBeforeSummariesForTest(v *server) *func() {
	return &v.Hooks.RouteStatusBeforeSummaries
}

var ServerRunSubscriptionForTest = func(s *server, arg0 context.Context, arg1 *duty.Work, arg2 func(ctx context.Context)) *apiaccess.RunningSubscription {
	return (&apiaccess.Server{Server: s.Server}).RunSubscription(arg0, arg1, arg2)
}

var ServerServeLiveSocketForTest = func(s *server, arg0 apihttp.ResponseWriter, arg1 *apihttp.Request) {
	(&apiaccess.Server{Server: s.Server}).ServeLiveSocket(arg0, arg1)
}

var ServerServedOpenAPIRoutesForTest = (*server).servedOpenAPIRoutes

var ServerStartBoundedCheckForTest = func(s *server, r *apihttp.Request, check func(*apihttp.Request) error) <-chan error {
	return usecases.Of(s.Server).StartBoundedCheck(r, check)
}

var ServerThroughLayersForTest = (*server).throughLayers

var ServerTimeGitHubSnippetWaitForTest = func(s *server, arg0 string) func() {
	return (&github.Server{Server: s.Server}).TimeGitHubSnippetWait(arg0)
}

func ServerUndecidableWritesFuncForTest(v *server) func(routes []core.ApiRoute) []string {
	return usecases.Of(v.Server).UndecidableWrites
}

var ServerViewerAtForTest = (*server).ViewerAt

func ServerWhoamiFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) {
	return (&apiaccess.Server{Server: v.Server}).Whoami
}

func ServerWriteConflictsForTest(v *server) **metrics.Counter { return &v.WriteConflicts }

var ServerWithinGoingRunForTest = func(s *server, handler apihttp.HandlerFunc, keyed bool) apihttp.HandlerFunc {
	return apigoing.Of(s.Server).WithinGoingRun(handler, keyed, nil)
}

var ServerWriteRefreshedForTest = (*server).WriteRefreshed

const SocketsGaugeForTest = socketsGauge

var StartTestHookFanoutForTest = startTestHookFanout

var UndecidedIDRoutesForTest = undecidedIDRoutes

var WithinHandlerScopeForTest = withinHandlerScope

var ServerFenceDaemonWritesForTest = func(s *server, route apicore.ApiRoute, handler apihttp.HandlerFunc) apihttp.HandlerFunc {
	return apilegion2.Of(s.Server).FenceDaemonWrites(route, handler)
}

var (
	UnstatedKeptAnswersForTest   = unstatedKeptAnswers
	RecoveredNamingWritesForTest = recoveredNamingWrites
)
