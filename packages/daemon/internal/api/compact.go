package api

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/redact"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

type CompactResponse struct {
	Compacted bool   `json:"compacted"`
	Reason    string `json:"reason,omitempty"`
}

const reasonBound = 200

const (
	claimNotRunning  = "CLAIM_NOT_RUNNING"
	claimNotOnOmp    = "CLAIM_NOT_ON_OMP"
	compactionFailed = "COMPACTION_FAILED"
)

const compactInstructions = "Write the summary as text. " +
	"Keep what the rest of this task needs: the task itself, the decisions you made, the files you changed, " +
	"the commands you ran and what they answered, and what is still open. " +
	"Keep every issue key, file path, branch name, commit id and pull request number you still need. " +
	"Drop the full text of a file you read and the full output of a command that passed."

var compactOp = agentAction{
	name:               "a compaction",
	invalidRole:        "the controller does not compact its own session",
	checksStepStanding: true,
	cutsTheTurn:        "Oh My Pi refuses a compaction's handoff in that turn",
	reaches:            "A compaction reaches an agent that is ready or idle",
}

func (s *server) claimCompact(w http.ResponseWriter, r *http.Request) {
	target, ok := s.agentDoor(w, r, compactOp)
	if !ok {
		return
	}
	defer target.release()
	answer, ok := s.compact(w, target.request, target.machine, target.token, target.by)
	if !ok {
		return
	}
	s.log.Info("api: "+callerName(target.by)+" compacted an agent's session", "claim", target.token, "issue", target.issue,
		"role", target.role, "compacted", answer.Compacted, "reason", answer.Reason)
	s.writeAnswer(w, r, AnswerCompact, http.StatusOK, answer)
}

func (s *server) compactClaim(w http.ResponseWriter, r *http.Request) {
	token := claim.Token(r.PathValue("token"))
	m, release, ok := s.operatorMachine(w, r, token)
	if !ok {
		return
	}
	defer release()
	answer, ok := s.compact(w, r, m, token, supervise.AskedByOperator)
	if !ok {
		return
	}
	s.operatorDone(r, token)
	s.log.Info("api: the operator compacted a claim's session", "claim", token,
		"compacted", answer.Compacted, "reason", answer.Reason)
	s.writeUnparsedAnswer(w, r, http.StatusOK, answer)
}

func (s *server) compact(w http.ResponseWriter, r *http.Request, m *supervise.Machine, token claim.Token,
	by supervise.Asker) (CompactResponse, bool) {
	c := m.Claim()
	launchersRun := s.agentRun != nil && s.agentRun(token, c.Generation)
	backend := c.RecordedSessionBackend()
	if backend == "" && s.backend != nil {
		backend = s.backend(c.Role)
	}
	if !launchersRun && runtime.Of(backend) != runtime.BackendOmp {
		s.refuseCompactBackend(w, r, token, backend)
		return CompactResponse{}, false
	}
	ctx, decided := s.decision(r, token)
	defer decided()
	if s.stopped(w, r, "compact") || s.releaseRefused(w, r, "compact") {
		return CompactResponse{}, false
	}
	if s.refusedWhilePaused(w, r, "compact", m.View().Claim) {
		return CompactResponse{}, false
	}
	if launchersRun {
		compacted, reason, err := s.agentOrders.Compact(ctx, token, c.Generation, compactInstructions)
		if err != nil {
			s.refuseOrder(w, r, m, token, compactOp, err)
			return CompactResponse{}, false
		}
		return CompactResponse{Compacted: compacted, Reason: boundReason(reason)}, true
	}
	var backendRefusal *supervise.CompactBackendError
	switch err := m.Compact(ctx, compactInstructions); {
	case err == nil:
		return CompactResponse{Compacted: true}, true
	case errors.As(err, &backendRefusal):
		s.refuseCompactBackend(w, r, token, backendRefusal.Backend)
		return CompactResponse{}, false
	case errors.Is(err, supervise.ErrCompactInstructions):
		s.logFailure("api: the compaction carried no instructions", "claim", token, "error", err)
		s.writeFailure(w, r, http.StatusInternalServerError, compactionFailed, err.Error())
		return CompactResponse{}, false
	case errors.Is(err, supervise.ErrCompactNotTaken):
		s.log.Warn("api: the claim was not taken for a compaction", "claim", token, "error", err)
		s.writeFailure(w, r, http.StatusConflict, compactionFailed, err.Error())
		return CompactResponse{}, false
	case errors.Is(err, supervise.ErrCompactNotEnded):
		s.logFailure("api: the compaction ended and the claim could not be given back", "claim", token, "error", err)
		s.writeFailure(w, r, http.StatusInternalServerError, compactionFailed, err.Error())
		return CompactResponse{}, false
	case errors.Is(err, supervise.ErrCompactProcessGone):
		s.log.Warn("api: the claim lost its process while its session was being compacted", "claim", token)
		s.writeFailure(w, r, http.StatusConflict, compactionFailed, fmt.Sprintf(
			"%s lost its process while its session was being compacted: it was not given back, and the task it owes was not sent. %s", token, askAgainLater))
		return CompactResponse{}, false
	default:
		var refused *supervise.RefusedError
		if errors.As(err, &refused) {
			return CompactResponse{}, s.refuseState(w, r, m, token, refused.State, m.View())
		}
		reason := boundReason(runtime.RefusalReason(err))
		if reason == "" {
			reason = boundReason(err.Error())
		}
		s.log.Warn("api: the claim's session was not compacted; the claim is back and whatever task it owes was sent again",
			"claim", token, "reason", reason)
		return CompactResponse{Reason: reason}, true
	}
}

func (s *server) refuseCompactBackend(w http.ResponseWriter, r *http.Request, token claim.Token, backend runtime.Backend) {
	name := runtime.Backends[backend].Name
	if name == "" {
		name = string(backend)
	}
	s.writeFailure(w, r, http.StatusConflict, claimNotOnOmp, fmt.Sprintf(
		"%s runs on %s, which has no Oh My Pi session to compact; %s is what starts it again",
		token, name, freshSessionName))
}

func boundReason(text string) string {
	kept, cut := redact.Bytes(text, reasonBound)
	if cut {
		return kept + "…"
	}
	return kept
}

func (s *server) refuseState(w http.ResponseWriter, r *http.Request, m *supervise.Machine, token claim.Token,
	state supervise.ClaimState, view supervise.ClaimView) bool {
	switch {
	case state == supervise.StateWorking && view.State != supervise.StateWorking:
		s.refuseMovedClaim(w, r, token, compactOp)
	case state == supervise.StateWorking && view.Compacting:
		s.writeFailure(w, r, http.StatusConflict, claimInATurn, fmt.Sprintf(
			"%s is being compacted already. %s. %s", token, compactOp.reaches, askAgainLater))
	case state == supervise.StateWorking:
		if s.refuseWorkingClaim(w, r, m, token, view, compactOp) {
			return false
		}
		if view.Role == claim.RoleController {
			s.refuseDeadController(w, r, token)
			return false
		}
		s.refuseNotRunning(w, r, token, overADeadProcess, view.Claim)
	case startsAgain(state):
		s.refuseNotRunning(w, r, token, string(state), view.Claim)
	default:
		s.writeFailure(w, r, http.StatusConflict, claimUnsettled, fmt.Sprintf(
			"%s is %s. %s. %s", token, state, compactOp.reaches, askAgainLater))
	}
	return false
}

const overADeadProcess = "stored working over a process that is no longer running"

func (s *server) refuseNotRunning(w http.ResponseWriter, r *http.Request, token claim.Token, doing string, c supervise.Claim) {
	s.writeFailure(w, r, http.StatusConflict, claimNotRunning, fmt.Sprintf(
		"%s is %s, so it runs no Oh My Pi session to compact; %s starts it again instead",
		token, doing, startsAgainName(c.Role)))
}

func (s *server) refuseDeadController(w http.ResponseWriter, r *http.Request, token claim.Token) {
	s.writeFailure(w, r, http.StatusConflict, claimNotRunning, fmt.Sprintf(
		"%s is %s, so it runs no Oh My Pi session to compact. The operator starts it again: `legion claims stop --claim %s`, after which the keeper launches the queued controller",
		token, overADeadProcess, token))
}

const freshSessionName = "fresh_session (`legion claims retry --fresh-session`)"

const controllerKeeperName = "the daemon's controller keeper"

func startsAgainName(role claim.Role) string {
	if role == claim.RoleController {
		return controllerKeeperName
	}
	return freshSessionName
}
