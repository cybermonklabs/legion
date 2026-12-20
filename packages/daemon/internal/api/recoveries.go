package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Refusal describes a recovery that could not complete.
// AfterStop reports that the recovery stopped the claim before it was refused.
type Refusal struct {
	Status    int
	Code      string
	Message   string
	AfterStop bool

	pause        *PauseFailure
	sentenceOnly bool
}

// Recoveries runs claim recovery operations for daemon code that holds no HTTP request; the routes
// run them through it too.
type Recoveries struct {
	server  *server
	machine *supervise.Machine
}

var errRecoveryDecisionsRequired = errors.New("recovery operations require shared route decisions")

// NewRecoveries builds recovery operations with the daemon's shared route decisions.
func NewRecoveries(opts Options) (*Recoveries, error) {
	if opts.Decisions == nil {
		return nil, errRecoveryDecisionsRequired
	}
	return &Recoveries{server: newServer(opts)}, nil
}

func (r *Recoveries) machineFor(token claim.Token) (*supervise.Machine, bool) {
	if r.machine != nil {
		return r.machine, true
	}
	return r.server.supervisor.Machine(token)
}

func recoveryConflict(code, format string, args ...any) *Refusal {
	return &Refusal{Status: http.StatusConflict, Code: code, Message: fmt.Sprintf(format, args...)}
}

func (s *server) writeRecoveryRefusal(w http.ResponseWriter, r *http.Request, refusal *Refusal) {
	switch {
	case refusal.pause != nil:
		s.writeAnswer(w, r, AnswerRefusal, refusal.Status, *refusal.pause)
	case refusal.sentenceOnly:
		s.refuse(w, r, refusal.Status, refusal.Message)
	default:
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
	}
}

func (s *server) recoveryWorkingRefusal(ctx context.Context, m *supervise.Machine, token claim.Token,
	view supervise.ClaimView, op agentAction) *Refusal {
	parked := func() *Refusal {
		return recoveryConflict(claimUnsettled, "%s has a relaunch in flight: the daemon is starting its process again, and that relaunch waits its turn in the wake pacing. %s. %s", token, op.reaches, askAgainLater)
	}
	inTurn := func() *Refusal {
		return recoveryConflict(claimInATurn, "%s is stored working: if a turn of it is running, %s. %s. %s", token, op.cutsTheTurn, op.reaches, askAgainLater)
	}
	// A parked launch or an ongoing compaction owns the process, so neither is probed.
	if relaunchWaits(view) {
		return parked()
	}
	if view.Compacting {
		return inTurn()
	}
	ctx, decided := s.decisionContext(ctx, token)
	defer decided()
	switch read := m.ReadProcess(ctx); read {
	case supervise.ProcessGone:
		return nil
	case supervise.ProcessUnanswered:
		return recoveryConflict(claimUnsettled, "%s is stored working and the daemon could not read whether its process is running: the runtime did not answer, and nothing of the claim changed. %s. %s", token, op.reaches, askAgainLater)
	case supervise.ProcessRuns:
		if state := m.View().State; state != supervise.StateWorking {
			return recoveryConflict(claimInATurn, "%s is no longer stored working: this request's read found its process running, and the claim is %s now. %s. %s", token, state, op.reaches, askAgainLater)
		}
		return inTurn()
	case supervise.ProcessReplacedByLaunch:
		return parked()
	case supervise.ProcessNotRecorded:
		return recoveryConflict(claimUnsettled, "%s is stored working and records no process for the daemon to read, so nothing says whether a turn of it is running, and nothing of the claim changed. %s. %s", token, op.reaches, askAgainLater)
	default:
		s.logFailure("api: the read of a claim's process gave an answer no refusal decides", "claim", token, "read", string(read))
		return &Refusal{Status: http.StatusInternalServerError, sentenceOnly: true, Message: fmt.Sprintf(
			"the read of %s's process answered %q, which this daemon has no answer for; nothing of the claim changed", token, read)}
	}
}

func (s *server) compactStateRefusal(ctx context.Context, m *supervise.Machine, token claim.Token,
	state supervise.ClaimState, view supervise.ClaimView, by supervise.SuspendSource) *Refusal {
	hold := view.HeldAgainst(by)
	switch {
	case view.SuspensionHeld:
		return makeHeldSuspensionRefusal(token, state, view.Role, compactOp, hold)
	case state == supervise.StateWorking && view.State != supervise.StateWorking:
		return recoveryMovedRefusal(token, compactOp)
	case state == supervise.StateWorking && view.Compacting:
		return recoveryConflict(claimInATurn, "%s is being compacted already. %s. %s",
			token, compactOp.reaches, askAgainLater)
	case state == supervise.StateWorking:
		if refusal := s.recoveryWorkingRefusal(ctx, m, token, view, compactOp); refusal != nil {
			return refusal
		}
		if view.Role == claim.RoleController {
			return compactDeadControllerRefusal(token)
		}
		return compactNotRunningRefusal(token, overADeadProcess, view.Claim, hold)
	case startsAgain(state):
		return compactNotRunningRefusal(token, string(state), view.Claim, hold)
	default:
		return recoveryConflict(claimUnsettled, "%s is %s. %s. %s", token, state, compactOp.reaches, askAgainLater)
	}
}

// Compact compacts the named claim's session and returns the refusal, if any. ctx gets the
// claim-role catalogue the server gives every request, so a caller's context need not carry it.
func (r *Recoveries) Compact(ctx context.Context, token claim.Token, by supervise.SuspendSource) (CompactResponse, *Refusal) {
	m, ok := r.machineFor(token)
	if !ok {
		return CompactResponse{}, &Refusal{Status: http.StatusNotFound, Code: "NO_CLAIM", Message: "no claim " + string(token)}
	}
	return r.server.compactEffect(pods.WithClaimRoles(ctx, r.server.roleCatalogue), m, token, by)
}

// compactEffect is the one compaction: the claim's Oh My Pi session is compacted, and then the
// task the claim owes is sent to it again. The session, its workspace and everything the worker
// knows of its issue stay where they are, and what goes is the length of the transcript the
// provider is asked to read, where a fresh session keeps nothing at all. A claim whose role runs
// on the Claude Code backend has no Oh My Pi session to compact at all, and this effect refuses it
// itself, since no state of the claim says which harness it runs; a read of that harness that
// fails is answered 500 RECORD_UNAVAILABLE, and nothing of the claim changes. Which harness a role
// runs on is the daemon's configuration and the plan of the claim's issue rather than anything the
// claim records, so it is handed to this server as Options.Backend (internal/daemon's
// roleBackends says how it decides).
func (s *server) compactEffect(ctx context.Context, m *supervise.Machine, token claim.Token, by supervise.SuspendSource) (CompactResponse, *Refusal) {
	if c := m.Claim(); s.backend != nil {
		backend, err := s.backend(ctx, c.Issue, c.Role)
		if err != nil {
			s.logContextFailure(ctx, err, "api: the harness of a claim to compact")
			return CompactResponse{}, &Refusal{Status: http.StatusInternalServerError, Code: "RECORD_UNAVAILABLE",
				Message: "could not read the harness of " + string(token)}
		}
		if runtime.Of(backend) == runtime.BackendClaude {
			return CompactResponse{}, recoveryConflict(claimNotOnOmp,
				"%s runs on %s, which has no Oh My Pi session to compact; %s is what starts it again",
				token, runtime.Backends[runtime.BackendClaude].Name, freshSessionName)
		}
	}
	requestContext := ctx
	ctx, decided := s.decisionContext(ctx, token)
	defer decided()
	if stopping := s.stopRefusal("compact"); stopping != "" {
		return CompactResponse{}, &Refusal{Status: http.StatusServiceUnavailable, Message: stopping, sentenceOnly: true}
	}
	c := m.View().Claim
	if !claim.IsController(c.Role, c.Issue, c.Tree) {
		if body := s.pauseRefusal(requestContext, "compact", string(c.Token),
			"a paused project starts no turn of a role but the controller's", "claim", c.Token); body != nil {
			return CompactResponse{}, &Refusal{Status: http.StatusConflict, Code: body.Code, Message: body.Error, pause: body}
		}
	}
	switch err := m.Compact(ctx, compactInstructions); {
	case err == nil:
		return CompactResponse{Compacted: true}, nil
	case errors.Is(err, supervise.ErrCompactInstructions):
		s.logFailure("api: the compaction carried no instructions", "claim", token, "error", err)
		return CompactResponse{}, &Refusal{Status: http.StatusInternalServerError, Code: compactionFailed, Message: err.Error()}
	case errors.Is(err, supervise.ErrCompactNotTaken):
		s.log.Warn("api: the claim was not taken for a compaction", "claim", token, "error", err)
		return CompactResponse{}, recoveryConflict(compactionFailed, "%s", err)
	case errors.Is(err, supervise.ErrCompactNotEnded):
		s.logFailure("api: the compaction ended and the claim could not be given back", "claim", token, "error", err)
		return CompactResponse{}, &Refusal{Status: http.StatusInternalServerError, Code: compactionFailed, Message: err.Error()}
	case errors.Is(err, supervise.ErrCompactProcessGone):
		s.log.Warn("api: the claim lost its process while its session was being compacted", "claim", token)
		return CompactResponse{}, recoveryConflict(compactionFailed,
			"%s lost its process while its session was being compacted: it was not given back, and the task it owes was not sent. %s", token, askAgainLater)
	case errors.Is(err, supervise.ErrCompactSuspended):
		s.log.Warn("api: a suspension held over the claim ended its compaction", "claim", token)
		return CompactResponse{}, recoveryConflict(compactionFailed,
			"%s's session was compacted, and a suspension held over the claim ended that compaction rather than the claim coming back: it was not given back, and the task it owes was not sent. %s", token, askAgainLater)
	default:
		var refused *supervise.RefusedError
		if errors.As(err, &refused) {
			return CompactResponse{}, s.compactStateRefusal(ctx, m, token, refused.State, m.View(), by)
		}
		reason := boundReason(runtime.RefusalReason(err))
		if reason == "" {
			reason = boundReason(err.Error())
		}
		s.log.Warn("api: the claim's session was not compacted; the claim is back and whatever task it owes was sent again",
			"claim", token, "reason", reason)
		return CompactResponse{Reason: reason}, nil
	}
}

func (s *server) suspensionWorkingRefusal(ctx context.Context, m *supervise.Machine, token claim.Token,
	view supervise.ClaimView, by supervise.SuspendSource) *Refusal {
	switch {
	case view.SuspensionHeld:
		return makeHeldSuspensionRefusal(token, view.State, view.Role, freshSessionOp, view.HeldAgainst(by))
	case view.State != supervise.StateWorking:
		return recoveryMovedRefusal(token, freshSessionOp)
	default:
		if refusal := s.recoveryWorkingRefusal(ctx, m, token, view, freshSessionOp); refusal != nil {
			return refusal
		}
		return recoveryMovedRefusal(token, freshSessionOp)
	}
}

func (s *server) suspendFreshEffect(ctx context.Context, m *supervise.Machine, token claim.Token, by supervise.SuspendSource) *Refusal {
	decision, decided := s.decisionContext(ctx, token)
	if stopping := s.stopRefusal("suspend"); stopping != "" {
		decided()
		return &Refusal{Status: http.StatusServiceUnavailable, Message: stopping, sentenceOnly: true}
	}
	// A held suspension could stop a later turn after this request reports a refusal.
	err := m.Handle(decision, supervise.RequestSuspend{Claim: token, Reason: freshSessionReason, By: by, NeverHold: true})
	decided()
	var refused *supervise.RefusedError
	switch {
	case errors.As(err, &refused) && refused.State == supervise.StateWorking:
		return s.suspensionWorkingRefusal(ctx, m, token, m.View(), by)
	case holdRefusal(err):
		return s.holdRefusal(token, freshSessionOp, by, err, nothingChanged)
	case err != nil:
		return s.operationRefusal(by, "suspend", token, err)
	default:
		return nil
	}
}

type recoveryStart struct {
	status       int
	note         string
	started      bool
	refusal      *Refusal
	oldRefusal   *Refusal
	waiting      bool
	forgot       string
	refusalText  string
	oldOperation *recoveryOperation
}

type recoveryOperation struct {
	by      supervise.SuspendSource
	request string
	err     error
}

func (s *server) operationRefusedAfterForget(m *supervise.Machine, token claim.Token, forgot string,
	by supervise.SuspendSource, request string, err error) recoveryStart {
	if forgot == "" {
		return recoveryStart{refusal: s.operationRefusal(by, request, token, err)}
	}
	result := s.startRefusedAfterForget(m, token, forgot, err.Error(), operationRefusalValue(request, token, err))
	result.oldOperation = &recoveryOperation{by: by, request: request, err: err}
	return result
}

func (s *server) startRefusedAfterForget(m *supervise.Machine, token claim.Token, forgot, message string,
	refusal *Refusal) recoveryStart {
	if forgot == "" {
		return recoveryStart{refusal: refusal}
	}
	state := m.View().State
	return recoveryStart{
		status:     http.StatusOK,
		note:       refusedAfterForgetNote(token, forgot, message, state),
		oldRefusal: refusal, forgot: forgot, refusalText: message,
	}
}

func refusedAfterForgetNote(token claim.Token, forgot, message string, state supervise.ClaimState) string {
	return fmt.Sprintf("%s left its recorded session %s behind for a fresh session, and its start was refused: %s. It is %s now, with no session recorded; %s",
		token, forgot, message, state, showsItsState)
}

func (s *server) retryStartEffect(ctx context.Context, m *supervise.Machine, token claim.Token,
	fresh bool, forgot string, by supervise.SuspendSource) recoveryStart {
	c := m.Claim()
	if supervise.FailedOrRetired(c.State) {
		if isPhaseWorker(c.Role) {
			decision, done := s.decisionContext(ctx, token)
			err := m.ForgetLaunchFailures(decision, string(by))
			done()
			if err != nil {
				return recoveryStart{refusal: s.operationRefusal(by, "retry", token, failedAfterTheForget(err, token, forgot))}
			}
		}
		if status, refusal, waits, restarted := s.restartWorkedPhase(ctx, token, c, fresh); restarted {
			switch {
			case refusal != "" && status == http.StatusInternalServerError:
				return recoveryStart{refusal: &Refusal{Status: status, Message: refusal + leftBehind(token, forgot), sentenceOnly: true}}
			case refusal != "":
				return s.startRefusedAfterForget(m, token, forgot, refusal, &Refusal{Status: status, Message: refusal, sentenceOnly: true})
			case waits != nil:
				return recoveryStart{status: status, note: waits.stays(token, c.State, forgot), waiting: true}
			default:
				return recoveryStart{status: status, started: true}
			}
		}
	}
	underWay, stopping, err := s.startUnderWayContext(ctx, m, token, "retry",
		supervise.RequestAskedRetry{Claim: token, FreshSession: fresh, By: by})
	switch {
	case stopping != "":
		return s.startRefusedAfterForget(m, token, forgot, stopping,
			&Refusal{Status: http.StatusServiceUnavailable, Message: stopping, sentenceOnly: true})
	case underWay, errors.Is(err, supervise.ErrSuspendHeld):
		return recoveryStart{status: http.StatusAccepted, started: true}
	case err != nil && !refusedByTheMachine(err):
		return recoveryStart{refusal: s.operationRefusal(by, "retry", token, failedAfterTheForget(err, token, forgot))}
	case err != nil:
		return s.operationRefusedAfterForget(m, token, forgot, by, "retry", err)
	default:
		return recoveryStart{status: http.StatusOK, started: true}
	}
}

type freshRecovery struct {
	recoveryStart
	outcome  freshOutcome
	stopStep refusedStep
	stopErr  error
	stopBy   supervise.SuspendSource
}

// FreshSession leaves the claim's recorded session and starts it again. ctx gets the claim-role
// catalogue the server gives every request, as Compact's does.
func (r *Recoveries) FreshSession(ctx context.Context, token claim.Token, by supervise.SuspendSource) (FreshSessionResponse, bool, *Refusal) {
	m, ok := r.machineFor(token)
	if !ok {
		return FreshSessionResponse{}, false, &Refusal{Status: http.StatusNotFound, Code: "NO_CLAIM", Message: "no claim " + string(token)}
	}
	result := r.server.freshSessionEffect(pods.WithClaimRoles(ctx, r.server.roleCatalogue), m, token, by)
	response := FreshSessionResponse{PhaseNotRestarted: result.note, result: &result}
	if result.refusal != nil {
		return response, false, result.refusal
	}
	if result.oldRefusal != nil {
		return response, false, result.oldRefusal
	}
	return response, result.started, nil
}

func (s *server) stoppedFresh(m *supervise.Machine, token claim.Token, by supervise.SuspendSource,
	step refusedStep, err error, detail ...any) freshRecovery {
	s.log.Warn(step.warning, append(append([]any{"claim", token}, detail...), "error", err)...)
	refusal := operationRefusalValue(step.request, token, err)
	refusal.AfterStop = true
	return freshRecovery{
		recoveryStart: recoveryStart{status: http.StatusOK, note: notStartedAgain(token, m.View().State, step.step, err), oldRefusal: refusal},
		outcome:       freshStopped, stopStep: step, stopErr: err, stopBy: by,
	}
}

func (s *server) freshSessionEffect(ctx context.Context, m *supervise.Machine, token claim.Token, by supervise.SuspendSource) freshRecovery {
	c := m.Claim()
	if c.Role == claim.RoleController {
		return freshRecovery{recoveryStart: recoveryStart{refusal: recoveryConflict("NOT_THE_CONTROLLER",
			"%s is the project's controller: %s is what starts it — it launches a queued controller, resumes one the daemon suspended, and retries one that failed or retired — so the controller is left to that keeper, whatever state it is in, and no fresh session is run on it here",
			token, controllerKeeperName)}}
	}
	if !claim.IsController(c.Role, c.Issue, c.Tree) {
		if body := s.pauseRefusal(ctx, "fresh session", string(c.Token),
			"a paused project starts no turn of a role but the controller's", "claim", c.Token); body != nil {
			return freshRecovery{recoveryStart: recoveryStart{refusal: &Refusal{
				Status: http.StatusConflict, Code: body.Code, Message: body.Error, pause: body}}}
		}
	}
	view := m.View()
	stopped := false
	outcome := nothingChanged
	hold := c.HeldAgainst(by)
	switch {
	case view.SuspensionHeld:
		return freshRecovery{recoveryStart: recoveryStart{refusal: makeHeldSuspensionRefusal(token, c.State, c.Role, freshSessionOp, hold)}}
	case hold != nil:
		return freshRecovery{recoveryStart: recoveryStart{refusal: s.holdRefusal(token, freshSessionOp, by, hold, nothingChanged)}}
	case storedWorking(c.State):
		if refusal := s.recoveryWorkingRefusal(ctx, m, token, view, freshSessionOp); refusal != nil {
			return freshRecovery{recoveryStart: recoveryStart{refusal: refusal}}
		}
		fallthrough
	case agentRunning(c.State):
		if refusal := s.suspendFreshEffect(ctx, m, token, by); refusal != nil {
			return freshRecovery{recoveryStart: recoveryStart{refusal: refusal}}
		}
		stopped, outcome = true, itsSuspensionTakenOver
	case heldForItsFailedLaunches(c, view):
	case startsAgain(c.State):
	default:
		return freshRecovery{recoveryStart: recoveryStart{refusal: recoveryConflict(claimUnsettled,
			"%s is %s. %s. %s", token, c.State, freshSessionOp.reaches, askAgainLater)}}
	}
	// The restart can wake the outbox as soon as its fact commits, so forget first.
	forgot := ""
	if session := m.Claim().Session; session != "" && !heldForItsFailedLaunches(c, view) {
		switch err := s.forgetRecordedSession(ctx, m, token, session, by); {
		case holdRefusal(err):
			s.log.Warn("api: a suspension above the caller took the agent over before the fresh session's forget, which kept its session",
				"claim", token, "session", session, "stopped", stopped, "error", err)
			refusal := s.holdRefusal(token, freshSessionOp, by, err, outcome)
			refusal.AfterStop = stopped
			return freshRecovery{recoveryStart: recoveryStart{refusal: refusal}}
		case err != nil && stopped:
			return s.stoppedFresh(m, token, by, forgetAfterTheStop, err, "session", session)
		case err != nil:
			return freshRecovery{recoveryStart: recoveryStart{refusal: s.operationRefusal(by, "forget-session", token, err)}}
		}
		outcome, forgot = sessionLeftBehind, session
	}
	if s.beforeFreshSessionResume != nil {
		s.beforeFreshSessionResume()
	}
	if m.Claim().State != supervise.StateSuspended {
		result := s.retryStartEffect(ctx, m, token, true, forgot, by)
		if stopped && result.refusal != nil {
			result.refusal.AfterStop = true
		}
		if stopped && result.oldRefusal != nil {
			result.oldRefusal.AfterStop = true
		}
		return freshRecovery{recoveryStart: result, outcome: outcomeOf(result.started)}
	}
	// Resume before restarting the phase, so the outbox cannot race the resume.
	underWay, stopping, err := s.startUnderWayContext(ctx, m, token, "resume", supervise.RequestResume{Claim: token, By: by})
	switch {
	case stopping != "" && stopped:
		return freshRecovery{recoveryStart: recoveryStart{refusal: &Refusal{Status: http.StatusServiceUnavailable,
			Message: stopping, sentenceOnly: true, AfterStop: true}}}
	case stopping != "":
		return freshRecovery{recoveryStart: s.startRefusedAfterForget(m, token, forgot, stopping,
			&Refusal{Status: http.StatusServiceUnavailable, Message: stopping, sentenceOnly: true}), outcome: freshLeft}
	case err != nil && stopped:
		return s.stoppedFresh(m, token, by, resumeAfterTheStop, err, "state", m.View().State)
	case holdRefusal(err):
		_, heldBy, lifts, _ := holdSentences(token, err)
		return freshRecovery{recoveryStart: s.startRefusedAfterForget(m, token, forgot, "it is "+heldBy+". "+lifts,
			s.holdRefusal(token, freshSessionOp, by, err, outcome)), outcome: freshLeft}
	case err != nil && !refusedByTheMachine(err):
		return freshRecovery{recoveryStart: recoveryStart{refusal: s.operationRefusal(by, "resume", token,
			failedAfterTheForget(err, token, forgot))}, outcome: freshLeft}
	case err != nil:
		return freshRecovery{recoveryStart: s.operationRefusedAfterForget(m, token, forgot, by, "resume", err), outcome: freshLeft}
	}
	result := freshRecovery{recoveryStart: recoveryStart{status: http.StatusOK, started: true}, outcome: freshStarted}
	if underWay {
		result.status = http.StatusAccepted
	}
	back := m.View().Claim
	switch owes, err := s.owesTask(ctx, back); {
	case err != nil:
		s.logContextFailure(ctx, err, "api: read whether a fresh session's task is of a production check look that still holds", "claim", token)
		result.status, result.note = http.StatusOK, fmt.Sprintf("%s is back in a new session, and nothing restarted its phase: could not read the production check of %s: %v",
			token, back.Issue, err)
	case !owes:
		if status, refusal, waits, restarted := s.restartWorkedPhase(ctx, token, back, false); restarted {
			result.status = status
			switch {
			case refusal != "":
				result.status, result.note = http.StatusOK, fmt.Sprintf(
					"%s is back in a new session owing no task, and nothing restarted its phase: %s", token, refusal)
				s.log.Info("api: a fresh session started a claim whose phase was not restarted", "claim", token, "refusal", refusal)
			case waits != nil:
				result.note, result.waiting = waits.runs(token), true
			}
		}
	}
	s.log.Info("api: a fresh session was started for a claim that was suspended", "claim", token, "underWay", underWay)
	return result
}
