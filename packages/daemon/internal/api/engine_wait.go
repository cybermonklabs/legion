package api

import (
	"context"
	"errors"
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
	id := req.WaitID
	if id == "" && req.EndsOn == nil {
		id = uuid.NewString()
	} else {
		if !s.waitFields(w, r, held.Token, field{"waitId", id}) {
			return
		}
		if len(req.EndsOn) == 0 {
			s.refuseBadBody(w, r, errors.New("endsOn must contain at least one predicate"))
			return
		}
		for _, predicate := range req.EndsOn {
			switch predicate.Type {
			case "work.obligation_opened":
			case "ask.answered", "issue.status_changed":
				if strings.TrimSpace(predicate.ID) == "" {
					s.refuseBadBody(w, r, errors.New("ask.answered and issue.status_changed predicates require an id"))
					return
				}
			default:
				s.refuseBadBody(w, r, errors.New("endsOn must name work.obligation_opened, ask.answered, or issue.status_changed predicates"))
				return
			}
		}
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
		message := "the claim has no attempt in the current run; nothing was recorded"
		if stored.ID != "" {
			message = "waitId is already taken; declare the wait with a new waitId"
		}
		s.refuseWait(w, r, held.Token, http.StatusConflict, "WAIT_NOT_OPEN_PHASE", message)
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
