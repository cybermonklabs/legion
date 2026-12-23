package api

import (
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

type IssueStatusRequest struct {
	GrantID          string `json:"grantId"`
	Issue            string `json:"issue"`
	Status           string `json:"status"`
	ExpectedSequence int64  `json:"expectedSequence,omitempty"`
}

// IssueStatusResponse confirms Dispatch took the status write at the sequence of the caller's
// reading (expectedSequence) and the record took it (applyOwnStatusWrite): an issue the controller
// parks stops before the answer, not when the move's event comes back through the Dispatch
// consumer. A change Dispatch recorded after that reading refuses the write 409 ISSUE_CHANGED
// instead, and nothing is written.
type IssueStatusResponse struct{}

func (s *server) issueStatus(w http.ResponseWriter, r *http.Request) {
	var req IssueStatusRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r, field{"grantId", req.GrantID}, field{"issue", req.Issue}, field{"status", req.Status}) {
		return
	}
	if req.ExpectedSequence < 1 {
		s.writeFailure(w, r, http.StatusBadRequest, "MISSING_FIELD", "expectedSequence is required")
		return
	}
	grant, ok := s.redeem(w, r, req.GrantID)
	if !ok {
		return
	}
	if !grant.Controller {
		s.writeFailure(w, r, http.StatusForbidden, "CONTROLLER_REQUIRED", "issue status requires a controller grant")
		return
	}
	if !s.issueOfOwnProject(w, r, req.Issue) {
		return
	}
	if req.Status != "todo" && req.Status != "backlog" && req.Status != "icebox" {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_STATUS", "status must be todo, backlog, or icebox")
		return
	}
	reading := dispatch.Issue{Key: req.Issue, LastSeq: req.ExpectedSequence}
	requester, person := ownWriteAsker(grant)
	if written, ok := s.setDispatchStatus(w, r, setStatusRoute, callerOf(grant), reading, req.Status, requester, person); ok && s.applyOwnStatusWrite(w, r, written, requester, person) {
		s.writeAnswer(w, r, AnswerEmptyObject, http.StatusOK, IssueStatusResponse{})
	}
}
