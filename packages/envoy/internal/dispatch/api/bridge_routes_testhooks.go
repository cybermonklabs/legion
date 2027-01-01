//go:build testhooks

package api

import (
	"context"

	"io"
	"net/http"
	apiMoveHttp "net/http"

	"github.com/swaggest/openapi-go/openapi31"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/github"
	apilegion "github.com/sjawhar/envoy/internal/dispatch/api/legion"
)

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var ApproveOnlyRefusalForForTest = approveOnlyRefusalFor

const AsOfCallerV2RowForTest = asOfCallerV2Row

const AsOfMemberReadsRowForTest = asOfMemberReadsRow

const AsOfMemberReadsV2RowForTest = asOfMemberReadsV2Row

const AsOfUnsetForTest = asOfUnset

type BoundaryMaskFieldsForTest struct {
	Boundary []byte
	W        io.Writer
}

var BoundaryMaskFlushForTest = (*boundaryMask).flush

var CallerKindNameForTest = callerKindName

var CallerRuleAlternativeForTest = callerRuleAlternative

var CallerRuleRefusalsForTest = callerRuleRefusals

var ComposedRoutesForTest = composedRoutes

const DocumentOwnerNoneForTest = core.DocumentOwnerNone

const GitHubRequestsMetricForTest = gitHubRequestsMetric

const IncludedPageMaxForTest = core.IncludedPageMax

const KeyedLeaseRenewalForTest = keyedLeaseRenewal

type LayerJudgeForTest = layerJudge

var LegionPublisherRefusalForForTest = legionPublisherRefusalFor

var LinkSuccessorForTest = linkSuccessor

var MaskedBoundaryForTest = maskedBoundary

func NewBoundaryMaskForTest(f BoundaryMaskFieldsForTest) *boundaryMask {
	return &boundaryMask{boundary: f.Boundary, w: f.W}
}

var NewOpenAPIEmitterForTest = newOpenAPIEmitter

func NewRouteLayerForTest(f RouteLayerFieldsForTest) *routeLayer {
	return &routeLayer{applies: f.Applies, judge: f.Judge, wrap: f.Wrap}
}

type OpenAPIEmitterForTest = openAPIEmitter

var OpenAPIEmitterRecipientAnswerForTest = (*openAPIEmitter).recipientAnswer

func OpenAPIEmitterReflectorForTest(v *openAPIEmitter) *openapi31.Reflector { return v.reflector }

var OpenAPIEmitterSchemaForTest = (*openAPIEmitter).schema

var OpenAPIRoutesForTest = openAPIRoutes

var OpenAPITimestampForTest = openAPITimestamp

func PlanWritePolicyForTest(route core.ApiRoute, planWrites map[[2]string]bool) (policed, refusesChangedPlan bool) {
	base := routeRefusalPolicy(route)
	if base == nil {
		return false, false
	}
	return true, planWritePolicy(route, planWrites, base).HandlerCodes.Has(apicode.GoingPlanChanged)
}

var PreparedKeyedRequestCloseForTest = (*preparedKeyedRequest).close

var ProvesControllerSessionForTest = provesControllerSession

type RawFieldForTest = rawField

type RawFieldKeyOfForTest = rawFieldKeyOf

var RawFieldMatchForTest = rawFieldMatch

type ReadWritesForTest = core.ReadWrites

var RenderV2OpenAPIDocumentForTest = renderV2OpenAPIDocument

var ReportMisnamedAbsentForTest = reportMisnamedAbsent

var RouteIndexEntriesForTest = routeIndexEntries

type RouteIndexForTest = routeIndex

type RouteIndexPositionForTest = core.RouteIndexPosition

var RouteIndexV2EntriesForTest = routeIndexV2Entries

type RouteIndexV2ForTest = routeIndexV2

func RouteIndexV2PageForTest(v *routeIndexV2) core.Page[core.RouteIndexV2Entry] { return v.Page }

type RouteLayerFieldsForTest struct {
	Applies func(core.ApiRoute) bool
	Judge   layerJudge
	Wrap    func(*server, core.ApiRoute, http.HandlerFunc) http.HandlerFunc
}

type RouteLayerForTest = routeLayer

var RouteRefusalPolicyForTest = routeRefusalPolicy

var ServeAtCutForTest = serveAtCut

var ServerAdmittedCallerForTest = (*server).AdmittedCaller

func ServerAfterControllerAdmittedForTest(v *server) *func(ctx context.Context) {
	return &v.Hooks.AfterControllerAdmitted
}

var ServerClaimRequestKeyForTest = (*server).claimRequestKey

var ServerDeleteLegionSettingForTest = func(apiMoveServer *server, arg0 apiMoveHttp.ResponseWriter, arg1 *apiMoveHttp.Request) {
	(&apilegion.Server{Server: apiMoveServer.Server}).DeleteLegionSetting(arg0, arg1)
}

var ServerGateCallerRuleForTest = (*server).gateCallerRule

var ServerGateControllerRuleForTest = (*server).gateControllerRule

func ServerGetMeV2FuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) {
	return (&apiaccess.Server{Server: v.Server}).GetMeV2
}

var ServerGoingPlanBackendForTest = (*server).GoingPlanBackend

var ServerJudgeCallerRuleForTest = (*server).judgeCallerRule

var ServerJudgeCallerRuleLateForTest = (*server).judgeCallerRuleLate

var ServerJudgeCallerScopesForTest = (*server).judgeCallerScopes

var ServerJudgeRulesForTest = (*server).judgeRules

var ServerNameWriteRecipientsForTest = (*server).NameWriteRecipients

var ServerPrepareKeyedRequestForTest = (*server).prepareKeyedRequest

func ServerQuestionMapSealForTest(v *server) *core.QuestionMapETagSeal { return &v.QuestionMapSeal }

var ServerReadEventsForTest = (*server).ReadEvents

var ServerReadV2BodyForTest = (*server).readV2Body

var ServerRenewRequestKeyForTest = (*server).renewRequestKey

func ServerRouteStatusBeforeSummariesForTest(v *server) *func() {
	return &v.Hooks.RouteStatusBeforeSummaries
}

var ServerServedOpenAPIRoutesForTest = (*server).servedOpenAPIRoutes

var ServerThroughLayersForTest = (*server).throughLayers

var ServerTimeGitHubSnippetWaitForTest = func(apiMoveServer *server, arg0 string) func() {
	return (&github.Server{Server: apiMoveServer.Server}).TimeGitHubSnippetWait(arg0)
}

func ServerUndecidableWritesFuncForTest(v *server) func(routes []core.ApiRoute) []string {
	return v.undecidableWrites
}

var ServerViewerAtForTest = (*server).ViewerAt

func ServerWhoamiFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) {
	return (&apiaccess.Server{Server: v.Server}).Whoami
}

var ServerWithinGoingRunForTest = (*server).withinGoingRun

var ServerWriteRefreshedForTest = (*server).WriteRefreshed

var ShapelessRoutesForTest = shapelessRoutes

const SocketsGaugeForTest = socketsGauge

var StartTestHookFanoutForTest = startTestHookFanout

var SweepRequestInvocationsForTest = sweepRequestInvocations

var TakeFilePickerUploadForTest = takeFilePickerUpload

var TakeSuccessorValuesForTest = takeSuccessorValues

var UndecidedIDRoutesForTest = undecidedIDRoutes

var V2DecoderDecodeBodyForTest = (*v2Decoder).decodeBody

var WithinHandlerScopeForTest = withinHandlerScope

var ServerFenceDaemonWritesForTest = (*server).fenceDaemonWrites

var (
	UnstatedKeptAnswersForTest   = unstatedKeptAnswers
	RecoveredNamingWritesForTest = recoveredNamingWrites
)
