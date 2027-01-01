package api

import (
	"context"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	issueRetryPath            = "/legion/v1/issues/retry"
	AnswerIssueRetry AnswerID = "issue-retry"
)

// IssueRetryRequest names one issue whose pod the daemon stopped starting, or all of them.
type IssueRetryRequest struct {
	GrantID string `json:"grantId"`
	Issue   string `json:"issue,omitempty"`
	All     bool   `json:"all,omitempty"`
}

// IssueRetryResponse names the issues that were stopped and are no more.
type IssueRetryResponse struct {
	Issues []string `json:"issues"`
}

func (s *server) retryIssues(w http.ResponseWriter, r *http.Request) {
	var req IssueRetryRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r, field{"grantId", req.GrantID}) {
		return
	}
	switch {
	case req.All == (req.Issue != ""):
		s.writeFailure(w, r, http.StatusBadRequest, "ISSUE_REQUIRED", "name one issue, or all of them with all")
		return
	case req.Issue != "" && !claim.IsIssueKey(req.Issue):
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_ISSUE", "issue must be a Dispatch issue key")
		return
	}
	grant, ok := s.redeem(w, r, req.GrantID)
	if !ok {
		return
	}
	if !grant.Controller {
		s.writeFailure(w, r, http.StatusForbidden, "CONTROLLER_REQUIRED", "a retry of an issue requires a controller grant")
		return
	}
	issues, err := s.letPodTriesGoOn(r.Context(), req.Issue, supervise.AskedByController)
	if err != nil {
		s.logRequestFailure(r, err, "api: let the tries to start the pods of stopped issues go on", "issue", req.Issue)
		s.writeFailure(w, r, http.StatusInternalServerError, "RETRY_FAILED", err.Error())
		return
	}
	s.writeAnswer(w, r, AnswerIssueRetry, http.StatusOK, IssueRetryResponse{Issues: issues})
}

// letPodTriesGoOn ends the stop of issue, or of every issue of the project when issue is empty, and answers the
// issues that had one. Their agents start again at their next check, and at once where the workflow reads the
// tasks of the issue.
func (s *server) letPodTriesGoOn(ctx context.Context, issue string, by supervise.Asker) ([]string, error) {
	issues := []string{}
	if s.pool == nil {
		return issues, nil
	}
	err := store.Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) error {
		stopped, err := record.LetPodTriesGoOn(ctx, tx, s.dispatchProject, issue)
		issues = append(issues[:0], stopped...)
		return err
	})
	if err != nil {
		return nil, err
	}
	for _, key := range issues {
		s.log.Info("api: "+callerName(by)+" let the tries to start the pod of an issue go on", "issue", key)
		if s.wakeTaskIssue == nil {
			continue
		}
		if err := s.wakeTaskIssue(ctx, key); err != nil {
			s.log.Warn("api: the tasks of an issue whose tries go on are read again only at their next turn", "issue", key, "error", err)
		}
	}
	return issues, nil
}
