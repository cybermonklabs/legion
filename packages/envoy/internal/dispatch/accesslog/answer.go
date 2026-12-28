package accesslog

import (
	"net/http"
	"time"
)

// Outcome is how an answer under the answer boundary ended, as its request's row reads it. Each
// outcome outranks the ones declared before it (Record).
type Outcome uint8

const (
	// Answered is an answer that ended without a fault.
	Answered Outcome = iota
	// Aborted is a plain abort, by http.ErrAbortHandler or a failed write: the row keeps the
	// status sent and reads aborted=true.
	Aborted
	// ClientClosed is a request its client closed (MarkClosedByClient): the row reads
	// StatusClientClosed and no aborted.
	ClientClosed
	// PanicAborted is an unexpected panic after commitment, whose connection the boundary
	// aborts: the row keeps the status sent and reads aborted=true.
	PanicAborted
	// DeadlineCut is a write-deadline cut: the row keeps the status sent and reads
	// cut=write_deadline and aborted=true.
	DeadlineCut
	// Panic500 is an unexpected panic before commitment, answered with the fixed 500: the row
	// reads status=500 and aborted=true.
	Panic500
)

// AnswerObservation holds the transport outcome before the request's existing row is written.
type AnswerObservation struct {
	Status  int
	Route   string
	Whole   bool
	Outcome Outcome
	// FixedBody is the length of the fixed body that the boundary sent in place of the handler's
	// unsent answer, which the row counts in place of the bytes the handler wrote; zero where it
	// sent none.
	FixedBody   int64
	CommittedAt time.Time
	ReturnedAt  time.Time
	complete    *answerLine
}

// Record sets the answer's outcome to outcome where outcome outranks the one it holds.
func (a *AnswerObservation) Record(outcome Outcome) {
	a.Outcome = max(a.Outcome, outcome)
}

func (a *AnswerObservation) outranksClientClose() bool {
	return a != nil && a.Outcome > ClientClosed
}

type answerLine struct {
	recorder *recorder
	request  *http.Request
	address  string
	elapsed  time.Duration
	returned time.Time
	aborted  bool
	shares   *Shares
}

func observeAnswer(w http.ResponseWriter) *AnswerObservation {
	for w != nil {
		if answer, ok := w.(interface{ AnswerObservation() *AnswerObservation }); ok {
			return answer.AnswerObservation()
		}
		layer, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return nil
		}
		w = layer.Unwrap()
	}
	return nil
}

// Complete writes the existing access-log row after recovery and final transport flushing.
func (a *AnswerObservation) Complete() {
	if line := a.complete; line != nil {
		a.complete = nil
		line.recorder.write(line.request, line.address, line.elapsed, line.returned, line.aborted, line.shares)
	}
}
