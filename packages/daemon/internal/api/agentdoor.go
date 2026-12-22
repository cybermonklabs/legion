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

// ClaimRequest names an agent by issue and role, optionally selecting its claim or plan task.
// A role shared by multiple claims that are not over requires a claim token or a plan task.
type ClaimRequest struct {
	GrantID  string `json:"grantId"`
	Issue    string `json:"issue"`
	Role     string `json:"role"`
	Claim    string `json:"claim,omitempty"`
	PlanTask string `json:"planTask,omitempty"`
}

// agentAction is one of the four agent actions in the words its own refusals name it by, which
// every door it has gives; each action is described in this one place. name reads inside a
// sentence about the action, and invalidRole is what the door's refusal of the role `controller`
// (INVALID_ROLE) says the action does not do to the project's own controller, which no role names
// (agentDoor). request is the word for the request the stop makes as a single event to the
// claim's machine, which the daemon's stop and the machine's refusals name it by
// (stopAgent, postClaimEvent, operationFailure), and did is what the log line of a stop or
// a retry that ran says the caller did to the agent (answerAgentAction). The retry starts the
// agent through retryStart, the start the operator's own retry route makes too, rather than one
// event, so it leaves request empty (retryAgent, retryStart); the two recoveries write their own
// answers and log lines, and leave both empty.
//
// cutsTheTurn is what the refusal of an agent whose claim is stored working says the action would
// do to that agent's running turn (refuseInATurn), and reaches is the states the action does
// reach, which every refusal of a claim's state that ends in askAgainLater gives as a
// sentence of its own: it is the one thing a refused caller can act on, since the claim's state
// is published and this says which door that state belongs to (askAgainLater).
//
// No field says which action a paused project refuses: each door that starts a turn refuses it
// itself, 409 PROJECT_PAUSED with the pause that stands, after the door and before an event for the
// agent action is posted to its machine (refusedWhilePaused), as the operator's doors do: the
// retry before its read of the claim's state (retryAgent), and the two recoveries in the paths
// they share with the operator's door (freshSession, compact). No agent action undoes the pause,
// which the project's resume alone lifts. The stop starts nothing and is let through, as the
// operator's is.
type agentAction struct {
	name        string
	invalidRole string
	request     string
	did         string
	cutsTheTurn string
	reaches     string
}

// claimTarget is the claim of the agent an action of the agent door named, read and
// authenticated: the machine to run the effect on, the issue and role the caller spelled, which
// the route logs as the caller named them, by, who the caller is — the project's controller,
// supervise.AskedByController — and request, the caller's request carrying the step's standing,
// which the two recoveries run on (agentDoor, claimFreshSession, claimCompact).
type claimTarget struct {
	machine *supervise.Machine
	release func()
	token   claim.Token
	issue   string
	role    claim.Role
	by      supervise.Asker
	request *http.Request
}

// agentDoor is the door all four agent actions come through — the two recoveries
// (claimFreshSession, claimCompact) and the two that stop and retry an agent (stopAgent,
// retryAgent). The controller names an agent by issue and role, optionally selecting its claim or
// plan task, rather than by a token the caller never sees, and the caller is its project's
// controller rather than the operator. The door answers every refusal of the body, the grant and
// the lookup itself, and reports false when it has; only the effect differs between the four.
//
// The controller's grant is the one grant it takes, and the controller reaches every agent of its
// project. Every other grant, an architect's or a phase worker's, is refused 403
// CONTROLLER_REQUIRED before the claim is looked up, so nothing of any claim is read or changed
// for it.
//
// The controller is refused its own agent here and nowhere else: the token is the claim of the
// agent that works the role's step of the issue (workerToken), which the issue's role names, or
// the claim the body names, which must be an agent's claim of the issue (claim.AgentToken refuses
// the controller's name); no issue's role spells the controller's token (claim.ControllerToken),
// so neither can name it. That claim is read from the record once the grant is the controller's,
// so nothing of any claim is read for another grant.
//
// For the step's worker, compaction and fresh session check that the claim still works the
// step (worksStep, supervise.Standing). The machine checks under its lock before acting.
// If the step moved, the check refuses with ErrStepLeft.
// A claim the body names must hold the role the body names (409 CLAIM_NOT_OF_ROLE). One
// that is not the step's worker does not depend on which claim works the step.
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
	// The claim the body names is judged by its form here, with the body's other fields: that form
	// reads nothing of any claim. The record is read only below the controller's grant.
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
	if !grant.Controller {
		s.writeFailure(w, r, http.StatusForbidden, "CONTROLLER_REQUIRED", op.name+" requires a controller grant")
		return claimTarget{}, false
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
		// The claim the body names is the agent the request means, whichever step it works.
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
	by := supervise.AskedByController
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
	if req.Claim != "" {
		if held := m.View().Role; held != role {
			s.writeFailure(w, r, http.StatusConflict, "CLAIM_NOT_OF_ROLE", fmt.Sprintf(
				"claim %s holds the role %s of %s, not %s: name the role it holds", token, held, req.Issue, role))
			release()
			return claimTarget{}, false
		}
	}
	request := r
	if token == worker {
		request = r.WithContext(supervise.Standing(r.Context(), s.worksStep(req.Issue, role, req.PlanTask, token)))
	}
	return claimTarget{machine: m, release: release, token: token, issue: req.Issue, role: role, by: by, request: request}, true
}

// ambiguousRoleClaims is the sorted tokens of role's claims of issue that are not over when there
// are two or more. A server with no supervisor holds no claims, so no role of it is ambiguous.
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
		// #8921 port: leaves out a claim once it is over (follow-up commit on this rehearsal)
		if c.Role == role && !supervise.ClaimOver(&c) {
			tokens = append(tokens, string(c.Token))
		}
	}
	if len(tokens) < 2 {
		return nil, nil
	}
	slices.Sort(tokens)
	return tokens, nil
}

// roleList is the roles a claim can be on as a refusal names them: Legion's six, in claim.Roles'
// order, then ", or a role of this deployment", which stands for each role the deployment
// defines, the role a claim of an issue's step is on. Those are the roles this door and the
// operator's spawn route take (claim.IsRole); the list names none of the deployment's roles.
func roleList() string {
	names := make([]string, 0, len(claim.Roles))
	for _, role := range claim.Roles {
		names = append(names, string(role))
	}
	return strings.Join(names, ", ") + ", or a role of this deployment"
}
