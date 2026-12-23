package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// AgentActionResponse is what two of the agent door's four agent actions answer — the
// controller's stop and retry (stopAgent, retryAgent): the claim's state after the request, read
// from its machine's published view as every operator request on an agent reads it
// (claimRequest).
//
// `phaseNotRestarted` came with the claim start entry, and a plugin below that entry is served the
// body without it (shapeAnswer).
type AgentActionResponse struct {
	// State is the claim's word after the request (ClaimWordOf): queued after a stop, its session
	// ended; starting after a retry the claim's own machine ran; and still failed to start or
	// queued after a retry of a phase worker, whose start the issue's phase queued and runs once
	// that start comes (the 202 answer, retryStart). A caller below the claim-words entry is served
	// the stored state instead (shapeAnswer), which is why the answer keeps it beside the word.
	State string `json:"state"`
	// Claim is the token of the stopped claim, present on a stop answer.
	Claim string `json:"claim,omitempty"`
	// stored is the state the claim is stored in, which only a caller below the claim-words entry
	// is served.
	stored supervise.ClaimState
	// PhaseNotRestarted is what the controller's retry did that the state cannot say, and absent
	// everywhere else: the retry of a failed or queued phase worker whose phase's start the
	// workflow queued behind its issue's admission slot, which the issue does not hold, so the
	// claim stays failed or queued until the slot comes (slotWait.stays, retryStart). A caller
	// below claimStartContract is served the answer without it (shapeAnswer).
	PhaseNotRestarted string `json:"phaseNotRestarted,omitempty"`
}

// The two lifecycle actions on an agent in the words their refusals name them by (agentAction),
// with what the log line of each says it did (answerAgentAction) and, for the stop, the request
// its one event to the claim's machine makes (stopAgent). Each takes the name and the
// refusal of the role `controller` its door gives (agentDoor). The retry refuses a claim in a turn
// from its own read of the claim's state, made before anything is asked of the machine, and names
// the states it does reach (refuseClaimInATurn). The turn's cut and the live states are the two
// recoveries' own (freshSessionOp, compactOp): a stop ends a turn by design.
var (
	stopOp = agentAction{
		name:        "a stop",
		invalidRole: "the controller does not stop its own agent",
		request:     "stop",
		did:         "stopped",
	}
	retryOp = agentAction{
		name:        "a retry",
		invalidRole: "the controller does not retry its own agent",
		did:         "retried",
		reaches:     "A retry reaches an agent that is queued or failed",
	}
)

// callerName is who came through a door of the agent actions (claimTarget.by, and the
// operator's fresh session), in the words its refusals and its log lines name it by. Each asker
// that comes through one has its own words, and any other is named as the asker it is, so a
// sentence never gives one caller's request another's name.
func callerName(by supervise.Asker) string {
	switch by {
	case supervise.AskedByController:
		return "the controller"
	case supervise.AskedByOperator:
		return "the operator"
	default:
		return fmt.Sprintf("a caller asking as %q, which no door of the agent actions lets in", by)
	}
}

// stopAgent is the agent door's `legion claims stop` (stopEvent): the agent is named by its issue
// and role and the caller authenticated as the project's controller (agentDoor), and its session
// is ended, a turn it is in cut off with it, leaving the claim queued with its session kept; the
// claim is answered as it then stands.
func (s *server) stopAgent(w http.ResponseWriter, r *http.Request) {
	target, ok := s.agentDoor(w, r, stopOp)
	if !ok {
		return
	}
	defer target.release()
	ev := supervise.RequestStop{Claim: target.token, By: target.by, Asked: true}
	posted, err := s.postClaimEvent(w, r, target.machine, target.token, stopOp.request, ev)
	if !posted {
		return
	}
	if err != nil {
		s.operationFailure(w, r, target.by, stopOp.request, target.token, err)
		return
	}
	s.answerAgentAction(w, r, target, stopOp.did, http.StatusOK, "")
}

// retryAgent is the agent door's plain `legion claims retry` (retryStart), with no fresh
// session: an agent that failed, or that is queued because a stop or the daemon ended its session,
// is started again in the session its claim recorded — a phase worker through its issue's phase,
// which hands it that phase's task, and an architect by its own machine. The store records no one
// as having stopped the agent (supervise.Machine.retire writes the claim's state alone), so an
// agent the operator stopped is retried here as one the controller stopped is. A claim stored
// working is refused as a claim in a turn (refuseClaimInATurn); every other refusal is the
// effect's own, in the words the operator's door gives it. While the project is paused it is
// refused PROJECT_PAUSED before the read of the claim's state, and nothing of the claim changes
// (refusedWhilePaused), as the operator's retry is.
func (s *server) retryAgent(w http.ResponseWriter, r *http.Request) {
	target, ok := s.agentDoor(w, r, retryOp)
	if !ok {
		return
	}
	defer target.release()
	if s.releaseRefused(w, r, "retry") || s.refusedWhilePaused(w, r, "retry", target.machine.View().Claim) {
		return
	}
	if target.machine.View().State == supervise.StateWorking {
		s.refuseClaimInATurn(w, r, target.token, retryOp)
		return
	}
	status, notRestarted, _, ok := s.retryStart(w, r, target.machine, target.token, false, target.by)
	if !ok {
		return
	}
	s.answerAgentAction(w, r, target, retryOp.did, status, notRestarted)
}

// refuseClaimInATurn is the retry's refusal of a claim stored working (claimInATurn): it reaches
// no agent in a turn, and the code is the one both recoveries give a claim stored working, so the
// caller reads one code for it whichever action it asked. The sentence names the states the
// action reaches and sends the caller to the state (askAgainLater).
func (s *server) refuseClaimInATurn(w http.ResponseWriter, r *http.Request, token claim.Token, op agentAction) {
	s.writeFailure(w, r, http.StatusConflict, claimInATurn, fmt.Sprintf(
		"%s is stored working, and %s reaches no agent in a turn. %s. %s", token, op.name, op.reaches, askAgainLater))
}

// answerAgentAction writes the claim's state after the caller's action (AgentActionResponse) under
// status, with the retry's sentence where it has one (notRestarted), as the answer the agent
// actions' row of the table names (AnswerAgentAction), and logs what the caller did to which agent,
// as the caller named it.
func (s *server) answerAgentAction(w http.ResponseWriter, r *http.Request, target claimTarget, did string, status int, notRestarted string) {
	answer := agentActionAnswer(target.machine.View().Claim, notRestarted)
	if did == stopOp.did {
		answer.Claim = string(target.token)
	}
	s.log.Info("api: "+callerName(target.by)+" "+did+" an agent", "claim", target.token, "issue", target.issue, "role", target.role,
		"state", answer.State, "status", status, "phaseNotRestarted", notRestarted)
	s.writeAnswer(w, r, AnswerAgentAction, status, answer)
}

// agentActionAnswer is the agent actions' answer of c, the claim as its machine holds it after the
// caller's action, with the retry's sentence where it has one (notRestarted).
func agentActionAnswer(c supervise.Claim, notRestarted string) AgentActionResponse {
	return AgentActionResponse{State: string(ClaimWordOf(c.State)), stored: c.State, PhaseNotRestarted: notRestarted}
}

// removedSuspensionRoute answers a released caller's call of a route that suspended, resumed or
// forgot the session of one agent, which this daemon no longer serves: the controller's
// `agents/suspend` and `agents/resume`, which pi-legion v25.5.0 calls, and the operator's
// `claims/{token}/suspend`, `claims/{token}/resume` and `claims/{token}/forget-session`, which the
// `legion` CLI of legion-v28.13.1 calls. No stored state keeps an agent stopped any more: an issue
// in backlog wants no agents, and a fresh session is the retry's. So the route reads no body and
// changes nothing, and answers 410 ROUTE_REMOVED with what to do instead, as removedChildRoute
// does: an older plugin's tool gives its agent the code and the reason of any 4xx as the result of
// the call.
func (s *server) removedSuspensionRoute(w http.ResponseWriter, r *http.Request) {
	s.writeFailure(w, r, http.StatusGone, "ROUTE_REMOVED", "This route is removed: Legion has no suspend, resume or forget-session "+
		"action any more. To stop an issue's work, move the issue to backlog in Dispatch; move it back to todo to start it "+
		"again. To end one agent, stop it. To start an agent again, retry it; to start it in a new session, ask for a fresh "+
		"session.")
}
