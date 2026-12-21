package api

import (
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

type IssueStatusRequest struct {
	GrantID string `json:"grantId"`
	Issue   string `json:"issue"`
	Status  string `json:"status"`
	// ExpectedSequence is the Dispatch sequence (last_seq) of the reading of the issue that the
	// caller decided this status on. It is required and at least 1: Go's int64 cannot tell an
	// absent member from 0, so the route refuses both as a blank field.
	ExpectedSequence int64 `json:"expectedSequence,omitempty"`
}

// IssueStatusResponse confirms Dispatch took the status write at the sequence of the caller's
// reading (expectedSequence) and the record took it (applyOwnStatusWrite): an issue the controller
// parks stops before the answer, not when the move's event comes back through the Dispatch
// consumer. A change Dispatch recorded after that reading refuses the write 409 ISSUE_CHANGED
// instead, and nothing is written.
type IssueStatusResponse struct{}

// issueStatus is the controller's set_status, and the operator's `legion issue status`. It answers
// its refusals in this order: a blank field, where a missing or non-positive expectedSequence is
// blank too (400 MISSING_FIELD); the grant (redeem's GRANT_* refusals); a grant that is not a
// controller grant (403 CONTROLLER_REQUIRED); the project step (issueOfOwnProject: 400
// INVALID_ISSUE, 403 ISSUE_OF_ANOTHER_PROJECT), which makes no Dispatch call; then a status other
// than todo or icebox (400 INVALID_STATUS). Only then does it write the status in Dispatch,
// fenced on the caller's reading of the issue at expectedSequence (setDispatchStatus), for the
// controller session or the operator that minted the grant. Backlog is refused with words of its
// own (backlogInDispatch): the daemon writes as itself, and Dispatch takes a move to backlog only
// from a person or the project's controller under its own credential (R36 of
// dispatch://INFRA-3570/spec), so the controller makes that move in Dispatch.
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
	if req.Status == "backlog" {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_STATUS", backlogInDispatch(req.Issue))
		return
	}
	if req.Status != "todo" && req.Status != "icebox" {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_STATUS", "status must be todo or icebox")
		return
	}
	reading := dispatch.Issue{Key: req.Issue, LastSeq: req.ExpectedSequence}
	requester, person := ownWriteAsker(grant)
	if written, ok := s.setDispatchStatus(w, r, setStatusRoute, callerOf(grant), reading, req.Status, requester, person); ok && s.applyOwnStatusWrite(w, r, written, requester, person) {
		s.writeAnswer(w, r, AnswerEmptyObject, http.StatusOK, IssueStatusResponse{})
	}
}

// backlogInDispatch is set_status's refusal of backlog for issue: what the controller does instead.
func backlogInDispatch(issue string) string {
	return "set_status writes todo or icebox, not backlog: Dispatch takes a move to backlog, which stops the issue and every issue under it, " +
		"only from a person or the project's controller under its own credential, not from the daemon. " +
		"Move it in Dispatch yourself: dispatch issue-update --issue " + issue + " --status backlog"
}
