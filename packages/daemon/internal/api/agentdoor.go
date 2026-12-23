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

// ClaimRequest names an agent by claim token. Deployed callers also send issue and role,
// optionally selecting a claim or plan task.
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
type agentAction struct {
	name                 string
	invalidRole          string
	request              string
	did                  string
	refusesATurn         bool
	controllerPassesHold bool
	checksStepStanding   bool
	startsTheAgent       bool
	cutsTheTurn          string
	reaches              string
	liveStates           string
}

// claimTarget holds the target's pinned machine, its recorded address, and the caller's
// request with its step standing. by is the source the controller's suspension records
// and what decides which suspensions refuse the action (supervise.Claim.HeldAgainst).
type claimTarget struct {
	machine *supervise.Machine
	release func()
	token   claim.Token
	issue   string
	role    claim.Role
	by      supervise.SuspendSource
	request *http.Request
}

// agentDoor is the door all six agent actions come through — the two recoveries
// (claimFreshSession, claimCompact) and the four that stop, retry, suspend and resume an agent
// (stopAgent, retryAgent, suspendAgent, resumeAgent). The door authenticates the controller
// before reading the target claim; only the effect differs.
//
// The controller's grant is the one grant it takes, and the controller reaches every agent of its
// project. Every other grant, an architect's or a phase worker's, is refused 403
// CONTROLLER_REQUIRED before the claim is looked up, so nothing of any claim is read or changed
// for it.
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
// A claim-only call reads the claim's issue and role without choosing an agent by role.
// The two recovery actions also read whether the claim works a step before pinning
// the machine. The machine rechecks that standing before it acts.
func (s *server) agentDoor(w http.ResponseWriter, r *http.Request, op agentAction) (claimTarget, bool) {
	var req ClaimRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) ||
		!s.requireFailureFields(w, r, field{"grantId", req.GrantID}) {
		return claimTarget{}, false
	}
	claimOnly := req.Claim != "" && req.Issue == "" && req.Role == "" && req.PlanTask == ""
	role := claim.Role(req.Role)
	if !claimOnly && !s.validateLegacyAgentRequest(w, r, op, req, role) {
		return claimTarget{}, false
	}
	grant, ok := s.redeem(w, r, req.GrantID)
	if !ok {
		return claimTarget{}, false
	}
	if !grant.Controller {
		s.writeFailure(w, r, http.StatusForbidden, "CONTROLLER_REQUIRED", op.name+" requires a controller grant")
		return claimTarget{}, false
	}
	token := claim.Token(req.Claim)
	request := r
	if claimOnly {
		c, found, err := s.supervisor.ClaimOfProject(r.Context(), token)
		if err != nil {
			s.logRequestFailure(r, err, "api: read the agent's claim")
			s.writeFailure(w, r, http.StatusInternalServerError, "CLAIM_READ_FAILED", "the daemon could not read claim "+string(token))
			return claimTarget{}, false
		}
		if !found || c.Project != s.project || !claim.IsIssueKey(c.Issue) || !claim.IsRole(c.Role) {
			s.writeFailure(w, r, http.StatusNotFound, "NO_CLAIM", "no claim "+string(token))
			return claimTarget{}, false
		}
		req.Issue, role = c.Issue, c.Role
		if op.checksStepStanding {
			standing := s.claimStepStanding(req.Issue, role, token)
			works, err := standing(r.Context())
			if err != nil {
				s.logRequestFailure(r, err, "api: read the agent's step")
				s.writeFailure(w, r, http.StatusInternalServerError, "CLAIM_READ_FAILED", "the daemon could not read the step of claim "+string(token))
				return claimTarget{}, false
			}
			if works {
				request = r.WithContext(supervise.Standing(r.Context(), standing))
			}
		}
	} else {
		worker, ok := s.legacyAgentWorker(w, r, op, req, role)
		if !ok {
			return claimTarget{}, false
		}
		if token == "" {
			token = worker
		}
		if token == worker {
			request = r.WithContext(supervise.Standing(r.Context(), s.worksStep(req.Issue, role, req.PlanTask, token)))
		}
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
		if claimOnly && (view.Project != s.project || view.Issue != req.Issue || view.Role != role) {
			s.writeFailure(w, r, http.StatusNotFound, "NO_CLAIM", "no claim "+string(token))
			release()
			return claimTarget{}, false
		} else if req.Claim != "" && view.Role != role {
			s.writeFailure(w, r, http.StatusConflict, "CLAIM_NOT_OF_ROLE", fmt.Sprintf(
				"claim %s holds the role %s of %s, not %s: name the role it holds", token, view.Role, req.Issue, role))
			release()
			return claimTarget{}, false
		}
		if !op.controllerPassesHold {
			if err := view.HeldAgainst(by); err != nil {
				s.refuseHold(w, r, token, op, by, err, nothingChanged)
				release()
				return claimTarget{}, false
			}
		}
	}
	return claimTarget{machine: m, release: release, token: token, issue: req.Issue, role: role, by: by, request: request}, true
}

func (s *server) validateLegacyAgentRequest(w http.ResponseWriter, r *http.Request, op agentAction, req ClaimRequest, role claim.Role) bool {
	if !s.requireFailureFields(w, r, field{"issue", req.Issue}, field{"role", req.Role}) {
		return false
	}
	if !claim.IsIssueKey(req.Issue) {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_ISSUE", "issue must be a Dispatch issue key")
		return false
	}
	if !claim.IsRole(role) {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_ROLE", fmt.Sprintf(
			"role must be one of %s; the project's controller is none of them, and %s",
			roleList(), op.invalidRole))
		return false
	}
	if req.Claim != "" {
		_, agent, cut := claim.Token(req.Claim).Cut()
		if of, err := claim.AgentToken(s.project, req.Issue, agent); !cut || err != nil || of != claim.Token(req.Claim) {
			s.writeFailure(w, r, http.StatusBadRequest, "INVALID_CLAIM", fmt.Sprintf(
				"claim %s is no claim of %s: name the token of an agent of the issue, as a notice names it, or leave claim out to reach the claim that works the %s's step",
				req.Claim, req.Issue, role))
			return false
		}
	}
	return true
}

func (s *server) legacyAgentWorker(w http.ResponseWriter, r *http.Request, op agentAction, req ClaimRequest, role claim.Role) (claim.Token, bool) {
	worker, err := s.workerToken(r.Context(), req.Issue, role, req.PlanTask)
	var several *tasksOfRole
	var notOfRole *planTaskNotOfRole
	if errors.As(err, &notOfRole) {
		s.writeFailure(w, r, http.StatusConflict, "PLAN_TASK_NOT_OF_ROLE", notOfRole.Error())
		return "", false
	}
	if req.Claim == "" && req.PlanTask == "" {
		tokens, readErr := s.ambiguousRoleClaims(r.Context(), req.Issue, role)
		if readErr != nil {
			s.logFailure("api: read claims for role selection", "issue", req.Issue, "role", role, "error", readErr)
			s.writeFailure(w, r, http.StatusInternalServerError, "CLAIM_READ_FAILED", readErr.Error())
			return "", false
		}
		if len(tokens) > 0 {
			s.writeFailure(w, r, http.StatusConflict, "CLAIM_REQUIRED", fmt.Sprintf(
				"role %s of %s has multiple claims: %s; name the claim token", role, req.Issue, strings.Join(tokens, ", ")))
			return "", false
		}
	}
	switch {
	case errors.As(err, &several) && req.Claim == "":
		s.writeFailure(w, r, http.StatusConflict, "TASK_REQUIRED", several.Error())
		return "", false
	case errors.As(err, &several):
		return "", true
	case err != nil:
		s.logFailure("api: build the claim token of "+op.name, "issue", req.Issue, "role", role, "error", err)
		s.writeFailure(w, r, http.StatusInternalServerError, "CLAIM_TOKEN_FAILED", err.Error())
		return "", false
	default:
		return worker, true
	}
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
