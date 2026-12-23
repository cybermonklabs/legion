package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type ClaimRequest struct {
	GrantID  string `json:"grantId"`
	Issue    string `json:"issue"`
	Role     string `json:"role"`
	Claim    string `json:"claim,omitempty"`
	PlanTask string `json:"planTask,omitempty"`
}

type agentAction struct {
	name                 string
	invalidRole          string
	request              string
	did                  string
	refusesATurn         bool
	controllerPassesHold bool
	startsTheAgent       bool
	architectOwns        bool
	ownAct               string
	cutsTheTurn          string
	reaches              string
	liveStates           string
}

type claimTarget struct {
	machine   *supervise.Machine
	release   func()
	token     claim.Token
	issue     string
	role      claim.Role
	by        supervise.SuspendSource
	architect claim.Token
	request   *http.Request
}

func (t claimTarget) caller() string {
	return callerWords(t.by, t.architect)
}

func callerWords(by supervise.SuspendSource, architect claim.Token) string {
	if architect != "" {
		return "the architect " + string(architect)
	}
	return callerName(by)
}

func (s *server) agentDoor(w http.ResponseWriter, r *http.Request, op agentAction) (claimTarget, bool) {
	var req ClaimRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r,
		field{"grantId", req.GrantID}, field{"issue", req.Issue}, field{"role", req.Role}) {
		return claimTarget{}, false
	}
	if !claim.IsIssueKey(req.Issue) {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_ISSUE", "issue must be a Dispatch issue key")
		return claimTarget{}, false
	}
	role := claim.Role(req.Role)
	if !claim.IsRole(role) {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_ROLE", fmt.Sprintf(
			"role must be one of %s; the project's controller is none of them, and %s",
			roleList(), op.invalidRole))
		return claimTarget{}, false
	}
	if req.Claim != "" {
		_, agent, cut := claim.Token(req.Claim).Cut()
		if of, err := claim.AgentToken(s.project, req.Issue, agent); !cut || err != nil || of != claim.Token(req.Claim) {
			s.writeFailure(w, r, http.StatusBadRequest, "INVALID_CLAIM", fmt.Sprintf(
				"claim %s is no claim of %s: name the token of an agent of the issue, as a notice names it, or leave claim out to reach the claim that works the %s's step",
				req.Claim, req.Issue, role))
			return claimTarget{}, false
		}
	}
	grant, ok := s.redeem(w, r, req.GrantID)
	if !ok {
		return claimTarget{}, false
	}
	var architect claim.Token
	if !grant.Controller {
		if !op.architectOwns {
			s.writeFailure(w, r, http.StatusForbidden, "CONTROLLER_REQUIRED", op.name+" requires a controller grant")
			return claimTarget{}, false
		}
		actor, ok := s.actorOfGrant(w, r, grant, op.name+" requires a controller grant or the grant of the architect that owns the issue")
		if !ok || !s.podOwner(w, r, actor, req.Issue, op.ownAct, " Nothing of the claim changed.") {
			return claimTarget{}, false
		}
		architect = actor.architect
	}
	worker, err := s.workerToken(r.Context(), req.Issue, role, req.PlanTask)
	var several *tasksOfRole
	var notOfRole *planTaskNotOfRole
	if errors.As(err, &notOfRole) {
		s.writeFailure(w, r, http.StatusConflict, "PLAN_TASK_NOT_OF_ROLE", notOfRole.Error())
		return claimTarget{}, false
	}
	if req.Claim == "" && req.PlanTask == "" {
		tokens, readErr := s.ambiguousRoleClaims(r.Context(), req.Issue, role)
		if readErr != nil {
			s.logFailure("api: read claims for role selection", "issue", req.Issue, "role", role, "error", readErr)
			s.writeFailure(w, r, http.StatusInternalServerError, "CLAIM_READ_FAILED", readErr.Error())
			return claimTarget{}, false
		}
		if len(tokens) > 0 {
			s.writeFailure(w, r, http.StatusConflict, "CLAIM_REQUIRED", fmt.Sprintf(
				"role %s of %s has multiple claims: %s; name the claim token", role, req.Issue, strings.Join(tokens, ", ")))
			return claimTarget{}, false
		}
	}
	switch {
	case errors.As(err, &several) && req.Claim == "":
		s.writeFailure(w, r, http.StatusConflict, "TASK_REQUIRED", several.Error())
		return claimTarget{}, false
	case errors.As(err, &several):
		worker = ""
	case err != nil:
		s.logFailure("api: build the claim token of "+op.name, "issue", req.Issue, "role", req.Role, "error", err)
		s.writeFailure(w, r, http.StatusInternalServerError, "CLAIM_TOKEN_FAILED", err.Error())
		return claimTarget{}, false
	}
	token := worker
	if req.Claim != "" {
		token = claim.Token(req.Claim)
	}
	by := supervise.SuspendedByController
	m, release, supervised, err := s.supervisor.MachineOf(r.Context(), token)
	if err != nil {
		s.logRequestFailure(r, err, "api: read the agent's claim")
		s.writeFailure(w, r, http.StatusInternalServerError, "CLAIM_READ_FAILED", "the daemon could not read claim "+string(token))
		return claimTarget{}, false
	}
	if !supervised {
		s.writeFailure(w, r, http.StatusNotFound, "NO_CLAIM", "no claim "+string(token))
		return claimTarget{}, false
	}
	if req.Claim != "" || !op.controllerPassesHold {
		view := m.View()
		if req.Claim != "" && view.Role != role {
			s.writeFailure(w, r, http.StatusConflict, "CLAIM_NOT_OF_ROLE", fmt.Sprintf(
				"claim %s holds the role %s of %s, not %s: name the role it holds", token, view.Role, req.Issue, role))
			release()
			return claimTarget{}, false
		}
		if !op.controllerPassesHold {
			if err := view.HeldAgainst(by); err != nil {
				s.refuseHoldOf(w, r, token, op, callerWords(by, architect), err, nothingChanged)
				release()
				return claimTarget{}, false
			}
		}
	}
	request := r
	if token == worker {
		request = r.WithContext(supervise.Standing(r.Context(), s.worksStep(req.Issue, role, req.PlanTask, token)))
	}
	return claimTarget{machine: m, release: release, token: token, issue: req.Issue, role: role, by: by, architect: architect, request: request}, true
}

func (s *server) ambiguousRoleClaims(ctx context.Context, issue string, role claim.Role) ([]string, error) {
	if s.supervisor == nil {
		return nil, nil
	}
	claims, err := s.supervisor.IssueClaims(ctx, issue)
	if err != nil {
		return nil, err
	}
	var tokens []string
	for _, c := range claims {
		if c.Role == role && c.State != supervise.StateRetired {
			tokens = append(tokens, string(c.Token))
		}
	}
	if len(tokens) < 2 {
		return nil, nil
	}
	slices.Sort(tokens)
	return tokens, nil
}

func roleList() string {
	names := make([]string, 0, len(claim.Roles))
	for _, role := range claim.Roles {
		names = append(names, string(role))
	}
	return strings.Join(names, ", ") + ", or a role of the issue's plan"
}
