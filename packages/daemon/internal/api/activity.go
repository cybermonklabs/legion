package api

import (
	"errors"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (s *server) activity(w http.ResponseWriter, r *http.Request) {
	var req claim.ActivityRequest
	if !s.readBody(w, r, &req, nil) {
		return
	}
	if !s.requireFields(w, r,
		field{"claimToken", string(req.ClaimToken)}, field{"sessionId", req.SessionID}, field{"secret", req.Secret},
	) {
		s.log.Warn("api: refused a session activity report", "claim", req.ClaimToken, "session", req.SessionID, "reason", "a required field is missing")
		return
	}
	if req.Activity.At.IsZero() {
		s.log.Warn("api: refused a session activity report", "claim", req.ClaimToken, "session", req.SessionID, "reason", "activity.at is required")
		s.refuse(w, r, http.StatusBadRequest, "activity.at is required")
		return
	}
	m, held, ok := s.authenticated(req.ClaimToken, req.Secret)
	if !ok {
		reason := s.refuseReportClaim(w, r, req.ClaimToken, req.Secret)
		s.log.Warn("api: refused a session activity report", "claim", req.ClaimToken, "session", req.SessionID, "reason", reason)
		return
	}
	if supervise.StaleRefusesCalls(held, DaemonAPIVersion(), s.pluginRelaunchable, s.noPluginInstall) {
		if !s.storeStaleActivity(w, r, m, held.Generation, req) {
			return
		}
		if !req.Activity.BackgroundWork.Running && s.raiseStaleRefresh != nil {
			s.raiseStaleRefresh(r.Context(), req.ClaimToken, "activity")
		}
	} else if !s.storeActivity(w, r, held.Generation, req) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *server) storeActivity(w http.ResponseWriter, r *http.Request, generation uint64, req claim.ActivityRequest) bool {
	if s.claimActivity == nil {
		s.log.Warn("api: refused a session activity report", "claim", req.ClaimToken, "session", req.SessionID, "reason", "the daemon has no store to record session activity in")
		s.refuse(w, r, http.StatusInternalServerError, "the daemon has no store to record session activity in")
		return false
	}
	known, err := s.claimActivity.PutClaimActivity(r.Context(), req.ClaimToken, generation, req.Activity)
	if err != nil {
		s.logRequestFailure(r, err, "api: a session's activity report was not recorded", "claim", req.ClaimToken,
			"session", req.SessionID)
		s.refuse(w, r, http.StatusInternalServerError, "record session activity: "+err.Error())
		return false
	}
	if !known {
		s.log.Warn("api: refused a session activity report", "claim", req.ClaimToken, "session", req.SessionID, "reason", claim.InvalidSecret.Message)
		s.writeAnswer(w, r, AnswerRefusal, claim.InvalidSecret.Status, claim.InvalidSecret)
		return false
	}
	return true
}

func (s *server) storeStaleActivity(w http.ResponseWriter, r *http.Request, m *supervise.Machine, generation uint64, req claim.ActivityRequest) bool {
	ctx, decided := s.decision(r, req.ClaimToken)
	defer decided()
	err := m.Handle(ctx, supervise.RequestActivity{
		Claim: req.ClaimToken, Generation: generation, Session: req.SessionID, Activity: req.Activity,
	})
	switch {
	case err == nil:
		return true
	case errors.Is(err, claim.InvalidSecret):
		s.log.Warn("api: refused a session activity report", "claim", req.ClaimToken, "session", req.SessionID, "reason", claim.InvalidSecret.Message)
		s.writeAnswer(w, r, AnswerRefusal, claim.InvalidSecret.Status, claim.InvalidSecret)
	default:
		s.claimFailure(w, r, "activity", req.ClaimToken, err)
	}
	return false
}
