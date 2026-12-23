package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type serverGoingState struct {
	goingCancels sync.Map // request ID to context.CancelCauseFunc
	shortCards   shortCardQueue
}

// goingCancellation is what the cancel route answers: the run and when it was cancelled, the
// first cancel's moment for a run cancelled before.
type goingCancellation struct {
	ID          string    `json:"id"`
	CancelledAt time.Time `json:"cancelled_at"`
}

// goingCancelInput is the cancel route's optional body: why its author stops the run, which
// names the ending the run stores (goingCancelEndings). No body, {} and an empty reason are the
// person's stop.
type goingCancelInput struct {
	Reason string `json:"reason,omitempty" enum:",stopped,superseded"`
}

// The reasons a cancel names, and the ending each stores: the person stopped the answer
// (ANSWER_STOPPED), the default, or asked a newer question, which the bar cancels the older run
// for on the keystroke before that question's POST (ANSWER_SUPERSEDED).
const (
	goingCancelStopped    = "stopped"
	goingCancelSuperseded = "superseded"
)

// goingCancelEndings is the ending each reason a cancel may name stores, the empty reason being
// the person's stop.
var goingCancelEndings = map[string]string{
	"":                    going.AnswerStopped,
	goingCancelStopped:    going.AnswerStopped,
	goingCancelSuperseded: going.AnswerSuperseded,
}

// cancelGoingRequest ends an answer without allowing another frame to be stored.
func (s *server) cancelGoingRequest(w http.ResponseWriter, r *http.Request) {
	input := v2Body[goingCancelInput](r)
	ending, known := goingCancelEndings[input.Reason]
	if !known {
		writeError(w, r, apicode.InvalidBody, fmt.Sprintf("reason %q is no reason of a cancel: %s (the person stopped the answer, the reason of a cancel that names none) or %s (the person asked a newer question)",
			input.Reason, goingCancelStopped, goingCancelSuperseded))
		return
	}
	request, ok := s.readCallersGoingRequest(w, r)
	if !ok {
		return
	}
	cancelled, err := s.cancelGoingRun(r.Context(), request.ID, ending)
	if errors.Is(err, pgx.ErrNoRows) {
		// The sweep deleted the run between the read and the cancel: there is nothing left to
		// stop, and nothing of it to read.
		writeGoingRequestNotFound(w, r)
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if cancel, running := s.goingCancels.Load(request.ID); running {
		cancel.(context.CancelCauseFunc)(going.Stop{Code: ending})
	}
	WriteJSON(w, http.StatusOK, goingCancellation{ID: request.ID, CancelledAt: cancelled})
}

func (s *server) cancelGoingRun(ctx context.Context, requestID, code string) (time.Time, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return time.Time{}, err
	}
	defer tx.Rollback(ctx)
	if _, err := endGoingRun(ctx, tx, requestID, going.Fault(code)); err != nil {
		return time.Time{}, err
	}
	var cancelled time.Time
	if err := tx.QueryRow(ctx, `
		update going_requests set cancelled_at = coalesce(cancelled_at, now())
		where id = $1::uuid
		returning cancelled_at
	`, requestID).Scan(&cancelled); err != nil {
		return time.Time{}, err
	}
	return cancelled, tx.Commit(ctx)
}
