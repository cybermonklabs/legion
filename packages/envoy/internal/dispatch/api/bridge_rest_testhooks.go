//go:build testhooks

package api

import (
	"context"
	apiMoveContext "context"
	"encoding/json"
	"net/http"
	apiMoveHttp "net/http"
	apiMoveTime "time"

	"github.com/sjawhar/envoy/internal/contracts"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveCore "github.com/sjawhar/envoy/internal/dispatch/api/core"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	apiissues "github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

var BoundedTransactionForTest = core.BoundedTransaction

type CallerWriterForTest = callerWriter

var CliBindingStepsForTest = cliBindingSteps

var CommandCallOfForTest = commandCallOf

var CommandCallTextForTest = (*commandCall).text

var CompressAnswersForTest = compressAnswers

type CompressingWriterForTest = compressingWriter

var DecodeDelegatedBodyForTest = decodeDelegatedBody

const SignInCommitAgeForTest = signInCommitAge

var DeniedStepForTest = deniedStep

var DispatchLinkForTest = dispatchLink

type DrainedBodyFieldsForTest struct {
	Ended bool
}

type DrainingWriterFieldsForTest struct {
	ResponseWriter http.ResponseWriter
	Begun          bool
	Body           *drainedBody
}

var EncodeOpenAPISpecForTest = encodeOpenAPISpec

const GapRouteNotChosenForTest = gapRouteNotChosen

func HandlerRefusalMessageForTest(v *handlerRefusal) string { return v.message }

func InvocationRefusalWriterBodyForTest(v *invocationRefusalWriter) []byte { return v.body }

type InvocationRefusalWriterForTest = invocationRefusalWriter

func InvocationRefusalWriterHoldingForTest(v *invocationRefusalWriter) bool { return v.holding }

const InvocationStateAnsweredForTest = invocationStateAnswered

const InvocationStateCommittedForTest = invocationStateCommitted

const InvocationStateInFlightForTest = invocationStateInFlight

const InvocationStateRecoveredForTest = invocationStateRecovered

var LiveSocketPathForTest = liveSocketPath

func NewAskKitForTest(f AskKitFieldsForTest) *core.AskKit {
	return &core.AskKit{Server: f.Server.Server}
}

func NewDrainedBodyForTest(f DrainedBodyFieldsForTest) *drainedBody {
	return &drainedBody{ended: f.Ended}
}

func NewDrainingWriterForTest(f DrainingWriterFieldsForTest) *drainingWriter {
	return &drainingWriter{ResponseWriter: f.ResponseWriter, begun: f.Begun, body: f.Body}
}

func NewSuccessorWriterForTest(f SuccessorWriterFieldsForTest) *successorWriter {
	return &successorWriter{ResponseWriter: f.ResponseWriter, linked: f.Linked}
}

func NewTestHookFanoutForTest(f TestHookFanoutFieldsForTest) *core.TestHookFanout {
	return &core.TestHookFanout{Lifetime: f.Lifetime, Partial: f.Partial, Server: f.Server.Server, Waiting: f.Waiting}
}

var OpenAPIDocumentForForTest = openAPIDocumentFor

var PathObjectOfForTest = pathObjectOf

func PlannedStepValuesForTest(v *plannedStep) core.StepPath { return v.values }

func QueryKeyUnknownErrorDeclaredForTest(v *queryKeyUnknownError) []string { return v.declared }

type QueryKeyUnknownErrorForTest = queryKeyUnknownError

func QueryKeyUnknownErrorKeyForTest(v *queryKeyUnknownError) string { return v.key }

const ReasonInputRefusedForTest = reasonInputRefused

const ReasonTargetNotReadableForTest = reasonTargetNotReadable

type RequestPartForTest = core.RequestPart

func RouteLayerJudgeForTest(v *routeLayer) layerJudge { return v.judge }

func RouteLayerWrapForTest(v *routeLayer) func(*server, core.ApiRoute, http.HandlerFunc) http.HandlerFunc {
	return v.wrap
}

var ServerAdmitsDirectPostReadForTest = func(apiMoveServer *server, arg0 apiMoveHttp.ResponseWriter, arg1 *apiMoveHttp.Request) bool {
	return (&conversations.Server{Server: apiMoveServer.Server}).AdmitsDirectPostRead(arg0, arg1)
}

var ServerAsOfGateForTest = (*server).asOfGate

var ServerAskRewriteRefusalForTest = (*server).askRewriteRefusal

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

var ServerClaimSideQuestionForTest = (*server).ClaimSideQuestion

var ServerGateApproveOnlyAskAnswerForTest = (*server).gateApproveOnlyAskAnswer

var ServerGateApproveOnlyStatesForTest = (*server).gateApproveOnlyStates

var ServerGateCredentialCreationStatesForTest = (*server).gateCredentialCreationStates

var ServerGateDelegatedWriteForTest = (*server).gateDelegatedWrite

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

var ServerJudgeSightForTest = (*server).judgeSight

var ServerKeptRoleHolderForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 string) (conversations.KeptRoleReplier, error) {
	return (&conversations.Server{Server: apiMoveServer.Server}).KeptRoleHolder(arg0, arg1)
}

var ServerKeyLeaseForTest = (*server).keyLease

var ServerLateBodyAskForTest = (*server).lateBodyAsk

func ServerListAgentCommentsFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) {
	return (&conversations.Server{Server: v.Server}).ListAgentComments
}

func ServerListAgentMessagesFuncForTest(v *server) func(w http.ResponseWriter, r *http.Request) {
	return (&conversations.Server{Server: v.Server}).ListAgentMessages
}

var ServerLookUpRoleHolderReplyForTest = (*server).LookUpRoleHolderReply

var ServerModelAidRecordForTest = (*server).ModelAidRecord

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

var ServerRefusesSessionOtherThanProvedForTest = (*server).refusesSessionOtherThanProved

var ServerRequireCIAbsenceForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 apiissues.ResolvedCheck, arg2 apiMoveCore.CheckStateSubject) error {
	return (&apiissues.Server{Server: apiMoveServer.Server}).RequireCIAbsence(arg0, arg1, arg2)
}

var ServerResolveIDPrefixesForTest = (*server).resolveIDPrefixes

var ServerResolverOfForTest = (*server).resolverOf

var ServerResumeDefinitionForTest = (*server).ResumeDefinition

var ServerResumeSideQuestionForTest = (*server).ResumeSideQuestion

var ServerSecondProjectResolverForForTest = (*server).secondProjectResolverFor

var ServerSettleLapsedSideQuestionsForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context) error {
	return (&graph.Server{Server: apiMoveServer.Server}).SettleLapsedSideQuestions(arg0)
}

var ServerSettleSideQuestionForTest = (*server).SettleSideQuestion

func ServerSignInRequiredFuncForTest(v *server) func(r *http.Request) (string, bool, error) {
	return v.SignInRequired
}

var ServerSocketCheckRefusalForTest = func(apiMoveServer *server, arg0 *apiMoveHttp.Request, arg1 error) error {
	return (&apiaccess.Server{Server: apiMoveServer.Server}).SocketCheckRefusal(arg0, arg1)
}

var ServerStatusChangeKeyedRouteForTest = func(apiMoveServer *server) apiMoveCore.KeyedRoute {
	return (&apiissues.Server{Server: apiMoveServer.Server}).StatusChangeKeyedRoute()
}

func ServerTestHooksForTest(v *server) **core.TestHookFanout { return &v.Hooks.Fanout }

var ServerTrackWriteCredentialForTest = (*server).trackWriteCredential

var ServerVerifyRefusalForTest = (*server).VerifyRefusal

var ServerWithDocumentWriterForTest = (*server).WithDocumentWriter

var ServerWithResolvedCallerForTest = (*server).WithResolvedCaller

var ServerWithWriteCredentialCheckForTest = (*server).withWriteCredentialCheck

var ServerWithinProjectScopeForTest = (*server).withinProjectScope

var ServerWithinReviewLimitForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 apiMoveTime.Duration, arg2 func(apiMoveContext.Context) error) error {
	return (&apigoing.Server{Server: apiMoveServer.Server}).WithinReviewLimit(arg0, arg1, arg2)
}

var ServerWriteAuthenticationErrorForTest = (*server).WriteAuthenticationError

var ServerWriteBrokerLookupErrorForTest = func(apiMoveServer *server, arg0 apiMoveHttp.ResponseWriter, arg1 *apiMoveHttp.Request, arg2 error) {
	(&apiaccess.Server{Server: apiMoveServer.Server}).WriteBrokerLookupError(arg0, arg1, arg2)
}

var ServerWriteRoundTripForTest = (*server).WriteRoundTrip

var ServerWriteStatusChangeRefusalForTest = func(apiMoveServer *server, arg0 apiMoveHttp.ResponseWriter, arg1 *apiMoveHttp.Request, arg2 error, arg3 []apiMoveCore.StatusChangeEntry) {
	(&apiissues.Server{Server: apiMoveServer.Server}).WriteStatusChangeRefusal(arg0, arg1, arg2, arg3)
}

var ServerWriteTextRefusalForTest = (*server).WriteTextRefusal

var ServerWriteV2DecodeErrorForTest = (*server).writeV2DecodeError

const SideQuestionPollForTest = sideQuestionPoll

type SuccessorWriterFieldsForTest struct {
	ResponseWriter http.ResponseWriter
	Linked         bool
}

const SuggestionPageStatementTimeoutForTest = suggestionPageStatementTimeout

type TaggingWriterForTest = taggingWriter

type TestHookFanoutFieldsForTest struct {
	Lifetime context.Context
	Partial  map[string]*core.TestHookParts
	Server   *server
	Waiting  map[string]*core.TestHookWait
}

func TestHookRoutesForTest(s *server, hook core.RouteDecl) []core.ApiRoute {
	return testHookRoutes(hook, core.V1Route(s.Server, hook))
}

type TypedWriterForTest = typedWriter

var UnreadableTargetStepForTest = unreadableTargetStep

var V2DecoderReadBodyForTest = (*v2Decoder).readBody

var V2DecoderReadJSONBytesForTest = (*v2Decoder).readJSONBytes

var ValidateCLIMetadataForTest = validateCLIMetadata

const VerdictAllowedForTest = verdictAllowed

const VerdictAtCallForTest = verdictAtCall

const VerdictDeniedForTest = verdictDenied
