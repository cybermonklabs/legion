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

// FreshSessionResponse confirms the claim left the session it recorded behind: the daemon
// started it again here, its start ended or under way, or the phase's restart it queued will,
// and where none of those ran the sentence in PhaseNotRestarted says so. The controller is told
// nothing else, since what it does next it reads in the state.
type FreshSessionResponse struct {
	// PhaseNotRestarted is what this request did to the claim that no reader of the claim can
	// tell, which is one of four things and never two (freshSession):
	//
	//   - the claim is back in a new session owing no task, and the workflow refused the
	//     restart that would have handed it one, or moved the issue to awaiting_children in its
	//     place, which the sentence names with the open children (restartWorkedPhase); or it is
	//     back holding the task of a production check look, and the read of whether that look
	//     still holds failed, so nothing restarted its phase, which the sentence names (owesTask);
	//   - the claim is back in a new session, and its phase's task waits for its issue's
	//     admission slot, which the issue does not hold (slotWait.runs);
	//   - the claim runs nothing, failed, and its start waits for that slot
	//     (slotWait.stays);
	//   - this request let the claim's agent go and left its session behind, and the machine
	//     failed to launch the new one, and the sentence names that failure and the state the
	//     claim stands in after it (notStartedAgain).
	//
	// It is absent wherever the claim came back started, or with its start under way, and
	// holding whatever it owes, and wherever no phase restart was due — a claim that still owes
	// a task, and an architect, work no phase start. `read_state` shows how a start under way
	// ended. The answer carries the sentence because the state records none of it: a reader of
	// the claim sees the state it is in, and nothing of what this request asked for and did not
	// get. A caller below claimStartContract reads the second and third as the daemon answered
	// them before (answersAsBefore).
	PhaseNotRestarted string `json:"phaseNotRestarted,omitempty"`
}

// The refusals both recoveries write themselves, which all four doors give word for word
// (freshSession, compact).
const (
	// claimInATurn: cutting a running turn off would lose the turn that may be the one ending
	// the run of provider errors, so both recoveries refuse a claim stored working whose
	// process the read at the request finds running, and one whose session is being compacted,
	// which runs its agent all the while (refuseWorkingClaim, refuseInATurn). It is given for no
	// other claim the read decides: a read that could not be made says nothing of a turn, and
	// the code says one is running (claimUnsettled). So does a claim stored working that the read
	// finds running and that is no longer working after it, as when the read gave it back from a
	// compaction a false death dropped: the read found the process running, which is the case
	// the contract gives this code to, and what differs is the sentence (refuseNoLongerWorking).
	// The claim stored working that read finds no process behind takes it at neither door: the
	// fresh session starts such a claim again, and the compaction names that door in the code of
	// a claim with no session to compact (freshSession, claimNotRunning, refuseState).
	claimInATurn = "CLAIM_IN_A_TURN"
	// claimUnsettled: a claim between states has no settled agent for either recovery to act on
	// — one queued, one with a launch in flight, and one stored working under a launch the wake
	// pacing parks, which has a launch in flight as much as the other two (refuseParkedRelaunch).
	// The compaction gives it for a registered claim as well, which runs no session to ask yet
	// where the fresh session starts it again in a new one (agentRunning, supervise's onCompact
	// rows).
	// A claim stored working that the read at the request could not settle takes it too: one
	// whose process the runtime would not answer for, one that records no process for a read to
	// be made of, and one that moved between the read and the fresh session's decision
	// (refuseUnreadableProcess, refuseUnrecordedProcess, refuseMovedClaim). Each has no state the
	// daemon can act on, and none is read as a turn the daemon did not find.
	claimUnsettled = "CLAIM_UNSETTLED"
)

// askAgainLater is how the refusals that send the caller back end: a claim in a turn, a claim
// stored working that the read at the request could not settle — its process unanswered for,
// no process recorded, or the claim moved under the request — and a claim between states. The two
// COMPACTION_FAILED answers whose claim was not given back end this way too (compact). The ones
// that send the caller to another operation instead do
// not: a claim that runs nothing — one that is stopped, and one stored working that the
// compaction's read finds no process behind — and the project's own controller are named what
// starts them again (claimNotRunning, NOT_THE_CONTROLLER, startsAgainName), and a Claude Code
// claim is named the fresh session (claimNotOnOmp). A refusal says what the claim is doing
// when it is given and what the caller may do, and nothing of what the next report, turn or
// relaunch will make of it: each of those ends is the machine's to decide when it comes, and
// a sentence that named one of them sent callers back for states that never arrived. So the
// caller is sent to the list the state is published on rather than to a moment, in both the
// forms its two callers have: the controller reads `read_state`, the one of the two it holds a
// grant for, and the operator runs `legion claims list` (freshSessionName spells its own
// operation both ways for the same reason).
const askAgainLater = "Ask again later; `read_state` (`legion claims list`) shows its state"

// freshSessionOp is the fresh session in the words its own refusals name it by, which both of
// its doors give; the compaction's own is compact.go's (compactOp). The states reaches names are
// the three sets the operation acts on, in the words `legion claims list` prints them: the agent
// whose process it lets go (agentRunning), a registered one among them, the claim that runs no
// agent, which it starts where it stands (startsAgain) — queued, where a stop or the daemon ended
// its session, or failed — and the claim stored working that the read of its process at the
// request finds nothing behind (storedWorking, refuseWorkingClaim). That last one is named by what
// the read found and not by the state alone, because the state alone is true of a claim in a turn
// as well, which the operation does not reach.
var freshSessionOp = agentAction{
	name:        "a fresh session",
	invalidRole: "its own agent takes no fresh session",
	cutsTheTurn: "a fresh session would cut that turn off",
	reaches:     "A fresh session reaches an agent that is registered, ready or idle, one that is queued or failed, and one whose claim is stored working and that no process stands behind",
}

// claimFreshSession is the agent door's fresh session (freshSession). The effect is the
// operator's own, and so are its refusals; only the authentication differs (agentDoor), and the
// decision it asks names the controller as who asked. Its log line says which of the three
// successes the effect reported: the agent started again; its agent let go by this request and
// not started again, whose sentence rides the answer (notStartedAgain); or running nothing before
// and after, its start waiting for its issue's admission slot (freshLeft).
func (s *server) claimFreshSession(w http.ResponseWriter, r *http.Request) {
	target, ok := s.agentDoor(w, r, freshSessionOp)
	if !ok {
		return
	}
	defer target.release()
	_, notRestarted, effect, ok := s.freshSession(w, target.request, target.machine, target.token, target.by)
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
	// freshStopped: this request let the claim's agent go and left its session behind, and the
	// machine did not launch the new one (notStartedAgain).
	freshStopped
	// freshLeft: the claim ran nothing before the request and runs nothing after it — failed —
	// because its start waits for its issue's admission slot (slotWait.stays).
	freshLeft
)

// outcomeOf is the outcome of a fresh session that stopped nothing, from whether its start ran.
func outcomeOf(started bool) freshOutcome {
	if started {
		return freshStarted
	}
	return freshLeft
}

// freshSession is the one fresh-session effect, which `legion claims retry --fresh-session`
// (retryClaim) and the controller's fresh_session (claimFreshSession) both run: the claim leaves
// the session it recorded behind and starts again in a new one. It answers every refusal itself
// and reports the status its caller's success answer takes, with the sentence that answer
// carries when the claim came back short of what this operation promises
// (FreshSessionResponse.PhaseNotRestarted), and what it did to the claim (freshOutcome): started
// again, let go by this request and not started again (notStartedAgain), or left running
// nothing, as it was, with its start waiting for its issue's admission slot. A caller's log says
// what the request did from that rather than reading it off the sentence, which a phase that was
// not restarted carries for a claim that did start.
//
// It reaches a claim whose agent is registered, ready or idle (agentRunning), one that runs no
// agent — queued or failed (startsAgain) — and one stored working that the read of its process at
// the request finds nothing behind (storedWorking, refuseWorkingClaim): one idle on the
// provider-error ladder, one whose session the daemon ended, one an operator stopped, which ends
// its session and leaves it queued, a failed one, a dead architect whose project controller has no
// other recovery for it, and a root architect as much as a phase worker. Every other state is
// refused below: a claim stored working whose process that read finds running, cannot read at all
// or has no record of, one between states — launching or shim_connected — and the project's own
// controller in every state of it.
//
// A claim with an agent or a queued one takes the machine's one decision (supervise
// .RequestFreshSession, startFresh): the process, or the launch under way, is let go, the recorded
// session left behind, and a new agent launched, a launch of the claim that waits in the wake
// pacing keeping its place. A failed claim, and a launch held for its failed launches, takes the
// retry in a new session (retryStart), which leaves the recorded session behind before the restart
// is written (supervise.Machine.PrepareAskedRetry) and starts the agent, through the issue's phase
// for a phase worker, since that is what hands the relaunched role the phase's task. Either way the
// new session puts the claim's run of provider-error turns back to zero, so a second notice can
// come for the same claim.
//
// The project's controller is refused whatever state it is in: its keeper starts it, as that
// keeper alone is told when it must (supervise's askedRetry refuses the controller's retry for the
// same reason), and the controller's own door cannot name it at all, since that door names a claim
// by an issue and a role of it, or by the token of an agent of that issue, and the controller's
// claim belongs to no issue (agentDoor, claimFreshSession).
//
// While the project is paused, every other claim is refused PROJECT_PAUSED before anything is
// asked of it, at both doors, and nothing of it changes: the start this operation ends in is a
// launch the pause holds (refusedWhilePaused).
func (s *server) freshSession(w http.ResponseWriter, r *http.Request, m *supervise.Machine, token claim.Token,
	by supervise.Asker) (status int, notRestarted string, effect freshOutcome, ok bool) {
	// A fresh session stops the claim and starts it again, which the project release holds at
	// both doors, before anything of the claim is read or asked.
	if s.releaseRefused(w, r, "fresh-session") {
		return 0, "", freshStarted, false
	}
	c := m.Claim()
	if c.Role == claim.RoleController {
		// It is the one place the keeper is named in full, and the compaction's refusals of the
		// controller name it in the same words (controllerKeeperName, startsAgainName).
		s.writeFailure(w, r, http.StatusConflict, "NOT_THE_CONTROLLER", fmt.Sprintf(
			"%s is the project's controller: %s is what starts it — it launches a queued controller and retries one that failed — so the controller is left to that keeper, whatever state it is in, and no fresh session is run on it here",
			token, controllerKeeperName))
		return 0, "", freshStarted, false
	}
	if s.refusedWhilePaused(w, r, "fresh session", c) {
		return 0, "", freshStarted, false
	}
	view := m.View()
	switch {
	case storedWorking(c.State):
		// Every claim stored working comes here, and the read is what tells them apart: the one
		// no process stands behind goes to the machine's decision below, as an agent that runs
		// does, and every other one has been answered already (refuseWorkingClaim). The machine
		// takes it over the dead process the read recorded (supervise's freshSessionOf).
		if s.refuseWorkingClaim(w, r, m, token, view, freshSessionOp) {
			return 0, "", freshStarted, false
		}
		return s.startFresh(w, r, m, token, c, by)
	case agentRunning(c.State), c.State == supervise.StateQueued:
		// A queued claim — one whose session a stop or the daemon ended — is started again in a
		// new session at once, by the machine's own decision, as a claim with an agent is.
		return s.startFresh(w, r, m, token, c, by)
	case heldForItsFailedLaunches(c, view), supervise.RunsNothingState(c.State):
		// A claim that failed, and a launch held for its claim's failed launches, which waits
		// launching with no process until a retry a person or the controller asks launches it
		// before its hour ends (supervise's waitOutLaunchFailures), take the retry in a new
		// session (retryStart): through the issue's phase for a phase worker, and it starts the
		// hour of failed launches over.
		status, notRestarted, started, ok := s.retryStart(w, r, m, token, true, by)
		return status, notRestarted, outcomeOf(started), ok
	}
	s.writeFailure(w, r, http.StatusConflict, claimUnsettled, fmt.Sprintf(
		"%s is %s. %s. %s", token, c.State, freshSessionOp.reaches, askAgainLater))
	return 0, "", freshStarted, false
}

// startFresh asks the claim's machine for the fresh session's one decision
// (supervise.RequestFreshSession) and answers it, before is the claim as the request found it.
// The start is answered once it is under way, never once it has ended (startUnderWay,
// dispatch://INFRA-5649 R4), so every read of the claim from here on is its published view
// (supervise.Machine.View), never Machine.Claim, which waits out the start.
//
// A claim that entered a turn between the request's read and the machine's lock is refused by the
// machine with nothing recorded, and is read again under the lock (refuseFreshSessionRefusedAsWorking).
// Any other refusal that changed nothing is the machine's own answer, in the words operationFailure
// gives it. A failure after the decision let the agent go and left its session behind is no
// refusal of the request: the claim changed, so the answer is 200 with what became of it
// (refusedAfterTheStop).
//
// A phase worker that comes back owing no task is handed one by its issue's phase, through the
// same restart the start of a stopped claim runs (restartWorkedPhase): the machine starts the
// agent and nothing more, so without it a tester waiting on CI comes back in a new session with
// nothing to do. A claim that still owes a task keeps it — the launch sends that one — and an
// architect is never started through a phase at all. The daemon's own delivery of a relaunch's
// record is no task it owes (supervise.HoldsTask), so a claim holding that alone is read as owing
// nothing, and the phase's task takes its place (supervise's queue). Nor is a task of news of the
// approved design alone (supervise.HoldsWork): the phase's task is restarted beside it, and waits
// behind it until a turn has taken it. Nor is the task of a production check look whose look no
// longer holds (owesTask). A phase's task that waits for the issue's admission slot is named, since
// the claim runs and the work does not reach it until then (slotWait.runs). A restart the workflow
// refuses is no refusal of the fresh session: the claim is back in a new session, and this answers
// success with the refusal named in it.
func (s *server) startFresh(w http.ResponseWriter, r *http.Request, m *supervise.Machine, token claim.Token,
	before supervise.Claim, by supervise.Asker) (status int, notRestarted string, effect freshOutcome, ok bool) {
	underWay, stopping, err := s.startUnderWay(r, m, token, "fresh session", supervise.RequestFreshSession{Claim: token, By: by})
	var refused *supervise.RefusedError
	switch {
	case stopping != "":
		s.refuse(w, r, http.StatusServiceUnavailable, stopping)
		return 0, "", freshStarted, false
	case errors.As(err, &refused) && refused.State == supervise.StateWorking:
		s.refuseFreshSessionRefusedAsWorking(w, r, m, token, m.View())
		return 0, "", freshStarted, false
	case err != nil && changedBefore(before, m.View().Claim):
		return s.refusedAfterTheStop(w, r, m, token, by, err)
	case err != nil:
		s.operationFailure(w, r, by, "fresh session", token, err)
		return 0, "", freshStarted, false
	}
	status = http.StatusOK
	if underWay {
		status = http.StatusAccepted
	}
	back := m.View().Claim
	switch owes, err := s.owesTask(r.Context(), back); {
	case err != nil:
		s.logRequestFailure(r, err, "api: read whether a fresh session's task is of a production check look that still holds", "claim", token)
		status, notRestarted = http.StatusOK, fmt.Sprintf("%s is back in a new session, and nothing restarted its phase: could not read the production check of %s: %v",
			token, back.Issue, err)
	case !owes:
		if phaseStatus, refusal, waits, restarted := s.restartWorkedPhase(r, token, back, false); restarted {
			status = phaseStatus
			switch {
			case refusal != "":
				status, notRestarted = http.StatusOK, fmt.Sprintf(
					"%s is back in a new session owing no task, and nothing restarted its phase: %s", token, refusal)
				s.log.Info("api: a fresh session started a claim whose phase was not restarted",
					"claim", token, "refusal", refusal)
			case waits != nil:
				notRestarted = s.waitNamed(r, token, waits.runs(token))
			}
		}
	}
	s.log.Info("api: a fresh session started the claim in a new session", "claim", token, "underWay", underWay)
	return status, notRestarted, freshStarted, true
}

// changedBefore is whether the fresh session's decision changed the claim before it failed: the
// claim no longer records the session it recorded when the request found it (before), or stands
// in another state. Such a failure is answered as what the request did (refusedAfterTheStop).
func changedBefore(before, after supervise.Claim) bool {
	return after.Session != before.Session || after.State != before.State
}

// heldForItsFailedLaunches is whether c, as view publishes it, is a launch its machine holds for
// its failed launches over no process (supervise.WakeLaunchHeld): the one
// launching claim a fresh session reaches (freshSession).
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
		holds, err = record.ReadLookHolds(ctx, s.records, tx, c.Issue, c.Role, pending.CheckLook, pending.LookID)
		return err
	})
	return holds, err
}

// refuseInATurn is the refusal of a claim stored working that runs an agent the operation
// would cut off, which both recoveries give (refuseWorkingClaim): one whose process the read
// at the request found running (supervise.ProcessRuns), and one whose session is being
// compacted, which is not read at all because its agent runs all the while
// (supervise.ClaimView.Compacting). It is given on nothing less: a claim whose read was not
// answered, or that records no process to read, is refused in words of its own
// (refuseUnreadableProcess, refuseUnrecordedProcess). The sentence says the claim is stored
// working and no more, because whether a turn of it is running is the agent's own and not the
// daemon's to state: a turn is running under the first of them; under the claim being
// compacted none is, and the compaction in flight owns what becomes of its agent either way.
//
// What the operation would do to a turn is a fact about the operation, true whether one is
// running or not, and the sentence gives it as the condition it is. The operation names
// itself there, so a controller told to compact first is not told to ask for a fresh session
// instead, and then the states it does reach (agentAction). It says nothing of the turn's
// end, which is the machine's to bring and not this answer's to promise (askAgainLater).
func (s *server) refuseInATurn(w http.ResponseWriter, r *http.Request, token claim.Token, op agentAction) {
	s.writeFailure(w, r, http.StatusConflict, claimInATurn, fmt.Sprintf(
		"%s is stored working: if a turn of it is running, %s. %s. %s", token, op.cutsTheTurn, op.reaches, askAgainLater))
}

// refuseWorkingClaim is the one read of a claim stored working, which both recoveries make in
// this order, and it reports whether it answered the caller. It has three callers: the
// compaction's door (refuseState), the fresh session's (freshSession), and the fresh session's
// second read of a claim the machine refused as working (refuseFreshSessionRefusedAsWorking).
//
// A launch the wake pacing parks is read first, because such a claim is nearest to that
// launch whatever its process is doing: the launch's turn lets that process go and starts the
// next, so what the process is doing now decides nothing (relaunchWaits, supervise's wakeNow).
//
// A claim whose session is being compacted is read next, and its process is not read at all:
// such a claim runs an agent, and the compaction in flight owns what becomes of it, so a read
// could answer nothing but "running" while a door that acted on any other answer would stop
// an agent mid-compaction. The compaction's own door answers such a claim before it ever
// reaches here, in its own words (refuseState), so this arm is the fresh session's.
//
// What is left is read at the runtime, now, and the answer is of the process itself rather
// than of the daemon's memory of a report a restart forgets (supervise.Machine.ReadProcess):
//
//   - a process that is gone is answered by no caller here: this reports that it answered
//     nothing, and each caller acts on it in its own words — the fresh session stops the claim
//     and starts it again (freshSession, storedWorking), the compaction, which has no agent to
//     ask, names that door (refuseState), and the fresh session's second read, made once the
//     machine refused the claim as working, answers that the claim moved under the request
//     (refuseFreshSessionRefusedAsWorking, refuseMovedClaim);
//   - a runtime that would not say is no statement about the process, so neither door acts
//     and nothing of the claim changes (refuseUnreadableProcess);
//   - a process that is running is a claim in a turn, in the words every claim stored working
//     took before this read existed (refuseInATurn). Where the claim, read after that read, is
//     no longer working — most often because the read gave it back from the compaction a false
//     death dropped (supervise.Machine.ReadProcess) — the answer says only that, and the state
//     the claim is in now (refuseNoLongerWorking);
//   - a claim whose process a launch the wake pacing parks now replaces was not read, and is
//     answered as the park is above (supervise.ProcessReplacedByLaunch, refuseParkedRelaunch).
//     Such a park can be raised between the view this was handed and the machine's lock — the
//     sweep's death of the process parks its relaunch there — and the machine says so under
//     that lock, where it is true of the claim; a view read again after the lock would be of a
//     later moment, in which the parked launch may already have run and the claim be launching;
//   - a claim recording no process at all was not read either, and nothing says whether a turn
//     of it is running: no door acts on it and nothing of the claim changes, as for a runtime
//     that would not say (supervise.ProcessNotRecorded, refuseUnrecordedProcess).
//
// The switch names every answer a read gives, and an answer it does not name is the daemon's own
// failure rather than another answer's words: it is logged and answered 500 with nothing of the
// claim changed, so a value added to supervise.ProcessRead is decided here by whoever adds it,
// never by a default that reads it as a turn, and no caller's connection is dropped for it.
func (s *server) refuseWorkingClaim(w http.ResponseWriter, r *http.Request, m *supervise.Machine,
	token claim.Token, view supervise.ClaimView, op agentAction) (answered bool) {
	switch {
	case relaunchWaits(view):
		s.refuseParkedRelaunch(w, r, token, op)
		return true
	case view.Compacting:
		s.refuseInATurn(w, r, token, op)
		return true
	}
	// The read is a decision of this claim, as every other request either recovery makes of the
	// machine is (server.decision): the context it runs under outlives the caller's connection
	// and ends at the daemon's drain, so a caller that hangs up mid-request does not cut the
	// probe short, nor the write of a death charge the read clears (supervise.Machine.ReadProcess).
	// The decision ends when this returns; the fresh session that follows a gone read runs under a
	// decision of its own (startUnderWay). Nesting one inside another decision is the
	// compaction's case, and the set counts them (RouteDecisions.begin).
	ctx, decided := s.decision(r, token)
	defer decided()
	switch read := m.ReadProcess(ctx); read {
	case supervise.ProcessGone:
		return false
	case supervise.ProcessUnanswered:
		s.refuseUnreadableProcess(w, r, token, op)
	case supervise.ProcessRuns:
		if state := m.View().State; state != supervise.StateWorking {
			s.refuseNoLongerWorking(w, r, token, op, state)
		} else {
			s.refuseInATurn(w, r, token, op)
		}
	case supervise.ProcessReplacedByLaunch:
		s.refuseParkedRelaunch(w, r, token, op)
	case supervise.ProcessNotRecorded:
		s.refuseUnrecordedProcess(w, r, token, op)
	default:
		s.logFailure("api: the read of a claim's process gave an answer no refusal decides", "claim", token, "read", string(read))
		s.refuse(w, r, http.StatusInternalServerError, fmt.Sprintf(
			"the read of %s's process answered %q, which this daemon has no answer for; nothing of the claim changed", token, read))
	}
	return true
}

// refuseParkedRelaunch is the refusal of a claim stored working while a launch the daemon's
// wake pacing holds waits over it (relaunchWaits), which both recoveries give: such a claim is
// a claim between states with a launch in flight, which is what claimUnsettled says, and the
// refusal names that launch and the states the action does reach (agentAction). What the
// launch's turn brings is not in it (askAgainLater).
//
// The refusal names no session and no agent, because the claim may still have both: the park
// can hold over a process that is alive and in a turn of its own (supervise's repoint), and
// what every such claim has in common is the launch, not what it is running under it.
func (s *server) refuseParkedRelaunch(w http.ResponseWriter, r *http.Request, token claim.Token, op agentAction) {
	s.writeFailure(w, r, http.StatusConflict, claimUnsettled, fmt.Sprintf(
		"%s has a relaunch in flight: the daemon is starting its process again, and that relaunch waits its turn in the wake pacing. %s. %s",
		token, op.reaches, askAgainLater))
}

// refuseUnreadableProcess is the refusal of a claim stored working whose process the runtime
// would not answer for (supervise.ProcessUnanswered), which both recoveries give: a verdict of
// uncertain, which is a verdict of its own precisely so that it is never read as gone, and a
// probe that failed, which is the runtime not being askable and no statement about the process
// (runtime's Probe, Uncertain).
//
// Neither door may act on a claim it could not read: a fresh session that took an unread
// process for a dead one would stop a process that is running and cut its turn off. Nor may
// the answer say a turn is running, which nobody read: the code is the one of a claim with no
// state the daemon can act on (claimUnsettled), and the sentence names the read that did not
// happen and says the claim is left exactly as the request found it — nothing stopped,
// nothing left behind and nothing started. What the caller does is ask again, once the runtime
// answers again (askAgainLater); the sentence names no moment for that, as no refusal here
// does.
func (s *server) refuseUnreadableProcess(w http.ResponseWriter, r *http.Request, token claim.Token, op agentAction) {
	s.writeFailure(w, r, http.StatusConflict, claimUnsettled, fmt.Sprintf(
		"%s is stored working and the daemon could not read whether its process is running: the runtime did not answer, and nothing of the claim changed. %s. %s",
		token, op.reaches, askAgainLater))
}

// refuseUnrecordedProcess is the refusal of a claim stored working that records no process
// (supervise.ProcessNotRecorded), which both recoveries give: the runtime is asked nothing,
// because there is nothing to ask it about, so nothing says whether a turn of the claim is
// running. It is refused as the unanswered read is and for the same reason — no door acts on a
// claim it could not read, and no answer states a turn nobody found — in words that say which
// read was missing (claimUnsettled, refuseUnreadableProcess).
func (s *server) refuseUnrecordedProcess(w http.ResponseWriter, r *http.Request, token claim.Token, op agentAction) {
	s.writeFailure(w, r, http.StatusConflict, claimUnsettled, fmt.Sprintf(
		"%s is stored working and records no process for the daemon to read, so nothing says whether a turn of it is running, and nothing of the claim changed. %s. %s",
		token, op.reaches, askAgainLater))
}

// refuseMovedClaim is the refusal of a claim whose state moved under the request, which both
// recoveries give. The fresh session gives it where the machine refused the fresh session of a
// claim it found working and either the view read after that refusal no longer shows it
// working or the read made again found the process gone, which is not the claim the machine
// refused (refuseFreshSessionRefusedAsWorking); the compaction gives it where the machine
// refused the compaction of a claim it found working and the view read after that refusal no
// longer shows it working (refuseState). This request does not chase the claim: the caller is
// told so, that nothing of the claim changed, and to read the state and ask again
// (askAgainLater).
func (s *server) refuseMovedClaim(w http.ResponseWriter, r *http.Request, token claim.Token, op agentAction) {
	s.writeFailure(w, r, http.StatusConflict, claimUnsettled, fmt.Sprintf(
		"%s moved while the request was made, and nothing of it changed. %s. %s",
		token, op.reaches, askAgainLater))
}

// refuseNoLongerWorking is the refusal of a claim stored working whose process the read at the
// request found running and which, read after that read, is no longer working
// (refuseWorkingClaim), which both recoveries give. Most often the read itself moved it: the
// claim was working for a compaction a gone verdict had dropped with its process, and the read
// is the running verdict that gives the claim back from it (supervise.Machine.ReadProcess). A
// decision of the claim between the read and the view can move it too, and the door cannot tell
// those apart, so the sentence names no cause:
// it says what the door knows — the read found the process running, and the claim is state now.
//
// It is not refuseMovedClaim, whose "nothing of it changed" this request's own read can make
// false. It keeps refuseInATurn's code, which the contract gives a claim stored working whose
// process the read at the request finds running (packages/contracts/src/legion-claim-recovery.ts):
// the read found the process running, and only the sentence differs because refuseInATurn's says
// the claim is stored working, which it is no longer — the give-back may have sent its task, held
// that send (supervise's sendPending), or started a stale-plugin relaunch (supervise's
// afterTurn), or another decision may have moved it. This request does not chase the
// claim into its new state: the caller reads the state and asks again (askAgainLater).
func (s *server) refuseNoLongerWorking(w http.ResponseWriter, r *http.Request, token claim.Token, op agentAction, state supervise.ClaimState) {
	s.writeFailure(w, r, http.StatusConflict, claimInATurn, fmt.Sprintf(
		"%s is no longer stored working: this request's read found its process running, and the claim is %s now. %s. %s",
		token, state, op.reaches, askAgainLater))
}

// relaunchWaits is whether a launch the daemon's wake pacing holds waits over this claim
// (supervise.ClaimView.WakeWaiting, supervise.StartsProcess). Read of a claim that is working,
// it is the window a death under a compaction leaves when the pacing parks the relaunch: the
// claim is stored working over the process it lost, with nothing in a turn and nothing that
// will end one, and the launch it waits for is the one the refusal names (supervise's
// TestACompactionWhoseRelaunchWaitsItsTurnLeavesTheOwedTaskToThatTurn). Both recoveries read
// it before anything else of a claim stored working, because the launch owns the process it
// waits over: its turn lets that process go and starts the next, so what a read of that
// process found would decide nothing (refuseWorkingClaim). The machine says the same from its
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

// startsAgain is whether a claim runs no agent that a fresh session could let go: queued (its
// session ended, or nothing launched it) or failed. The fresh session starts such a claim where it
// stands, with the retry in a new session (retryStart).
func startsAgain(state supervise.ClaimState) bool {
	return supervise.RunsNothingState(state)
}

// agentRunning is whether a claim runs an agent that is in no turn: one registered, ready or
// idle. It is the set whose process the fresh session lets go at once (startFresh), where a claim
// whose launch has not registered yet is refused rather than waited for. A compaction takes a
// narrower set, the two the machine itself takes one in (supervise's onCompact rows).
func agentRunning(state supervise.ClaimState) bool {
	return state == supervise.StateRegistered || state == supervise.StateReady || state == supervise.StateIdle
}

// storedWorking is whether the claim's record says working, which is the whole of what it
// checks: every claim in a turn passes it, as the claim no process stands behind does. The
// fresh session reaches only the second of those, and it tells the two apart by the read of
// the claim's process made at the request, never by the record (refuseWorkingClaim,
// supervise.Machine.ReadProcess), so this names no more than the state that read is made of.
// It stands beside agentRunning and startsAgain because the sentence the operation gives of
// what it reaches is built from all three (freshSessionOp,
// TestEachDoorNamesTheStatesItsOwnPredicatesReach).
func storedWorking(state supervise.ClaimState) bool {
	return state == supervise.StateWorking
}

// refuseFreshSessionRefusedAsWorking answers a fresh session the machine refused because it found
// the claim working, from view, the claim as the machine published it after that refusal: the
// claim entered a turn, or another request moved it, between the route's view and the machine's
// lock, and nothing of it changed. A claim no longer stored working moved under the request
// (refuseMovedClaim); a claim still stored working is read again under the machine's lock, in the
// one order both doors read such a claim (refuseWorkingClaim), and answered by what that read
// finds, a process found gone once more being the claim that moved: the machine takes a fresh
// session over a process its read recorded gone, so the claim was not that claim when the
// decision reached it. It is not read a third time: a request that chased the claim would have
// no end it could promise. It takes the view rather than reading it, so the moment between the
// machine's refusal and that view is one a caller can hand it.
func (s *server) refuseFreshSessionRefusedAsWorking(w http.ResponseWriter, r *http.Request, m *supervise.Machine,
	token claim.Token, view supervise.ClaimView) {
	switch {
	case view.State != supervise.StateWorking:
		s.refuseMovedClaim(w, r, token, freshSessionOp)
	case !s.refuseWorkingClaim(w, r, m, token, view, freshSessionOp):
		s.refuseMovedClaim(w, r, token, freshSessionOp)
	}
}

// notStartedAgain is the sentence of a fresh session whose decision let the claim's agent go and
// left its session behind, and whose launch of the new agent then failed, which rides the 200
// answer (FreshSessionResponse.PhaseNotRestarted). It names the claim and the machine's own words
// for the failure, and then the state the claim stands in after it, read from the machine rather
// than assumed: a launch the store would not write leaves the claim launching, tried again at the
// probe interval (supervise's launchNow, relaunchLater), and one the lifecycle recheck refused
// leaves it queued, which a fresh session asked again starts. The sentence promises nothing of
// what comes next (askAgainLater).
func notStartedAgain(token claim.Token, state supervise.ClaimState, failure error) string {
	return fmt.Sprintf("%s was stopped for a fresh session, and the start of it in a new session was refused: %v. It is %s now; `read_state` (`legion claims list`) shows its state",
		token, failure, state)
}

// refusedAfterTheStop answers a fresh session whose decision let the claim's agent go and left
// its session behind, and whose launch of the new agent then failed:
//
//  1. It writes a Warn line with the claim, its state and the machine's error.
//  2. It reads where the caller is placed (readsTheStopAsAFailure).
//  3. A caller at processReadContract or above gets the 200 with the failure in
//     phaseNotRestarted (notStartedAgain).
//  4. A caller below it gets the failure that contract 103 gave for the refused step
//     (operationFailure, under by, the caller whose door the fresh session came through), and
//     one Info line (servedTheStopAsAFailure) says that the daemon served that caller the
//     failure in place of the 200.
//
// The Info line names the caller's address, its pod (empty for a caller its header placed), the
// contract the decision followed, which is restore, and the contract this daemon declares, as a
// value strip's line of the state does (recordShaping). It also names the claim.
// operationFailure writes its own line, "api: an agent action failed", for a failure that is
// no RefusedError, on every door, and that line names by and does not say that the caller was
// served down.
func (s *server) refusedAfterTheStop(w http.ResponseWriter, r *http.Request, m *supervise.Machine, token claim.Token,
	by supervise.Asker, err error) (status int, notRestarted string, effect freshOutcome, ok bool) {
	state := m.View().State
	s.log.Warn("api: a fresh session let the claim's agent go and the start of it in a new session failed",
		"claim", token, "state", state, "error", err)
	at, servedDown := s.readsTheStopAsAFailure(r)
	if !servedDown {
		return http.StatusOK, notStartedAgain(token, state, err), freshStopped, true
	}
	s.operationFailure(w, r, by, "fresh session", token, err)
	s.log.Info(servedTheStopAsAFailure, "caller", r.RemoteAddr, "pod", at.pod,
		"pluginContract", at.restore, "daemonApiVersion", DaemonAPIVersion(), "follows", followsRestore,
		"claim", token, "request", "fresh session", "served", servedTheRefusedStep)
	return 0, "", freshStopped, false
}

// servedTheStopAsAFailure is the message of the line that refusedAfterTheStop writes for a
// caller below processReadContract, and servedTheRefusedStep is what that line says the caller
// was served. The test that reads the daemon's log reads the same strings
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
// issue's admission slot (waitNamed). The `legion` tool description of a plugin below
// claimStartContract says that an empty answer means the start ran and that phaseNotRestarted
// names a claim that runs, so a controller reading the new answer would read a start that has not
// happened. The decision follows restore, as readsTheStopAsAFailure's does and for its reason:
// what moved is what an answer means, and no key of it (followsRestore).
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
// place of the newer answer, with the fields refusedAfterTheStop's line names.
func (s *server) servedAsBefore(r *http.Request, at placement, token claim.Token, served string) {
	s.log.Info(servedAClaimStartAsBefore, "caller", r.RemoteAddr, "pod", at.pod,
		"pluginContract", at.restore, "daemonApiVersion", DaemonAPIVersion(), "follows", followsRestore,
		"claim", token, "served", served)
}

// servedAClaimStartAsBefore is the message of servedAsBefore's line, and servedNoWait what it
// says the caller was served.
const (
	servedAClaimStartAsBefore = "api: answered a claim's start to the caller's plugin contract"
	servedNoWait              = "no phaseNotRestarted for a start that waits for its issue's admission slot, as before claimStartContract"
	servedTheRefusal          = "the refusal of a start after the fresh session's forget, as before claimStartContract, in place of the 200 with phaseNotRestarted"
)
