package accesslog

import (
	"net/http"
	"time"
)

// AnswerObservation holds the transport outcome before the request's existing row is written.
type AnswerObservation struct {
	Status        int
	Route         string
	Whole         bool
	Aborted       bool
	WriteDeadline bool
	// Panicked marks an unexpected handler panic that the boundary recovered. Like a write-deadline
	// cut, it outranks a client-close mark: the row keeps the status sent and reads aborted=true.
	Panicked bool
	// FixedBody is the length of the fixed body that the boundary sent in place of the handler's
	// unsent answer, which the row counts in place of the bytes the handler wrote; zero where it
	// sent none.
	FixedBody   int64
	CommittedAt time.Time
	ReturnedAt  time.Time
	complete    *answerLine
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
