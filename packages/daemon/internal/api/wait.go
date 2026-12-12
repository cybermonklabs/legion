package api

import (
	"context"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// WaitRequest declares a wait for the authenticated session's current stored run.
type WaitRequest struct {
	ClaimToken claim.Token `json:"claimToken"`
	SessionID  string      `json:"sessionId"`
	Secret     string      `json:"secret"`
	WaitingOn  string      `json:"waitingOn"`
	WakeAt     string      `json:"wakeAt"`
}

// WaitView identifies the stored run as well as its declaration and work stamps.
type WaitView struct {
	ID            string      `json:"id"`
	Issue         string      `json:"issue"`
	Generation    uint64      `json:"generation"`
	Task          string      `json:"task"`
	Kind          string      `json:"kind"`
	Position      int         `json:"position"`
	Attempt       int64       `json:"attempt"`
	Claim         claim.Token `json:"claim"`
	WaitingOn     string      `json:"waitingOn"`
	WakeAt        time.Time   `json:"wakeAt"`
	DeclaredAt    time.Time   `json:"declaredAt"`
	TakenEntry    int64       `json:"takenEntry"`
	TakenDelivery string      `json:"takenDelivery,omitempty"`
}

// WaitViewOf exposes the declaration on run without changing its stored identity.
func WaitViewOf(run record.Run) *WaitView {
	if run.Wait == nil || run.Wait.EndedAt != nil {
		return nil
	}
	wait := run.Wait
	return &WaitView{ID: wait.ID, Issue: run.Ref.Issue(), Generation: run.Ref.Generation(),
		Task: run.Ref.Task().String(), Kind: run.Ref.Kind(), Position: run.Ref.Position(), Attempt: run.Ref.Starts(), Claim: run.Claim,
		WaitingOn: wait.WaitingOn, WakeAt: wait.WakeAt.UTC(), DeclaredAt: wait.DeclaredAt.UTC(),
		TakenEntry: wait.TakenEntry, TakenDelivery: wait.TakenDelivery}
}

type WaitResponse struct {
	Wait *WaitView `json:"wait"`
}

func (s *server) wait(w http.ResponseWriter, r *http.Request) {
	var req WaitRequest
	if !s.readBody(w, r, &req, s.claimSecretCheck) || !s.requireFields(w, r,
		field{"claimToken", string(req.ClaimToken)}, field{"sessionId", req.SessionID}, field{"secret", req.Secret}, field{"wakeAt", req.WakeAt}) {
		return
	}
	wakeAt, err := time.Parse(time.RFC3339, req.WakeAt)
	if err != nil {
		s.writeFailure(w, r, http.StatusBadRequest, "WAIT_TIME_INVALID", "wakeAt must be an RFC 3339 time with seconds")
		return
	}
	held, ok := s.waitClaim(w, r, req.ClaimToken, req.SessionID, req.Secret)
	if !ok {
		return
	}
	var run record.Run
	var found bool
	err = store.TransactWith(r.Context(), s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		run, found, err = s.records.RunOfClaim(ctx, tx, held.Issue, held.ServingRun(), held.Token)
		return err
	})
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "WAIT_READ_FAILED", "could not read the claim's stored run")
		return
	}
	if !found {
		s.writeFailure(w, r, http.StatusConflict, "WAIT_NOT_OPEN_PHASE", "this claim works no stored phase run; nothing was recorded")
		return
	}
	entry, delivery := takenWaitWork(held, run.Role)
	id := uuid.NewString()
	result, err := s.apply(r.Context(), "api", "wait-declared:"+id, intake.WaitDeclared{Run: run.Ref,
		Claim: held.Token, Session: held.Session, ID: id, WaitingOn: strings.TrimSpace(req.WaitingOn),
		WakeAt: wakeAt.UTC().Truncate(time.Microsecond), At: s.now().UTC().Truncate(time.Microsecond),
		TakenEntry: entry, TakenDelivery: delivery})
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "FACT_APPLY_FAILED", "could not apply the wait")
		return
	}
	if result.Refusal != nil {
		s.writeFailure(w, r, result.Refusal.Status, result.Refusal.Code, result.Refusal.Message)
		return
	}
	if result.Wait == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "WAIT_NOT_RECORDED", "the declaration returned no stored wait")
		return
	}
	s.writeAnswer(w, r, AnswerWait, http.StatusOK, WaitResponse{Wait: WaitViewOf(*result.Wait)})
}

type WaitNewsRequest struct {
	ClaimToken  claim.Token `json:"claimToken"`
	SessionID   string      `json:"sessionId"`
	Secret      string      `json:"secret"`
	WaitID      string      `json:"waitId"`
	DeliveryKey string      `json:"deliveryKey,omitempty"`
}

type WaitNewsResponse struct {
	Ended     bool `json:"ended"`
	UpdateAsk bool `json:"updateAsk,omitempty"`
}

func (s *server) waitNews(w http.ResponseWriter, r *http.Request) {
	var req WaitNewsRequest
	if !s.readBody(w, r, &req, s.claimSecretCheck) || !s.requireFields(w, r,
		field{"claimToken", string(req.ClaimToken)}, field{"sessionId", req.SessionID}, field{"secret", req.Secret}, field{"waitId", req.WaitID}) {
		return
	}
	held, ok := s.waitClaim(w, r, req.ClaimToken, req.SessionID, req.Secret)
	if !ok {
		return
	}
	if record.IsUpdateAskKey(held.Token, req.DeliveryKey) {
		s.writeAnswer(w, r, AnswerWaitNews, http.StatusOK, WaitNewsResponse{UpdateAsk: true})
		return
	}
	result, err := s.apply(r.Context(), "api", "wait-news:"+string(held.Token)+":"+req.WaitID, intake.WaitNews{
		Issue: held.Issue, Claim: held.Token, Session: held.Session, ID: req.WaitID})
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "FACT_APPLY_FAILED", "could not apply the news report")
		return
	}
	s.writeAnswer(w, r, AnswerWaitNews, http.StatusOK, WaitNewsResponse{Ended: result.WaitEnded})
}

func (s *server) waitClaim(w http.ResponseWriter, r *http.Request, token claim.Token, session, secret string) (supervise.Claim, bool) {
	_, held, ok := s.authenticated(token, secret)
	if !ok {
		s.writeAnswer(w, r, AnswerRefusal, claim.InvalidSecret.Status, claim.InvalidSecret)
		return supervise.Claim{}, false
	}
	if s.refuseIfStaleClaim(w, r, held) {
		return supervise.Claim{}, false
	}
	if !held.HoldsSession(session) {
		s.writeAnswer(w, r, AnswerRefusal, claim.SameAgentRefusal.Status, claim.SameAgentRefusal)
		return supervise.Claim{}, false
	}
	if s.pool == nil || len(s.handlers) == 0 {
		s.writeFailure(w, r, http.StatusInternalServerError, "FACTS_UNAVAILABLE", "this daemon runs no workflow, so it records no wait")
		return supervise.Claim{}, false
	}
	return held, true
}

// takenWaitWork reads only work confirmed for this run's immutable role.
func takenWaitWork(c supervise.Claim, role claim.Role) (int64, string) {
	entry := c.RoleEntries[role].Served
	if supervise.OwnRole(c.Role, role) {
		entry = c.ServedEntry
	}
	if pending := c.Pending; pending != nil && !pending.ConfirmedAt.IsZero() {
		pendingRole := pending.Role
		if pendingRole == "" {
			pendingRole = c.Role
		}
		if pendingRole == role {
			return pending.Entry, pending.ID
		}
	}
	return entry, ""
}
