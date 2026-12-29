package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func (s *server) readyForUpdate(w http.ResponseWriter, r *http.Request) {
	var req claim.ReadyForUpdateRequest
	if !s.readBody(w, r, &req, s.claimSecretCheck) || !s.requireFields(w, r,
		field{"claimToken", string(req.ClaimToken)}, field{"sessionId", req.SessionID},
		field{"secret", req.Secret}, field{"round", req.Round},
	) || !s.requireGeneration(w, r, req.Generation) {
		return
	}
	m, held, ok := s.authenticated(req.ClaimToken, req.Secret)
	if !ok {
		s.writeAnswer(w, r, AnswerRefusal, claim.InvalidSecret.Status, claim.InvalidSecret)
		return
	}
	if s.refuseOtherGeneration(w, r, "ready_for_update", held, req.Generation) {
		return
	}
	ctx, decided := s.decision(r, req.ClaimToken)
	defer decided()
	if s.projectRelease != nil && req.Round == s.projectRelease.AskRound() {
		if err := s.projectRelease.Answer(ctx, req.ClaimToken, req.SessionID, req.Generation, req.Head); err != nil {
			s.claimFailure(w, r, "ready_for_update", req.ClaimToken, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
		return
	}
	err := m.Handle(ctx, supervise.PodUpdateSignalled{
		Claim: req.ClaimToken, Generation: req.Generation, Session: req.SessionID,
		Round: req.Round, Head: req.Head,
	})
	if err != nil {
		s.claimFailure(w, r, "ready_for_update", req.ClaimToken, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
