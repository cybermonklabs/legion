package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type AgentActionResponse struct {
	State             string `json:"state"`
	Claim             string `json:"claim,omitempty"`
	stored            supervise.ClaimState
	PhaseNotRestarted string `json:"phaseNotRestarted,omitempty"`
}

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

func callerName(by supervise.Asker) string {
	switch by {
	case supervise.AskedByController:
		return "the controller"
	case supervise.AskedByOperator:
		return "the operator"
	default:
		return fmt.Sprintf("a caller of source %q, which no door of the agent actions lets in", by)
	}
}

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
	if target.by == supervise.AskedByController && target.machine.View().RunsNothing() {
		ctx, decided := s.decision(r, target.token)
		err := target.machine.ClearRunnerExitForControllerRetry(pg.Worker(ctx, pg.ClassAPI))
		decided()
		if err != nil {
			s.operationFailure(w, r, target.by, "retry", target.token, err)
			return
		}
	}
	status, notRestarted, _, ok := s.retryStart(w, r, target.machine, target.token, false, target.by)
	if !ok {
		return
	}
	s.answerAgentAction(w, r, target, retryOp.did, status, notRestarted)
}

func (s *server) refuseClaimInATurn(w http.ResponseWriter, r *http.Request, token claim.Token, op agentAction) {
	s.writeFailure(w, r, http.StatusConflict, claimInATurn, fmt.Sprintf(
		"%s is stored working, and %s reaches no agent in a turn. %s. %s", token, op.name, op.reaches, askAgainLater))
}

func (s *server) answerAgentAction(w http.ResponseWriter, r *http.Request, target claimTarget, did string, status int, notRestarted string) {
	answer := agentActionAnswer(target.machine.View().Claim, notRestarted)
	if did == stopOp.did {
		answer.Claim = string(target.token)
	}
	s.log.Info("api: "+callerName(target.by)+" "+did+" an agent", "claim", target.token, "issue", target.issue, "role", target.role,
		"state", answer.State, "status", status, "phaseNotRestarted", notRestarted)
	s.writeAnswer(w, r, AnswerAgentAction, status, answer)
}

func agentActionAnswer(c supervise.Claim, notRestarted string) AgentActionResponse {
	return AgentActionResponse{State: string(ClaimWordOf(c.State)), stored: c.State, PhaseNotRestarted: notRestarted}
}

func (s *server) removedSuspensionRoute(w http.ResponseWriter, r *http.Request) {
	s.writeFailure(w, r, http.StatusGone, "ROUTE_REMOVED",
		"This route is removed: stop an agent with stop, start it again in its session with retry, or start it in a new session with fresh_session.")
}
