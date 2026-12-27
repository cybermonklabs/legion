package api

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// ForgetSessionRequest names the claim whose recorded session is left behind, and the session the caller expects it to
// record.
type ForgetSessionRequest struct {
	GrantID         string `json:"grantId"`
	Claim           string `json:"claim"`
	ExpectedSession string `json:"expectedSession"`
}

// ForgetSessionResponse is the receipt of a forget that is stored.
type ForgetSessionResponse struct {
	Claim              claim.Token `json:"claim"`
	ForgottenSession   string      `json:"forgottenSession"`
	HandoverSuppressed bool        `json:"handoverSuppressed"`
}

const (
	forgetRefused     = "FORGET_REFUSED"
	forgetUnconfirmed = "FORGET_UNCONFIRMED"
	forgetFailed      = "FORGET_FAILED"
)

var forgetSessionOp = agentAction{name: "a forget of a session"}

func (s *server) claimForgetSession(w http.ResponseWriter, r *http.Request) {
	var req ForgetSessionRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r,
		field{"grantId", req.GrantID}, field{"claim", req.Claim}, field{"expectedSession", req.ExpectedSession}) {
		return
	}
	target, ok := s.openAgentDoor(w, r, forgetSessionOp, ClaimRequest{GrantID: req.GrantID, Claim: req.Claim})
	if !ok {
		return
	}
	defer target.release()
	ctx, decided := s.decision(r, target.token)
	defer decided()
	if s.stopped(w, r, "forget-session") || s.releaseRefused(w, r, "forget-session") ||
		s.refusedForPause(w, r, "forget-session", req.Claim, "a pause keeps the session of each agent it stopped", "claim", target.token) {
		return
	}
	forgotten, err := target.machine.ForgetSession(ctx, target.by, req.ExpectedSession)
	if err != nil {
		s.refuseForget(w, r, target.token, err)
		return
	}
	s.log.Info("api: "+callerName(target.by)+" had an agent that runs nothing forget its session",
		"claim", target.token, "issue", target.issue, "role", target.role, "session", forgotten)
	s.writeAnswer(w, r, AnswerForgetSession, http.StatusOK,
		ForgetSessionResponse{Claim: target.token, ForgottenSession: forgotten, HandoverSuppressed: true})
}

func (s *server) refuseForget(w http.ResponseWriter, r *http.Request, token claim.Token, err error) {
	var refused *supervise.RefusedError
	switch {
	case errors.Is(err, supervise.ErrForgetUnconfirmed):
		s.logFailure("api: the store did not confirm a forget", "claim", token, "error", err)
		s.writeFailure(w, r, http.StatusInternalServerError, forgetUnconfirmed, fmt.Sprintf(
			"%v; send the same request again until it answers the receipt", supervise.ErrForgetUnconfirmed))
	case errors.Is(err, supervise.ErrForgetWaitsForRole):
		s.log.Warn("api: a forget waits for the listener to free the claim's role", "claim", token, "error", err)
		s.writeFailure(w, r, http.StatusConflict, claimUnsettled, fmt.Sprintf(
			"%s records a session that another claim holds, and the Envoy listener does not say that the session no longer holds its role; nothing of %s changed. %s",
			token, token, askAgainLater))
	case errors.As(err, &refused) && refused.Err != nil:
		s.logFailure("api: a forget was refused", "claim", token, "error", err)
		s.writeFailure(w, r, http.StatusConflict, forgetRefused, fmt.Sprintf(
			"%s records a session it does not hold, and the daemon cannot clear it safely; nothing of %s changed, and the daemon's log says why", token, token))
	case errors.As(err, &refused):
		s.writeFailure(w, r, http.StatusConflict, forgetRefused, fmt.Sprintf("%v; nothing of %s changed", refused, token))
	case errors.Is(err, wait.ErrWaiting), errors.Is(err, supervise.ErrEvicted):
		s.log.Info("api: a forget waits for the claim to settle", "claim", token, "error", err)
		s.writeFailure(w, r, http.StatusConflict, claimUnsettled, fmt.Sprintf(
			"the daemon is reading %s again or waits before it writes it; nothing of it changed. %s", token, askAgainLater))
	default:
		s.logFailure("api: a forget failed", "claim", token, "error", err)
		s.writeFailure(w, r, http.StatusInternalServerError, forgetFailed, fmt.Sprintf(
			"the daemon could not store the forget; nothing of %s changed, and the daemon's log says why", token))
	}
}
