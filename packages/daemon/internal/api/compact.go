package api

import (
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// CompactResponse reports whether Oh My Pi's handoff shortened the session. If it did not,
// Reason contains Oh My Pi's refusal or the daemon's description of the failure, cut to reasonBound.
//
// A 200 means the compaction handed the claim back, even when the handoff did not shorten
// the session. The claim's owed task has either been sent or will be sent by the turn or
// pending launch that owns it. A failed take or hand-back, including one where the process
// was lost, is an HTTP failure and does not promise the claim back or the task sent.
type CompactResponse struct {
	Compacted bool   `json:"compacted"`
	Reason    string `json:"reason,omitempty"`
}

// reasonBound caps Oh My Pi's words in the answer, which can reach a controller's next prompt.
const reasonBound = 200

const (
	claimNotRunning  = "CLAIM_NOT_RUNNING"
	claimNotOnOmp    = "CLAIM_NOT_ON_OMP"
	compactionFailed = "COMPACTION_FAILED"
)

// compactInstructions is the focus Oh My Pi's handoff prompt carries (shimwire.Handoff).
const compactInstructions = "Write the summary as text. " +
	"Keep what the rest of this task needs: the task itself, the decisions you made, the files you changed, " +
	"the commands you ran and what they answered, and what is still open. " +
	"Keep every issue key, file path, branch name, commit id and pull request number you still need. " +
	"Drop the full text of a file you read and the full output of a command that passed."

var compactOp = agentAction{
	name:        "a compaction",
	invalidRole: "the controller does not compact its own session",
	cutsTheTurn: "Oh My Pi refuses a compaction's handoff in that turn",
	reaches:     "A compaction reaches an agent that is ready or idle",
}

// claimCompact serves the controller's compaction. The resolved request carries the step's
// standing check, and the machine stays pinned until the route finishes.
func (s *server) claimCompact(w http.ResponseWriter, r *http.Request) {
	target, ok := s.agentDoor(w, r, compactOp)
	if !ok {
		return
	}
	defer target.release()
	answer, refusal := s.compactEffect(target.request.Context(), target.machine, target.token, target.by, RecoveryOptions{})
	if refusal != nil {
		s.writeRecoveryRefusal(w, r, refusal)
		return
	}
	s.log.Info("api: "+callerName(target.by)+" compacted an agent's session", "claim", target.token, "issue", target.issue,
		"role", target.role, "compacted", answer.Compacted, "reason", answer.Reason)
	s.writeAnswer(w, r, AnswerCompact, http.StatusOK, answer)
}

// compactClaim serves `legion claims compact`. The CLI reads an unshaped answer: only the
// controller's route declares AnswerCompact.
func (s *server) compactClaim(w http.ResponseWriter, r *http.Request) {
	token := claim.Token(r.PathValue("token"))
	m, release, ok := s.operatorMachine(w, r, token)
	if !ok {
		return
	}
	defer release()
	answer, refusal := s.compactEffect(r.Context(), m, token, supervise.AskedByOperator, RecoveryOptions{})
	if refusal != nil {
		s.writeRecoveryRefusal(w, r, refusal)
		return
	}
	s.operatorDone(r, token)
	s.log.Info("api: the operator compacted a claim's session", "claim", token,
		"compacted", answer.Compacted, "reason", answer.Reason)
	s.writeUnparsedAnswer(w, r, http.StatusOK, answer)
}

// boundReason redacts the complete text before cutting it, so a cut inside the userinfo of a
// URL cannot expose a fragment. The cut is on a rune boundary.
func boundReason(text string) string {
	kept, cut := redact.Bytes(text, reasonBound)
	if cut {
		return kept + "…"
	}
	return kept
}

const overADeadProcess = "stored working over a process that is no longer running"

func compactNotRunningRefusal(token claim.Token, doing string, role claim.Role) *Refusal {
	return recoveryConflict(claimNotRunning, "%s is %s, so it runs no Oh My Pi session to compact; %s starts it again instead",
		token, doing, startsAgainName(role))
}

// The keeper does not end a working controller before its turn bound, and fresh session never
// acts on it. An operator's stop leaves it queued for the keeper.
func compactDeadControllerRefusal(token claim.Token) *Refusal {
	return recoveryConflict(claimNotRunning,
		"%s is %s, so it runs no Oh My Pi session to compact. The daemon's controller keeper ends a controller stored working only once its turn has been open longer than controller_turn_bound_minutes, so the operator starts it again now: `legion claims stop --claim %s`, after which the keeper launches the queued controller",
		token, overADeadProcess, token)
}

const (
	freshSessionName     = "fresh_session (`legion claims retry --fresh-session`)"
	controllerKeeperName = "the daemon's controller keeper"
)

func startsAgainName(role claim.Role) string {
	if role == claim.RoleController {
		return controllerKeeperName
	}
	return freshSessionName
}
