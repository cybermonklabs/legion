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
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// FreshSessionResponse confirms the request to replace the claim's recorded session. A new
// session may have started, be starting, or wait for a phase start. PhaseNotRestarted explains a
// start waiting for admission, a phase restart that did not run, or a start that failed after the
// effect had already changed the claim. The caller reads the claim's state separately.
type FreshSessionResponse struct {
	PhaseNotRestarted string `json:"phaseNotRestarted,omitempty"`
}

const (
	// A running process behind a working claim, or an ongoing compaction, bars both recoveries.
	claimInATurn = "CLAIM_IN_A_TURN"
	// No settled agent to act on: a launch in flight, an unread process, or a claim that moved.
	claimUnsettled = "CLAIM_UNSETTLED"
)

const askAgainLater = "Ask again later; `read_state` (`legion claims list`) shows its state"

var freshSessionOp = agentAction{
	name:        "a fresh session",
	invalidRole: "its own agent takes no fresh session",
	cutsTheTurn: "a fresh session would cut that turn off",
	reaches:     "A fresh session reaches an agent that is registered, ready or idle, one that is queued or failed, and one whose claim is stored working and that no process stands behind",
}

// claimFreshSession serves the controller's fresh session as a shaped answer. Its status is
// always 200 for a successful request; the operator's door can report a start under way as 202.
func (s *server) claimFreshSession(w http.ResponseWriter, r *http.Request) {
	target, ok := s.agentDoor(w, r, freshSessionOp)
	if !ok {
		return
	}
	defer target.release()
	_, notRestarted, effect, ok := s.serveFreshSession(w, target.request, target.machine, target.token, target.by)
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

// freshOutcome tells the controller's log what the effect did, not what sentence it returned.
type freshOutcome int

const (
	freshStarted freshOutcome = iota
	freshStopped              // The direct fresh session changed the claim but the new start failed.
	freshLeft                 // The retry left the claim running nothing, for example waiting for a slot.
)

func outcomeOf(started bool) freshOutcome {
	if started {
		return freshStarted
	}
	return freshLeft
}

func (s *server) serveFreshSession(w http.ResponseWriter, r *http.Request, m *supervise.Machine, token claim.Token,
	by supervise.Asker) (int, string, freshOutcome, bool) {
	return s.serveFreshRecovery(w, r, m, token, s.freshSessionEffect(r.Context(), m, token, by, RecoveryOptions{}))
}

// serveFreshRecovery shapes partial outcomes for older HTTP callers. A non-HTTP caller
// instead gets a typed refusal with what changed (Recoveries.FreshSession).
func (s *server) serveFreshRecovery(w http.ResponseWriter, r *http.Request, m *supervise.Machine,
	token claim.Token, result freshRecovery) (int, string, freshOutcome, bool) {
	if result.outcome == freshStopped {
		if at, below := s.readsTheStopAsAFailure(r); below {
			stop := result.oldOperation
			s.operationFailure(w, r, stop.by, stop.request, token, stop.err)
			s.log.Info(servedTheStopAsAFailure, "caller", r.RemoteAddr, "pod", at.pod,
				"pluginContract", at.restore, "daemonApiVersion", DaemonAPIVersion(), "follows", followsRestore,
				"claim", token, "request", stop.request, "served", servedTheRefusedStep)
			return 0, "", freshStopped, false
		}
		return http.StatusOK, result.refusedNote(token, m.View().State), freshStopped, true
	}
	status, note, ok := s.serveRecoveryStart(w, r, m, token, result.recoveryStart)
	return status, note, result.outcome, ok
}

// heldForItsFailedLaunches identifies the one launching claim a fresh session reaches.
func heldForItsFailedLaunches(c supervise.Claim, view supervise.ClaimView) bool {
	return c.State == supervise.StateLaunching && c.Locator == nil &&
		view.WakeWaiting != nil && view.WakeWaiting.Kind == supervise.WakeLaunchHeld
}

// owesTask says whether the new session gets the claim's own pending task. A production check
// look is work only while the look still holds. Read it in its issue's tree scope.
func (s *server) owesTask(ctx context.Context, c supervise.Claim) (bool, error) {
	pending := c.Pending
	if !supervise.HoldsWork(pending) {
		return false, nil
	}
	if pending.CheckLook.Look <= 0 || s.pool == nil {
		return true, nil
	}
	var holds bool
	err := store.ReadScoped(ctx, s.pool, "read the task of a fresh session", treelock.ForIssueIfRecorded(c.Issue), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		holds, err = record.ReadLookHolds(ctx, s.records, tx, c.Issue, pending.CheckLook, pending.LookID)
		return err
	})
	return holds, err
}

func recoveryMovedRefusal(token claim.Token, op agentAction) *Refusal {
	return recoveryConflict(claimUnsettled, "%s moved while the request was made, and nothing of it changed. %s. %s",
		token, op.reaches, askAgainLater)
}

// A parked launch owns the process it waits over; neither recovery probes that process.
func relaunchWaits(view supervise.ClaimView) bool {
	return view.WakeWaiting != nil && supervise.StartsProcess(view.WakeWaiting.Kind)
}

func startsAgain(state supervise.ClaimState) bool {
	return supervise.RunsNothingState(state)
}

func agentRunning(state supervise.ClaimState) bool {
	return state == supervise.StateRegistered || state == supervise.StateReady || state == supervise.StateIdle
}

// storedWorking names the stored state, not whether the process is still alive.
func storedWorking(state supervise.ClaimState) bool {
	return state == supervise.StateWorking
}

func notStartedAgain(token claim.Token, state supervise.ClaimState, failure error) string {
	return fmt.Sprintf("%s was stopped for a fresh session, and the start of it in a new session failed: %v. It is %s now; `read_state` (`legion claims list`) shows its state",
		token, failure, state)
}

const (
	servedTheStopAsAFailure = "api: answered a fresh session to the caller's plugin contract"
	servedTheRefusedStep    = "the failure of the refused step, which contract 103 answered, in place of the 200 with phaseNotRestarted that contract 104 answers"
)

// A caller below processReadContract reads a 200 as a running claim. Serve it the failure
// when the direct fresh session changed the claim but could not start the new session.
func (s *server) readsTheStopAsAFailure(r *http.Request) (placement, bool) {
	at := s.contractsFor(r, s.placingClaims(r))
	return at, at.restore < processReadContract
}

// A caller below claimStartContract cannot read a wait note or a success status after the
// retry's forget but before a start. Use restore, which follows the contract the caller reads.
func (s *server) answersAsBefore(r *http.Request) (placement, bool) {
	at := s.contractsFor(r, s.placingClaims(r))
	return at, at.restore < entryNumber(claimStartContract)
}

func (s *server) waitNamed(r *http.Request, token claim.Token, sentence string) string {
	if at, below := s.answersAsBefore(r); below {
		s.servedAsBefore(r, at, token, servedNoWait)
		return ""
	}
	return sentence
}

func (s *server) servedAsBefore(r *http.Request, at placement, token claim.Token, served string) {
	s.log.Info(servedAClaimStartAsBefore, "caller", r.RemoteAddr, "pod", at.pod,
		"pluginContract", at.restore, "daemonApiVersion", DaemonAPIVersion(), "follows", followsRestore,
		"claim", token, "served", served)
}

const (
	servedAClaimStartAsBefore = "api: answered a claim's start to the caller's plugin contract"
	servedNoWait              = "no phaseNotRestarted for a start that waits for its issue's admission slot, as before claimStartContract"
	servedTheRefusal          = "the refusal of a start after the fresh session's forget, as before claimStartContract, in place of the 200 with phaseNotRestarted"
)
