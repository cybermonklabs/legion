package accesslog

import (
	"context"
	"errors"
	"net/http"
	"time"
)

// ErrReadDeadline is the cause with which the answer boundary ends a GET's or HEAD's request
// context when the read's bound passes before its answer's header goes to net/http. The row of
// such a request names cut=read_deadline and never StatusClientClosed.
var ErrReadDeadline = errors.New("the read ran past its bound")

// EndedByReadDeadline reports whether the read deadline ended a request's context (ErrReadDeadline).
// The client of such a request gets the boundary's 503, whatever the handler writes.
func EndedByReadDeadline(ctx context.Context) bool {
	return errors.Is(context.Cause(ctx), ErrReadDeadline)
}

// Outcome is how an answer under the answer boundary ended, as its request's row reads it. Each
// outcome outranks the ones declared before it (Record).
type Outcome uint8

const (
	// Answered is an answer that ended without a fault.
	Answered Outcome = iota
	// Aborted is a plain abort, by http.ErrAbortHandler or a failed write: the row keeps the
	// status sent and reads aborted=true.
	Aborted
	// ClientClosed is a request its client closed (MarkClosedByClient, MarkClientEnded): the row
	// reads StatusClientClosed and no aborted.
	ClientClosed
	// ReadDeadline is a read that the read deadline ended before its header, answered with the
	// boundary's 503: the row reads cut=read_deadline in place of a past-time read's source, and
	// no aborted.
	ReadDeadline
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
// Refusal is the code of a refusal that the boundary sent in the answer's place, which the row
// names over one that the handler noted (NoteRefusal).
type AnswerObservation struct {
	Status      int
	Route       string
	Whole       bool
	Outcome     Outcome
	FixedBody   int64
	Refusal     string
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

type boundary interface {
	AnswerObservation() *AnswerObservation
	BeginLastFlush()
}

func boundaryOf(w http.ResponseWriter) boundary {
	for w != nil {
		if answer, ok := w.(boundary); ok {
			return answer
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
