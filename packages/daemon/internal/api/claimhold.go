package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	claimHeldCode    = "CLAIM_HELD"
	holdStaleCode    = "HOLD_STALE"
	claimNotHeldCode = "CLAIM_NOT_HELD"
	holdConsumedCode = "HOLD_CONSUMED"
)

// IssueStandsInWorkflow answers whether an issue at that phase and status is one the workflow still
// runs: the rule a hold's consumption, and the boot's let-out of the launch a consumed hold owes, apply.
func IssueStandsInWorkflow(issuePhase, status string) bool {
	return phase.Phase(issuePhase) != phase.Done && !record.OutOfWorkflow(status)
}

func holdClassOf(by supervise.Asker) store.HoldClass {
	if by == supervise.AskedByController {
		return store.HoldByController
	}
	return store.HoldByOperator
}

func claimHeldSentence(hold store.ClaimHold, what string) string {
	only := " Only an operator consumes an operator's hold."
	if hold.Class == store.HoldByController {
		only = ""
	}
	return fmt.Sprintf("%s is held by the %s stop that the upgrade repair's conversion %s kept, so %s starts nothing. "+
		"`legion claims resume --claim %s` consumes that hold.%s",
		hold.Token, hold.Class, hold.ConversionID, what, hold.Token, only)
}

func (s *server) standingClaimHold(ctx context.Context, token claim.Token) (store.ClaimHold, bool, error) {
	if s.pool == nil {
		return store.ClaimHold{}, false, nil
	}
	var holds map[claim.Token]store.ClaimHold
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		holds, err = store.StandingClaimHoldsTx(ctx, tx, []claim.Token{token})
		return err
	})
	if err != nil {
		return store.ClaimHold{}, false, err
	}
	hold, held := holds[token]
	return hold, held, nil
}

func (s *server) refusedWhileHeld(w http.ResponseWriter, r *http.Request, what string, token claim.Token) bool {
	hold, held, err := s.standingClaimHold(r.Context(), token)
	switch {
	case err != nil:
		s.logRequestFailure(r, err, "api: read the standing hold of a claim", "claim", token)
		s.refuse(w, r, http.StatusInternalServerError, "the daemon could not read whether a hold stands on "+string(token))
		return true
	case !held:
		return false
	}
	s.log.Info("api: a request that would start a held claim was refused", "claim", token, "request", what,
		"class", hold.Class, "conversion", hold.ConversionID)
	s.writeFailure(w, r, http.StatusConflict, claimHeldCode, claimHeldSentence(hold, what))
	return true
}

func (s *server) consumeClaimHold(w http.ResponseWriter, r *http.Request, m *supervise.Machine, token claim.Token,
	by supervise.Asker, session string) (status int, notStarted string, ok bool) {
	if s.releaseRefused(w, r, "resume") {
		return 0, "", false
	}
	if s.pool == nil {
		s.refuse(w, r, http.StatusInternalServerError, "the daemon reads no store, so it consumes no hold of "+string(token))
		return 0, "", false
	}
	taken, err := store.ConsumeClaimHold(r.Context(), s.pool, store.ConsumeClaimHoldRequest{
		Token: token, By: holdClassOf(by), Session: session, ConsumptionID: requestFactID("claims/resume"),
		IssueStands: IssueStandsInWorkflow,
	})
	var authority *store.HoldAuthorityError
	var stale *store.HoldStaleError
	switch {
	case errors.Is(err, store.ErrClaimNotHeld):
		s.writeFailure(w, r, http.StatusConflict, claimNotHeldCode, fmt.Sprintf(
			"no hold of the upgrade repair stands on %s, so this resume consumed nothing and started nothing.", token))
		return 0, "", false
	case errors.As(err, &authority):
		s.writeFailure(w, r, http.StatusConflict, claimHeldCode,
			claimHeldSentence(authority.Hold, "a resume by "+callerName(by)))
		return 0, "", false
	case errors.As(err, &stale):
		s.writeFailure(w, r, http.StatusConflict, holdStaleCode, fmt.Sprintf(
			"%s, so the hold of %s stands and this resume started nothing.", stale, token))
		return 0, "", false
	case err != nil:
		s.operationFailure(w, r, by, "resume", token, err)
		return 0, "", false
	}
	if !taken.Consumed {
		s.log.Info("api: a resume reached a hold an earlier consumption took; it started nothing",
			"claim", token, "consumedBy", taken.By, "consumption", taken.ConsumptionID, "at", taken.At)
		s.writeFailure(w, r, http.StatusConflict, holdConsumedCode, fmt.Sprintf(
			"the hold of %s was consumed by the %s at %s (consumption %s), so this resume consumed nothing and started nothing.",
			token, taken.By, taken.At.UTC().Format(time.RFC3339), taken.ConsumptionID))
		return 0, "", false
	}
	ctx, decided := s.decision(r, token)
	defer decided()
	err = m.Handle(ctx, supervise.ConsumeHold{Claim: token, By: by})
	switch {
	case errors.Is(err, supervise.ErrStopFenced):
		c := m.View().Claim
		notStarted = fmt.Sprintf("this resume consumed the hold of %s, and the stop at outbox row %d refuses its launch: "+
			"that stop released its session and no start has been handed to it since. A start queued after the stop, "+
			"or `legion claims retry --claim %s`, starts it.", token, c.StoppedStartRow, token)
	case err != nil:
		s.consumedThenFailed(w, r, by, token, taken, err)
		return 0, "", false
	}
	if s.holdConsumed != nil {
		s.holdConsumed(m.View().Claim)
	}
	s.log.Info("api: "+callerName(by)+" consumed the hold of a claim", "claim", token, "class", taken.Hold.Class,
		"conversion", taken.Hold.ConversionID, "consumption", taken.ConsumptionID, "notStarted", notStarted)
	return http.StatusOK, notStarted, true
}

func (s *server) consumedThenFailed(w http.ResponseWriter, r *http.Request, by supervise.Asker, token claim.Token,
	taken store.ClaimHoldConsumption, err error) {
	consumed := fmt.Sprintf("this resume consumed the hold of %s (consumption %s), and its launch then failed, so a resume "+
		"again starts nothing; `legion claims retry --claim %s` starts it", token, taken.ConsumptionID, token)
	var refused *supervise.RefusedError
	if errors.As(err, &refused) {
		s.refuse(w, r, http.StatusConflict, consumed+": "+refused.Error())
		return
	}
	s.logFailure("api: the launch after a hold's consumption failed", "by", string(by), "claim", token,
		"consumption", taken.ConsumptionID, "error", err)
	s.refuse(w, r, http.StatusInternalServerError, fmt.Sprintf("%s: %v", consumed, err))
}

func (s *server) resumeAgent(w http.ResponseWriter, r *http.Request) {
	target, ok := s.agentDoor(w, r, resumeOp)
	if !ok {
		return
	}
	defer target.release()
	status, notStarted, ok := s.consumeClaimHold(w, r, target.machine, target.token, target.by, target.session)
	if !ok {
		return
	}
	s.answerAgentAction(w, r, target, resumeOp.did, status, notStarted)
}

func (s *server) resumeClaim(w http.ResponseWriter, r *http.Request) {
	token := claim.Token(r.PathValue("token"))
	m, release, ok := s.operatorMachine(w, r, token)
	if !ok {
		return
	}
	defer release()
	status, notStarted, ok := s.consumeClaimHold(w, r, m, token, supervise.AskedByOperator, "")
	if !ok {
		return
	}
	s.operatorDone(r, token)
	answer := s.operatorAnswer(r.Context(), m.View().Claim)
	answer.PhaseNotRestarted = cmp.Or(notStarted, answer.PhaseNotRestarted)
	s.writeUnparsedAnswer(w, r, status, answer)
}
