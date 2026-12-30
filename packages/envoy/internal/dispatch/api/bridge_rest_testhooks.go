//go:build testhooks

package api

import (
	"context"
	apiMoveContext "context"
	"encoding/json"
	apiMoveHttp "net/http"
	apiMoveTime "time"

	"net/http"

	apiMovePgx "github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveCore "github.com/sjawhar/envoy/internal/dispatch/api/core"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func AnswerHoldingsIdsForTest(v *answerHoldings) []string { return v.ids }

var AnswerHoldingsOfForTest = answerHoldingsOf

func AnswerHoldingsVersionDocumentsForTest(v *answerHoldings) []string { return v.versionDocuments }

func AnswerHoldingsVersionNumbersForTest(v *answerHoldings) []int64 { return v.versionNumbers }

var AskThreadPageQueryOpenForTest = askThreadPageQueryOpen

var AtCallStepForTest = atCallStep

var BeginSuggestionPageForTest = beginSuggestionPage

type BodyKindForTest = bodyKind

var CliBindingStepsForTest = cliBindingSteps

var CommandCallOfForTest = commandCallOf

var CommandCallTextForTest = (*commandCall).text

var CompressAnswersForTest = compressAnswers

type CompressingWriterForTest = compressingWriter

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

const EverySuggestionForTest = everySuggestion

const GapRouteNotChosenForTest = gapRouteNotChosen

func HandlerRefusalMessageForTest(v *handlerRefusal) string { return v.message }

func LayerJudgementAtCallForTest(v *layerJudgement) *core.RuleAtCall { return v.atCall }

func LayerJudgementMarkedForTest(v *layerJudgement) context.Context { return v.marked }

func LayerJudgementUnreadInHandlerForTest(v *layerJudgement) bool { return v.unreadInHandler }

func LayerJudgementUnreadableForTest(v *layerJudgement) bool { return v.unreadable }

var LiveSocketPathForTest = liveSocketPath

func NewDrainedBodyForTest(f DrainedBodyFieldsForTest) *drainedBody {
	return &drainedBody{ended: f.Ended}
}

func NewDrainingWriterForTest(f DrainingWriterFieldsForTest) *drainingWriter {
	return &drainingWriter{ResponseWriter: f.ResponseWriter, body: f.Body}
}

func NewSuccessorWriterForTest(f SuccessorWriterFieldsForTest) *successorWriter {
	return &successorWriter{ResponseWriter: f.ResponseWriter, linked: f.Linked}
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

var ServerCallerPrincipalForTest = func(apiMoveServer *server, arg0 *apiMoveHttp.Request) (string, error) {
	return (&conversations.Server{Server: apiMoveServer.Server}).CallerPrincipal(arg0)
}

func ServerCallerProjectFuncForTest(v *server) func(r *http.Request) (string, bool, error) {
	return v.CallerProject
}

func ServerCallerSessionFuncForTest(v *server) func(r *http.Request) (string, bool, error) {
	return v.CallerSession
}

var ServerClaimSideQuestionForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 string) (graph.SideQuestionClaim, error) {
	return (&graph.Server{Server: apiMoveServer.Server}).ClaimSideQuestion(arg0, arg1)
}

var ServerGateApproveOnlyAskAnswerForTest = (*server).gateApproveOnlyAskAnswer

var ServerGateApproveOnlyStatesForTest = (*server).gateApproveOnlyStates

var ServerGateCredentialCreationStatesForTest = (*server).gateCredentialCreationStates

var ServerGateDelegatedWriteForTest = (*server).gateDelegatedWrite

var ServerGoingGrantOfForTest = (*server).GoingGrantOf

var ServerHoldToSightClassForTest = func(apiMoveServer *server, arg0 apiMoveCore.ApiRoute, arg1 apiMoveHttp.HandlerFunc) apiMoveHttp.HandlerFunc {
	return (&apiaccess.Server{Server: apiMoveServer.Server}).HoldToSightClass(arg0, arg1)
}

var ServerHoldToSightForTest = func(apiMoveServer *server, arg0 apiMoveCore.ApiRoute, arg1 apiMoveHttp.HandlerFunc) apiMoveHttp.HandlerFunc {
	return (&apiaccess.Server{Server: apiMoveServer.Server}).HoldToSight(arg0, arg1)
}

var ServerIssueEventBasisForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 string, arg2 []any) (issues.EventFeedBasis, error) {
	return (&issues.Server{Server: apiMoveServer.Server}).IssueEventBasis(arg0, arg1, arg2)
}

var ServerJudgeSightForTest = (*server).judgeSight

var ServerKeyLeaseForTest = (*server).keyLease

var ServerModelAidRecordForTest = (*server).ModelAidRecord

var ServerPutAskSnoozeForTest = func(apiMoveServer *server, arg0 apiMoveHttp.ResponseWriter, arg1 *apiMoveHttp.Request) {
	(&apiaccess.Server{Server: apiMoveServer.Server}).PutAskSnooze(arg0, arg1)
}

var ServerQueueForUnknownSessionForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 model.Message, arg2 conversations.PendingMessageDelivery, arg3 string, arg4 contracts.ExpectsReply, arg5 string) (conversations.SendOutcome, error) {
	return (&conversations.Server{Server: apiMoveServer.Server}).QueueForUnknownSession(arg0, arg1, arg2, arg3, arg4, arg5)
}

var ServerReadIssuePartsForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 model.Actor, arg2 string, arg3 issues.IssueReadParts) (issues.IssueRead, error) {
	return (&issues.Server{Server: apiMoveServer.Server}).ReadIssueParts(arg0, arg1, arg2, arg3)
}

var ServerRefuseKeyedForTest = (*server).RefuseKeyed

var ServerRefuseOwnerlessCommentAfterDecoderForTest = (*server).refuseOwnerlessCommentAfterDecoder

var ServerRefusePersonPodDecisionForTest = (*server).refusePersonPodDecision

var ServerRefuseStatusChangeKeyForTest = func(apiMoveServer *server, arg0 apiMoveHttp.ResponseWriter, arg1 *apiMoveHttp.Request, arg2 error, arg3 json.RawMessage) {
	(&issues.Server{Server: apiMoveServer.Server}).RefuseStatusChangeKey(arg0, arg1, arg2, arg3)
}

var ServerRefusesSessionOtherThanProvedForTest = (*server).refusesSessionOtherThanProved

var ServerResolverOfForTest = (*server).resolverOf

var ServerResumeDefinitionForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 string, arg2 string) error {
	return (&graph.Server{Server: apiMoveServer.Server}).ResumeDefinition(arg0, arg1, arg2)
}

var ServerResumeSideQuestionForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 string) error {
	return (&graph.Server{Server: apiMoveServer.Server}).ResumeSideQuestion(arg0, arg1)
}

var ServerSecondProjectResolverForForTest = (*server).secondProjectResolverFor

var ServerSettleLapsedSideQuestionsForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context) error {
	return (&graph.Server{Server: apiMoveServer.Server}).SettleLapsedSideQuestions(arg0)
}

var ServerSettleSideQuestionForTest = func(apiMoveServer *server, arg0 graph.SideQuestionClaim, arg1 bool) error {
	return (&graph.Server{Server: apiMoveServer.Server}).SettleSideQuestion(arg0, arg1)
}

func ServerSignInRequiredFuncForTest(v *server) func(r *http.Request) (string, bool, error) {
	return v.SignInRequired
}

var ServerStatusChangeKeyedRouteForTest = func(apiMoveServer *server) apiMoveCore.KeyedRoute {
	return (&issues.Server{Server: apiMoveServer.Server}).StatusChangeKeyedRoute()
}

var ServerWithDocumentWriterForTest = (*server).WithDocumentWriter

var ServerWithinProjectScopeForTest = (*server).withinProjectScope

var ServerWithinReviewLimitForTest = func(apiMoveServer *server, arg0 apiMoveContext.Context, arg1 apiMoveTime.Duration, arg2 func(apiMoveContext.Context) error) error {
	return (&apigoing.Server{Server: apiMoveServer.Server}).WithinReviewLimit(arg0, arg1, arg2)
}

var ServerWriteBrokerLookupErrorForTest = func(apiMoveServer *server, arg0 apiMoveHttp.ResponseWriter, arg1 *apiMoveHttp.Request, arg2 error) {
	(&apiaccess.Server{Server: apiMoveServer.Server}).WriteBrokerLookupError(arg0, arg1, arg2)
}

var ServerWriteRoundTripForTest = (*server).WriteRoundTrip

var ServerWriteStatusChangeRefusalForTest = func(apiMoveServer *server, arg0 apiMoveHttp.ResponseWriter, arg1 *apiMoveHttp.Request, arg2 error, arg3 []apiMoveCore.StatusChangeEntry) {
	(&issues.Server{Server: apiMoveServer.Server}).WriteStatusChangeRefusal(arg0, arg1, arg2, arg3)
}

var ServerWriteTextRefusalForTest = (*server).WriteTextRefusal

var ServerWriteV2DecodeErrorForTest = (*server).writeV2DecodeError

const SideQuestionPollForTest = sideQuestionPoll

type SuccessorWriterFieldsForTest struct {
	ResponseWriter http.ResponseWriter
	Linked         bool
}

const SuggestionPageStatementTimeoutForTest = suggestionPageStatementTimeout

var SuggestionRulesForTest = suggestionRules

type TaggingWriterForTest = taggingWriter

var TestHookRoutesForTest = testHookRoutes

type TypedWriterForTest = typedWriter

var UnreadableTargetStepForTest = unreadableTargetStep

var V2DecoderReadBodyForTest = (*v2Decoder).readBody

var ValidateCLIMetadataForTest = validateCLIMetadata

const VerdictAllowedForTest = verdictAllowed

const VerdictAtCallForTest = verdictAtCall

const VerdictDeniedForTest = verdictDenied

var CollectMyAnswersForTest = func(apiMoveServer *server, arg0 *apiMoveHttp.Request, arg1 apiMovePgx.Rows, arg2 int, arg3 int) (displaymodel.MyAnswersResponse, error) {
	return (&apiaccess.Server{Server: apiMoveServer.Server}).CollectMyAnswers(arg0, arg1, arg2, arg3)
}

type HistoryColumnsForTest struct {
	Project, Issue, ActRecorded, TokenName, At string
}

func MyAnswersHistoryWhereForTest(filters apiaccess.HistoryFilters, args *[]any, columns HistoryColumnsForTest) string {
	return filters.Where(args, apiaccess.HistoryColumns{
		Project: columns.Project, Issue: columns.Issue, ActRecorded: columns.ActRecorded,
		TokenName: columns.TokenName, At: columns.At,
	})
}
