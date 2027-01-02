package api

import (
	"context"
	"net/http"
	"slices"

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
	issues, err := s.letPodTriesGoOn(r, req.Issue, supervise.AskedByController, "")
	if err != nil {
		s.logRequestFailure(r, err, "api: let the tries to start the pods of stopped issues go on", "issue", req.Issue)
		s.writeFailure(w, r, http.StatusInternalServerError, "RETRY_FAILED", err.Error())
		return
	}
	s.writeAnswer(w, r, AnswerIssueRetry, http.StatusOK, IssueRetryResponse{Issues: issues})
}

func (s *server) letPodTriesGoOn(r *http.Request, issue string, by supervise.Asker, except claim.Token) ([]string, error) {
	ctx := r.Context()
	issues := []string{}
	if s.pool == nil {
		return issues, nil
	}
	asked := []string{issue}
	if issue == "" {
		var err error
		if asked, err = store.ReadOnly(ctx, s.pool, "read the stopped issues to retry", func(ctx context.Context, tx pgx.Tx) ([]string, error) {
			return record.StoppedPods(ctx, tx, s.dispatchProject)
		}); err != nil {
			return nil, err
		}
	}
	for _, key := range asked {
		stopped := false
		if err := store.Transact(ctx, s.pool, func(ctx context.Context, tx pgx.Tx) (err error) {
			stopped, err = record.LetPodTriesGoOn(ctx, tx, s.dispatchProject, key)
			return err
		}); err != nil {
			return nil, err
		}
		if !stopped {
			continue
		}
		issues = append(issues, key)
		s.log.Info("api: "+callerName(by)+" let the tries to start the pod of an issue go on", "issue", key)
		s.relaunchEndedAgents(r, key, except)
		if s.wakeTaskIssue == nil {
			continue
		}
		if err := s.wakeTaskIssue(ctx, key); err != nil {
			s.log.Warn("api: the tasks of an issue whose tries go on are read again only at their next turn", "issue", key, "error", err)
		}
	}
	return issues, nil
}

func (s *server) relaunchEndedAgents(r *http.Request, issue string, except claim.Token) {
	if s.supervisor == nil {
		return
	}
	claims, err := s.supervisor.IssueClaims(r.Context(), issue)
	if err != nil {
		s.log.Warn("api: the agents of an issue whose tries go on were not read; an agent whose process ended while they were stopped starts at its next relaunch check",
			"issue", issue, "error", err)
		return
	}
	for _, c := range claims {
		if c.Token == except || c.Locator == nil || !slices.Contains(supervise.LiveStates(), c.State) {
			continue
		}
		m, release, found, err := s.supervisor.MachineOf(r.Context(), c.Token)
		if err != nil || !found {
			s.log.Warn("api: the machine of an agent of an issue whose tries go on was not loaded; it starts at its next relaunch check",
				"issue", issue, "claim", c.Token, "found", found, "error", err)
			continue
		}
		_, stopping, err := s.startUnderWay(r, m, c.Token, "relaunch", supervise.TriesGoOn{Claim: c.Token})
		release()
		if stopping != "" || err != nil {
			s.logFailureAt(supervise.DecisionErrorLevel(err), "api: the relaunch of an agent of an issue whose tries go on did not start; it starts at its next relaunch check",
				"issue", issue, "claim", c.Token, "stopping", stopping, "error", err)
		}
	}
}
