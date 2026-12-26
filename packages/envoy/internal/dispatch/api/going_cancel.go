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
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type serverGoingState struct {
	shortCardSlotsOnce sync.Once
	shortCardSlots     chan struct{}
}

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

func (s *server) cancelGoingRequest(w http.ResponseWriter, r *http.Request) {
	input := v2Body[goingCancelInput](r)
	ending, known := goingCancelEndings[input.Reason]
	if !known {
		writeError(w, r, apicode.InvalidBody, fmt.Sprintf("reason %q is no reason of a cancel: %s (the person stopped the answer, the reason of a cancel that names none) or %s (the person asked a newer question)",
			input.Reason, goingCancelStopped, goingCancelSuperseded))
		return
	}
	request, _, ok := s.readCallersGoingRequest(w, r)
	if !ok {
		return
	}
	cancelled, err := s.cancelGoingRun(r.Context(), request.ID, ending)
	if errors.Is(err, pgx.ErrNoRows) {
		writeGoingRequestNotFound(w, r)
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, goingCancellation{ID: request.ID, CancelledAt: cancelled})
}

func (s *server) cancelGoingRun(ctx context.Context, requestID, code string) (time.Time, error) {
	pool, err := s.readyPool()
	if err != nil {
		return time.Time{}, err
	}
	event := going.Fault(code)
	for range goingTerminalWrites {
		var cancelled time.Time
		_, err := appendGoingEvent(ctx, pool, requestID, event, goingFrameOptions{cancelledAt: &cancelled})
		if !errors.Is(err, errGoingFrameSequenceTaken) {
			return cancelled, err
		}
	}
	return time.Time{}, fmt.Errorf("end going run %s: %d writes each lost their sequence", requestID, goingTerminalWrites)
}

func queueGoingCancellation(batch *store.WriteBatch, requestID string, cancelledAt *time.Time) {
	batch.Queue("", `
		update going_requests set cancelled_at = coalesce(cancelled_at, now())
		where id = $1::uuid
		returning cancelled_at
	`, requestID).QueryRow(func(row pgx.Row) error {
		return row.Scan(cancelledAt)
	})
}
