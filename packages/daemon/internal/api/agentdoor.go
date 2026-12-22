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
// A role shared by multiple non-retired claims requires a claim token or a plan task.
// Every action accepts the project's controller grant. Resume also accepts the grant of the architect that owns the issue.
type ClaimRequest struct {
	GrantID  string `json:"grantId"`
	Issue    string `json:"issue"`
	Role     string `json:"role"`
	Claim    string `json:"claim,omitempty"`
	PlanTask string `json:"planTask,omitempty"`
}

// agentAction is one of the six agent actions in the words its own refusals name it by, which
// every door it has gives; each action is described in this one place. name reads inside a
// sentence about the action, and invalidRole is what the door's refusal of the role `controller`
// (INVALID_ROLE) says the action does not do to the project's own controller, which no role names
// (agentDoor). request is the word for the request the stop, the suspension and the resume each
// make as a single event to the claim's machine, which the daemon's stop and the machine's
// refusals name it by (agentEventAction, postClaimEvent, operationFailure), and did is what the
// log line of a stop, a retry, a suspension or a resume that ran says the caller did to the agent
// (answerAgentAction). The retry starts the agent through retryStart, the start the operator's
// own retry route makes too, rather than one event, so it leaves request empty (retryAgent,
// retryStart); the two recoveries write their own answers and log lines, and leave both empty.
//
// refusesATurn is whether the machine's refusal of one of those three events in state working
// is answered as a claim in a turn (refuseAgentAction, refuseClaimInATurn): the resume's
// alone is, since a resume reaches no agent in a turn, and reaches names the states it does
// reach. The stop's is not: the machine refuses a stop of an agent whose claim is working only
// for a tree's root, and that is the root's own refusal, in the machine's words
// (operationFailure). Nor is the suspension's, which is held for a turn rather than refused for it.
// The retry reaches no agent in a turn either, and refuses one from retryAgent's own read of the
// claim's state before the machine is asked anything, so it leaves refusesATurn false and names
// its states in reaches.
// controllerPassesHold is whether the controller's request is let past the operator's
// suspension at the door rather than refused there (agentDoor, supervise.Claim.HeldAgainst):
// the compaction's alone, which stops, takes over and lifts no suspension, so an agent the
// operator's suspension holds is answered by the compaction's own refusals of its claim as it
// stands, which name the operator's resume as what starts it (refuseHeldSuspension,
// refuseState, holdSentences).
//
// cutsTheTurn is what the refusal of an agent whose claim is stored working says the action would
// do to that agent's running turn (refuseInATurn), and reaches is the states the action does
// reach, which every refusal of a claim's state that ends in askAgainLater gives as a
// sentence of its own: it is the one thing a refused caller can act on, since the claim's state
// is published and this says which door that state belongs to (askAgainLater).
//
// liveStates is the live half of reaches on its own — the states of a claim in which the action
// reaches a running agent — for the one refusal that writes its own sentence around it, the
// held suspension's (refuseHeldSuspension). The two recoveries take different sets there, so
// each carries its own: a registered agent is one the fresh session suspends and the
// compaction has no session to ask yet (agentRunning, supervise's onCompact rows), and a
// sentence that named one set for both doors would be short by `registered` at one of them.
// TestEachDoorNamesTheStatesItsOwnPredicatesReach holds both fields to the predicates that
// decide them.
//
// No field says which action a paused project refuses: each door that starts a turn refuses it
// itself, 409 PROJECT_PAUSED with the pause that stands, after the door and before an event for the
// agent action is posted to its machine (refusedWhilePaused), as the operator's doors do. The
// resume refuses it in its own event builder (resumeAgent), as the operator's resume does
// (resumeEvent), the retry before its read of the claim's state (retryAgent), and the two
// recoveries in the paths they share with the operator's door (freshSession, compact). No agent
// action undoes the pause, which the project's resume alone lifts. The stop and the suspension
// start nothing and are let through, as the operator's are.
//
// startsTheAgent is whether the action's event starts the agent's session, the resume's alone:
// its answer is given once the start is under way, never once it ended (agentEventAction,
// startUnderWay, dispatch://INFRA-5649 R4), as the operator's resume is answered.
//
// architectOwns is whether the grant of the architect that owns the issue opens the action too,
// beside the controller's: the resume's alone (agentDoor, podOwner). That architect acts on its
// own issue's pod itself, and the resume of a role of that issue is how it gets a role to push
// the work in the pod where none runs, so it resumes the agents of the issue it owns. It lifts only
// a suspension the daemon placed (supervise.RequestResume.Architect): the controller's and the operator's
// decisions stand against it. ownAct is what the refusal of another issue's architect says an architect
// does of its own issue only (ISSUE_NOT_OWNED).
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

// claimTarget is the claim of the agent an action of the agent door named, read and
// authenticated: the machine to run the effect on, the issue and role the caller spelled, which
// the route logs as the caller named them, by, the source the caller asks with — the project's
// controller, supervise.SuspendedByController — which is the source its suspension records and what
// decides which suspensions refuse it (supervise.Claim.HeldAgainst), architect, the claim of the
// architect that owns the issue where that architect asked (agentAction.architectOwns), which asks
// with the controller's source and is named in its own words (caller), and request, the caller's
// request carrying the step's standing, which the two recoveries run on (agentDoor,
// claimFreshSession, claimCompact).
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

// agentDoor is the door all six agent actions come through — the two recoveries
// (claimFreshSession, claimCompact) and the four that stop, retry, suspend and resume an agent
// (stopAgent, retryAgent, suspendAgent, resumeAgent). The controller names an agent by issue and
// role, optionally selecting its claim or plan task. The door answers every refusal of the body,
// the grant and the lookup itself, and reports false when it has; only the effect differs.
//
// The controller's grant is the one grant every action takes, and the controller reaches every
// agent of its project. The resume also takes the grant of the architect that owns the issue
// (agentAction.architectOwns): the end of the owner walk from the issue, which the pod routes
// judge too (podOwner), so another architect is refused 403 ISSUE_NOT_OWNED, naming the owner,
// and an issue the daemon records nothing of 404 ISSUE_NOT_FOUND. The architect can lift only
// suspensions the daemon placed (supervise.RequestResume.Architect). Every other grant is refused before the
// claim is looked up, so nothing of any claim is read or changed for it: 403 CONTROLLER_REQUIRED,
// or at the resume 403 CONTROLLER_OR_ARCHITECT_REQUIRED.
//
// An agent the operator's suspension holds, held for a turn or landed, is refused here before the
// action asks anything (supervise.Claim.HeldAgainst, refuseHold: SUSPENDED_BY_OPERATOR). So a held
// suspension and a landed one take one code at every action, where the action's own refusals
// would give a held one the code of the claim's state (refuseHeldSuspension, refuseClaimInATurn).
// An operator's suspension that lands after this read is still the machine's to refuse, and each
// action that names its caller to the machine answers that refusal as the hold it is
// (refuseAgentAction, freshSession). The compaction never meets that refusal: the machine's
// compaction carries no caller (supervise.RequestCompact), so an agent such a suspension holds is
// answered by the compaction's own refusals of its claim's state, which name the holder's resume
// as what starts it (refuseState, holdSentences). The compaction is the one request let past such
// a suspension at this door (agentAction.controllerPassesHold).
//
// The controller is refused its own agent here and nowhere else: the token is the claim of the
// agent that works the role's step of the issue (workerToken), which the issue's role names, or
// the claim the body names, which must be an agent's claim of the issue (claim.AgentToken refuses
// the controller's name); no issue's role spells the controller's token (claim.ControllerToken),
// so neither can name it. That claim is read from the record once the grant is one the action
// takes, so nothing of any claim is read for another grant.
//
// For the step's worker, compaction and fresh session check that the claim still works the
// step (worksStep, supervise.Standing). The machine checks under its lock before acting,
// except that a fresh session's suspension checks before cancelling a start in flight.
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
	// reads nothing of any claim. The record is read only below a grant the action takes.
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

// ambiguousRoleClaims is the sorted tokens of role's non-retired claims of issue when there are
// two or more. A server with no supervisor holds no claims, so no role of it is ambiguous.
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
