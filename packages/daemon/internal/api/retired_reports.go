package api

import (
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// claimWithoutSecret is the claim a route reads when the caller cannot prove it holds the claim:
// the claim of its machine while the daemon holds one (held), else the stored claim of this
// project (found). Retirement and failure clear the secret, so the claim's state decides what such
// a caller is told. A store read that fails is logged and answered 500 here, naming the request
// (one: "a report"; the: "the report"), and read is false.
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

// refuseReportClaim names a retired claim after a report's authentication fails. It returns the
// reason for the refusal, including a failed claim read.
func (s *server) refuseReportClaim(w http.ResponseWriter, r *http.Request, token claim.Token) string {
	c, _, found, read := s.claimWithoutSecret(w, r, token, "a report", "the report")
	if !read {
		return "could not read the claim of the report"
	}
	if found && c.State == supervise.StateRetired {
		s.refuseRetiredReport(w, r)
		return retiredReportRefusal
	}
	s.writeAnswer(w, r, AnswerRefusal, claim.InvalidSecret.Status, claim.InvalidSecret)
	return claim.InvalidSecret.Message
}

const retiredReportRefusal = "the claim is retired; the report was not recorded"

// refuseRetiredReport answers an activity or turn-outcome report of a retired claim 409
// claim.RetiredClaimCode.
func (s *server) refuseRetiredReport(w http.ResponseWriter, r *http.Request) {
	s.writeFailure(w, r, http.StatusConflict, claim.RetiredClaimCode, retiredReportRefusal)
}

// bootOperation is what a boot-token caller asks for (claimByBootToken), as its logs and
// refusals name it.
type bootOperation string

const (
	bootTurnOutcome          bootOperation = "turn outcome"
	bootRepositoryVisibility bootOperation = "repository visibility"
)

// retiredRefusal is the sentence of a retired claim's 409: a report was not recorded, a read was
// refused.
func (o bootOperation) retiredRefusal() string {
	if o == bootRepositoryVisibility {
		return "the claim is retired; the read was refused"
	}
	return retiredReportRefusal
}
