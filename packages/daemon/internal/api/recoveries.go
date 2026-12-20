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

// Refusal describes a recovery that could not complete. Code is empty where the refusal is its
// Message alone. AfterStop reports that the recovery stopped the claim before it was refused, and
// SessionLeftBehind names the recorded session it left behind before it was refused, empty where
// it left none.
type Refusal struct {
	Status            int
	Code              string
	Message           string
	AfterStop         bool
	SessionLeftBehind string

	pause *PauseFailure
}

// Recoveries runs claim recovery operations for daemon code that holds no HTTP request. The
// routes run the same effects (compactEffect, freshSessionEffect) on the machine they resolved.
type Recoveries struct {
	server *server
}

var errRecoveryDecisionsRequired = errors.New("recovery operations require shared route decisions")

// NewRecoveries builds recovery operations with the daemon's shared route decisions.
func NewRecoveries(opts Options) (*Recoveries, error) {
	if opts.Decisions == nil {
		return nil, errRecoveryDecisionsRequired
	}
	return &Recoveries{server: newServer(opts)}, nil
}

// target is the machine of token, and ctx with the claim-role catalogue the server gives every
// request, so a caller's context need not carry it.
func (r *Recoveries) target(ctx context.Context, token claim.Token) (context.Context, *supervise.Machine, *Refusal) {
	m, ok := r.server.supervisor.Machine(token)
	if !ok {
		return ctx, nil, &Refusal{Status: http.StatusNotFound, Code: "NO_CLAIM", Message: "no claim " + string(token)}
	}
	return pods.WithClaimRoles(ctx, r.server.roleCatalogue), m, nil
}

func recoveryConflict(code, format string, args ...any) *Refusal {
	return &Refusal{Status: http.StatusConflict, Code: code, Message: fmt.Sprintf(format, args...)}
}

func (s *server) writeRecoveryRefusal(w http.ResponseWriter, r *http.Request, refusal *Refusal) {
	switch {
	case refusal.pause != nil:
		s.writeAnswer(w, r, AnswerRefusal, refusal.Status, *refusal.pause)
	case refusal.Code == "":
		s.refuse(w, r, refusal.Status, refusal.Message)
	default:
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
	}
}

// claimPauseRefusal is refusedWhilePaused's refusal of c's agent as a value, for the recovery
// effects: nil for the controller's claim and while the project runs.
func (s *server) claimPauseRefusal(ctx context.Context, request string, c supervise.Claim) *Refusal {
	if claim.IsController(c.Role, c.Issue, c.Tree) {
		return nil
	}
	body := s.pauseRefusal(ctx, request, string(c.Token), "a paused project starts no turn of a role but the controller's", "claim", c.Token)
	if body == nil {
		return nil
	}
	return &Refusal{Status: http.StatusConflict, Code: body.Code, Message: body.Error, pause: body}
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
		return &Refusal{Status: http.StatusInternalServerError, Message: fmt.Sprintf(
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

// Compact compacts the named claim's session and returns the refusal, if any.
func (r *Recoveries) Compact(ctx context.Context, token claim.Token, by supervise.SuspendSource) (CompactResponse, *Refusal) {
	ctx, m, refusal := r.target(ctx, token)
	if refusal != nil {
		return CompactResponse{}, refusal
	}
	return r.server.compactEffect(ctx, m, token, by)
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
	decision, decided := s.decisionContext(ctx, token)
	defer decided()
	if stopping := s.stopRefusal("compact"); stopping != "" {
		return CompactResponse{}, &Refusal{Status: http.StatusServiceUnavailable, Message: stopping}
	}
	if refusal := s.claimPauseRefusal(ctx, "compact", m.View().Claim); refusal != nil {
		return CompactResponse{}, refusal
	}
	switch err := m.Compact(decision, compactInstructions); {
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
			return CompactResponse{}, s.compactStateRefusal(decision, m, token, refused.State, m.View(), by)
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
		return &Refusal{Status: http.StatusServiceUnavailable, Message: stopping}
	}
	// A held suspension could stop a later turn after this request reports a refusal.
	err := m.Handle(decision, supervise.RequestSuspend{Claim: token, Reason: freshSessionReason, By: by, NeverHold: true})
	decided()
	var refused *supervise.RefusedError
	switch {
	case errors.As(err, &refused) && refused.State == supervise.StateWorking:
		return s.suspensionWorkingRefusal(ctx, m, token, m.View(), by)
	case holdRefusal(err):
		return s.refusalOfHold(token, freshSessionOp, by, err, nothingChanged)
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

func (s *server) operationRefusedAfterForget(token claim.Token, forgot string, by supervise.SuspendSource,
	request string, err error) recoveryStart {
	if forgot == "" {
		return recoveryStart{refusal: s.operationRefusal(by, request, token, err)}
	}
	result := startRefusedAfterForget(forgot, err.Error(), operationRefusalValue(request, token, err))
	result.oldOperation = &recoveryOperation{by: by, request: request, err: err}
	return result
}

func startRefusedAfterForget(forgot, message string, refusal *Refusal) recoveryStart {
	if forgot == "" {
		return recoveryStart{refusal: refusal}
	}
	return recoveryStart{status: http.StatusOK, oldRefusal: refusal, forgot: forgot, refusalText: message}
}

func refusedAfterForgetNote(token claim.Token, forgot, message string, state supervise.ClaimState) string {
	return fmt.Sprintf("%s left its recorded session %s behind for a fresh session, and its start was refused: %s. It is %s now, with no session recorded; %s",
		token, forgot, message, state, showsItsState)
}

// retryStartEffect is the start retryStart answers, which the fresh session runs as well. The
// session is the claim's own either way: this start relaunches the recorded one, or a new one once
// supervise's Machine.forgetSession has dropped it. A caller that wants a new session forgets it
// before calling here (freshSessionEffect), which is also what reaches an agent this start
// refuses. forgot is the session that caller left behind, and "" for the plain retry and for a
// claim that recorded none. Once a session is forgotten the claim has changed, so a start refused
// after it is answered as what the request did and not as a refusal of it
// (startRefusedAfterForget). by is who asks — the operator or the controller — which the machine's
// retry names (supervise.RequestAskedRetry.By).
func (s *server) retryStartEffect(ctx context.Context, m *supervise.Machine, token claim.Token,
	fresh bool, forgot string, by supervise.SuspendSource) recoveryStart {
	c := m.Claim()
	if supervise.FailedOrRetired(c.State) {
		if isPhaseWorker(c.Role) {
			decision, decided := s.decisionContext(ctx, token)
			err := m.ForgetLaunchFailures(decision, string(by))
			decided()
			if err != nil {
				return recoveryStart{refusal: s.operationRefusal(by, "retry", token, failedAfterTheForget(err, token, forgot))}
			}
		}
		if status, refusal, waits, restarted := s.restartWorkedPhase(ctx, token, c, fresh); restarted {
			switch {
			case refusal != "" && status == http.StatusInternalServerError:
				return recoveryStart{refusal: &Refusal{Status: status, Message: refusal + leftBehind(token, forgot)}}
			case refusal != "":
				return startRefusedAfterForget(forgot, refusal, &Refusal{Status: status, Message: refusal})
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
		return startRefusedAfterForget(forgot, stopping, &Refusal{Status: http.StatusServiceUnavailable, Message: stopping})
	case underWay, errors.Is(err, supervise.ErrSuspendHeld):
		return recoveryStart{status: http.StatusAccepted, started: true}
	case err != nil && !refusedByTheMachine(err):
		return recoveryStart{refusal: s.operationRefusal(by, "retry", token, failedAfterTheForget(err, token, forgot))}
	case err != nil:
		return s.operationRefusedAfterForget(token, forgot, by, "retry", err)
	default:
		return recoveryStart{status: http.StatusOK, started: true}
	}
}

type freshRecovery struct {
	recoveryStart
	outcome  freshOutcome
	stopStep refusedStep
}

// refusedNote is the phaseNotRestarted sentence of a fresh session refused after it changed the
// claim (oldRefusal), with the state the claim stands in now.
func (r freshRecovery) refusedNote(token claim.Token, state supervise.ClaimState) string {
	if r.outcome == freshStopped {
		return notStartedAgain(token, state, r.stopStep.step, r.oldOperation.err)
	}
	return refusedAfterForgetNote(token, r.forgot, r.refusalText, state)
}

// FreshSession leaves the claim's recorded session and starts it again. A Refusal it returns
// names what the request had already done to the claim, either or both: AfterStop that it stopped
// the claim, and SessionLeftBehind the recorded session it left behind.
func (r *Recoveries) FreshSession(ctx context.Context, token claim.Token, by supervise.SuspendSource) (FreshSessionResponse, bool, *Refusal) {
	ctx, m, refusal := r.target(ctx, token)
	if refusal != nil {
		return FreshSessionResponse{}, false, refusal
	}
	return r.server.freshSessionEffect(ctx, m, token, by).answer(token, m)
}

// answer is the recovery as FreshSession gives it: its refusal, with the sentence of a claim it
// changed before that refusal, or whether it started the claim.
func (r freshRecovery) answer(token claim.Token, m *supervise.Machine) (FreshSessionResponse, bool, *Refusal) {
	switch {
	case r.refusal != nil:
		return FreshSessionResponse{PhaseNotRestarted: r.note}, false, r.refusal
	case r.oldRefusal != nil:
		return FreshSessionResponse{PhaseNotRestarted: r.refusedNote(token, m.View().State)}, false, r.oldRefusal
	default:
		return FreshSessionResponse{PhaseNotRestarted: r.note}, r.started, nil
	}
}

// leftSessionBehind marks the recovery's refusal, if it has one, as made once the claim's recorded
// session forgot was left behind.
func (r *freshRecovery) leftSessionBehind(forgot string) {
	if forgot == "" {
		return
	}
	for _, refusal := range []*Refusal{r.refusal, r.oldRefusal} {
		if refusal != nil {
			refusal.SessionLeftBehind = forgot
		}
	}
}

func (s *server) stoppedFresh(token claim.Token, by supervise.SuspendSource, step refusedStep, err error,
	detail ...any) freshRecovery {
	s.log.Warn(step.warning, append(append([]any{"claim", token}, detail...), "error", err)...)
	refusal := operationRefusalValue(step.request, token, err)
	refusal.AfterStop = true
	return freshRecovery{
		recoveryStart: recoveryStart{status: http.StatusOK, oldRefusal: refusal,
			oldOperation: &recoveryOperation{by: by, request: step.request, err: err}},
		outcome: freshStopped, stopStep: step,
	}
}

func (s *server) freshSessionEffect(ctx context.Context, m *supervise.Machine, token claim.Token, by supervise.SuspendSource) (recovery freshRecovery) {
	c := m.Claim()
	if c.Role == claim.RoleController {
		return freshRecovery{recoveryStart: recoveryStart{refusal: recoveryConflict("NOT_THE_CONTROLLER",
			"%s is the project's controller: %s is what starts it — it launches a queued controller, resumes one the daemon suspended, and retries one that failed or retired — so the controller is left to that keeper, whatever state it is in, and no fresh session is run on it here",
			token, controllerKeeperName)}}
	}
	if refusal := s.claimPauseRefusal(ctx, "fresh session", c); refusal != nil {
		return freshRecovery{recoveryStart: recoveryStart{refusal: refusal}}
	}
	view := m.View()
	stopped := false
	outcome := nothingChanged
	hold := c.HeldAgainst(by)
	switch {
	case view.SuspensionHeld:
		return freshRecovery{recoveryStart: recoveryStart{refusal: makeHeldSuspensionRefusal(token, c.State, c.Role, freshSessionOp, hold)}}
	case hold != nil:
		return freshRecovery{recoveryStart: recoveryStart{refusal: s.refusalOfHold(token, freshSessionOp, by, hold, nothingChanged)}}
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
	// A step that refuses after the forget refuses a claim that has already changed.
	defer func() { recovery.leftSessionBehind(forgot) }()
	if session := m.Claim().Session; session != "" && !heldForItsFailedLaunches(c, view) {
		switch err := s.forgetRecordedSession(ctx, m, token, session, by); {
		case holdRefusal(err):
			s.log.Warn("api: a suspension above the caller took the agent over before the fresh session's forget, which kept its session",
				"claim", token, "session", session, "stopped", stopped, "error", err)
			refusal := s.refusalOfHold(token, freshSessionOp, by, err, outcome)
			refusal.AfterStop = stopped
			return freshRecovery{recoveryStart: recoveryStart{refusal: refusal}}
		case err != nil && stopped:
			return s.stoppedFresh(token, by, forgetAfterTheStop, err, "session", session)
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
			Message: stopping, AfterStop: true}}}
	case stopping != "":
		return freshRecovery{recoveryStart: startRefusedAfterForget(forgot, stopping,
			&Refusal{Status: http.StatusServiceUnavailable, Message: stopping}), outcome: freshLeft}
	case err != nil && stopped:
		return s.stoppedFresh(token, by, resumeAfterTheStop, err, "state", m.View().State)
	case holdRefusal(err):
		_, heldBy, lifts, _ := holdSentences(token, err)
		return freshRecovery{recoveryStart: startRefusedAfterForget(forgot, "it is "+heldBy+". "+lifts,
			s.refusalOfHold(token, freshSessionOp, by, err, outcome)), outcome: freshLeft}
	case err != nil && !refusedByTheMachine(err):
		return freshRecovery{recoveryStart: recoveryStart{refusal: s.operationRefusal(by, "resume", token,
			failedAfterTheForget(err, token, forgot))}, outcome: freshLeft}
	case err != nil:
		return freshRecovery{recoveryStart: s.operationRefusedAfterForget(token, forgot, by, "resume", err), outcome: freshLeft}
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
