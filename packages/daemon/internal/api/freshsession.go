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

type FreshSessionResponse struct {
	PhaseNotRestarted string `json:"phaseNotRestarted,omitempty"`
}

const (
	claimInATurn   = "CLAIM_IN_A_TURN"
	claimUnsettled = "CLAIM_UNSETTLED"
)

const askAgainLater = "Ask again later; `read_state` (`legion claims list`) shows its state"

var freshSessionOp = agentAction{
	name:               "a fresh session",
	invalidRole:        "its own agent takes no fresh session",
	checksStepStanding: true,
	cutsTheTurn:        "a fresh session would cut that turn off",
	reaches:            "A fresh session reaches an agent that is registered, ready or idle, one that is queued or failed, and one whose claim is stored working and that no process stands behind",
}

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

type freshOutcome int

const (
	freshStarted freshOutcome = iota
	freshStopped
	freshLeft
)

func outcomeOf(started bool) freshOutcome {
	if started {
		return freshStarted
	}
	return freshLeft
}

func (s *server) freshSession(w http.ResponseWriter, r *http.Request, m *supervise.Machine, token claim.Token,
	by supervise.Asker) (status int, notRestarted string, effect freshOutcome, ok bool) {
	if s.releaseRefused(w, r, "fresh-session") {
		return 0, "", freshStarted, false
	}
	c := m.Claim()
	if c.Role == claim.RoleController {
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
		if s.refuseWorkingClaim(w, r, m, token, view, freshSessionOp) {
			return 0, "", freshStarted, false
		}
		return s.startFresh(w, r, m, token, c, by)
	case agentRunning(c.State), c.State == supervise.StateQueued:
		return s.startFresh(w, r, m, token, c, by)
	case heldForItsFailedLaunches(c, view), supervise.RunsNothingState(c.State):
		status, notRestarted, started, ok := s.retryStart(w, r, m, token, true, by)
		return status, notRestarted, outcomeOf(started), ok
	}
	s.writeFailure(w, r, http.StatusConflict, claimUnsettled, fmt.Sprintf(
		"%s is %s. %s. %s", token, c.State, freshSessionOp.reaches, askAgainLater))
	return 0, "", freshStarted, false
}

func (s *server) startFresh(w http.ResponseWriter, r *http.Request, m *supervise.Machine, token claim.Token,
	before supervise.Claim, by supervise.Asker) (status int, notRestarted string, effect freshOutcome, ok bool) {
	unlock := func() {}
	if s.pool != nil && before.Session != "" {
		ctx, release := s.issueLocks.LockContext(r.Context(), before.Issue)
		unlock = release
		r = r.WithContext(ctx)
	}
	underWay, stopping, err := s.startUnderWay(r, m, token, "fresh session", supervise.RequestFreshSession{
		Claim: token, By: by, CheckReportWork: func(ctx context.Context, current supervise.Claim) (bool, error) {
			if current.Generation != before.Generation || current.Session != before.Session {
				return false, &supervise.RefusedError{State: current.State, Request: "fresh session", Reason: "the recorded session or launch changed before the fresh session"}
			}
			if s.pool == nil {
				return false, nil
			}
			return s.freshSessionReportPending(ctx, current)
		},
	})
	unlock()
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
		if phaseStatus, refusal, waits, restarted := s.restartWorkedPhase(r, token, back, before.State == supervise.StateQueued); restarted {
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

func (s *server) freshSessionReportPending(ctx context.Context, c supervise.Claim) (bool, error) {
	return store.ReadOnly(ctx, s.pool, "read the recorded session's pending report work", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return record.ReportWorkPending(ctx, tx, c.Issue, c.Token, c.Generation, c.Session)
	})
}

func changedBefore(before, after supervise.Claim) bool {
	return after.Session != before.Session || after.State != before.State
}

func heldForItsFailedLaunches(c supervise.Claim, view supervise.ClaimView) bool {
	return c.State == supervise.StateLaunching && c.Locator == nil &&
		view.WakeWaiting != nil && view.WakeWaiting.Kind == supervise.WakeLaunchHeld
}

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

func (s *server) refuseInATurn(w http.ResponseWriter, r *http.Request, token claim.Token, op agentAction) {
	s.writeFailure(w, r, http.StatusConflict, claimInATurn, fmt.Sprintf(
		"%s is stored working: if a turn of it is running, %s. %s. %s", token, op.cutsTheTurn, op.reaches, askAgainLater))
}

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

func (s *server) refuseParkedRelaunch(w http.ResponseWriter, r *http.Request, token claim.Token, op agentAction) {
	s.writeFailure(w, r, http.StatusConflict, claimUnsettled, fmt.Sprintf(
		"%s has a relaunch in flight: the daemon is starting its process again, and that relaunch waits its turn in the wake pacing. %s. %s",
		token, op.reaches, askAgainLater))
}

func (s *server) refuseUnreadableProcess(w http.ResponseWriter, r *http.Request, token claim.Token, op agentAction) {
	s.writeFailure(w, r, http.StatusConflict, claimUnsettled, fmt.Sprintf(
		"%s is stored working and the daemon could not read whether its process is running: the runtime did not answer, and nothing of the claim changed. %s. %s",
		token, op.reaches, askAgainLater))
}

func (s *server) refuseUnrecordedProcess(w http.ResponseWriter, r *http.Request, token claim.Token, op agentAction) {
	s.writeFailure(w, r, http.StatusConflict, claimUnsettled, fmt.Sprintf(
		"%s is stored working and records no process for the daemon to read, so nothing says whether a turn of it is running, and nothing of the claim changed. %s. %s",
		token, op.reaches, askAgainLater))
}

func (s *server) refuseMovedClaim(w http.ResponseWriter, r *http.Request, token claim.Token, op agentAction) {
	s.writeFailure(w, r, http.StatusConflict, claimUnsettled, fmt.Sprintf(
		"%s moved while the request was made, and nothing of it changed. %s. %s",
		token, op.reaches, askAgainLater))
}

func (s *server) refuseNoLongerWorking(w http.ResponseWriter, r *http.Request, token claim.Token, op agentAction, state supervise.ClaimState) {
	s.writeFailure(w, r, http.StatusConflict, claimInATurn, fmt.Sprintf(
		"%s is no longer stored working: this request's read found its process running, and the claim is %s now. %s. %s",
		token, state, op.reaches, askAgainLater))
}

func relaunchWaits(view supervise.ClaimView) bool {
	return view.WakeWaiting != nil && supervise.StartsProcess(view.WakeWaiting.Kind)
}

func startsAgain(state supervise.ClaimState) bool {
	return supervise.RunsNothingState(state)
}

func agentRunning(state supervise.ClaimState) bool {
	return state == supervise.StateRegistered || state == supervise.StateReady || state == supervise.StateIdle
}

func storedWorking(state supervise.ClaimState) bool {
	return state == supervise.StateWorking
}

func (s *server) refuseFreshSessionRefusedAsWorking(w http.ResponseWriter, r *http.Request, m *supervise.Machine,
	token claim.Token, view supervise.ClaimView) {
	switch {
	case view.State != supervise.StateWorking:
		s.refuseMovedClaim(w, r, token, freshSessionOp)
	case !s.refuseWorkingClaim(w, r, m, token, view, freshSessionOp):
		s.refuseMovedClaim(w, r, token, freshSessionOp)
	}
}

func notStartedAgain(token claim.Token, state supervise.ClaimState, failure error) string {
	return fmt.Sprintf("%s was stopped for a fresh session, and the start of it in a new session was refused: %v. It is %s now; `read_state` (`legion claims list`) shows its state",
		token, failure, state)
}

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

const (
	servedTheStopAsAFailure = "api: answered a fresh session to the caller's plugin contract"
	servedTheRefusedStep    = "the failure of the refused step, which contract 103 answered, in place of the 200 with phaseNotRestarted that contract 104 answers"
)

func (s *server) readsTheStopAsAFailure(r *http.Request) (placement, bool) {
	at := s.contractsFor(r, s.placingClaims(r))
	return at, at.restore < processReadContract
}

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
