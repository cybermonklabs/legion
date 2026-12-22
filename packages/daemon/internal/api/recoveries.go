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

// RecoveryOptions lets a daemon caller record a recovery before its first effect.
type RecoveryOptions struct {
	// BeforeAct runs once under the claim's lock, after the effect's refusal checks.
	// Use the supplied snapshot rather than asking the machine for its claim again.
	BeforeAct func(context.Context, supervise.Claim) error
}

type recoveryAct struct {
	write func(context.Context, supervise.Claim) error
	wrote bool
}

type recoveryActRefused struct{ refusal *Refusal }

func (e *recoveryActRefused) Error() string { return e.refusal.Message }

func beforeActRefusal(err error) *Refusal {
	var refused *recoveryActRefused
	if errors.As(err, &refused) {
		return refused.refusal
	}
	return nil
}

func (s *server) withRecoveryAct(ctx context.Context, act *recoveryAct, request string) context.Context {
	if (act == nil || act.wrote) && s.releaseHolds == nil {
		return ctx
	}
	releaseRequest := request
	if request == "fresh session" {
		releaseRequest = "fresh-session"
	}
	return supervise.WithRecoveryBeforeAct(ctx, func(ctx context.Context, c supervise.Claim) error {
		// The release can begin while the operation waits for the machine lock. The
		// check itself acquires no lock. Only the daemon's recovery writes a mark.
		if refusal := s.releaseRefusal(releaseRequest); refusal != nil {
			return &recoveryActRefused{refusal}
		}
		if act == nil || act.wrote {
			return nil
		}
		// A pause or a stop can begin while the operation waits for the machine lock.
		if refusal := s.claimPauseRefusal(ctx, request, c); refusal != nil {
			return &recoveryActRefused{refusal}
		}
		if stopping := s.stopRefusal(request); stopping != "" {
			return &recoveryActRefused{&Refusal{Status: http.StatusServiceUnavailable, Message: stopping}}
		}
		if err := act.write(ctx, c); err != nil {
			s.logContextFailure(ctx, err, "api: write the recovery mark before acting", "claim", c.Token, "request", request)
			return &recoveryActRefused{&Refusal{Status: http.StatusInternalServerError, Code: "RECOVERY_MARK_UNWRITTEN",
				Message: "the daemon could not write the recovery mark for " + string(c.Token)}}
		}
		act.wrote = true
		if refusal := s.releaseRefusal(releaseRequest); refusal != nil {
			return &recoveryActRefused{refusal}
		}
		if request == "fresh session" {
			// The start can still be refused for a stop that began during the mark write.
			if stopping := s.stopRefusal(request); stopping != "" {
				return &recoveryActRefused{&Refusal{Status: http.StatusServiceUnavailable, Message: stopping}}
			}
		}
		return nil
	})
}

var errRecoveryDecisionsRequired = errors.New("recovery operations require shared route decisions")

// NewRecoveries builds recovery operations with the daemon's shared route decisions.
func NewRecoveries(opts Options) (*Recoveries, error) {
	if opts.Decisions == nil {
		return nil, errRecoveryDecisionsRequired
	}
	return &Recoveries{server: newServer(opts)}, nil
}

// target pins the claim's machine for the effect and adds the same claim roles the HTTP
// server puts on requests.
func (r *Recoveries) target(ctx context.Context, token claim.Token) (context.Context, *supervise.Machine, func(), *Refusal) {
	ctx = pods.WithClaimRoles(ctx, r.server.roleCatalogue)
	m, release, found, err := r.server.supervisor.MachineOf(ctx, token)
	if err != nil {
		r.server.logContextFailure(ctx, err, "api: read the recovery's claim")
		return ctx, nil, nil, &Refusal{Status: http.StatusInternalServerError, Code: "CLAIM_READ_FAILED",
			Message: "the daemon could not read claim " + string(token)}
	}
	if !found {
		return ctx, nil, nil, &Refusal{Status: http.StatusNotFound, Code: "NO_CLAIM", Message: "no claim " + string(token)}
	}
	return ctx, m, release, nil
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
	state supervise.ClaimState, view supervise.ClaimView) *Refusal {
	switch {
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
		return compactNotRunningRefusal(token, overADeadProcess, view.Role)
	case startsAgain(state):
		return compactNotRunningRefusal(token, string(state), view.Role)
	default:
		return recoveryConflict(claimUnsettled, "%s is %s. %s. %s", token, state, compactOp.reaches, askAgainLater)
	}
}

// Compact compacts the named claim's session and returns the refusal, if any.
func (r *Recoveries) Compact(ctx context.Context, token claim.Token, by supervise.Asker, opts RecoveryOptions) (CompactResponse, *Refusal) {
	ctx, m, release, refusal := r.target(ctx, token)
	if refusal != nil {
		return CompactResponse{}, refusal
	}
	defer release()
	return r.server.compactEffect(ctx, m, token, by, opts)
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
func (s *server) compactEffect(ctx context.Context, m *supervise.Machine, token claim.Token, _ supervise.Asker, opts RecoveryOptions) (CompactResponse, *Refusal) {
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
	if opts.BeforeAct == nil {
		if stopping := s.stopRefusal("compact"); stopping != "" {
			return CompactResponse{}, &Refusal{Status: http.StatusServiceUnavailable, Message: stopping}
		}
	}
	if refusal := s.releaseRefusal("compact"); refusal != nil {
		return CompactResponse{}, refusal
	}
	if refusal := s.claimPauseRefusal(ctx, "compact", m.View().Claim); refusal != nil {
		return CompactResponse{}, refusal
	}
	var act *recoveryAct
	if opts.BeforeAct != nil {
		if stopping := s.stopRefusal("compact"); stopping != "" {
			return CompactResponse{}, &Refusal{Status: http.StatusServiceUnavailable, Message: stopping}
		}
		act = &recoveryAct{write: opts.BeforeAct}
	}
	err := m.Compact(s.withRecoveryAct(decision, act, "compact"), compactInstructions)
	if refusal := beforeActRefusal(err); refusal != nil {
		return CompactResponse{}, refusal
	}
	switch {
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
	default:
		var refused *supervise.RefusedError
		if errors.As(err, &refused) {
			return CompactResponse{}, s.compactStateRefusal(decision, m, token, refused.State, m.View())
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

// freshWorkingRefusal reads the claim again after the machine refused a fresh session as
// working. If it is no longer working or the process is gone, do not chase the changed claim.
func (s *server) freshWorkingRefusal(ctx context.Context, m *supervise.Machine, token claim.Token, view supervise.ClaimView) *Refusal {
	if view.State == supervise.StateWorking {
		if refusal := s.recoveryWorkingRefusal(ctx, m, token, view, freshSessionOp); refusal != nil {
			return refusal
		}
	}
	return recoveryMovedRefusal(token, freshSessionOp)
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
	by      supervise.Asker
	request string
	err     error
}

func (s *server) operationRefusedAfterForget(token claim.Token, forgot string, by supervise.Asker,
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

// retryStartEffect retries a claim in its recorded session unless fresh asks for a new one.
// A phase worker's launch budget is reset, and a fresh retry leaves the old session behind,
// before the workflow writes the restart that can wake the launcher.
func (s *server) retryStartEffect(ctx context.Context, m *supervise.Machine, token claim.Token,
	fresh bool, by supervise.Asker, act *recoveryAct) (result recoveryStart) {
	c := m.Claim()
	forgot := ""
	if supervise.RunsNothingState(c.State) {
		if isPhaseWorker(c.Role) || fresh {
			decision, decided := s.decisionContext(ctx, token)
			if fresh {
				decision = s.withRecoveryAct(decision, act, "fresh session")
			}
			left, err := m.PrepareAskedRetry(decision, by, fresh)
			decided()
			if refusal := beforeActRefusal(err); refusal != nil {
				return recoveryStart{refusal: refusal}
			}
			if err != nil {
				return recoveryStart{refusal: s.operationRefusal(by, "retry", token, err)}
			}
			if forgot = left; forgot != "" {
				s.log.Info("api: a fresh session left the claim's recorded session behind", "claim", token, "session", forgot)
				defer func() {
					if result.refusal != nil {
						result.refusal.SessionLeftBehind = forgot
					}
					if result.oldRefusal != nil {
						result.oldRefusal.SessionLeftBehind = forgot
					}
				}()
			}
		}
		var beforeRestart func(context.Context) *Refusal
		if act != nil && !act.wrote {
			// PrepareAskedRetry had nothing to write. If the restart reaches the
			// workflow, its fact is the first write instead.
			beforeRestart = func(ctx context.Context) *Refusal {
				decision, decided := s.decisionContext(ctx, token)
				defer decided()
				err := m.BeforeRecoveryRestart(s.withRecoveryAct(decision, act, "fresh session"), c.Generation)
				if refusal := beforeActRefusal(err); refusal != nil {
					return refusal
				}
				if err != nil {
					return s.operationRefusal(by, "retry", token, err)
				}
				return nil
			}
		}
		if status, refusal, waits, restarted := s.restartWorkedPhase(ctx, token, c, fresh, by, beforeRestart); restarted {
			switch {
			case refusal != nil && refusal.Status == http.StatusInternalServerError:
				refusal.Message += leftBehind(token, forgot)
				return recoveryStart{refusal: refusal}
			case refusal != nil:
				return startRefusedAfterForget(forgot, refusal.Message, refusal)
			case waits != nil:
				return recoveryStart{status: status, note: waits.stays(token, c.State, forgot), waiting: true}
			default:
				return recoveryStart{status: status, started: true}
			}
		}
	}
	start := ctx
	if fresh {
		start = s.withRecoveryAct(start, act, "fresh session")
	}
	underWay, stopping, err := s.startUnderWayContext(start, m, token, "retry",
		supervise.RequestAskedRetry{Claim: token, FreshSession: fresh, By: by})
	if refusal := beforeActRefusal(err); refusal != nil {
		return recoveryStart{refusal: refusal}
	}
	switch {
	case stopping != "":
		return startRefusedAfterForget(forgot, stopping, &Refusal{Status: http.StatusServiceUnavailable, Message: stopping})
	case underWay:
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
	outcome freshOutcome
}

// refusedNote is the phaseNotRestarted sentence of a fresh session refused after it changed the
// claim (oldRefusal), with the state the claim stands in now.
func (r freshRecovery) refusedNote(token claim.Token, state supervise.ClaimState) string {
	if r.outcome == freshStopped {
		return notStartedAgain(token, state, r.oldOperation.err)
	}
	return refusedAfterForgetNote(token, r.forgot, r.refusalText, state)
}

// FreshSession leaves the claim's recorded session and starts it again. A Refusal it returns
// names what the request had already done to the claim, either or both: AfterStop that it stopped
// the claim, and SessionLeftBehind the recorded session it left behind.
func (r *Recoveries) FreshSession(ctx context.Context, token claim.Token, by supervise.Asker, opts RecoveryOptions) (FreshSessionResponse, bool, *Refusal) {
	ctx, m, release, refusal := r.target(ctx, token)
	if refusal != nil {
		return FreshSessionResponse{}, false, refusal
	}
	defer release()
	return r.server.freshSessionEffect(ctx, m, token, by, opts).answer(token, m)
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

// freshSessionEffect either asks the machine for one fresh-session decision or retries a failed
// claim through its phase. A working claim is probed first; only a gone process can be replaced.
func (s *server) freshSessionEffect(ctx context.Context, m *supervise.Machine, token claim.Token, by supervise.Asker, opts RecoveryOptions) freshRecovery {
	if refusal := s.releaseRefusal("fresh-session"); refusal != nil {
		return freshRecovery{recoveryStart: recoveryStart{refusal: refusal}}
	}
	c := m.Claim()
	if c.Role == claim.RoleController {
		return freshRecovery{recoveryStart: recoveryStart{refusal: recoveryConflict("NOT_THE_CONTROLLER",
			"%s is the project's controller: %s is what starts it — it launches a queued controller and retries one that failed — so the controller is left to that keeper, whatever state it is in, and no fresh session is run on it here",
			token, controllerKeeperName)}}
	}
	if refusal := s.claimPauseRefusal(ctx, "fresh session", c); refusal != nil {
		return freshRecovery{recoveryStart: recoveryStart{refusal: refusal}}
	}
	var act *recoveryAct
	if opts.BeforeAct != nil {
		_, decided := s.decisionContext(ctx, token)
		defer decided()
		if stopping := s.stopRefusal("fresh session"); stopping != "" {
			return freshRecovery{recoveryStart: recoveryStart{refusal: &Refusal{Status: http.StatusServiceUnavailable, Message: stopping}}}
		}
		act = &recoveryAct{write: opts.BeforeAct}
	}
	view := m.View()
	switch {
	case storedWorking(c.State):
		if refusal := s.recoveryWorkingRefusal(ctx, m, token, view, freshSessionOp); refusal != nil {
			return freshRecovery{recoveryStart: recoveryStart{refusal: refusal}}
		}
		return s.startFreshEffect(ctx, m, token, c, by, act)
	case agentRunning(c.State), c.State == supervise.StateQueued:
		return s.startFreshEffect(ctx, m, token, c, by, act)
	case heldForItsFailedLaunches(c, view), supervise.RunsNothingState(c.State):
		result := s.retryStartEffect(ctx, m, token, true, by, act)
		return freshRecovery{recoveryStart: result, outcome: outcomeOf(result.started)}
	default:
		return freshRecovery{recoveryStart: recoveryStart{refusal: recoveryConflict(claimUnsettled,
			"%s is %s. %s. %s", token, c.State, freshSessionOp.reaches, askAgainLater)}}
	}
}

// startFreshEffect asks the machine to end the old session and start a new one in a single
// decision. After the launch write, read View rather than waiting for the launch to finish.
func (s *server) startFreshEffect(ctx context.Context, m *supervise.Machine, token claim.Token,
	before supervise.Claim, by supervise.Asker, act *recoveryAct) freshRecovery {
	const request = "fresh session"
	underWay, stopping, err := s.startUnderWayContext(s.withRecoveryAct(ctx, act, request), m, token, request,
		supervise.RequestFreshSession{Claim: token, By: by})
	if refusal := beforeActRefusal(err); refusal != nil {
		return freshRecovery{recoveryStart: recoveryStart{refusal: refusal}}
	}
	var refused *supervise.RefusedError
	switch {
	case stopping != "":
		return freshRecovery{recoveryStart: recoveryStart{refusal: &Refusal{Status: http.StatusServiceUnavailable, Message: stopping}}}
	case errors.As(err, &refused) && refused.State == supervise.StateWorking:
		return freshRecovery{recoveryStart: recoveryStart{refusal: s.freshWorkingRefusal(ctx, m, token, m.View())}}
	case err != nil:
		after := m.View().Claim
		if after.Session == before.Session && after.State == before.State {
			return freshRecovery{recoveryStart: recoveryStart{refusal: s.operationRefusal(by, request, token, err)}}
		}
		// The decision changed the claim before failing. Admission can fail after the end,
		// leaving the old session recorded, so the two kinds of progress are independent.
		s.log.Warn("api: a fresh session let the claim's agent go and the start of it in a new session failed",
			"claim", token, "state", after.State, "error", err)
		refusal := operationRefusalValue(request, token, err)
		refusal.AfterStop = before.State != supervise.StateQueued
		if before.Session != after.Session && before.Session == after.Abandoned.Session {
			refusal.SessionLeftBehind = before.Session
		}
		return freshRecovery{
			recoveryStart: recoveryStart{status: http.StatusOK, oldRefusal: refusal,
				oldOperation: &recoveryOperation{by: by, request: request, err: err}},
			outcome: freshStopped,
		}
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
		if status, refusal, waits, restarted := s.restartWorkedPhase(ctx, token, back, false, by, nil); restarted {
			result.status = status
			switch {
			case refusal != nil:
				result.status, result.note = http.StatusOK, fmt.Sprintf(
					"%s is back in a new session owing no task, and nothing restarted its phase: %s", token, refusal.Message)
				s.log.Info("api: a fresh session started a claim whose phase was not restarted", "claim", token, "refusal", refusal.Message)
			case waits != nil:
				result.note, result.waiting = waits.runs(token), true
			}
		}
	}
	s.log.Info("api: a fresh session started the claim in a new session", "claim", token, "underWay", underWay)
	return result
}
