package api

import (
	"crypto/subtle"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (s *server) claimWithoutSecret(w http.ResponseWriter, r *http.Request, token claim.Token, one, the string, afterSecretFailure bool) (c supervise.Claim, held, found, read bool) {
	machine, held := s.supervisor.Machine(token)
	if held && !afterSecretFailure {
		return machine.Claim(), true, true, true
	}
	c, found, err := s.supervisor.ClaimOfProject(r.Context(), token)
	if err != nil {
		s.logRequestFailure(r, err, "api: could not read the claim of "+one, "claim", token)
		s.refuse(w, r, http.StatusInternalServerError, "could not read the claim of "+the)
		return supervise.Claim{}, false, false, false
	}
	if held {
		return machine.Claim(), true, true, true
	}
	return c, false, found, true
}

func provesTerminalClaim(c supervise.Claim, secret string) bool {
	return c.TerminalCapabilityGeneration != 0 && c.TerminalCapabilityGeneration == c.Generation &&
		len(c.TerminalCapabilityHash) != 0 &&
		subtle.ConstantTimeCompare(c.TerminalCapabilityHash, capabilityHash(secret)) == 1
}

func (s *server) answerTerminalReport(w http.ResponseWriter, r *http.Request, token claim.Token, secret string, replay func(supervise.Claim) bool) string {
	c, _, found, read := s.claimWithoutSecret(w, r, token, "a report", "the report", true)
	if !read {
		return "could not read the claim of the report"
	}
	if found && provesTerminalClaim(c, secret) {
		if replay != nil && replay(c) {
			return ""
		}
		if c.State == supervise.StateQueued {
			reason := bootTurnOutcome.endedRefusal()
			s.writeFailure(w, r, http.StatusConflict, claimRetired, reason)
			return reason
		}
	}
	s.writeAnswer(w, r, AnswerRefusal, claim.InvalidSecret.Status, claim.InvalidSecret)
	return claim.InvalidSecret.Message
}

type bootOperation string

const (
	bootTurnOutcome          bootOperation = "turn outcome"
	bootRepositoryVisibility bootOperation = "repository visibility"
)

func (o bootOperation) endedRefusal() string {
	if o == bootRepositoryVisibility {
		return "the claim's session has ended; the read was refused"
	}
	return "the claim's session has ended; the report was not recorded"
}
