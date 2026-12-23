package api

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// CompactResponse is what became of the compaction, and it is the same answer through both
// doors. Compacted is whether Oh My Pi's handoff shortened the session (stream's Conn.Compact);
// Reason is why it did not, which is Oh My Pi's own words for a handoff it refused ("Cannot hand
// off while a response is in progress", "Nothing to hand off (already compacted)"), the daemon's
// for a handoff Oh My Pi answered with no document, and the daemon's for a wait that ran out or a
// transport that failed, cut to reasonBound.
//
// A compaction that did not run is this answer and not a failure status, because the operation
// still did the whole of what it promises: it asked Oh My Pi, and it gave the claim back and
// sent it the task it owes again, or nothing when it owes none (supervise's compactEnded). So
// this answer always carries the claim back, whatever it says of the compaction, and the CLI
// prints both halves of it in one line (cmd/legion's printCompaction). What it promises of the
// owed task is that nothing of the daemon's is left holding it: either the send ran, or the
// claim came back into something whose own end sends it, and none of those ends leaves the
// worker stopped. There are two shapes of that. A turn Oh My Pi started under the compaction
// leaves the claim working for it and the end sends nothing at all: that turn's end gives the
// claim back and sends the task (supervise's compactEnded, turnEnded). Where the end does
// reach the send, the send itself can hold the task back — the paced turn of a launch parked
// over the process, an open update round the worker has answered — and each of those ends of
// the daemon's own accord with the task sent (supervise's sendPending).
//
// Every other outcome is a failure status and gives the claim back nothing here: a refusal made
// before anything was asked — a claim in no state to be compacted, a Claude Code claim, a role
// the request may not name — a take that did not happen at all
// (supervise.ErrCompactNotTaken), an end the store would not write
// (supervise.ErrCompactNotEnded), a claim that lost its process under the compaction, which
// was given back nothing and sent nothing (supervise.ErrCompactProcessGone), and an end that
// found a suspension held over the claim, which took the claim in place of its agent
// (supervise.ErrCompactSuspended).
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
	name:                 "a compaction",
	invalidRole:          "the controller does not compact its own session",
	controllerPassesHold: true,
	cutsTheTurn:          "Oh My Pi refuses a compaction's handoff in that turn",
	reaches:              "A compaction reaches an agent that is ready or idle",
	liveStates:           "ready or idle",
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
	answer, ok := s.compact(w, r, m, token, supervise.SuspendedByOperator)
	if !ok {
		return
	}
	s.operatorDone(r, token)
	s.log.Info("api: the operator compacted a claim's session", "claim", token,
		"compacted", answer.Compacted, "reason", answer.Reason)
	s.writeUnparsedAnswer(w, r, http.StatusOK, answer)
}

func (s *server) compact(w http.ResponseWriter, r *http.Request, m *supervise.Machine, token claim.Token,
	by supervise.SuspendSource) (CompactResponse, bool) {
	if c := m.Claim(); s.backend != nil {
		backend, err := s.backend(r.Context(), c.Issue, c.Role)
		if err != nil {
			s.logRequestFailure(r, err, "api: the harness of a claim to compact")
			s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the harness of "+string(token))
			return CompactResponse{}, false
		}
		if runtime.Of(backend) == runtime.BackendClaude {
			s.writeFailure(w, r, http.StatusConflict, claimNotOnOmp, fmt.Sprintf(
				"%s runs on %s, which has no Oh My Pi session to compact; %s is what starts it again",
				token, runtime.Backends[runtime.BackendClaude].Name, freshSessionName))
			return CompactResponse{}, false
		}
	}
	ctx, decided := s.decision(r, token)
	defer decided()
	if s.stopped(w, r, "compact") || s.releaseRefused(w, r, "compact") {
		return CompactResponse{}, false
	}
	if s.refusedWhilePaused(w, r, "compact", m.View().Claim) {
		return CompactResponse{}, false
	}
	switch err := m.Compact(ctx, compactInstructions); {
	case err == nil:
		return CompactResponse{Compacted: true}, true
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
	case errors.Is(err, supervise.ErrCompactSuspended):
		s.log.Warn("api: a suspension held over the claim ended its compaction", "claim", token)
		s.writeFailure(w, r, http.StatusConflict, compactionFailed, fmt.Sprintf(
			"%s's session was compacted, and a suspension held over the claim ended that compaction rather than the claim coming back: it was not given back, and the task it owes was not sent. %s", token, askAgainLater))
		return CompactResponse{}, false
	default:
		var refused *supervise.RefusedError
		if errors.As(err, &refused) {
			return CompactResponse{}, s.refuseState(w, r, m, token, refused.State, m.View(), by)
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

func boundReason(text string) string {
	kept, cut := redact.Bytes(text, reasonBound)
	if cut {
		return kept + "…"
	}
	return kept
}

func (s *server) refuseState(w http.ResponseWriter, r *http.Request, m *supervise.Machine, token claim.Token,
	state supervise.ClaimState, view supervise.ClaimView, by supervise.SuspendSource) bool {
	hold := view.HeldAgainst(by)
	switch {
	case view.SuspensionHeld:
		return s.refuseHeldSuspension(w, r, token, state, view.Role, compactOp, hold)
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
		s.refuseNotRunning(w, r, token, overADeadProcess, view.Claim, hold)
	case startsAgain(state):
		s.refuseNotRunning(w, r, token, string(state), view.Claim, hold)
	default:
		s.writeFailure(w, r, http.StatusConflict, claimUnsettled, fmt.Sprintf(
			"%s is %s. %s. %s", token, state, compactOp.reaches, askAgainLater))
	}
	return false
}

const overADeadProcess = "stored working over a process that is no longer running"

func (s *server) refuseNotRunning(w http.ResponseWriter, r *http.Request, token claim.Token, doing string, c supervise.Claim,
	hold error) {
	if _, heldBy, lifts, held := holdSentences(token, hold); held {
		s.writeFailure(w, r, http.StatusConflict, claimNotRunning, fmt.Sprintf(
			"%s is %s, so it runs no Oh My Pi session to compact; it is %s. %s", token, doing, heldBy, lifts))
		return
	}
	s.writeFailure(w, r, http.StatusConflict, claimNotRunning, fmt.Sprintf(
		"%s is %s, so it runs no Oh My Pi session to compact; %s starts it again instead",
		token, doing, startsAgainName(c.Role)))
}

func (s *server) refuseDeadController(w http.ResponseWriter, r *http.Request, token claim.Token) {
	s.writeFailure(w, r, http.StatusConflict, claimNotRunning, fmt.Sprintf(
		"%s is %s, so it runs no Oh My Pi session to compact. The daemon's controller keeper ends a controller stored working only once its turn has been open longer than controller_turn_bound_minutes, and does not resume one an operator suspended, so the operator starts it again now: `legion claims suspend --claim %s`, then `legion claims resume --claim %s`",
		token, overADeadProcess, token, token))
}

const freshSessionName = "fresh_session (`legion claims retry --fresh-session`)"

const controllerKeeperName = "the daemon's controller keeper (whose resume an operator's own suspension holds)"

func startsAgainName(role claim.Role) string {
	if role == claim.RoleController {
		return controllerKeeperName
	}
	return freshSessionName
}
