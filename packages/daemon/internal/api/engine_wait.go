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
	for _, predicate := range req.EndsOn {
		if !validEngineWaitPredicate(predicate) {
			s.refuseWait(w, r, held.Token, http.StatusBadRequest, "WAIT_PREDICATE_INVALID",
				"a session fact predicate needs a request_id UUID and a valid state, not id; other predicates use id")
			return
		}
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
		stored, accepted, err = record.DeclareEngineWait(ctx, tx, string(held.Token), declared)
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

func validEngineWaitPredicate(predicate record.WaitPredicate) bool {
	if predicate.Type != "session.fact_recorded" {
		return predicate.RequestID == "" && predicate.State == ""
	}
	if predicate.ID != "" || len(predicate.RequestID) != 36 || uuid.Validate(predicate.RequestID) != nil {
		return false
	}
	switch predicate.State {
	case record.SessionStarting, record.SessionRunning, record.SessionWaiting,
		record.SessionFailed, record.SessionEnded, "exhausted":
		return true
	default:
		return false
	}
}
