//go:build testhooks

package requestkit

import (
	"context"

	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func AnswerHoldingsIdsForTest(v *answerHoldings) []string { return v.ids }

var AnswerHoldingsOfForTest = answerHoldingsOf

func AnswerHoldingsVersionDocumentsForTest(v *answerHoldings) []string { return v.versionDocuments }

func AnswerHoldingsVersionNumbersForTest(v *answerHoldings) []int64 { return v.versionNumbers }

var AtCallStepForTest = AtCallStep

type BodyKindForTest = BodyKind

var CliBindingStepsForTest = CliBindingSteps

var CommandCallOfForTest = commandCallOf

var CommandCallTextForTest = (*CommandCall).text

var CompressAnswersForTest = CompressAnswers

type CompressingWriterForTest = compressingWriter

var DeniedStepForTest = DeniedStep

var DispatchLinkForTest = dispatchLink

type DrainedBodyFieldsForTest struct {
	Ended bool
}

type DrainingWriterFieldsForTest struct {
	ResponseWriter http.ResponseWriter
	Body           *drainedBody
}

const GapRouteNotChosenForTest = gapRouteNotChosen

func HandlerRefusalMessageForTest(v *HandlerRefusal) string { return v.Message }

func InvocationRefusalWriterBodyForTest(v *InvocationRefusalWriter) []byte { return v.Body }

type InvocationRefusalWriterForTest = InvocationRefusalWriter

func InvocationRefusalWriterHoldingForTest(v *InvocationRefusalWriter) bool { return v.Holding }

const InvocationStateAnsweredForTest = invocationStateAnswered

const InvocationStateCommittedForTest = invocationStateCommitted

const InvocationStateInFlightForTest = invocationStateInFlight

const InvocationStateRecoveredForTest = invocationStateRecovered

func LayerJudgementAtCallForTest(v *LayerJudgement) *core.RuleAtCall { return v.AtCall }

func LayerJudgementMarkedForTest(v *LayerJudgement) context.Context { return v.Marked }

func LayerJudgementUnreadInHandlerForTest(v *LayerJudgement) bool { return v.UnreadInHandler }

func LayerJudgementUnreadableForTest(v *LayerJudgement) bool { return v.Unreadable }

var LiveSocketPathForTest = LiveSocketPath

func NewDrainedBodyForTest(f DrainedBodyFieldsForTest) *drainedBody {
	return &drainedBody{ended: f.Ended}
}

func NewDrainingWriterForTest(f DrainingWriterFieldsForTest) *drainingWriter {
	return &drainingWriter{ResponseWriter: f.ResponseWriter, body: f.Body}
}

func NewSuccessorWriterForTest(f SuccessorWriterFieldsForTest) *successorWriter {
	return &successorWriter{ResponseWriter: f.ResponseWriter, linked: f.Linked}
}

var PathObjectOfForTest = PathObjectOf

func PlannedStepValuesForTest(v *PlannedStep) core.StepPath { return v.Values }

func QueryKeyUnknownErrorDeclaredForTest(v *QueryKeyUnknownError) []string { return v.Declared }

type QueryKeyUnknownErrorForTest = QueryKeyUnknownError

func QueryKeyUnknownErrorKeyForTest(v *QueryKeyUnknownError) string { return v.Key }

const ReasonInputRefusedForTest = ReasonInputRefused

const ReasonTargetNotReadableForTest = ReasonTargetNotReadable

type RequestPartForTest = requestPart

var RouteFromPolicyForTest = routeFromPolicy

type SuccessorWriterFieldsForTest struct {
	ResponseWriter http.ResponseWriter
	Linked         bool
}

type TaggingWriterForTest = taggingWriter

type TypedWriterForTest = typedWriter

var UnreadableTargetStepForTest = UnreadableTargetStep

const VerdictAllowedForTest = VerdictAllowed

const VerdictAtCallForTest = verdictAtCall

const VerdictDeniedForTest = VerdictDenied
