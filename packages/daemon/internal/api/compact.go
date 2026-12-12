package api

import (
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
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

// reasonBound is how much of a compaction's reason the answer carries. The reason is words the
// daemon did not write: Oh My Pi's for a handoff it refused, and through that a model's own
// explanation of a refusal. It reaches the controller's tool result and so its next prompt, where
// no text the daemon did not write belongs (dispatch://INFRA-956 R2, supervise's
// classifyProviderError). The known refusals are one short sentence each ("Nothing to hand off
// (already compacted)" is 39 bytes), and a transport failure's is of the same order, so 200 bytes
// carries every reason the operation has and no model's essay.
const reasonBound = 200

// The refusals the compaction writes itself, which both doors give word for word (compact).
const (
	// claimNotRunning: no agent runs behind the claim, so there is no session to compact, and
	// what starts the agent again is what reaches it — fresh_session for a workflow role, the
	// daemon's controller keeper for the project's own controller (startsAgain, startsAgainName),
	// and the holder's resume for an agent a suspension outranking the caller holds
	// (holdSentences). Two claims take it: one that is suspended, failed or retired, and one
	// stored working that the read of its process at the request finds nothing behind, which
	// runs no agent either however the record reads (refuseState, refuseWorkingClaim). The
	// project's own controller in that second window is named the operator's suspend and
	// resume instead, since its keeper ends a controller turn only past
	// controller_turn_bound_minutes (compactDeadControllerRefusal).
	claimNotRunning = "CLAIM_NOT_RUNNING"
	// claimNotOnOmp: the role runs on Claude Code, which has no Oh My Pi session at all.
	claimNotOnOmp = "CLAIM_NOT_ON_OMP"
	// compactionFailed: the daemon could not ask at all, or could not give the claim back.
	compactionFailed = "COMPACTION_FAILED"
)

// compactInstructions is what Oh My Pi writes the handoff document to: the focus its handoff
// prompt carries (shimwire.Handoff). The handoff writes text whatever the instructions say, so
// what they are for is what the document keeps.
//
// They keep word for word the reviewer's entry (reviewround.EntryLabel): the reviewer copies its
// number into the footer of its review, and a summary that dropped it leaves the reviewer no entry
// to write, so its review moves no commit (workflow's review). Only the last sentence of a task is
// the daemon's (reviewround.Sentences, supervise's Delivery.message): a task's own text can quote
// `Review entry: 2.` above it, and a task can end with `Review entry: none.`, which does not change
// the entry of the round. So the instruction first takes the last sentence of each task, and then
// keeps the newest of those that names a number.
//
// A model reads it, so it follows ASD-STE100: one instruction per sentence, active voice, and no
// word with a second reading.
const compactInstructions = "Write the summary as text. " +
	"Keep what the rest of this task needs: the task itself, the decisions you made, the files you changed, " +
	"the commands you ran and what they answered, and what is still open. " +
	"Keep every issue key, file path, branch name, commit id and pull request number you still need. " +
	"Find the last sentence of each task you were given. " +
	"Of these sentences, keep word for word the newest that starts \"" + reviewround.EntryLabel + ":\" and names a number. " +
	"Drop the full text of a file you read and the full output of a command that passed."

// compactOp is the compaction in the words its own refusals name it by, which both of its doors
// give: the role `controller` the controller's door may not name (claimCompact), the claim in a
// turn, in which Oh My Pi refuses the handoff a compaction asks for, and the states a compaction
// does reach (refuseState). Those states are the two the machine itself takes a compaction in,
// which is all a compaction reaches live, so reaches and liveStates name the same pair here where
// the fresh session's differ (supervise.TakesCompaction, agentAction). The type is every agent
// action's own (agentAction, freshsession.go).
//
// It is the one action the agent door lets the controller past a suspension that outranks
// it (controllerPassesHold): a compaction stops, takes over and lifts no suspension, so the
// operator's suspension is no refusal of it. An agent that suspension holds is answered by the
// compaction's own refusals of its claim as it stands: a landed one runs no session to compact,
// and a held one is the held suspension's refusal (refuseState, refuseHeldSuspension). Each of
// them names the operator's resume as what starts that agent again, since the controller's
// fresh session would be refused that suspension at the door (holdSentences).
var compactOp = agentAction{
	name:                 "a compaction",
	invalidRole:          "the controller does not compact its own session",
	controllerPassesHold: true,
	cutsTheTurn:          "Oh My Pi refuses a compaction's handoff in that turn",
	reaches:              "A compaction reaches an agent that is ready or idle",
	liveStates:           "ready or idle",
}

// claimCompact is the agent door's compaction (compact). The effect is the operator's own, and so
// are its refusals and its answer; only the authentication differs (agentDoor), which lets the
// controller past the operator's suspension (compactOp).
func (s *server) claimCompact(w http.ResponseWriter, r *http.Request) {
	target, ok := s.agentDoor(w, r, compactOp)
	if !ok {
		return
	}
	answer, refusal := (&Recoveries{server: s, machine: target.machine}).Compact(target.request.Context(), target.token, target.by)
	if refusal != nil {
		s.writeRecoveryRefusal(w, target.request, refusal)
		return
	}
	s.log.Info("api: "+callerName(target.by)+" compacted an agent's session", "claim", target.token, "issue", target.issue,
		"role", target.role, "compacted", answer.Compacted, "reason", answer.Reason)
	s.writeAnswer(w, r, AnswerCompact, http.StatusOK, answer)
}

// compactClaim is the operator's door onto the compaction: `legion claims compact --claim
// <token>`, which names the claim by its token and is authenticated by the operator's bearer, as
// every other `legion claims` subcommand is. The effect and the answer are the controller's own.
//
// The body is written as an answer no plugin parses (writeUnparsedAnswer), as every other
// operator door writes its own: `legion` the command reads this one, and AnswerCompact's routes
// name the controller's door alone (answers.go). Written under that id, this body would be
// shaped to a contract this door never declared.
func (s *server) compactClaim(w http.ResponseWriter, r *http.Request) {
	token := claim.Token(r.PathValue("token"))
	m, ok := s.supervisor.Machine(token)
	if !ok {
		s.refuse(w, r, http.StatusNotFound, "no claim "+string(token))
		return
	}
	answer, refusal := (&Recoveries{server: s, machine: m}).Compact(r.Context(), token, supervise.SuspendedByOperator)
	if refusal != nil {
		s.writeRecoveryRefusal(w, r, refusal)
		return
	}
	s.operatorDone(r, token)
	s.log.Info("api: the operator compacted a claim's session", "claim", token,
		"compacted", answer.Compacted, "reason", answer.Reason)
	s.writeUnparsedAnswer(w, r, http.StatusOK, answer)
}

// boundReason is a compaction's reason cut to reasonBound bytes, on a rune boundary so the cut
// leaves no partial character behind, with an ellipsis where it cut so a reader sees that the
// sentence did not end there. The reason is Oh My Pi's or the transport's, so redact.Bytes reads it
// whole through the URL rule before the cut: a cut made first could end inside a URL's userinfo,
// before its "@", and leave the start of a user name where the rule no longer finds it.
func boundReason(text string) string {
	kept, cut := redact.Bytes(text, reasonBound)
	if cut {
		return kept + "…"
	}
	return kept
}

// overADeadProcess is what a claim stored working that the read of its process found nothing
// behind is, in the words the compaction's refusals of it read it as: `legion claims list`
// prints such a claim as plain working, so the sentence says what the read found as well
// (compactNotRunningRefusal, compactDeadControllerRefusal).
const overADeadProcess = "stored working over a process that is no longer running"

// compactNotRunningRefusal names what starts a claim that has no session to compact.
func compactNotRunningRefusal(token claim.Token, doing string, c supervise.Claim, hold error) *Refusal {
	if _, heldBy, lifts, held := holdSentences(token, hold); held {
		return recoveryConflict(claimNotRunning, "%s is %s, so it runs no Oh My Pi session to compact; it is %s. %s",
			token, doing, heldBy, lifts)
	}
	return recoveryConflict(claimNotRunning, "%s is %s, so it runs no Oh My Pi session to compact; %s starts it again instead",
		token, doing, startsAgainName(c.Role))
}

// compactDeadControllerRefusal names the operator's actions for a dead controller process.
func compactDeadControllerRefusal(token claim.Token) *Refusal {
	return recoveryConflict(claimNotRunning,
		"%s is %s, so it runs no Oh My Pi session to compact. The daemon's controller keeper ends a controller stored working only once its turn has been open longer than controller_turn_bound_minutes, and does not resume one an operator suspended, so the operator starts it again now: `legion claims suspend --claim %s`, then `legion claims resume --claim %s`",
		token, overADeadProcess, token, token)
}

// freshSessionName is the operation a refusal of a compaction names as the one that reaches the
// claim instead, spelled as both doors' callers know it.
const freshSessionName = "fresh_session (`legion claims retry --fresh-session`)"

// controllerKeeperName is what starts the project's own controller again, in the words the
// fresh session's own refusal of the controller gives it (freshSession). It names the one state
// the keeper does not start, because the keeper's resume is the rule's: a controller an operator
// suspended stands until that operator resumes it, and a refusal that named the keeper alone
// would leave the operator waiting on a resume that never comes (the daemon's controllerKeeper,
// supervise.Claim.RuleHolds). The keeper launches a queued controller, resumes one the daemon
// suspended, and retries one that failed or retired.
const controllerKeeperName = "the daemon's controller keeper (whose resume an operator's own suspension holds)"

// startsAgainName is what a refusal names as starting the claim again once its process is gone —
// a claim that is suspended, failed or retired (startsAgain) — which the claim's role decides.
// Every workflow role's is the fresh session, which reaches all three of those states
// (freshSessionOp). The project's own controller's is the daemon's controller keeper: the fresh
// session refuses every controller, since stopping its process and starting it again is its
// keeper's alone (freshSession's NOT_THE_CONTROLLER), so a controller sent to the fresh session is
// sent to a door that refuses it. Only the compaction's refusals have a controller to answer,
// because the compaction is the one of the two recoveries that reaches it (compact).
func startsAgainName(role claim.Role) string {
	if role == claim.RoleController {
		return controllerKeeperName
	}
	return freshSessionName
}
