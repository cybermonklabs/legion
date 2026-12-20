package api

import (
	"context"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// FreshSessionResponse confirms the claim left the session it recorded behind: the daemon
// started it again here, its start ended or under way, or the phase's restart it queued will,
// and where none of those ran the sentence in PhaseNotRestarted says so. The controller is told
// nothing else, since what it does next it reads in the state.
type FreshSessionResponse struct {
	// PhaseNotRestarted is what this request did to the claim that no reader of the claim can
	// tell, which is one of four things and never two (freshSessionEffect):
	//
	//   - the claim is back in a new session owing no task, and the workflow refused the
	//     restart that would have handed it one, or moved the issue to awaiting_children in its
	//     place, which the sentence names with the open children (restartWorkedPhase); or it is
	//     back holding the task of a production check look, and the read of whether that look
	//     still holds failed, so nothing restarted its phase, which the sentence names (owesTask);
	//   - the claim is back in a new session, and its phase's task waits for its issue's
	//     admission slot, which the issue does not hold (slotWait.runs);
	//   - the claim runs nothing, failed or retired with its session left behind, and its start
	//     waits for that slot (slotWait.stays), or, failed, retired or suspended with no session,
	//     its start was refused after the session was left behind (startRefusedAfterForget);
	//   - this request stopped the claim, and the machine refused a step that would have
	//     brought it back — the forget of the session it recorded, or the start of it in a
	//     new session — and the sentence names that refusal and the state the claim stands in
	//     after it (notStartedAgain).
	//
	// It is absent wherever the claim came back started, or with its start under way, and
	// holding whatever it owes, and wherever no phase restart was due — a claim that still owes
	// a task, and an architect, work no phase start. `read_state` shows how a start under way
	// ended. The answer carries the sentence because the state records none of it: a reader of
	// the claim sees the state it is in, and nothing of what this request asked for and did not
	// get. A caller below claimStartContract reads the second and third as the daemon answered
	// them before (answersAsBefore).
	PhaseNotRestarted string `json:"phaseNotRestarted,omitempty"`

	// result carries the details the HTTP adapter needs; it is not part of the answer.
	result *freshRecovery
}

// The refusals both recoveries write themselves, which all four doors give word for word
// (freshSessionEffect, compactEffect).
const (
	// claimInATurn: cutting a running turn off would lose the turn that may be the one ending
	// the run of provider errors, so both recoveries refuse a claim stored working whose
	// process the read at the request finds running, and one whose session is being compacted,
	// which runs its agent all the while (recoveryWorkingRefusal). It is given for no
	// other claim the read decides: a read that could not be made says nothing of a turn, and
	// the code says one is running (claimUnsettled). A claim stored working that a suspension
	// is held over takes this code as well: it is stored working, as a claim in a turn is, and
	// what differs is the sentence (makeHeldSuspensionRefusal). So does one that read finds running
	// and that is no longer working after it, as when the read gave it back from a compaction a
	// false death dropped: the read found the process running, which is the case the contract
	// gives this code to, and what differs is the sentence (recoveryWorkingRefusal).
	// The claim stored working that read finds no process behind takes it at neither door: the
	// fresh session starts such a claim again, and the compaction names that door in the code of
	// a claim with no session to compact (freshSessionEffect, claimNotRunning,
	// compactStateRefusal).
	claimInATurn = "CLAIM_IN_A_TURN"
	// claimUnsettled: a claim between states has no settled agent for either recovery to act on
	// — one queued, one with a launch in flight, and one stored working under a launch the wake
	// pacing parks, which has a launch in flight as much as the other two (recoveryWorkingRefusal).
	// The compaction gives it for a registered claim as well, which runs no session to ask yet
	// where the fresh session suspends it and starts it again (agentRunning, supervise's
	// onCompact rows).
	// A claim stored working that the read at the request could not settle takes it too: one
	// whose process the runtime would not answer for, one that records no process for a read to
	// be made of, and one that moved between the fresh session's suspension and the read made
	// again after it (recoveryWorkingRefusal, suspensionWorkingRefusal, recoveryMovedRefusal).
	// Each has no state the daemon can act on, and none is read as a turn the daemon did not find.
	// A claim a suspension is held over that is not stored working takes it too: the hold is
	// held for a launch that has not reached ready and the claim has no settled agent either,
	// which is the code such a claim was refused with before the hold was read at all
	// (makeHeldSuspensionRefusal).
	claimUnsettled = "CLAIM_UNSETTLED"
)

// askAgainLater is how the refusals that send the caller back end: a claim in a turn, a claim
// stored working that the read at the request could not settle — its process unanswered for,
// no process recorded, or the claim moved under the request — a claim between states, and a
// claim a suspension is held over. The two COMPACTION_FAILED answers whose claim was not given
// back end this way too (compactEffect). The ones that send the caller to another operation instead
// do not: a claim that runs nothing — one that is stopped, and one stored working that the
// compaction's read finds no process behind — and the project's own controller are named what
// starts them again (claimNotRunning, NOT_THE_CONTROLLER, startsAgainName), and a Claude Code
// claim is named the fresh session (claimNotOnOmp). A refusal says what the claim is doing
// when it is given and what the caller may do, and nothing of what the next report, turn, hold
// or relaunch will make of it: each of those ends is the machine's to decide when it comes, and
// a sentence that named one of them sent callers back for states that never arrived. So the
// caller is sent to the list the state is published on rather than to a moment, in both the
// forms its two callers have: the controller reads `read_state`, the one of the two it holds a
// grant for, and the operator runs `legion claims list` (freshSessionName spells its own
// operation both ways for the same reason).
const askAgainLater = "Ask again later; `read_state` (`legion claims list`) shows its state"

// freshSessionReason is what the suspension of a live claim records as its cause.
const freshSessionReason = "a fresh session was asked for"

// freshSessionOp is the fresh session in the words its own refusals name it by, which both of
// its doors give; the compaction's own is compact.go's (compactOp). The states reaches names are
// the three sets the operation acts on, in the words `legion claims list` prints them: the agent
// it suspends first (agentRunning), a registered one among them, the stopped claim it starts
// where it stands (startsAgain), which is retired where an operator stopped it, and the claim
// stored working that the read of its process at the request finds nothing behind
// (storedWorking, recoveryWorkingRefusal). That last one is named by what the read found and not
// by the state alone, because the state alone is true of a claim in a turn as well, which the
// operation does not reach. liveStates is the first of those three sets alone (agentRunning).
var freshSessionOp = agentAction{
	name:        "a fresh session",
	invalidRole: "its own agent takes no fresh session",
	cutsTheTurn: "a fresh session would cut that turn off",
	reaches:     "A fresh session reaches an agent that is registered, ready or idle, one that is suspended, failed or retired, and one whose claim is stored working and that no process stands behind",
	liveStates:  "registered, ready or idle",
}

// claimFreshSession is the agent door's fresh session (freshSessionEffect). The effect is the
// operator's own, and so are its refusals; only the authentication differs (agentDoor), and the
// suspension and the resume it runs are the controller's, so it is refused an agent the
// operator's own suspension holds (SUSPENDED_BY_OPERATOR). Its log line says which of the three
// successes the effect reported: the agent started again; stopped by this request and not
// started, whose sentence rides the answer (notStartedAgain); or running nothing before and after,
// its start waiting for its issue's admission slot or refused after the forget (freshLeft).
func (s *server) claimFreshSession(w http.ResponseWriter, r *http.Request) {
	target, ok := s.agentDoor(w, r, freshSessionOp)
	if !ok {
		return
	}
	answer, _, refusal := (&Recoveries{server: s, machine: target.machine}).FreshSession(target.request.Context(), target.token, target.by)
	if answer.result == nil {
		s.writeRecoveryRefusal(w, target.request, refusal)
		return
	}
	_, notRestarted, effect, ok := s.serveFreshRecovery(w, target.request, target.machine, target.token, *answer.result)
	if !ok {
		return
	}
	switch effect {
	case freshStarted:
		s.log.Info("api: "+callerName(target.by)+" started an agent in a fresh session",
			"claim", target.token, "issue", target.issue, "role", target.role, "phaseNotRestarted", notRestarted)
	case freshStopped:
		s.log.Info("api: "+callerName(target.by)+"'s fresh session stopped an agent and did not start it again",
			"claim", target.token, "issue", target.issue, "role", target.role, "phaseNotRestarted", notRestarted)
	default:
		s.log.Info("api: "+callerName(target.by)+"'s fresh session did not start an agent that runs nothing",
			"claim", target.token, "issue", target.issue, "role", target.role, "phaseNotRestarted", notRestarted)
	}
	s.writeAnswer(w, r, AnswerFreshSession, http.StatusOK, FreshSessionResponse{PhaseNotRestarted: notRestarted})
}

// freshOutcome is what a fresh session that succeeded did to the claim, which the agent door
// logs (claimFreshSession) and the answer alone cannot say: a phase that was not restarted is
// named in phaseNotRestarted for a claim that did start.
type freshOutcome int

const (
	// freshStarted: the claim started again in a new session, its start ended or under way.
	freshStarted freshOutcome = iota
	// freshStopped: this request stopped the claim, and the machine refused a step that would
	// have brought it back (notStartedAgain).
	freshStopped
	// freshLeft: the claim ran nothing before the request and runs nothing after it — failed,
	// retired, or suspended before the request — because its start waits for its issue's
	// admission slot (slotWait.stays) or was refused after the forget (startRefusedAfterForget).
	freshLeft
)

// outcomeOf is the outcome of a fresh session that stopped nothing, from whether its start ran.
func outcomeOf(started bool) freshOutcome {
	if started {
		return freshStarted
	}
	return freshLeft
}

func (s *server) serveFreshRecovery(w http.ResponseWriter, r *http.Request, m *supervise.Machine,
	token claim.Token, result freshRecovery) (int, string, freshOutcome, bool) {
	if result.stopErr != nil {
		if at, below := s.readsTheStopAsAFailure(r); below {
			s.operationFailure(w, r, result.stopBy, result.stopStep.request, token, result.stopErr)
			s.log.Info(servedTheStopAsAFailure, "caller", r.RemoteAddr, "pod", at.pod,
				"pluginContract", at.restore, "daemonApiVersion", DaemonAPIVersion(), "follows", followsRestore,
				"claim", token, "request", result.stopStep.request, "served", servedTheRefusedStep)
			return 0, "", freshStopped, false
		}
		return result.status, notStartedAgain(token, m.View().State, result.stopStep.step, result.stopErr), freshStopped, true
	}
	status, note, _, ok := s.serveRecoveryStart(w, r, m, token, result.recoveryStart)
	return status, note, result.outcome, ok
}

// heldForItsFailedLaunches is whether c, as view publishes it, is a launch its machine holds for
// its failed launches over no process (supervise.WakeLaunchHeld): the one
// launching claim a fresh session reaches (freshSessionEffect).
func heldForItsFailedLaunches(c supervise.Claim, view supervise.ClaimView) bool {
	return c.State == supervise.StateLaunching && c.Locator == nil &&
		view.WakeWaiting != nil && view.WakeWaiting.Kind == supervise.WakeLaunchHeld
}

// owesTask says whether c's pending task is one c owes, which the fresh session's resume sends and
// no restart of its phase replaces: a task that holds work (supervise.HoldsWork), less the task of
// a production check look whose look no longer holds (record.LookHolds: the check closed or was
// replaced, the look ended, or the issue runs again). The issue and its check are read in one
// read-only transaction (record.ReadLookHolds), and only for a look's task. A daemon that records
// no issues holds every look's task, as its supervisor's look fence does.
func (s *server) owesTask(ctx context.Context, c supervise.Claim) (bool, error) {
	pending := c.Pending
	if !supervise.HoldsWork(pending) {
		return false, nil
	}
	if pending.CheckLook.Look <= 0 || s.pool == nil {
		return true, nil
	}
	var holds bool
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		holds, err = record.ReadLookHolds(ctx, s.records, tx, c.Issue, pending.CheckLook, pending.LookID)
		return err
	})
	return holds, err
}

// recoveryMovedRefusal answers a claim that moved while its state was being read.
func recoveryMovedRefusal(token claim.Token, op agentAction) *Refusal {
	return recoveryConflict(claimUnsettled, "%s moved while the request was made, and nothing of it changed. %s. %s",
		token, op.reaches, askAgainLater)
}

// makeHeldSuspensionRefusal names the holder and the caller's reachable states.
func makeHeldSuspensionRefusal(token claim.Token, state supervise.ClaimState, role claim.Role, op agentAction, hold error) *Refusal {
	code := claimUnsettled
	if state == supervise.StateWorking {
		code = claimInATurn
	}
	if _, heldBy, lifts, held := holdSentences(token, hold); held {
		return recoveryConflict(code, "%s has a suspension held over it, and %s reaches no agent a suspension waits over, whatever state it is in; it is %s. %s",
			token, op.name, heldBy, lifts)
	}
	return recoveryConflict(code, "%s has a suspension held over it, and %s reaches no agent a suspension waits over, whatever state it is in. Of the agents with no suspension held over them, %s reaches those that are suspended, failed or retired, and %s reaches those that are %s. %s",
		token, op.name, startsAgainName(role), op.name, op.liveStates, askAgainLater)
}

// relaunchWaits is whether a launch the daemon's wake pacing holds waits over this claim
// (supervise.ClaimView.WakeWaiting, supervise.StartsProcess). Read of a claim that is working,
// it is the window a death under a compaction leaves when the pacing parks the relaunch: the
// claim is stored working over the process it lost, with nothing in a turn and nothing that
// will end one, and the launch it waits for is the one the refusal names (supervise's
// TestACompactionWhoseRelaunchWaitsItsTurnLeavesTheOwedTaskToThatTurn). Both recoveries read
// it before anything else of a claim stored working, because the launch owns the process it
// waits over: its turn lets that process go and starts the next, so what a read of that
// process found would decide nothing (recoveryWorkingRefusal). The machine says the same from its
// own side — a read asked of such a claim is not made at all
// (supervise.Machine.ReadProcess, supervise.ProcessReplacedByLaunch).
//
// It asks the supervise package whether the waiting wake starts a process rather than naming a
// kind, because what the refusal says is that a launch is in flight, and every lane that parks
// one in a machine says so: the ordinary launch and the relaunch the stale-plugin refresh lane
// raises, which is told apart on the wire for a reader counting that lane's work and nowhere
// else (supervise.WakePluginRefresh, dispatch://INFRA-2712 R4). A wake of a kind that starts no
// process would leave the claim to the two windows below, which is where such a claim belongs.
//
// A turn that started under a launch parked over a process that is still alive reads the same
// here (supervise's repoint), and the refusal is as true of it, since it says only that the
// launch is in flight. Nothing the claim records tells the two apart — a park writes nothing
// of the claim, and the dead process is kept until the turn — so neither door says which of
// the two it found.
func relaunchWaits(view supervise.ClaimView) bool {
	return view.WakeWaiting != nil && supervise.StartsProcess(view.WakeWaiting.Kind)
}

// startsAgain is whether a claim's process is already gone, so the fresh session starts it rather
// than suspending it first: suspended, failed and retired, the states the forget acts on bar the
// queued one (supervise's onForgetSession rows). What starts the agent again differs by state —
// a resume for one whose claim is suspended, the retry for one whose claim is failed or retired,
// which a resume is refused for (supervise's onResume and onAskedRetry rows) — and
// freshSessionEffect picks between the two.
func startsAgain(state supervise.ClaimState) bool {
	return state == supervise.StateSuspended || supervise.FailedOrRetired(state)
}

// agentRunning is whether a claim runs an agent that is in no turn: one registered, ready or
// idle. It is the set the fresh session suspends at once (suspendFreshEffect), where a claim
// whose launch has not registered yet is refused rather than waited for, because its suspension
// is one the machine would hold for the agent it is still waiting for (supervise's
// holdSuspendUntilReady) and this operation has none held. A compaction takes a narrower set,
// the two the machine itself takes one in (supervise's onCompact rows).
func agentRunning(state supervise.ClaimState) bool {
	return state == supervise.StateRegistered || state == supervise.StateReady || state == supervise.StateIdle
}

// storedWorking is whether the claim's record says working, which is the whole of what it
// checks: every claim in a turn passes it, as the claim no process stands behind does. The
// fresh session reaches only the second of those, and it tells the two apart by the read of
// the claim's process made at the request, never by the record (recoveryWorkingRefusal,
// supervise.Machine.ReadProcess), so this names no more than the state that read is made of.
// It stands beside agentRunning and startsAgain because the sentence the operation gives of
// what it reaches is built from all three (freshSessionOp,
// TestEachDoorNamesTheStatesItsOwnPredicatesReach).
func storedWorking(state supervise.ClaimState) bool {
	return state == supervise.StateWorking
}

// notStartedAgain is the sentence of a fresh session that stopped the claim and then met the
// machine's refusal of a step that would have brought it back — the forget of the session it
// recorded, or the start of it in a new session — which rides the 200 answer
// (FreshSessionResponse.PhaseNotRestarted). It names the claim, the step and the machine's own
// words for the refusal, and then the state the claim stands in after that step, read from the
// machine rather than assumed, because a refused step leaves more than one state behind.
//
// A forget the machine refuses, and a start the lifecycle recheck refuses, leave the claim
// suspended (supervise's forgetSession, relaunchRefused). Nothing starts a suspended claim by
// itself — the suspension this request ran is the operator's, which the rule does not resume —
// so a fresh session asked again is what starts it, and the sentence says so. A start whose
// launch the store would not write leaves the claim launching instead, with that launch tried
// again at the probe interval (supervise's launchNow, relaunchLater): that claim starts by
// itself, and a fresh session asked of it then is refused as a claim between states
// (claimUnsettled). So every state but suspended is named as it stands, with the list it is
// read in, and the sentence promises nothing of what comes next (askAgainLater).
func notStartedAgain(token claim.Token, state supervise.ClaimState, step string, refusal error) string {
	said := fmt.Sprintf("%s was stopped for a fresh session, and %s was refused: %v", token, step, refusal)
	if state == supervise.StateSuspended {
		return said + ". It is suspended, and nothing starts a suspended claim by itself, so a fresh session asked again is what starts it"
	}
	return fmt.Sprintf("%s. It is %s now; `read_state` (`legion claims list`) shows its state", said, state)
}

// refusedStep is one step that a fresh session takes after it stopped the agent, and that the
// machine can refuse: the request that operationFailure names it by, the words that
// notStartedAgain names it in, and the Warn line that the daemon writes when the machine refuses
// it.
type refusedStep struct {
	request, step, warning string
}

// forgetAfterTheStop and resumeAfterTheStop are the two steps that bring a stopped claim back:
// the forget of the session it recorded, and the start of it in a new session.
var (
	forgetAfterTheStop = refusedStep{
		request: "forget-session",
		step:    "the forget of the session it recorded",
		warning: "api: a fresh session stopped the claim and the forget of its session was refused",
	}
	resumeAfterTheStop = refusedStep{
		request: "resume",
		step:    "the start of it in a new session",
		warning: "api: a fresh session stopped the claim and the start that would have brought it back was refused",
	}
)

// servedTheStopAsAFailure is logged when an older caller receives the refused step.
// The test reads the same strings
// (TestAFreshSessionThatCouldNotStartTheClaimAgainAnswersACallerBelow104AsBefore).
const (
	servedTheStopAsAFailure = "api: answered a fresh session to the caller's plugin contract"
	servedTheRefusedStep    = "the failure of the refused step, which contract 103 answered, in place of the 200 with phaseNotRestarted that contract 104 answers"
)

// readsTheStopAsAFailure is where the caller of r is placed (contractsFor), and whether that
// placement is below processReadContract. Such a caller gets the answer that contract 103 gave
// to a fresh session that stopped the agent and could not start it again: the failure that
// operationFailure writes for the refused step, and no 200. The `legion` tool description of a
// plugin below processReadContract says that a 200 means the claim runs again. A 200 with
// phaseNotRestarted therefore makes that controller read a stopped claim as a live one, and
// nothing starts the claim.
//
// The decision reads restore (the contract the caller states, else the lowest its pod records;
// contractsFor) and not strip. What moved at processReadContract is what one answer means, and
// no key of it, so the decision follows restore as a value strip does (followsRestore).
//
// The caller is placed by the claims placingClaims reads, which says when it reads them and when
// it reads none. `legion` sends no contract header, so it is placed like any caller that states
// none: run from no pod, it is placed at this daemon's own contract and gets the 200, and run from
// a pod below processReadContract, as the worker image's `legion` can be, it gets the failure.
func (s *server) readsTheStopAsAFailure(r *http.Request) (placement, bool) {
	at := s.contractsFor(r, s.placingClaims(r))
	return at, at.restore < processReadContract
}

// answersAsBefore is where the caller of r is placed (contractsFor), and whether that placement
// is below claimStartContract. Such a caller is answered as the daemon answered before that
// contract (dispatch://INFRA-5649 R3): no phaseNotRestarted for a start that waits for its
// issue's admission slot (waitNamed), and the refusal itself, as the error it was, for a start
// refused after a fresh session left the claim's session behind (serveRecoveryStart). The
// `legion` tool description of a plugin below claimStartContract says that an empty answer means
// the start ran and that phaseNotRestarted names a claim that runs, so a controller reading
// either new answer would read a start that has not happened. The decision follows restore, as
// readsTheStopAsAFailure's does and for its reason: what moved is what an answer means, and no
// key of it (followsRestore).
func (s *server) answersAsBefore(r *http.Request) (placement, bool) {
	at := s.contractsFor(r, s.placingClaims(r))
	return at, at.restore < entryNumber(claimStartContract)
}

// waitNamed is sentence, the start that waits for its issue's admission slot in words
// (slotWait), for a caller at claimStartContract or above, and "" for one below it, which reads
// no sentence there, as before (answersAsBefore); the line servedAsBefore writes says so.
func (s *server) waitNamed(r *http.Request, token claim.Token, sentence string) string {
	if at, below := s.answersAsBefore(r); below {
		s.servedAsBefore(r, at, token, servedNoWait)
		return ""
	}
	return sentence
}

// servedAsBefore writes the one Info line of a claim's start answered to a caller below
// claimStartContract as the daemon answered before it, naming what that caller was served in
// place of the newer answer, with the fields serveFreshRecovery's line names.
func (s *server) servedAsBefore(r *http.Request, at placement, token claim.Token, served string) {
	s.log.Info(servedAClaimStartAsBefore, "caller", r.RemoteAddr, "pod", at.pod,
		"pluginContract", at.restore, "daemonApiVersion", DaemonAPIVersion(), "follows", followsRestore,
		"claim", token, "served", served)
}

// servedAClaimStartAsBefore is the message of servedAsBefore's line, and servedNoWait and
// servedTheRefusal what it says the caller was served.
const (
	servedAClaimStartAsBefore = "api: answered a claim's start to the caller's plugin contract"
	servedNoWait              = "no phaseNotRestarted for a start that waits for its issue's admission slot, as before claimStartContract"
	servedTheRefusal          = "the refusal of a start after the fresh session's forget, as before claimStartContract, in place of the 200 with phaseNotRestarted"
)
