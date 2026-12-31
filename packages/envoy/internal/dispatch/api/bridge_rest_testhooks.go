//go:build testhooks

package api

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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

func LayerJudgementAtCallForTest(v *layerJudgement) *core.RuleAtCall { return v.atCall }

func LayerJudgementMarkedForTest(v *layerJudgement) context.Context { return v.marked }

func LayerJudgementUnreadInHandlerForTest(v *layerJudgement) bool { return v.unreadInHandler }

func LayerJudgementUnreadableForTest(v *layerJudgement) bool { return v.unreadable }

var LiveSocketPathForTest = liveSocketPath

func NewAskKitForTest(f AskKitFieldsForTest) *core.AskKit {
	return &core.AskKit{Server: f.Server.Server}
}

func NewDrainedBodyForTest(f DrainedBodyFieldsForTest) *drainedBody {
	return &drainedBody{ended: f.Ended}
}

func NewDrainingWriterForTest(f DrainingWriterFieldsForTest) *drainingWriter {
	return &drainingWriter{ResponseWriter: f.ResponseWriter, body: f.Body}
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

type RequestPartForTest = requestPart

var RouteFromPolicyForTest = routeFromPolicy

func RouteLayerJudgeForTest(v *routeLayer) layerJudge { return v.judge }

func RouteLayerWrapForTest(v *routeLayer) func(*server, core.ApiRoute, http.HandlerFunc) http.HandlerFunc {
	return v.wrap
}

var ServerAsOfGateForTest = (*server).asOfGate

var ServerAskRewriteRefusalForTest = (*server).askRewriteRefusal

var ServerBearerSessionActorForTest = (*server).BearerSessionActor

var ServerCallerPrincipalForTest = func(s *server, arg0 *http.Request) (string, error) {
	return (&conversations.Server{Server: s.Server}).CallerPrincipal(arg0)
}

func ServerCallerProjectFuncForTest(v *server) func(r *http.Request) (string, bool, error) {
	return v.CallerProject
}

func ServerCallerSessionFuncForTest(v *server) func(r *http.Request) (string, bool, error) {
	return v.CallerSession
}

var ServerClaimSideQuestionForTest = (*server).ClaimSideQuestion

var ServerGateApproveOnlyAskAnswerForTest = (*server).gateApproveOnlyAskAnswer

var ServerGateApproveOnlyStatesForTest = (*server).gateApproveOnlyStates

var ServerGateCredentialCreationStatesForTest = (*server).gateCredentialCreationStates

var ServerGateDelegatedWriteForTest = (*server).gateDelegatedWrite

var ServerGoingGrantOfForTest = (*server).GoingGrantOf

func ServerGoingRunEventsForTest(v *server) *core.GoingRunEventSignal { return v.GoingRunEvents }

var ServerHoldToSightClassForTest = func(s *server, arg0 core.ApiRoute, arg1 http.HandlerFunc) http.HandlerFunc {
	return (&apiaccess.Server{Server: s.Server}).HoldToSightClass(arg0, arg1)
}

var ServerHoldToSightForTest = (*server).holdToSight

var ServerIssueEventBasisForTest = func(s *server, arg0 context.Context, arg1 string, arg2 []any) (apiissues.EventFeedBasis, error) {
	return (&apiissues.Server{Server: s.Server}).IssueEventBasis(arg0, arg1, arg2)
}

var ServerJudgeSightForTest = (*server).judgeSight

var ServerKeptRoleHolderForTest = func(s *server, arg0 context.Context, arg1 string) (conversations.KeptRoleReplier, error) {
	return (&conversations.Server{Server: s.Server}).KeptRoleHolder(arg0, arg1)
}

var ServerKeyLeaseForTest = (*server).keyLease

var ServerLateBodyAskForTest = (*server).lateBodyAsk

var ServerLookUpRoleHolderReplyForTest = func(s *server, arg0 context.Context, arg1 string, arg2 *string, arg3 model.Actor, arg4 string) (conversations.RoleHolderReply, error) {
	return (&conversations.Server{Server: s.Server}).LookUpRoleHolderReply(arg0, arg1, arg2, arg3, arg4)
}

var ServerModelAidRecordForTest = (*server).ModelAidRecord

var ServerQueueForUnknownSessionForTest = func(s *server, arg0 context.Context, arg1 model.Message, arg2 conversations.PendingMessageDelivery, arg3 string, arg4 contracts.ExpectsReply, arg5 string) (conversations.SendOutcome, error) {
	return (&conversations.Server{Server: s.Server}).QueueForUnknownSession(arg0, arg1, arg2, arg3, arg4, arg5)
}

var ServerReadIssuePartsForTest = func(s *server, arg0 context.Context, arg1 model.Actor, arg2 string, arg3 apiissues.IssueReadParts) (apiissues.IssueRead, error) {
	return (&apiissues.Server{Server: s.Server}).ReadIssueParts(arg0, arg1, arg2, arg3)
}

var ServerRefuseKeyedForTest = (*server).RefuseKeyed

var ServerRefuseOwnerlessCommentAfterDecoderForTest = (*server).refuseOwnerlessCommentAfterDecoder

var ServerRefuseStatusChangeKeyForTest = func(s *server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 error, arg3 json.RawMessage) {
	(&apiissues.Server{Server: s.Server}).RefuseStatusChangeKey(arg0, arg1, arg2, arg3)
}

var ServerRefusesSessionOtherThanProvedForTest = (*server).refusesSessionOtherThanProved

var ServerRequireCIAbsenceForTest = func(s *server, arg0 context.Context, arg1 apiissues.ResolvedCheck, arg2 core.CheckStateSubject) error {
	return (&apiissues.Server{Server: s.Server}).RequireCIAbsence(arg0, arg1, arg2)
}

var ServerResolveIDPrefixesForTest = (*server).resolveIDPrefixes

var ServerResolverOfForTest = (*server).resolverOf

var ServerResumeDefinitionForTest = (*server).ResumeDefinition

var ServerResumeSideQuestionForTest = (*server).ResumeSideQuestion

var ServerSecondProjectResolverForForTest = (*server).secondProjectResolverFor

var ServerSettleLapsedSideQuestionsForTest = func(s *server, arg0 context.Context) error {
	return (&graph.Server{Server: s.Server}).SettleLapsedSideQuestions(arg0)
}

var ServerSettleSideQuestionForTest = (*server).SettleSideQuestion

func ServerSignInRequiredFuncForTest(v *server) func(r *http.Request) (string, bool, error) {
	return v.SignInRequired
}

var ServerSocketCheckRefusalForTest = func(s *server, arg0 *http.Request, arg1 error) error {
	return (&apiaccess.Server{Server: s.Server}).SocketCheckRefusal(arg0, arg1)
}

var ServerStatusChangeKeyedRouteForTest = func(s *server) core.KeyedRoute {
	return (&apiissues.Server{Server: s.Server}).StatusChangeKeyedRoute()
}

func ServerTestHooksForTest(v *server) **core.TestHookFanout { return &v.Hooks.Fanout }

var ServerTrackWriteCredentialForTest = (*server).trackWriteCredential

var ServerVerifyRefusalForTest = (*server).VerifyRefusal

var ServerWithDocumentWriterForTest = (*server).WithDocumentWriter

var ServerWithResolvedCallerForTest = (*server).WithResolvedCaller

var ServerWithWriteCredentialCheckForTest = (*server).withWriteCredentialCheck

var ServerWithinProjectScopeForTest = (*server).withinProjectScope

var ServerWithinReviewLimitForTest = func(s *server, arg0 context.Context, arg1 time.Duration, arg2 func(context.Context) error) error {
	return (&apigoing.Server{Server: s.Server}).WithinReviewLimit(arg0, arg1, arg2)
}

var ServerWriteAuthenticationErrorForTest = (*server).WriteAuthenticationError

var ServerWriteBrokerLookupErrorForTest = func(s *server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 error) {
	(&apiaccess.Server{Server: s.Server}).WriteBrokerLookupError(arg0, arg1, arg2)
}

var ServerWriteRoundTripForTest = (*server).WriteRoundTrip

var ServerWriteStatusChangeRefusalForTest = func(s *server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 error, arg3 []core.StatusChangeEntry) {
	(&apiissues.Server{Server: s.Server}).WriteStatusChangeRefusal(arg0, arg1, arg2, arg3)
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

var TestHookRoutesForTest = testHookRoutes

type TypedWriterForTest = typedWriter

var UnreadableTargetStepForTest = unreadableTargetStep

var V2DecoderReadBodyForTest = (*v2Decoder).readBody

var V2DecoderReadJSONBytesForTest = (*v2Decoder).readJSONBytes

var ValidateCLIMetadataForTest = validateCLIMetadata

const VerdictAllowedForTest = verdictAllowed

const VerdictAtCallForTest = verdictAtCall

const VerdictDeniedForTest = verdictDenied
