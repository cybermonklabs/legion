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

type bootOperation string

const (
	bootTurnOutcome          bootOperation = "turn outcome"
	bootCapacityRefusal      bootOperation = "capacity refusal"
	bootRepositoryVisibility bootOperation = "repository visibility"
	bootTaskDelivery         bootOperation = "task delivery"
)

func (o bootOperation) endedRefusal() string {
	if o == bootRepositoryVisibility || o == bootTaskDelivery {
		return "the claim's session has ended; the read was refused"
	}
	return "the claim's session has ended; the report was not recorded"
}
