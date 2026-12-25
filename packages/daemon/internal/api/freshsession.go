package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"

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

const freshSessionReason = "a fresh session was asked for"

var freshSessionOp = agentAction{
	name:               "a fresh session",
	invalidRole:        "its own agent takes no fresh session",
	checksStepStanding: true,
	cutsTheTurn:        "a fresh session would cut that turn off",
	reaches:            "A fresh session reaches an agent that is registered, ready or idle, one that is suspended, failed or retired, and one whose claim is stored working and that no process stands behind",
	liveStates:         "registered, ready or idle",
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
	by supervise.SuspendSource) (status int, notRestarted string, effect freshOutcome, ok bool) {
	if s.releaseRefused(w, r, "fresh-session") {
		return 0, "", freshStarted, false
	}
	c := m.Claim()
	if c.Role == claim.RoleController {
		s.writeFailure(w, r, http.StatusConflict, "NOT_THE_CONTROLLER", fmt.Sprintf(
			"%s is the project's controller: %s is what starts it — it launches a queued controller, resumes one the daemon suspended, and retries one that failed or retired — so the controller is left to that keeper, whatever state it is in, and no fresh session is run on it here",
			token, controllerKeeperName))
		return 0, "", freshStarted, false
	}
	if s.refusedWhilePaused(w, r, "fresh session", c) {
		return 0, "", freshStarted, false
	}
	view := m.View()
	stopped := false
	outcome := nothingChanged
	releaseReports := func() {}
	hold := c.HeldAgainst(by)
	switch {
	case view.SuspensionHeld:
		return 0, "", freshStarted, s.refuseHeldSuspension(w, r, token, c.State, c.Role, freshSessionOp, hold)
	case hold != nil:
		s.refuseHold(w, r, token, freshSessionOp, by, hold, nothingChanged)
		return 0, "", freshStarted, false
	case storedWorking(c.State):
		if s.refuseWorkingClaim(w, r, m, token, view, freshSessionOp) {
			return 0, "", freshStarted, false
		}
		fallthrough
	case agentRunning(c.State):
		releaseReports = sync.OnceFunc(s.issueLocks.Lock(c.Issue))
		defer releaseReports()
		if !s.suspendForFreshSession(w, r, m, c, by) {
			return 0, "", freshStarted, false
		}
		stopped, outcome = true, itsSuspensionTakenOver
	case heldForItsFailedLaunches(c, view):
	case startsAgain(c.State):
	default:
		s.writeFailure(w, r, http.StatusConflict, claimUnsettled, fmt.Sprintf(
			"%s is %s. %s. %s", token, c.State, freshSessionOp.reaches, askAgainLater))
		return 0, "", freshStarted, false
	}
	forgot := ""
	if session := m.Claim().Session; session != "" && !heldForItsFailedLaunches(c, view) {
		switch err := s.forgetRecordedSession(r, m, token, session, by, c.HoldsSuspendedSession()); {
		case holdRefusal(err):
			s.log.Warn("api: a suspension above the caller took the agent over before the fresh session's forget, which kept its session",
				"claim", token, "session", session, "stopped", stopped, "error", err)
			s.refuseHold(w, r, token, freshSessionOp, by, err, outcome)
			return 0, "", freshStarted, false
		case err != nil && stopped:
			return s.refusedAfterTheStop(w, r, m, token, by, forgetAfterTheStop, err, "session", session)
		case err != nil:
			s.operationFailure(w, r, by, "forget-session", token, err)
			return 0, "", freshStarted, false
		}
		outcome, forgot = sessionLeftBehind, session
	}
	releaseReports()
	if s.beforeFreshSessionResume != nil {
		s.beforeFreshSessionResume()
	}
	if m.Claim().State != supervise.StateSuspended {
		status, notRestarted, started, ok := s.retryStart(w, r, m, token, true, forgot, by)
		return status, notRestarted, outcomeOf(started), ok
	}
	resume := supervise.RequestResume{Claim: token, By: by}
	underWay, stopping, err := s.startUnderWay(r, m, token, "resume", resume)
	switch {
	case stopping != "" && stopped:
		s.refuse(w, r, http.StatusServiceUnavailable, stopping)
		return 0, "", freshStarted, false
	case stopping != "":
		status, notRestarted, _, ok := s.refusedAfterTheForget(w, r, m, token, forgot, stopping,
			func() { s.refuse(w, r, http.StatusServiceUnavailable, stopping) })
		return status, notRestarted, freshLeft, ok
	case err != nil && stopped:
		return s.refusedAfterTheStop(w, r, m, token, by, resumeAfterTheStop, err, "state", m.View().State)
	case holdRefusal(err):
		_, heldBy, lifts, _ := holdSentences(token, err)
		status, notRestarted, _, ok := s.refusedAfterTheForget(w, r, m, token, forgot, "it is "+heldBy+". "+lifts,
			func() { s.refuseHold(w, r, token, freshSessionOp, by, err, outcome) })
		return status, notRestarted, freshLeft, ok
	case err != nil && !refusedByTheMachine(err):
		s.operationFailure(w, r, by, "resume", token, failedAfterTheForget(err, token, forgot))
		return 0, "", freshLeft, false
	case err != nil:
		status, notRestarted, _, ok := s.refusedAfterTheForget(w, r, m, token, forgot, err.Error(),
			func() { s.operationFailure(w, r, by, "resume", token, err) })
		return status, notRestarted, freshLeft, ok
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
	s.log.Info("api: a fresh session was started for a claim that was suspended", "claim", token, "underWay", underWay)
	return status, notRestarted, freshStarted, true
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

func (s *server) refuseHeldSuspension(w http.ResponseWriter, r *http.Request, token claim.Token, state supervise.ClaimState,
	role claim.Role, op agentAction, hold error) bool {
	code := claimUnsettled
	if state == supervise.StateWorking {
		code = claimInATurn
	}
	if _, heldBy, lifts, held := holdSentences(token, hold); held {
		s.writeFailure(w, r, http.StatusConflict, code, fmt.Sprintf(
			"%s has a suspension held over it, and %s reaches no agent a suspension waits over, whatever state it is in; it is %s. %s",
			token, op.name, heldBy, lifts))
		return false
	}
	s.writeFailure(w, r, http.StatusConflict, code, fmt.Sprintf(
		"%s has a suspension held over it, and %s reaches no agent a suspension waits over, whatever state it is in. Of the agents with no suspension held over them, %s reaches those that are suspended, failed or retired, and %s reaches those that are %s. %s",
		token, op.name, startsAgainName(role), op.name, op.liveStates, askAgainLater))
	return false
}

func relaunchWaits(view supervise.ClaimView) bool {
	return view.WakeWaiting != nil && supervise.StartsProcess(view.WakeWaiting.Kind)
}

func startsAgain(state supervise.ClaimState) bool {
	return state == supervise.StateSuspended || supervise.FailedOrRetired(state)
}

func agentRunning(state supervise.ClaimState) bool {
	return state == supervise.StateRegistered || state == supervise.StateReady || state == supervise.StateIdle
}

func storedWorking(state supervise.ClaimState) bool {
	return state == supervise.StateWorking
}

func (s *server) suspendForFreshSession(w http.ResponseWriter, r *http.Request, m *supervise.Machine, c supervise.Claim,
	by supervise.SuspendSource) bool {
	token := c.Token
	ctx, decided := s.decision(r, token)
	defer decided()
	if s.stopped(w, r, "suspend") {
		return false
	}
	err := m.SuspendForFreshSession(ctx, supervise.RequestSuspend{
		Claim: token, Reason: freshSessionReason, By: by, NeverHold: true,
	}, c.Generation, c.Session, s.freshSessionReportPending)
	var refused *supervise.RefusedError
	switch {
	case errors.As(err, &refused) && refused.State == supervise.StateWorking:
		s.refuseSuspensionRefusedAsWorking(w, r, m, token, m.View(), by)
		return false
	case holdRefusal(err):
		s.refuseHold(w, r, token, freshSessionOp, by, err, nothingChanged)
		return false
	case err != nil:
		s.operationFailure(w, r, by, "suspend", token, err)
		return false
	}
	return true
}

func (s *server) freshSessionReportPending(ctx context.Context, c supervise.Claim) (bool, error) {
	return store.ReadOnly(ctx, s.pool, "read the recorded session's pending report work", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return record.ReportWorkPending(ctx, tx, c.Issue, c.Token, c.Generation, c.Session)
	})
}

func (s *server) refuseSuspensionRefusedAsWorking(w http.ResponseWriter, r *http.Request, m *supervise.Machine,
	token claim.Token, view supervise.ClaimView, by supervise.SuspendSource) {
	switch {
	case view.SuspensionHeld:
		s.refuseHeldSuspension(w, r, token, view.State, view.Role, freshSessionOp, view.HeldAgainst(by))
	case view.State != supervise.StateWorking:
		s.refuseMovedClaim(w, r, token, freshSessionOp)
	case !s.refuseWorkingClaim(w, r, m, token, view, freshSessionOp):
		s.refuseMovedClaim(w, r, token, freshSessionOp)
	}
}

func notStartedAgain(token claim.Token, state supervise.ClaimState, step string, refusal error) string {
	said := fmt.Sprintf("%s was stopped for a fresh session, and %s was refused: %v", token, step, refusal)
	if state == supervise.StateSuspended {
		return said + ". It is suspended, and nothing starts a suspended claim by itself, so a fresh session asked again is what starts it"
	}
	return fmt.Sprintf("%s. It is %s now; `read_state` (`legion claims list`) shows its state", said, state)
}

type refusedStep struct {
	request, step, warning string
}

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

func (s *server) refusedAfterTheStop(w http.ResponseWriter, r *http.Request, m *supervise.Machine, token claim.Token,
	by supervise.SuspendSource, step refusedStep, err error, detail ...any) (status int, notRestarted string, effect freshOutcome, ok bool) {
	s.log.Warn(step.warning, append(append([]any{"claim", token}, detail...), "error", err)...)
	at, servedDown := s.readsTheStopAsAFailure(r)
	if !servedDown {
		return http.StatusOK, notStartedAgain(token, m.View().State, step.step, err), freshStopped, true
	}
	s.operationFailure(w, r, by, step.request, token, err)
	s.log.Info(servedTheStopAsAFailure, "caller", r.RemoteAddr, "pod", at.pod,
		"pluginContract", at.restore, "daemonApiVersion", DaemonAPIVersion(), "follows", followsRestore,
		"claim", token, "request", step.request, "served", servedTheRefusedStep)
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
