package api

import (
	"context"
	"encoding/json"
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

type waitWirePredicate struct {
	Type      string       `json:"type"`
	ID        waitSelector `json:"id,omitzero"`
	RequestID waitSelector `json:"request_id,omitzero"`
	State     waitSelector `json:"state,omitzero"`
}

type waitSelector struct {
	value   string
	present bool
}

func (s *waitSelector) UnmarshalJSON(data []byte) error {
	*s = waitSelector{present: true}
	return json.Unmarshal(data, &s.value)
}

func (s waitSelector) MarshalJSON() ([]byte, error) {
	return json.Marshal(s.value)
}

func (s waitSelector) invalid() bool {
	return s.present && s.value == ""
}

func (s *server) waitForEngineEvents(w http.ResponseWriter, r *http.Request, held supervise.Claim, req *WaitRequest, wakeAt time.Time) {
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
	if !s.waitFields(w, r, held.Token, field{"waitId", req.WaitID}) {
		return
	}
	if len(req.EndsOn) == 0 {
		s.refuseBadBody(w, r, errors.New("endsOn must contain at least one predicate"))
		return
	}
	predicates := make([]record.WaitPredicate, len(req.EndsOn))
	for i := range req.EndsOn {
		wire := &req.EndsOn[i]
		if !wire.valid() {
			s.refuseWait(w, r, held.Token, http.StatusBadRequest, "WAIT_PREDICATE_INVALID",
				"endsOn must name a supported event with its required selectors; nothing was recorded")
			return
		}
		predicates[i] = record.WaitPredicate{Type: wire.Type, ID: wire.ID.value, RequestID: wire.RequestID.value, State: wire.State.value}
	}
	declared := record.EngineWait{ID: req.WaitID, Issue: held.Issue, SessionID: held.Session,
		WaitingOn: text, EndsOn: predicates, Deadline: wakeAt, DeclaredAt: at}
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

func (predicate *waitWirePredicate) valid() bool {
	if predicate.ID.invalid() || predicate.RequestID.invalid() || predicate.State.invalid() {
		return false
	}
	switch predicate.Type {
	case "work.obligation_opened":
		return !predicate.RequestID.present && !predicate.State.present
	case "review.ready_changed", "evidence.standing_changed":
		return predicate.ID.present && !predicate.RequestID.present && !predicate.State.present
	case "session.fact_recorded":
	default:
		return false
	}
	if predicate.ID.present || !validWaitRequestUUID(predicate.RequestID.value) {
		return false
	}
	switch predicate.State.value {
	case record.SessionStarting, record.SessionRunning, record.SessionWaiting,
		record.SessionFailed, record.SessionEnded, "exhausted":
		return true
	default:
		return false
	}
}

func validWaitRequestUUID(value string) bool {
	if len(value) != 36 {
		return false
	}
	id, err := uuid.Parse(value)
	if err != nil {
		return false
	}
	switch value {
	case "00000000-0000-0000-0000-000000000000", "ffffffff-ffff-ffff-ffff-ffffffffffff":
		return true
	}
	return id.Variant() == uuid.RFC4122 && id.Version() >= 1 && id.Version() <= 8
}
