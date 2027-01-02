package going

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type goingCancellation struct {
	ID          string    `json:"id"`
	CancelledAt time.Time `json:"cancelled_at"`
}

type goingCancelInput struct {
	Reason string `json:"reason,omitempty" enum:",stopped,superseded"`
}

const (
	goingCancelStopped    = "stopped"
	goingCancelSuperseded = "superseded"
)

var goingCancelEndings = map[string]string{
	"":                    going.AnswerStopped,
	goingCancelStopped:    going.AnswerStopped,
	goingCancelSuperseded: going.AnswerSuperseded,
}

func (s *Server) cancelGoingRequest(w http.ResponseWriter, r *http.Request) {
	input := core.V2Body[goingCancelInput](r)
	ending, known := goingCancelEndings[input.Reason]
	if !known {
		core.WriteError(w, r, apicode.InvalidBody, fmt.Sprintf("reason %q is no reason of a cancel: %s (the person stopped the answer, the reason of a cancel that names none) or %s (the person asked a newer question)",
			input.Reason, goingCancelStopped, goingCancelSuperseded))
		return
	}
	request, _, ok := s.readCallersGoingRequest(w, r)
	if !ok {
		return
	}
	cancelled, err := s.cancelGoingRun(r.Context(), request.ID, ending, func(tx pgx.Tx, cancelled goingCancellation) error {
		return core.HandOver(w, r, tx, core.WriteAnswer{Status: http.StatusOK, Body: cancelled})
	})
	if errors.Is(err, pgx.ErrNoRows) {
		WriteGoingRequestNotFound(w, r)
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, cancelled)
}

func (s *Server) cancelGoingRun(
	ctx context.Context, requestID, code string, last func(pgx.Tx, goingCancellation) error,
) (goingCancellation, error) {
	tx, err := s.Begin(ctx)
	if err != nil {
		return goingCancellation{}, err
	}
	defer tx.Rollback(ctx)
	if _, err := endGoingRun(ctx, tx, requestID, going.Fault(code)); err != nil {
		return goingCancellation{}, err
	}
	cancelled := goingCancellation{ID: requestID}
	if err := tx.QueryRow(ctx, `
		update going_requests set cancelled_at = coalesce(cancelled_at, now())
		where id = $1::uuid
		returning cancelled_at
	`, requestID).Scan(&cancelled.CancelledAt); err != nil {
		return goingCancellation{}, err
	}
	if err := last(tx, cancelled); err != nil {
		return goingCancellation{}, err
	}
	return cancelled, tx.Commit(ctx)
}
