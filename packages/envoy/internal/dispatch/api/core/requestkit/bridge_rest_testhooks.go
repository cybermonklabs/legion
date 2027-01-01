//go:build testhooks

package requestkit

import (
	"context"

	"net/http"
)

// What the tests of rest alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func AnswerHoldingsIdsForTest(v *answerHoldings) []string { return v.ids }

var AnswerHoldingsOfForTest = answerHoldingsOf

func AnswerHoldingsVersionDocumentsForTest(v *answerHoldings) []string { return v.versionDocuments }

func AnswerHoldingsVersionNumbersForTest(v *answerHoldings) []int64 { return v.versionNumbers }

type BodyKindForTest = BodyKind

var CompressAnswersForTest = CompressAnswers

type CompressingWriterForTest = compressingWriter

type DrainedBodyFieldsForTest struct {
	Ended bool
}

type DrainingWriterFieldsForTest struct {
	ResponseWriter http.ResponseWriter
	Begun          bool
	Body           *drainedBody
}

func HandlerRefusalMessageForTest(v *HandlerRefusal) string { return v.Message }

func InvocationRefusalWriterBodyForTest(v *InvocationRefusalWriter) []byte { return v.Body }

type InvocationRefusalWriterForTest = InvocationRefusalWriter

func InvocationRefusalWriterHoldingForTest(v *InvocationRefusalWriter) bool { return v.Holding }

const InvocationStateAnsweredForTest = invocationStateAnswered

const InvocationStateCommittedForTest = invocationStateCommitted

const InvocationStateInFlightForTest = invocationStateInFlight

const InvocationStateRecoveredForTest = invocationStateRecovered

func LayerJudgementMarkedForTest(v *LayerJudgement) context.Context { return v.Marked }

func LayerJudgementUndecidedForTest(v *LayerJudgement) bool { return v.Undecided }

func NewDrainedBodyForTest(f DrainedBodyFieldsForTest) *drainedBody {
	return &drainedBody{ended: f.Ended}
}

func NewDrainingWriterForTest(f DrainingWriterFieldsForTest) *drainingWriter {
	return &drainingWriter{ResponseWriter: f.ResponseWriter, begun: f.Begun, body: f.Body}
}

func NewSuccessorWriterForTest(f SuccessorWriterFieldsForTest) *successorWriter {
	return &successorWriter{ResponseWriter: f.ResponseWriter, linked: f.Linked}
}

var PathObjectOfForTest = PathObjectOf

func QueryKeyUnknownErrorDeclaredForTest(v *QueryKeyUnknownError) []string { return v.Declared }

type QueryKeyUnknownErrorForTest = QueryKeyUnknownError

func QueryKeyUnknownErrorKeyForTest(v *QueryKeyUnknownError) string { return v.Key }

type SuccessorWriterFieldsForTest struct {
	ResponseWriter http.ResponseWriter
	Linked         bool
}

type TaggingWriterForTest = taggingWriter

type TypedWriterForTest = typedWriter
