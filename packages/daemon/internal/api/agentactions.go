package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type AgentActionResponse struct {
	State             string `json:"state"`
	Claim             string `json:"claim,omitempty"`
	SuspendedBy       string `json:"suspendedBy,omitempty"`
	SuspensionHeld    bool   `json:"suspensionHeld,omitempty"`
	SuspensionHeldBy  string `json:"suspensionHeldBy,omitempty"`
	PhaseNotRestarted string `json:"phaseNotRestarted,omitempty"`
}

const suspendedByOperator = "SUSPENDED_BY_OPERATOR"

const (
	nothingChanged         = "is refused and nothing of the claim changed"
	itsSuspensionTakenOver = "went no further than its own suspension of the agent, which that suspension then took over, and the agent keeps the session its claim recorded"
	sessionLeftBehind      = "went no further than leaving behind the session the claim recorded before that suspension took the agent over, so the agent starts in a new session once it is started"
)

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
		reaches:     "A retry reaches an agent that failed and one that a stop retired",
	}
	suspendOp = agentAction{
		name:        "a suspension",
		invalidRole: "the controller does not suspend its own agent",
		request:     "suspend",
		did:         "suspended",
	}
	resumeOp = agentAction{
		name:           "a resume",
		invalidRole:    "the controller does not resume its own agent",
		request:        "resume",
		did:            "resumed",
		refusesATurn:   true,
		startsTheAgent: true,
		architectOwns:  true,
		ownAct:         "resumes the agents",
		reaches:        "A resume reaches a suspended agent: the controller's every one but one the operator's own suspension holds",
	}
)

func callerName(by supervise.SuspendSource) string {
	switch by {
	case supervise.SuspendedByController:
		return "the controller"
	case supervise.SuspendedByOperator:
		return "the operator"
	default:
		return fmt.Sprintf("a caller of source %q, which no door of the agent actions lets in", by)
	}
}

func (s *server) stopAgent(w http.ResponseWriter, r *http.Request) {
	s.agentEventAction(w, r, stopOp, func(_ http.ResponseWriter, _ *http.Request, target claimTarget) (supervise.Event, bool) {
		return supervise.RequestStop{Claim: target.token, By: target.by, Asked: true}, true
	})
}

func (s *server) suspendAgent(w http.ResponseWriter, r *http.Request) {
	s.agentEventAction(w, r, suspendOp, func(_ http.ResponseWriter, _ *http.Request, target claimTarget) (supervise.Event, bool) {
		return supervise.RequestSuspend{Claim: target.token, Reason: callerName(target.by) + " suspended it", By: target.by, Asked: true}, true
	})
}

func (s *server) resumeAgent(w http.ResponseWriter, r *http.Request) {
	s.agentEventAction(w, r, resumeOp, func(w http.ResponseWriter, r *http.Request, target claimTarget) (supervise.Event, bool) {
		if s.releaseRefused(w, r, "resume") || s.refusedWhilePaused(w, r, "resume", target.machine.View().Claim) {
			return nil, false
		}
		issue, architect := target.issue, target.architect
		resume := supervise.RequestResume{Claim: target.token, By: target.by, Architect: architect}
		if architect != "" {
			resume.AdmissionContext = func(ctx context.Context) context.Context {
				return store.WithClaimAdmissionCheck(ctx, func(ctx context.Context, tx pgx.Tx) error {
					return record.RequireOwningArchitect(ctx, s.records, tx, s.project, issue, architect)
				})
			}
		}
		return resume, true
	})
}

const suspendedByController = "SUSPENDED_BY_CONTROLLER"

func placerName(by supervise.SuspendSource) string {
	switch by {
	case supervise.SuspendedByController:
		return "the project's controller"
	case supervise.SuspendedByUnknown, "":
		return "a placer this daemon's record does not name (a suspension older than that record), whom the operator or the controller stands for"
	}
	return fmt.Sprintf("the daemon (%s)", by)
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
	status, notRestarted, _, ok := s.retryStart(w, r, target.machine, target.token, false, "", target.by)
	if !ok {
		return
	}
	s.answerAgentAction(w, r, target, retryOp.did, status, notRestarted)
}

func (s *server) agentEventAction(w http.ResponseWriter, r *http.Request, op agentAction,
	event func(http.ResponseWriter, *http.Request, claimTarget) (supervise.Event, bool)) {
	target, ok := s.agentDoor(w, r, op)
	if !ok {
		return
	}
	defer target.release()
	ev, ok := event(w, r, target)
	if !ok {
		return
	}
	if op.startsTheAgent {
		underWay, stopping, err := s.startUnderWay(r, target.machine, target.token, op.request, ev)
		switch {
		case stopping != "":
			s.refuse(w, r, http.StatusServiceUnavailable, stopping)
		case underWay, errors.Is(err, supervise.ErrSuspendHeld):
			s.answerAgentAction(w, r, target, op.did, http.StatusAccepted, "")
		case err != nil:
			s.refuseAgentAction(w, r, target, err, op)
		default:
			s.answerAgentAction(w, r, target, op.did, http.StatusOK, "")
		}
		return
	}
	posted, err := s.postClaimEvent(w, r, target.machine, target.token, op.request, ev)
	if !posted {
		return
	}
	status := http.StatusOK
	if errors.Is(err, supervise.ErrSuspendHeld) {
		status = http.StatusAccepted
	} else if err != nil {
		s.refuseAgentAction(w, r, target, err, op)
		return
	}
	s.answerAgentAction(w, r, target, op.did, status, "")
}

func (s *server) refuseAgentAction(w http.ResponseWriter, r *http.Request, target claimTarget, err error, op agentAction) {
	var refused *supervise.RefusedError
	var architectHold *supervise.ArchitectResumeHoldError
	var ownerRefused *record.ArchitectActRefused
	switch {
	case errors.As(err, &ownerRefused):
		s.refusePodOwner(w, r, target.architect, target.issue, op.ownAct, " Nothing of the claim changed.", ownerRefused)
	case holdRefusal(err):
		s.refuseHoldOf(w, r, target.token, op, target.caller(), err, nothingChanged)
	case errors.As(err, &architectHold):
		placer := placerName(architectHold.By)
		s.writeFailure(w, r, http.StatusConflict, suspendedByController, fmt.Sprintf(
			"%s is held by a suspension that %s placed, which the architect's resume does not lift, so a resume by %s %s. "+
				"The architect lifts only a suspension the daemon placed on its issue's agents; ask %s to resume it",
			target.token, placer, target.caller(), nothingChanged, placer))
	case op.refusesATurn && errors.As(err, &refused) && refused.State == supervise.StateWorking:
		s.refuseClaimInATurn(w, r, target.token, op)
	default:
		s.operationFailure(w, r, target.by, op.request, target.token, err)
	}
}

func holdRefusal(err error) bool {
	_, _, _, held := holdSentences("", err)
	return held
}

func (s *server) refuseHold(w http.ResponseWriter, r *http.Request, token claim.Token, op agentAction, by supervise.SuspendSource,
	err error, outcome string) {
	s.refuseHoldOf(w, r, token, op, callerName(by), err, outcome)
}

func (s *server) refuseHoldOf(w http.ResponseWriter, r *http.Request, token claim.Token, op agentAction, caller string,
	err error, outcome string) {
	code, heldBy, lifts, held := holdSentences(token, err)
	if !held {
		s.logFailure("api: a refusal of a hold that no answer of the agent door decides", "claim", token, "error", err)
		s.refuse(w, r, http.StatusInternalServerError, fmt.Sprintf(
			"%s by %s of %s met a refusal this daemon has no answer for: %v", op.name, caller, token, err))
		return
	}
	s.writeFailure(w, r, http.StatusConflict, code, fmt.Sprintf(
		"%s is %s, so %s by %s %s. %s", token, heldBy, op.name, caller, outcome, lifts))
}

func holdSentences(token claim.Token, err error) (code, heldBy, lifts string, held bool) {
	if !errors.Is(err, supervise.ErrOperatorHolds) {
		return "", "", "", false
	}
	return suspendedByOperator, "held by the operator's own suspension, which only the operator lifts",
		"Ask the operator: `legion claims resume --claim " + string(token) + "` is theirs to run", true
}

func (s *server) refuseClaimInATurn(w http.ResponseWriter, r *http.Request, token claim.Token, op agentAction) {
	s.writeFailure(w, r, http.StatusConflict, claimInATurn, fmt.Sprintf(
		"%s is stored working, and %s reaches no agent in a turn. %s. %s", token, op.name, op.reaches, askAgainLater))
}

func (s *server) answerAgentAction(w http.ResponseWriter, r *http.Request, target claimTarget, did string, status int, notRestarted string) {
	view := target.machine.View().Claim
	answer := AgentActionResponse{
		State:             string(view.State),
		SuspensionHeld:    view.SuspensionHeld,
		SuspensionHeldBy:  string(view.SuspensionHeldBy),
		PhaseNotRestarted: notRestarted,
	}
	if did == stopOp.did {
		answer.Claim = string(target.token)
	}
	if view.State == supervise.StateSuspended {
		answer.SuspendedBy = string(view.SuspendedBy)
	}
	s.log.Info("api: "+target.caller()+" "+did+" an agent", "claim", target.token, "issue", target.issue, "role", target.role,
		"state", answer.State, "suspendedBy", answer.SuspendedBy, "suspensionHeldBy", answer.SuspensionHeldBy, "status", status,
		"phaseNotRestarted", notRestarted)
	s.writeAnswer(w, r, AnswerAgentAction, status, answer)
}
