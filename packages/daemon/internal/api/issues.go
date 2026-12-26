package api

import (
	"context"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type IssueStatusRequest struct {
	GrantID          string `json:"grantId"`
	Issue            string `json:"issue"`
	Status           string `json:"status"`
	ExpectedSequence int64  `json:"expectedSequence,omitempty"`
}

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
	if requester == claim.RoleController && req.Status == "todo" && !s.controllerMayResume(w, r, req.Issue) {
		return
	}
	if written, ok := s.setDispatchStatus(w, r, setStatusRoute, callerOf(grant), reading, req.Status, requester, person); ok && s.applyOwnStatusWrite(w, r, written, requester, person) {
		s.writeAnswer(w, r, AnswerEmptyObject, http.StatusOK, IssueStatusResponse{})
	}
}

// controllerMayResume answers whether the project's controller may take this todo. A tree root a
// person's stop holds resumes only on that person's own move, so the controller is refused it; an
// issue below a root is the controller's to move, and is not read here.
func (s *server) controllerMayResume(w http.ResponseWriter, r *http.Request, key string) bool {
	if s.pool == nil || s.records == nil {
		return true
	}
	var stopped *record.Issue
	if err := store.TransactWith(r.Context(), s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := s.records.Issue(ctx, tx, key)
		if err == nil && issue != nil && claim.IsTreeRoot(issue.Key, issue.Tree) && issue.HandedOver && issue.Phase == phase.Done &&
			record.OutOfWorkflow(issue.Status) && issue.Status != record.DoneStatus {
			stopped = issue
		}
		return err
	}); err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the issue the status write names")
		return false
	}
	if stopped == nil {
		return true
	}
	s.writeFailure(w, r, http.StatusConflict, "ROOT_STOPPED", fmt.Sprintf("%s is stopped in %s: a stopped Legion root resumes only on a person's own move to todo. "+
		"Nothing was written. Tell the person; do not set it to todo.", stopped.Key, stopped.Status))
	return false
}
