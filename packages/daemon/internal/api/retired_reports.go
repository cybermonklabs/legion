package api

import (
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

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

func (s *server) refuseRetiredReport(w http.ResponseWriter, r *http.Request) {
	s.writeFailure(w, r, http.StatusConflict, claim.RetiredClaimCode, retiredReportRefusal)
}

type bootOperation string

const (
	bootTurnOutcome          bootOperation = "turn outcome"
	bootRepositoryVisibility bootOperation = "repository visibility"
)

func (o bootOperation) retiredRefusal() string {
	if o == bootRepositoryVisibility {
		return "the claim is retired; the read was refused"
	}
	return retiredReportRefusal
}
