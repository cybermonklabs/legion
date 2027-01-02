package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

const taskTakePath = "/legion/v1/tasks/take"

const AnswerTaskTake AnswerID = "task-take"

var ErrTaskTakeRefused = errors.New("the task cannot be taken")

var errTaskTakeActorChanged = errors.New(grantRevoked)

type TaskTakeRequest struct {
	GrantID string `json:"grantId"`
	Issue   string `json:"issue"`
	Task    string `json:"task"`
}

type TaskTakeResponse struct {
	Issue   string `json:"issue"`
	Task    string `json:"task"`
	Attempt string `json:"attempt"`
}

type TaskTaker func(ctx context.Context, architect supervise.Claim, issue, task string, current func() error) (TaskTakeResponse, error)

func (s *server) takeTask(w http.ResponseWriter, r *http.Request) {
	var req TaskTakeRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r,
		field{"grantId", provenGrant(r, &req.GrantID)}, field{"issue", req.Issue}, field{"task", req.Task}) {
		return
	}
	if !claim.IsIssueKey(req.Issue) {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_ISSUE", "issue is not an issue key")
		return
	}
	grant, ok := s.architectGrant(w, r, req.GrantID)
	if !ok {
		return
	}
	architect, ok := s.claimHolds(grant)
	if !ok {
		s.writeFailure(w, r, http.StatusForbidden, "GRANT_REVOKED", grantRevoked)
		return
	}
	current := func() error {
		if _, err := s.grants.Redeem(grant.ID); err != nil {
			return errTaskTakeActorChanged
		}
		m, supervised := s.supervisor.Machine(grant.Claim)
		if !supervised {
			return errTaskTakeActorChanged
		}
		held := m.Claim()
		if architect.Session == "" || held.Session != architect.Session || !s.grants.StillMatches(grant, held) {
			return errTaskTakeActorChanged
		}
		return nil
	}
	if err := current(); err != nil {
		s.writeFailure(w, r, http.StatusForbidden, "GRANT_REVOKED", grantRevoked)
		return
	}
	if s.taskTaker == nil {
		s.writeFailure(w, r, http.StatusServiceUnavailable, "TASK_TAKE_UNAVAILABLE", "this daemon cannot take tasks")
		return
	}
	grantAnswer, err := s.taskTaker(r.Context(), architect, req.Issue, req.Task, current)
	switch {
	case err == nil:
		s.writeAnswer(w, r, AnswerTaskTake, http.StatusOK, grantAnswer)
	case errors.Is(err, errTaskTakeActorChanged):
		s.writeFailure(w, r, http.StatusForbidden, "GRANT_REVOKED", grantRevoked)
	case errors.Is(err, ErrTaskTakeRefused):
		s.writeFailure(w, r, http.StatusConflict, "TASK_TAKE_REFUSED", err.Error())
	default:
		s.logRequestFailure(r, err, "api: could not confirm task take", "issue", req.Issue, "task", req.Task, "team", architect.Issue)
		s.writeFailure(w, r, http.StatusServiceUnavailable, "TASK_TAKE_UNAVAILABLE", "the daemon could not confirm the take")
	}
}
