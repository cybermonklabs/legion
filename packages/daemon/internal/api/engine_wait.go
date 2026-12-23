package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (s *server) waitForEngineEvents(w http.ResponseWriter, r *http.Request, held supervise.Claim, req WaitRequest, wakeAt time.Time) {
	text := strings.TrimSpace(req.WaitingOn)
	if text == "" {
		s.refuseWait(w, r, held.Token, http.StatusBadRequest, "WAIT_TEXT_REQUIRED", "waitingOn must say what you wait for; nothing was recorded")
		return
	}
	at := s.now().UTC().Truncate(time.Microsecond)
	wakeAt = wakeAt.UTC().Truncate(time.Microsecond)
	if wakeAt.Sub(at) > record.MaxWaitAhead {
		s.refuseWait(w, r, held.Token, http.StatusBadRequest, "WAIT_TOO_FAR", "wakeAt must be at most 24 hours after the declaration; nothing was recorded")
		return
	}
	if s.engineProjectionReady != nil && !s.engineProjectionReady() {
		s.refuseWait(w, r, held.Token, http.StatusServiceUnavailable, "ENGINE_SNAPSHOT_UNAVAILABLE", "the Dispatch engine snapshot is not ready; nothing was recorded")
		return
	}
	id := req.WaitID
	if id == "" {
		id = uuid.NewString()
	}
	declared := record.EngineWait{ID: id, Issue: held.Issue, SessionID: held.Session,
		WaitingOn: text, EndsOn: req.EndsOn, Deadline: wakeAt, DeclaredAt: at}
	var stored record.EngineWait
	var accepted bool
	err := store.Transact(r.Context(), s.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		stored, accepted, err = record.DeclareEngineWait(ctx, tx, s.records, string(held.Token), declared)
		return err
	})
	if err != nil {
		s.logRequestFailure(r, err, "api: a wait request failed", "route", r.URL.Path, "claim", held.Token, "code", "FACT_APPLY_FAILED")
		s.writeFailure(w, r, http.StatusInternalServerError, "FACT_APPLY_FAILED", "could not apply the wait")
		return
	}
	if !accepted {
		s.refuseWait(w, r, held.Token, http.StatusConflict, "WAIT_NOT_OPEN_PHASE", "the claim has no attempt in the current run; nothing was recorded")
		return
	}
	if s.engineWaitChanged != nil {
		s.engineWaitChanged()
	}
	s.writeAnswer(w, r, AnswerWait, http.StatusOK, WaitResponse{Wait: &WaitView{
		ID: stored.ID, Issue: stored.Issue, Claim: held.Token, WaitingOn: stored.WaitingOn,
		WakeAt: stored.Deadline, DeclaredAt: stored.DeclaredAt,
	}})
}
