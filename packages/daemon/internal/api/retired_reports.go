package api

import (
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// claimWithoutSecret is the claim a route reads when the caller cannot prove it holds the claim:
// the claim of its machine while the daemon holds one (held), else the stored claim of this
// project (found). The end of a session and failure clear the secret, so the claim's state decides
// what such a caller is told. A store read that fails is logged and answered 500 here, naming the
// request (one: "a report"; the: "the report"), and read is false.
func (s *server) claimWithoutSecret(w http.ResponseWriter, r *http.Request, token claim.Token, one, the string) (c supervise.Claim, held, found, read bool) {
	if machine, ok := s.supervisor.Machine(token); ok {
		return machine.Claim(), true, true, true
	}
	c, found, err := s.supervisor.ClaimOfProject(r.Context(), token)
	if err != nil {
		s.logRequestFailure(r, err, "api: could not read the claim of "+one, "claim", token)
		s.refuse(w, r, http.StatusInternalServerError, "could not read the claim of "+the)
		return supervise.Claim{}, false, false, false
	}
	return c, false, found, true
}

// bootOperation is what a boot-token caller asks for (claimByBootToken), as its logs and
// refusals name it.
type bootOperation string

const (
	bootTurnOutcome          bootOperation = "turn outcome"
	bootRepositoryVisibility bootOperation = "repository visibility"
)

// endedRefusal is the sentence of the 409 a caller of a claim whose session ended is told: a
// report was not recorded, a read was refused.
func (o bootOperation) endedRefusal() string {
	if o == bootRepositoryVisibility {
		return "the claim's session has ended; the read was refused"
	}
	return "the claim's session has ended; the report was not recorded"
}
