package supervise

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

type RuntimeObservation struct{ Observation runtime.Observation }

type StreamHello struct {
	Claim        claim.Token
	Generation   uint64
	AgentSecrets *AgentSecretsIdentity
}

// StreamTurnStart is the start of a turn of the claim's agent. Generation is the launch that began it, 0 from a stream
// that does not say it. Again is true when that launch told the start before: only a claim that reads ready takes it,
// because it was not ready at the first telling. NoWork is true for a turn that is no work of the agent: a compaction, or a
// turn whose program has not asked the model yet. Such a turn moves no issue, so its start leaves StepRecord.TurnStartedAt
// as it is.
type StreamTurnStart struct {
	Claim      claim.Token
	Generation uint64
	Again      bool
	NoWork     bool
}

// StreamTurnEnd is the end of the claim's turn. Generation is the launch that ended it, 0 from a stream that does not say it.
type StreamTurnEnd struct {
	Claim      claim.Token
	Generation uint64
}

type TimerKind string

const (
	TimerBoot         TimerKind = "boot"
	TimerRegistration TimerKind = "registration"
	TimerProbe        TimerKind = "probe"
	TimerRelaunch     TimerKind = "relaunch"
	TimerWake         TimerKind = "wake"
	TimerPause        TimerKind = "pause"
	TimerPodStart     TimerKind = "pod_start"
	TimerReread       TimerKind = "reread"
	TimerWindowEnd    TimerKind = "window_end"
	TimerExitRead     TimerKind = "exit_read"
)

type Timer struct {
	Claim      claim.Token
	Kind       TimerKind
	Generation uint64
	Seq        uint64
}

type StalePlugin struct {
	Claim   claim.Token
	Trigger string
	Credit  *RefreshCredit
}

type RecordedDeath struct {
	Claim      claim.Token
	Generation uint64
	Place      *wakepace.Place
}

type ReportWait struct {
	Run        string
	Receipt    string
	Generation uint64
}

type ReportRetirement struct {
	Waiting  ReportWait
	WasBound bool
}

type ReportSettled struct {
	Claim claim.Token
	ReportWait
	Retired bool
}

type PodUpdateOpen struct {
	Claim      claim.Token
	Round      string
	Reasons    string
	Repository ghrepo.Repository
	Restate    bool
}

type PodUpdateEnded struct {
	Claim claim.Token
	Round string
}

type RoundHoldReleased struct {
	Claim claim.Token
	Hold  PodReplacementHold
}

type PodUpdateSignalled struct {
	Claim      claim.Token
	Generation uint64
	Session    string
	Round      string
	Head       string
}

type RequestSpawn struct {
	Claim                  claim.Token
	Exempt                 bool
	Start                  StartWork
	Readmission            Readmission
	CallerRetriesAdmission bool
	Unfinished             bool
	UnfinishedGeneration   *uint64
	Place                  *wakepace.Place
}

// RequestRegister records the session of the process that a launch started. Launcher says that the daemon
// asks it itself, because the agent's launcher told the session. Such a request leaves a session whose
// registration in this launch is complete as it is, and its refusal is the claim's last start failure.
type RequestRegister struct {
	Claim          claim.Token
	Generation     uint64
	Session        string
	SessionFile    string
	CapabilityHash []byte
	PluginContract int
	Launcher       bool
	Accepted       func(context.Context, Claim)
}

// RequestReady says that the registered session takes work. With Launcher it follows the daemon's own
// registration, and it does nothing unless that session is registered and its ready is not complete yet.
type RequestReady struct {
	Claim      claim.Token
	Generation uint64
	Session    string
	Launcher   bool
	Publish    func(context.Context, Claim) error
	Accepted   func(context.Context, Claim)
}

type RequestEnd struct {
	Claim          claim.Token
	Tree           string
	Reason         string
	Pause          int64
	CutsTurn       bool
	Release        bool
	ProjectRelease bool
	PodUID         string
	TurnStart      *time.Time
	StartRow       int64
	StartAttempt   string
}

type RequestFreshSession struct {
	Claim claim.Token
	By    Asker
}

type Asker string

const (
	AskedByOperator   Asker = "operator"
	AskedByController Asker = "controller"
	AskedByDaemon     Asker = "daemon"
)

type ResumePause struct {
	Claim claim.Token
	Pause int64
}

type MessageMarked struct {
	Claim claim.Token
	At    time.Time
}

type OverMoved struct {
	Claim claim.Token
}

type SignOffMarked struct {
	Claim claim.Token
	Row   int64
	At    time.Time
	Entry int64
}

type RequestStop struct {
	Claim claim.Token
	By    Asker
	Asked bool
}

type RequestTreeClose struct {
	Claim       claim.Token
	IfUnstarted bool
}

type RequestSpawnRetire struct{ Claim claim.Token }

var ErrIssueCloseSuperseded = errors.New("a new process generation superseded the issue close")

type RequestIssueClose struct {
	Claim              claim.Token
	ExpectedGeneration *uint64
}

type RequestOperatorClose struct{ Claim claim.Token }

type RequestRetry struct {
	Claim          claim.Token
	FreshSession   bool
	Readmission    Readmission
	OneAttemptLeft bool
	Start          StartWork
	// Row is the outbox start row the retry runs, which StartedBy recorded first. A retry with a row is a
	// queued start: a person's or the controller's stop refuses it while the stop mark holds (Claim.StopHolds).
	// A retry with no row is asked now, after any stop, and lifts the stop (spec R36: only an older queued
	// start, wait or retry stays refused).
	Row int64
}

type RequestAskedRetry struct {
	Claim        claim.Token
	FreshSession bool
	By           Asker
}

type SessionConflict struct {
	Claim  claim.Token
	Reason string
}

type RequestExit struct {
	Claim      claim.Token
	Generation uint64
	Session    string
	Reason     string
}

type RequestCompact struct{ Claim claim.Token }

type CompactEnded struct {
	Claim      claim.Token
	Generation uint64
	Compacted  bool
}

func (RuntimeObservation) isEvent()   {}
func (StreamHello) isEvent()          {}
func (StreamTurnStart) isEvent()      {}
func (StreamTurnEnd) isEvent()        {}
func (Timer) isEvent()                {}
func (StalePlugin) isEvent()          {}
func (RecordedDeath) isEvent()        {}
func (ReportSettled) isEvent()        {}
func (PodUpdateOpen) isEvent()        {}
func (PodUpdateEnded) isEvent()       {}
func (RoundHoldReleased) isEvent()    {}
func (PodUpdateSignalled) isEvent()   {}
func (RequestSpawn) isEvent()         {}
func (RequestRegister) isEvent()      {}
func (RequestReady) isEvent()         {}
func (RequestEnd) isEvent()           {}
func (RequestFreshSession) isEvent()  {}
func (RequestStop) isEvent()          {}
func (RequestTreeClose) isEvent()     {}
func (RequestSpawnRetire) isEvent()   {}
func (RequestIssueClose) isEvent()    {}
func (RequestOperatorClose) isEvent() {}
func (RequestRetry) isEvent()         {}
func (RequestAskedRetry) isEvent()    {}
func (RequestExit) isEvent()          {}
func (RequestCompact) isEvent()       {}
func (CompactEnded) isEvent()         {}
func (ResumePause) isEvent()          {}
func (MessageMarked) isEvent()        {}
func (OverMoved) isEvent()            {}
func (SignOffMarked) isEvent()        {}
func (PodSessionTaken) isEvent()      {}
func (SessionConflict) isEvent()      {}

type eventKind string

const (
	onObservation    eventKind = "runtime_observation"
	onHello          eventKind = "stream_hello"
	onTurnStart      eventKind = "stream_turn_start"
	onTurnEnd        eventKind = "stream_turn_end"
	onBootTimer      eventKind = timerPrefix + eventKind(TimerBoot)
	onDeadline       eventKind = timerPrefix + eventKind(TimerRegistration)
	onProbeTimer     eventKind = timerPrefix + eventKind(TimerProbe)
	onRelaunchTimer  eventKind = timerPrefix + eventKind(TimerRelaunch)
	onWakeTimer      eventKind = timerPrefix + eventKind(TimerWake)
	onPauseTimer     eventKind = timerPrefix + eventKind(TimerPause)
	onPodStartTimer  eventKind = timerPrefix + eventKind(TimerPodStart)
	onRereadTimer    eventKind = timerPrefix + eventKind(TimerReread)
	onWindowEndTimer eventKind = timerPrefix + eventKind(TimerWindowEnd)
	onExitReadTimer  eventKind = timerPrefix + eventKind(TimerExitRead)

	onSpawn         eventKind = "request_spawn"
	onRegister      eventKind = "request_register"
	onReady         eventKind = "request_ready"
	onEnd           eventKind = "request_end"
	onFreshSession  eventKind = "request_fresh_session"
	onStop          eventKind = "request_stop"
	onTreeClose     eventKind = "request_tree_close"
	onSpawnRetire   eventKind = "request_spawn_retire"
	onIssueClose    eventKind = "request_issue_close"
	onOperatorClose eventKind = "request_operator_close"
	onRetry         eventKind = "request_retry"
	onAskedRetry    eventKind = "request_asked_retry"
	onExit          eventKind = "request_exit"
	onCompact       eventKind = "request_compact"

	onCompactEnded eventKind = "compact_ended"

	onStalePlugin   eventKind = "stale_plugin"
	onRecordedDeath eventKind = "recorded_death"
	onReportSettled eventKind = "report_settled"

	onPodUpdateOpen      eventKind = "pod_update_open"
	onPodUpdateEnded     eventKind = "pod_update_ended"
	onRoundHoldReleased  eventKind = "round_hold_released"
	onPodUpdateSignalled eventKind = "pod_update_signalled"

	onResumePause eventKind = "resume_pause"

	onMessageMarked   eventKind = "message_marked"
	onOverMoved       eventKind = "over_moved"
	onSignOffMarked   eventKind = "sign_off_marked"
	onPodSessionTaken eventKind = "pod_session_taken"
	onSessionConflict eventKind = "session_conflict"
	onNewTriesSpent   eventKind = "new_tries_spent"

	timerPrefix eventKind = "timer:"
)

func kindOf(ev Event) eventKind {
	switch ev := ev.(type) {
	case RuntimeObservation:
		return onObservation
	case StreamHello:
		return onHello
	case StreamTurnStart:
		return onTurnStart
	case StreamTurnEnd:
		return onTurnEnd
	case Timer:
		return timerPrefix + eventKind(ev.Kind)
	case StalePlugin:
		return onStalePlugin
	case RecordedDeath:
		return onRecordedDeath
	case ReportSettled:
		return onReportSettled
	case PodUpdateOpen:
		return onPodUpdateOpen
	case PodUpdateEnded:
		return onPodUpdateEnded
	case RoundHoldReleased:
		return onRoundHoldReleased
	case PodUpdateSignalled:
		return onPodUpdateSignalled
	case RequestSpawn:
		return onSpawn
	case RequestRegister:
		return onRegister
	case RequestReady:
		return onReady
	case RequestEnd:
		return onEnd
	case RequestFreshSession:
		return onFreshSession
	case RequestStop:
		return onStop
	case RequestTreeClose:
		return onTreeClose
	case RequestSpawnRetire:
		return onSpawnRetire
	case RequestIssueClose:
		return onIssueClose
	case RequestOperatorClose:
		return onOperatorClose
	case RequestRetry:
		return onRetry
	case RequestAskedRetry:
		return onAskedRetry
	case RequestExit:
		return onExit
	case RequestCompact:
		return onCompact
	case CompactEnded:
		return onCompactEnded
	case ResumePause:
		return onResumePause
	case MessageMarked:
		return onMessageMarked
	case OverMoved:
		return onOverMoved
	case SignOffMarked:
		return onSignOffMarked
	case PodSessionTaken:
		return onPodSessionTaken
	case SessionConflict:
		return onSessionConflict
	case NewTriesSpent:
		return onNewTriesSpent
	}
	return ""
}

func requestName(ev Event) (string, bool) {
	switch ev.(type) {
	case RequestSpawn:
		return "spawn", true
	case RequestRegister:
		return "register", true
	case RequestReady:
		return "ready", true
	case RequestEnd:
		return "end", true
	case RequestFreshSession:
		return "fresh session", true
	case RequestStop:
		return "stop", true
	case RequestTreeClose, RequestOperatorClose, RequestIssueClose:
		return "close", true
	case RequestSpawnRetire:
		return "retire unlaunched spawn", true
	case RequestRetry, RequestAskedRetry:
		return "retry", true
	case RequestExit:
		return "exit", true
	case RequestCompact:
		return "compact", true
	case PodUpdateSignalled:
		return "ready_for_update", true
	case SessionConflict:
		return "fail over a session name not its own", true
	}
	return "", false
}

type key struct {
	state ClaimState
	kind  eventKind
}

type rule struct {
	name   string
	to     []ClaimState
	act    func(m *Machine, ctx context.Context, ev Event) error
	ignore string
}

var (
	live         = []ClaimState{StateLaunching, StateShimConnected, StateRegistered, StateReady, StateWorking, StateIdle}
	booting      = []ClaimState{StateLaunching, StateShimConnected}
	prompted     = []ClaimState{StateReady, StateIdle}
	processless  = []ClaimState{StateQueued, StateFailed, StateExhausted}
	unready      = []ClaimState{StateQueued, StateLaunching, StateShimConnected, StateRegistered}
	gone         = []ClaimState{StateFailed, StateExhausted}
	runsNothing  = append([]ClaimState{StateQueued}, gone...)
	unregistered = []ClaimState{StateQueued, StateLaunching, StateShimConnected}
)

func LiveStates() []ClaimState {
	return slices.Clone(live)
}

func RunsNothingStates() []ClaimState {
	return slices.Clone(runsNothing)
}

func GoneStates() []ClaimState {
	return slices.Clone(gone)
}

func UnreadyStates() []ClaimState {
	return slices.Clone(unready)
}

func IsGone(state ClaimState) bool { return slices.Contains(gone, state) }

func IsStarting(state ClaimState) bool { return slices.Contains(unready, state) }

func RunsNothingState(state ClaimState) bool { return slices.Contains(runsNothing, state) }

func IsBooting(state ClaimState) bool { return slices.Contains(booting, state) }

func Unregistered(state ClaimState) bool { return slices.Contains(unregistered, state) }

func TakesCompaction(state ClaimState) bool {
	r, ok := table[key{state, onCompact}]
	return ok && r.act != nil
}

const (
	noProcess     = "no process of this claim is running"
	noSend        = "no prompt is sent in this state"
	failedClaim   = "the claim failed; what happens to it next is not the supervisor's decision"
	notRegistered = "the agent has not registered"
)

var table map[key]rule

func init() { table = build(fillTable) }

func fillTable(t *builder) {
	t.row(onObservation, "judge the process; where the daemon started again over a working row, ask whether its turn is over", observe,
		[]ClaimState{StateLaunching, StateFailed, StateQueued, StateWorking, StateReady, StateIdle}, live...)
	t.ignore(onObservation, noProcess, processless...)

	turnEnd := []ClaimState{StateIdle, StateWorking, StateLaunching, StateFailed, StateQueued}
	t.row(onHello, "the agent's program connected", helloed, []ClaimState{StateShimConnected}, StateLaunching)
	t.row(onHello, "the agent's program connected again before ready: hand it the enrollment if it lacks one", reconnectedBeforeReady, nil, StateShimConnected, StateRegistered)
	t.row(onHello, "the agent's program connected again: hand it the enrollment if it lacks one", reconnected, []ClaimState{StateWorking}, prompted...)
	t.row(onHello, "the agent's program connected again in a turn: hand it the enrollment if it lacks one, and ask about the turn of a claim built from a working row",
		reconnectedMidTurn, turnEnd, StateWorking)
	t.ignore(onHello, "no launch has minted a boot token", StateQueued)
	t.ignore(onHello, noProcess, gone...)

	t.row(onTurnStart, "a turn started", turnStarted, []ClaimState{StateWorking}, prompted...)
	t.row(onTurnStart, "a turn is already in flight; the start of a turn the agent reported is decided as any start is, and a turn under a compaction is recorded for its end", turnStartedWhileBusy, nil, StateWorking)
	t.ignore(onTurnStart, "the agent is not ready, so it is in no turn", unready...)
	t.ignore(onTurnStart, noProcess, gone...)

	t.row(onTurnEnd, "the turn ended", turnEnded, turnEnd, StateWorking)
	t.ignore(onTurnEnd, "the claim is in no turn", prompted...)
	t.ignore(onTurnEnd, "the agent is not ready, so it is in no turn", unready...)
	t.ignore(onTurnEnd, noProcess, gone...)

	t.row(onBootTimer, "the boot interval: probe the unregistered process", bootInterval,
		[]ClaimState{StateLaunching, StateFailed, StateQueued}, booting...)
	t.ignore(onBootTimer, "the agent registered, so its process is no longer probed each interval", StateRegistered, StateReady, StateWorking, StateIdle)
	t.ignore(onBootTimer, "no boot is being watched", processless...)

	t.row(onDeadline, "the registration deadline: the agent never registered, or never said it was ready", registrationDeadline,
		[]ClaimState{StateLaunching, StateFailed, StateQueued}, StateLaunching, StateShimConnected, StateRegistered)
	t.ignore(onDeadline, "the agent is ready, so the boot watch is over", StateReady, StateWorking, StateIdle)
	t.ignore(onDeadline, "no boot is being watched", processless...)

	t.row(onProbeTimer, "probe the uncertain process again", reprobe, []ClaimState{StateLaunching, StateFailed, StateQueued, StateReady, StateIdle}, live...)
	t.ignore(onProbeTimer, noProcess, processless...)

	t.row(onRelaunchTimer, "the waiting relaunch is tried again", relaunchAgain,
		[]ClaimState{StateFailed, StateQueued}, StateLaunching)
	t.ignore(onRelaunchTimer, "no relaunch is waiting", StateQueued, StateShimConnected, StateRegistered,
		StateReady, StateWorking, StateIdle, StateFailed)

	t.row(onExitReadTimer, "the read of what an architect's exit left open on its issue failed: read it again, and launch the architect again if nothing is open", exitReadAgain,
		[]ClaimState{StateQueued, StateLaunching}, StateQueued)
	t.ignore(onExitReadTimer, "a start or an end after the failed read let the read go: a start writes a new generation and an end disarms every timer (letGo)",
		slices.Concat(live, gone)...)

	t.row(onWakeTimer, "the wake the pacing held runs its launch now", wakeNow,
		[]ClaimState{StateLaunching, StateFailed, StateQueued}, live...)
	t.row(onWakeTimer, "the turn of the task process start the pacing held asks the task roster to start it: that start waits with its claim queued, since the roster's pass owns it", taskStartTurn,
		nil, StateQueued)
	t.ignore(onWakeTimer, "no wake is waiting: a paced wake of a claim with no process is written launching before it waits, and an end, a failure and an undecided pane each leave the claim without one",
		StateFailed)

	t.row(onPauseTimer, "the gate held this claim's launch: check whether its pause still holds, or let the launch out", pauseStopDue,
		[]ClaimState{StateQueued, StateLaunching, StateFailed}, live...)
	t.ignore(onPauseTimer, "no launch is held by the pause's gate: a claim with no process it holds is written launching, and an end, a failure and an undecided pane each leave the claim without one",
		processless...)

	t.row(onPodStartTimer, "the issue pod's gate granted this claim's parked launch its start: ask the runtime for its process now", podStartDue,
		[]ClaimState{StateLaunching, StateFailed, StateQueued}, StateLaunching)
	t.ignore(onPodStartTimer, "no launch waits at the issue pod's gate: a parked launch keeps its claim launching, and every decision that moves the claim out of launching lets that launch go with its park",
		StateQueued, StateShimConnected, StateRegistered, StateReady, StateWorking, StateIdle,
		StateFailed)

	t.ignore(onRereadTimer, "no read of the claim is owed: a read after a refused claim write that landed built the machine again over the row, which leaves this timer disarmed",
		slices.Concat(live, processless)...)

	t.ignore(onWindowEndTimer, "the window's end is decided by the repair at the head of its decision, which makes the claim write the window held, and by nothing else",
		slices.Concat(live, processless)...)

	t.row(onStalePlugin, "the process speaks another plugin contract: relaunch it onto the current one", refreshStalePlugin,
		[]ClaimState{StateLaunching, StateFailed, StateQueued}, StateRegistered, StateReady, StateWorking, StateIdle)
	t.ignore(onStalePlugin, "a claim still launching is left to its registration, which decides it the moment it arrives",
		StateQueued, StateLaunching, StateShimConnected, StateFailed)

	t.row(onRecordedDeath, "the record says the process's end is decided: raise again the relaunch the end raised", relaunchRecordedDeath,
		[]ClaimState{StateLaunching, StateFailed, StateQueued}, live...)
	t.ignore(onRecordedDeath, "no process is recorded, so no death of one is", processless...)

	t.row(onReportSettled, "a report settled: reconsider the launch that waited for it", relaunchAfterReport,
		[]ClaimState{StateLaunching, StateFailed, StateQueued}, slices.Concat(live, processless)...)

	inRound := []ClaimState{StateQueued, StateLaunching, StateShimConnected,
		StateRegistered, StateReady, StateWorking, StateIdle}
	t.row(onPodUpdateOpen, "record the update round; the sweep publishes the round's ask", openPodUpdate,
		[]ClaimState{StateWorking}, inRound...)
	t.ignore(onPodUpdateOpen, "the claim failed; what happens to it next is not the supervisor's decision, and no process of it would read the ask", StateFailed)

	t.row(onPodUpdateEnded, "the update round is over: clear it, and start the process that waited for it", endPodUpdate,
		[]ClaimState{StateLaunching, StateFailed, StateQueued, StateWorking}, append(slices.Clone(inRound), StateFailed)...)
	t.row(onRoundHoldReleased, "the update round's replacement took nothing: release its hold", roundHoldReleased,
		[]ClaimState{StateLaunching, StateFailed, StateQueued, StateWorking}, slices.Concat(live, processless)...)

	answering := []ClaimState{StateQueued, StateRegistered, StateReady, StateWorking, StateIdle}
	t.row(onPodUpdateSignalled, "the worker signalled that its work is pushed and its process may be replaced", podUpdateSignalled,
		nil, answering...)
	t.ignore(onPodUpdateSignalled, "a claim with no registered agent cannot have signalled", StateLaunching, StateShimConnected)
	t.ignore(onPodUpdateSignalled, "the claim failed; the process that would have signalled is gone", StateFailed)

	t.row(onSpawn, "launch, resuming the session the claim records unless the start is another agent's", spawn, []ClaimState{StateLaunching, StateFailed, StateQueued}, StateQueued)
	t.ignore(onSpawn, "the claim is already launched", live...)
	t.ignore(onSpawn, failedClaim, StateFailed)

	t.row(onRegister, "the agent registered", register, []ClaimState{StateRegistered, StateLaunching, StateFailed, StateQueued}, booting...)
	t.row(onRegister, "the recorded session registered again", reregister, []ClaimState{StateLaunching, StateFailed, StateWorking, StateQueued},
		StateRegistered, StateReady, StateWorking, StateIdle)
	t.ignore(onRegister, "no launch has minted a boot token", StateQueued)
	t.ignore(onRegister, failedClaim, StateFailed)

	t.row(onReady, "the agent is ready", ready, []ClaimState{StateReady, StateWorking}, StateRegistered)
	t.row(onReady, "the agent said ready again", reready, []ClaimState{StateWorking}, StateReady, StateIdle, StateWorking)
	t.ignore(onReady, notRegistered, booting...)
	t.ignore(onReady, "no launch has minted a boot token", StateQueued)
	t.ignore(onReady, failedClaim, StateFailed)

	t.row(onEnd, "end the session: stop the process or the launch under way, keep the session, leave the claim queued", endSession,
		[]ClaimState{StateQueued}, StateLaunching, StateShimConnected, StateRegistered, StateReady, StateIdle)
	t.row(onEnd, "a claim in a turn or a compaction is not ended, since the end cuts off no turn, unless no process stands behind the claim: that one is ended here", endSession,
		[]ClaimState{StateQueued}, StateWorking)
	t.row(onEnd, "cancel a requeued launch if the claim owes one; otherwise its session is already ended", endQueuedSession,
		[]ClaimState{StateQueued}, StateQueued)
	t.row(onEnd, "the claim runs nothing: its session is already ended", nothingToDo, nil, StateFailed)

	t.row(onSessionConflict, "the claim records a session name it does not hold: fail it as a launch the hold refuses, stopping its process",
		failSessionConflict, []ClaimState{StateFailed},
		StateLaunching, StateShimConnected, StateRegistered, StateReady, StateWorking, StateIdle)
	t.ignore(onSessionConflict, "no process runs, and each launch of the claim is refused under the name until its launch budget fails it",
		StateQueued)
	t.ignore(onSessionConflict, failedClaim, StateFailed)

	t.row(onNewTriesSpent, "the launcher used up its new tries after a model error: a worker ends exhausted with its process stopped, so its architect hears of it once; an architect keeps its process and its state",
		newTriesSpent, []ClaimState{StateExhausted}, live...)
	t.ignore(onNewTriesSpent, "no process runs: a launch of the claim starts its own tries, and the launcher's report at their limit decides it then",
		StateQueued)
	t.ignore(onNewTriesSpent, failedClaim, gone...)

	t.row(onFreshSession, "a fresh session: let the process or the launch go, leave the session behind and launch a new agent", freshSessionOf,
		[]ClaimState{StateLaunching, StateFailed, StateQueued}, StateQueued, StateLaunching, StateShimConnected, StateRegistered, StateReady, StateIdle)
	t.row(onFreshSession, "a fresh session of a claim in a turn is refused, since it cuts off no turn, unless no process stands behind the claim: that one is ended over its dead process and a new agent launched", freshSessionOf,
		[]ClaimState{StateLaunching, StateFailed, StateQueued}, StateWorking)
	t.ignore(onFreshSession, "a failed agent starts in a new session by its retry in a new session", StateFailed)

	stoppable := []ClaimState{StateQueued, StateLaunching, StateShimConnected, StateRegistered,
		StateReady, StateWorking, StateIdle, StateFailed}
	t.row(onStop, "release the claim and end its session, keeping it queued", stop, []ClaimState{StateQueued}, stoppable...)

	t.row(onTreeClose, "the workflow's close of the tree: release the claim and end its session, keeping it queued", treeClose, []ClaimState{StateQueued}, stoppable...)

	t.row(onSpawnRetire, "release the claim the operator's spawn stored but did not launch, keeping it queued", spawnRetire, []ClaimState{StateQueued}, StateQueued)
	t.ignore(onSpawnRetire, "only a queued claim without a locator can be let go by its spawn",
		StateLaunching, StateShimConnected, StateRegistered, StateReady,
		StateWorking, StateIdle, StateFailed)

	t.row(onIssueClose, "the workflow's close of the issue as done: release the claim and end its session, kept for a reopen", issueClose,
		[]ClaimState{StateQueued}, stoppable...)

	t.row(onOperatorClose, "the operator's close of the tree, if no workflow issue backs it", operatorClose, []ClaimState{StateQueued}, stoppable...)

	t.row(onRetry, "retry: fresh budgets, and the same session relaunched unless the retry asked for a new one, is for a step's agent whose session the claim does not hold, or no store holds it", retry, []ClaimState{StateLaunching, StateFailed, StateQueued}, StateFailed, StateQueued)
	t.ignore(onRetry, "the claim has not failed", live...)

	t.row(onAskedRetry, "the retry the operator or the controller asks of an architect or a phase worker, failed or ended: fresh budgets, and the same session relaunched unless the retry asked for a new one or no store holds it", askedRetry,
		[]ClaimState{StateLaunching, StateFailed, StateQueued}, StateFailed, StateQueued)
	t.ignore(onAskedRetry, "the claim has not failed", live...)

	t.row(onExit, "the agent reported its exit: release a worker's claim, stop the tree's root's process, and end the session; an architect whose exit leaves its issue nothing open is launched again",
		exit, []ClaimState{StateQueued, StateLaunching}, StateRegistered, StateReady, StateWorking, StateIdle)
	t.row(onExit, "the exit of a process the daemon already ended (a queued claim a registered agent reports from has had its session ended)", nothingToDo, nil, slices.Concat([]ClaimState{StateQueued}, gone)...)
	t.ignore(onExit, notRegistered, StateLaunching, StateShimConnected)

	t.row(onCompact, "take the claim for a compaction of its session", compactStart, []ClaimState{StateWorking}, prompted...)
	t.ignore(onCompact, "the claim is busy: a turn is running, or its session is already being compacted", StateWorking)
	t.ignore(onCompact, "the agent is not ready, so it has no session to compact", unready...)
	t.ignore(onCompact, "no process of this claim is running, so it has no session to compact", gone...)

	t.row(onCompactEnded, "the compaction is over: give the claim back", compactEnded,
		[]ClaimState{StateReady, StateIdle, StateWorking, StateLaunching, StateFailed}, StateWorking)
	t.ignore(onCompactEnded, "the claim is not in a compaction: the process it ran on was let go first", prompted...)
	t.ignore(onCompactEnded, "the agent is not ready, so the compaction's process is gone", unready...)
	t.ignore(onCompactEnded, "no process of this claim is running, so the compaction's own is gone", gone...)

	t.row(onResumePause, "the project's pause is over: let out the launch its gate held", resumePause,
		[]ClaimState{StateLaunching, StateFailed, StateQueued, StateWorking}, slices.Concat(live, processless)...)

	t.row(onMessageMarked, "a wake for a waiting message marks the claim: its paced wake goes to the message queue", messageMarked,
		nil, slices.Concat(live, processless)...)

	t.row(onOverMoved, "the claim's issue moved into or out of the workflow: the claim takes the over mark its row holds", overMoved,
		nil, slices.Concat(live, processless)...)

	t.row(onPodSessionTaken, "record the current process's taken pod-session registration", podSessionTaken,
		nil, slices.Concat(live, processless)...)

	t.row(onSignOffMarked, "the merger's start after the owner's sign-off marks the claim: its paced wake goes to the first queue", signOffMarked,
		nil, slices.Concat(live, processless)...)
}

type builder struct{ rules map[key]rule }

func build(fill func(*builder)) map[key]rule {
	b := &builder{rules: map[key]rule{}}
	fill(b)
	return b.rules
}

func (b *builder) put(k key, r rule) {
	if _, taken := b.rules[k]; taken {
		panic(fmt.Sprintf("supervise: two rules for %s in %s", k.kind, k.state))
	}
	b.rules[k] = r
}

func (b *builder) row(kind eventKind, name string, act func(*Machine, context.Context, Event) error, to []ClaimState, states ...ClaimState) {
	for _, state := range withExhausted(states) {
		b.put(key{state, kind}, rule{name: name, to: withExhausted(to), act: act})
	}
}

func (b *builder) ignore(kind eventKind, reason string, states ...ClaimState) {
	for _, state := range withExhausted(states) {
		b.put(key{state, kind}, rule{ignore: reason})
	}
}

func withExhausted(states []ClaimState) []ClaimState {
	if slices.Contains(states, StateFailed) && !slices.Contains(states, StateExhausted) {
		return append(slices.Clone(states), StateExhausted)
	}
	return states
}

func observe(m *Machine, ctx context.Context, ev Event) error {
	observation := ev.(RuntimeObservation).Observation
	alive := func(ctx context.Context) error {
		if err := m.ensureEnrolled(ctx); err != nil {
			return err
		}
		if m.restoredTurn && m.helloSeen && m.claim.State == StateWorking {
			return m.askRestoredTurn(ctx, ev)
		}
		return nil
	}
	if observation.Kind == runtime.Alive && m.claim.UncertainStreak > 0 && m.claim.Locator != nil {
		return m.probeProcess(ctx, *m.claim.Locator, alive, TimerProbe, m.deps.Timeouts.Probe)
	}
	return m.judge(ctx, observation, alive, TimerProbe, m.deps.Timeouts.Probe)
}

func helloed(m *Machine, ctx context.Context, _ Event) error {
	m.helloSeen = true
	m.claim.State = StateShimConnected
	m.armRegistration()
	if err := m.persist(ctx); err != nil {
		return err
	}
	return m.ensureEnrolled(ctx)
}

func reconnectedBeforeReady(m *Machine, ctx context.Context, _ Event) error {
	m.helloSeen = true
	return m.ensureEnrolled(ctx)
}

// reconnectedMidTurn takes a hello on a working claim. Where this daemon built the claim from a working row, at its start
// or again after a refused write, the turn may have ended while nothing read the stream, so the daemon asks whether the
// turn still runs, at this hello and at each observation until it has an answer. That a hello came is kept for the
// connection, across a rebuild of the row; letting the process go forgets it.
func reconnectedMidTurn(m *Machine, ctx context.Context, ev Event) error {
	m.helloSeen = true
	if err := m.ensureEnrolled(ctx); err != nil {
		return err
	}
	if !m.restoredTurn {
		return nil
	}
	return m.askRestoredTurn(ctx, ev)
}

const unansweredTurnAsksWarn = 3

// askRestoredTurn asks whether the turn of the working row the machine was built from still runs, and ends the turn when
// it does not.
func (m *Machine) askRestoredTurn(ctx context.Context, ev Event) error {
	conn, ok := m.deps.Conns.Conn(m.claim.Token)
	if !ok {
		return nil
	}
	streaming, answered := m.streaming(ctx, conn)
	if !answered {
		m.unansweredTurnAsks++
		level := slog.LevelInfo
		if m.unansweredTurnAsks >= unansweredTurnAsksWarn {
			level = slog.LevelWarn
		}
		m.log.Log(ctx, level, "supervise: the agent did not say whether the turn of the working row is over; the claim stays working and the next observation asks again",
			"unanswered", m.unansweredTurnAsks)
		return nil
	}
	m.restoredTurn, m.unansweredTurnAsks = false, 0
	if streaming {
		return nil
	}
	const over = "supervise: the turn of the working row is over; the agent is in no turn"
	m.log.Info(over)
	return turnEnded(m, ctx, ev)
}

func reconnected(m *Machine, ctx context.Context, _ Event) error {
	m.helloSeen = true
	return m.ensureEnrolled(ctx)
}

func reprobe(m *Machine, ctx context.Context, _ Event) error {
	return m.probe(ctx, nothing, TimerProbe, m.deps.Timeouts.Probe)
}

var laneUnavailable = storeFailureLines{
	failed:  "supervise: the daemon's store could not record the prompt on the worker lane; the prompt was never sent and the delivery waits",
	stopped: "supervise: the daemon's stop cut short the record of the prompt on the worker lane; the prompt was never sent and the delivery waits",
}

func turnStarted(m *Machine, ctx context.Context, ev Event) error {
	m.lostCompaction = nil
	m.claim.State = StateWorking
	return m.beginTurn(ctx, ev.(StreamTurnStart))
}

func (m *Machine) beginTurn(ctx context.Context, start StreamTurnStart) error {
	m.startTurn()
	if err := m.durableWrite(ctx, StateWorking, m.persist); err != nil || start.NoWork {
		return err
	}
	return m.putStep(ctx, StepRecord{TurnStartedAt: m.deps.Clock.Now()})
}

func turnStartedWhileBusy(m *Machine, ctx context.Context, ev Event) error {
	m.lostCompaction = nil
	if _, open := m.claim.OpenTurn(); m.compacting == nil && open {
		if m.turnStartRead {
			m.logRunInOpenTurn()
		}
		m.turnStartRead = true
		return nil
	}
	if m.compacting != nil {
		if m.compacting.inTurn && m.turnStartRead {
			m.logTurn(turnEndedLine, "endRead", false)
		}
		m.compacting.inTurn, m.compacting.back = true, StateIdle
	} else {
		m.restoredTurn = false
	}
	m.log.Info("supervise: a turn started while this claim works for a compaction; the claim is left working for it",
		"generation", m.claim.Generation, "compactionKnown", m.compacting != nil)
	return m.beginTurn(ctx, ev.(StreamTurnStart))
}

func (m *Machine) logRunInOpenTurn() {
	m.logTurn(turnEndedLine, "endRead", false)
	m.logTurn(turnStartedLine, "inOpenTurn", true)
}

func turnEnded(m *Machine, ctx context.Context, _ Event) error {
	m.clearTurnUndo()
	m.endTurn()
	m.restoredTurn, m.unansweredTurnAsks = false, 0
	m.claim.LastTurnEnd = m.deps.Clock.Now()
	m.claim.Budgets.Deaths = 0
	m.claim.SessionRun.Ends, m.claim.SessionRun.Endings, m.claim.SessionRun.TurnFinished = 0, nil, true
	m.claim.SessionRun.TurnFinishedAt = m.claim.LastTurnEnd
	m.endUnreported = true
	if m.compacting != nil {
		m.log.Info("supervise: a turn ended while this claim's session is being compacted; the claim stays working until the compaction ends")
		m.compacting.inTurn, m.compacting.back = false, StateIdle
		return nil
	}
	m.lostCompaction = nil
	m.claim.State = StateIdle
	if err := m.persist(ctx); err != nil {
		return err
	}
	m.reportEnd()
	return m.afterTurn(ctx)
}

func (m *Machine) afterTurn(ctx context.Context) error {
	if held := m.staleRelaunch; held != nil {
		m.staleRelaunch = nil
		if PluginWorkOwed(m.claim) {
			if err := m.refreshPlugin(ctx, held.trigger, nil); err != nil {
				return err
			}
		}
	}
	if held := m.turnRepoint; held != nil {
		m.turnRepoint = nil
		if loc := m.claim.Locator; loc != nil && loc.Incarnation == held.Locator.Incarnation && m.claim.State != StateWorking && HoldsCapability(m.claim.State) {
			if err := m.repoint(ctx, *held); err != nil {
				return err
			}
		}
	}
	return nil
}

const restoredDoubtTurnLog = "supervise: the agent is in a prompt at the bound of a task whose confirmation is in doubt; the claim is recorded working for that prompt's turn, and the bound counts again from its end"

const waitedOutTurnLog = "supervise: the shim answered the send from its record of the task's prompt, whose wait for its turn ran out; the agent holds that prompt, and the claim is recorded working for its turn"

func bootInterval(m *Machine, ctx context.Context, _ Event) error {
	return m.probe(ctx, func(context.Context) error {
		m.arm(TimerBoot, m.deps.Timeouts.Boot)
		return nil
	}, TimerBoot, m.deps.Timeouts.Boot)
}

func registrationDeadline(m *Machine, ctx context.Context, _ Event) error {
	never := "never registered"
	if m.claim.State == StateRegistered {
		never = "registered and never said it was ready"
	}
	if task, err := m.taskProcessHeld(ctx); task || err != nil {
		if err == nil {
			err = m.endTaskProcessForRecovery(ctx, endNeverReady(never))
		}
		if err == nil {
			m.endCauseFailedStart(endNeverReady(never))
		}
		if err != nil {
			m.arm(TimerRegistration, m.deps.Timeouts.Probe)
			return fmt.Errorf("retire %s, whose agent %s: %w", m.claim.Token, never, err)
		}
		o := m.endOutcome(runtime.OutcomeNeverRegistered, "the registration deadline")
		m.log.Warn("supervise: the agent "+never+"; its task process ended",
			"generation", m.claim.Generation, "incarnation", m.claim.ProcessEnded.Incarnation)
		return m.finishTaskLaunchFailure(ctx, o)
	}
	return m.probe(ctx, func(ctx context.Context) error {
		if err := m.checkLaunch(ctx); err != nil {
			m.arm(TimerRegistration, m.deps.Timeouts.Probe)
			return fmt.Errorf("retire %s, whose agent %s: %w", m.claim.Token, never, err)
		}
		incarnation := m.claim.Locator.Incarnation
		o := m.endOutcome(runtime.OutcomeNeverRegistered, "the registration deadline")
		m.endCauseFailedStart(endNeverReady(never))
		fails := m.relaunchSpends(o)
		if !fails {
			if err := m.stopProcess(ctx, endNeverReady(never)); err != nil {
				m.arm(TimerRegistration, m.deps.Timeouts.Probe)
				return fmt.Errorf("retire %s, whose agent %s: stop: %w", m.claim.Token, never, err)
			}
		}
		args := []any{"incarnation", incarnation}
		if Charges(o) {
			args = append(args, "launchFailure", m.claim.Budgets.LaunchFailures+1, "limit", m.deps.Limits.LaunchFailures)
		}
		m.log.Warn("supervise: the agent "+never+"; retired its process", args...)
		if Charges(o) {
			m.sessionEnded("its agent " + never)
		}
		if fails {
			m.recordEnd(ctx, endNeverReady(never), "", false, false, false)
			_, err := m.chargeRelaunch(ctx, o)
			return err
		}
		return m.relaunchAfterFailure(ctx, o, noEnd, nil)
	}, TimerRegistration, m.deps.Timeouts.Probe)
}

func spawn(m *Machine, ctx context.Context, ev Event) error {
	spawn, start := ev.(RequestSpawn), m.claim.Start
	generationBound := spawn.Unfinished && spawn.UnfinishedGeneration != nil
	if spawn.Unfinished {
		if m.claim.Locator != nil {
			return nil
		}
		if generation := spawn.UnfinishedGeneration; generation != nil {
			if *generation != m.claim.Generation || m.launchMet() {
				return nil
			}
			owed, err := m.readBootRelaunch(ctx)
			if err != nil || !owed {
				return err
			}
		}
	}
	if !spawn.Exempt {
		if err := m.stopHeldStart("spawn"); err != nil {
			return err
		}
	}
	if !spawn.Unfinished {
		start = spawn.Start
		if err := m.startHolds(ctx, start); err != nil {
			return err
		}
	}
	if m.claim.Launched() {
		if err := m.resumeRefusal(ctx, "spawn", start); err != nil {
			return err
		}
	}
	if generationBound || spawn.CallerRetriesAdmission {
		if until, waits := m.writesWait(); waits {
			err := writesHeldUntil(until)
			if generationBound {
				err = fmt.Errorf("%w: %w", ErrRetryOwedRelaunch, err)
			}
			return wait.Routine(err)
		}
	}
	requested := exemptWake(ev) || !m.claim.ProjectReleased()
	admitted := m.takingReadmission(spawn.Readmission)
	return m.revive(ctx, "spawn", exemptWake(ev), requested, spawn.Place, start, reviveSession{liftsStop: spawn.Exempt}, func() {
		if admitted != nil {
			admitted()
		}
	})
}

func register(m *Machine, ctx context.Context, ev Event) error {
	r := ev.(RequestRegister)
	activate, err := m.prepareRegistration(ctx, r)
	if err != nil {
		return err
	}
	if reader, ok := m.deps.Runtime.(runtime.WorkerImageReader); ok && m.deps.WorkerRelease != "" && m.claim.Issue != "" {
		image, found := reader.WorkerImageReference(m.claim.Issue)
		if !found {
			m.log.Warn("supervise: the worker image of the registering process was not read; its launch names none",
				"issue", m.claim.Issue, "session", r.Session)
		}
		m.claim.SessionRun.WorkerImage = image
	}
	m.sessionBegins(r.Session)
	m.claim.Session, m.claim.SessionFile = r.Session, r.SessionFile
	m.claim.SessionRun.Profile = cmp.Or(m.claim.LaunchProfile, m.claim.SessionRun.Profile, runtime.LegacyRoleProfile)
	m.registeredPods.add(locatorPod(m.claim.Locator))
	m.claim.AgentResumeGeneration = 0
	m.claim.CapabilityHash = bytes.Clone(r.CapabilityHash)
	m.claim.PluginContract = r.PluginContract
	if r.PluginContract == m.deps.PluginContract {
		m.claim.PluginRelaunchFor = 0
	}
	m.claim.State = StateRegistered
	m.disarm(TimerBoot)
	m.armRegistration()
	if err := m.persist(ctx); err != nil {
		return err
	}
	if err := m.finishRegistration(ctx, r.PluginContract, activate); err != nil {
		return err
	}
	return m.ensureEnrolled(ctx)
}

func reregister(m *Machine, ctx context.Context, ev Event) error {
	r := ev.(RequestRegister)
	activate, err := m.prepareRegistration(ctx, r)
	if err != nil {
		return err
	}
	m.claim.SessionFile = r.SessionFile
	m.claim.CapabilityHash = bytes.Clone(r.CapabilityHash)
	m.claim.PluginContract = r.PluginContract
	if r.PluginContract == m.deps.PluginContract {
		m.claim.PluginRelaunchFor = 0
	}
	if err := m.persist(ctx); err != nil {
		return err
	}
	return m.finishRegistration(ctx, r.PluginContract, activate)
}

func (m *Machine) prepareRegistration(ctx context.Context, r RequestRegister) (func(context.Context) error, error) {
	panes := m.paneDataDirs()
	if r.SessionFile == "" && m.agentRun() {
		panes = nil // Its launcher opens the conversation, so the agent names no file.
	}
	if err := checkSessionNames(r.Session, r.SessionFile, panes); err != nil {
		return nil, err
	}
	var activate func(context.Context) error
	c := &m.claim
	if adopter, ok := m.deps.Runtime.(runtime.SessionAdopter); ok && c.Locator != nil {
		var err error
		activate, err = adopter.PrepareSessionAdoption(ctx, runtime.SessionAdoption{
			Locator: *c.Locator, Backend: c.SessionRun.Backend, Generation: r.Generation,
			Session: r.Session, SessionFile: r.SessionFile, PreviousSessionFile: c.SessionFile,
		})
		if err != nil {
			return nil, err
		}
	}
	if err := m.holdRecorded(ctx, r.Session, r.SessionFile); err != nil {
		return nil, err
	}
	return activate, nil
}

func (m *Machine) finishRegistration(ctx context.Context, plugin int, activate func(context.Context) error) error {
	if activate == nil {
		m.registered(ctx)
		return m.staleRegistration(ctx, plugin)
	}
	if err := m.staleRegistration(ctx, plugin); err != nil {
		return err
	}
	if err := activate(ctx); err != nil {
		return err
	}
	m.registered(ctx)
	return nil
}

func ready(m *Machine, ctx context.Context, _ Event) error {
	m.keptPlace = wakepace.KeptPlace{}
	m.claim.WakePlace = nil
	m.claim.State = StateReady
	m.lostCause = ""
	m.claim.LastReady = m.deps.Clock.Now()
	if a := &m.claim.Abandoned; m.claim.Role == claim.RoleController && a.Tells() && !a.ReadyNamed {
		a.ReadyNamed = true
		m.log.Info(freshSessionReadyLine, "oldSession", a.Session, "newSession", m.claim.Session, "reason", a.Why)
	}
	m.claim.PendingCause = ""
	// An architect that starts and then exits with nothing open fails again at its exit, not at its launch; its
	// count runs on past ready so that the backoff grows and its issue is told at the limit.
	m.claim.Budgets.LaunchFailures = m.claim.ArchitectExitStreak
	if m.claim.ArchitectExitStreak == 0 {
		m.clearLaunchFailures()
	}
	if m.claim.ArchitectExitStreak == 0 || m.claim.LastStartFailure != UnproductiveExit {
		m.claim.LastStartFailure, m.claim.LastStartFailureAt = "", time.Time{}
	}
	if !m.launchMet() {
		m.claim.StartOwedSince, m.claim.StartOwedGeneration = time.Time{}, 0
	}
	m.disarm(TimerRegistration)
	return finishReady(m, ctx)
}

func finishReady(m *Machine, ctx context.Context) error {
	if err := m.durableWrite(ctx, StateReady, m.persist); err != nil {
		return err
	}
	return m.queueRelaunch(ctx)
}

func reready(m *Machine, ctx context.Context, _ Event) error {
	return finishReady(m, ctx)
}

func (m *Machine) resumeRefusal(ctx context.Context, request string, start StartWork) error {
	if m.claim.SessionOfAnotherAgent(start.Agent) || m.claim.Session == "" {
		return nil
	}
	var err error
	if m.claim.SessionFile == "" {
		err = m.holdByID(ctx, m.claim.Session)
	} else {
		err = m.holdRecorded(ctx, m.claim.Session, m.claim.SessionFile)
	}
	var refusal claim.Refusal
	if !errors.As(err, &refusal) {
		return nil
	}
	return &RefusedError{State: m.claim.State, Request: request, Err: fmt.Errorf(
		"%s records session %s, which it does not hold (%w), so a relaunch that resumed its agent in that session would be refused at every try until the claim failed; ask a fresh session of the agent (the `fresh_session` of the controller's `legion` tool, or the operator's), which leaves that session behind and starts the agent in a new one, instead of the %s",
		m.claim.Token, m.claim.Session, err, request)}
}

func retry(m *Machine, ctx context.Context, ev Event) error {
	var start StartWork
	if r, ok := ev.(RequestRetry); ok {
		start = r.Start
		if r.Row != 0 {
			if err := m.stopHeldStart("retry"); err != nil {
				return err
			}
			if err := m.supersededStart(ctx, "retry", r.Row, start); err != nil {
				return err
			}
		}
	}
	if err := m.startHolds(ctx, start); err != nil {
		return err
	}
	fresh, why := freshSession(ev)
	var session reviveSession
	if fresh {
		session.replacementReason = cmp.Or(m.claim.Failure, why)
	} else if err := m.resumeRefusal(ctx, "retry", start); err != nil {
		return err
	}
	oneAttemptLeft := false
	if r, ok := ev.(RequestRetry); ok {
		oneAttemptLeft = r.OneAttemptLeft
	}
	leftSession := m.claim.Session
	asked, direct := ev.(RequestAskedRetry)
	session.newCodexHome = fresh && direct && (asked.By == AskedByOperator || asked.By == AskedByController)
	retried, isRetry := ev.(RequestRetry)
	rowless := isRetry && retried.Row == 0
	session.liftsStop = direct || rowless
	if rowless && m.claim.StoppedStartRow != 0 {
		m.log.Info("supervise: a retry asked after the stop lifts the stop of this claim",
			"lastStartRow", m.claim.LastStartRow, "stoppedStartRow", m.claim.StoppedStartRow)
	}
	return m.revive(ctx, "retry", exemptWake(ev), true, nil, start, session, func() {
		if fresh {
			m.log.Info("supervise: retrying in a new session", "why", why, "session", leftSession)
		}
		budgets := Budgets{}
		if oneAttemptLeft {
			budgets = m.claim.Budgets.OneAttemptLeft(m.deps.Limits)
			m.log.Info("supervise: retrying with one attempt left of each budget the failure spent",
				"failed", m.claim.Budgets, "budgets", budgets, "cause", m.claim.FailureCause)
		}
		m.claim.Budgets, m.claim.PendingCause = budgets, ""
		m.claim.Failure, m.claim.FailureCause, m.claim.FailedAt = "", "", time.Time{}
		m.claim.LeakCheckCause = ""
		switch ev := ev.(type) {
		case RequestAskedRetry:
			m.clearLaunchFailures()
		case RequestRetry:
			m.takeReadmission(ev.Readmission)
		}
	})
}

func askedRetry(m *Machine, ctx context.Context, ev Event) error {
	if err := askedBy(m, "retry", ev.(RequestAskedRetry).By); err != nil {
		return err
	}
	if _, held := m.launchFailuresFull(); m.claim.Role == claim.RoleController && !held {
		return &RefusedError{State: m.claim.State, Request: "retry",
			Err: fmt.Errorf("%w; the daemon's controller keeper retries the controller", ErrRetryNotTheController)}
	}
	return retry(m, ctx, ev)
}

func stop(m *Machine, ctx context.Context, ev Event) error {
	by := ev.(RequestStop).By
	m.askEnd(askedEnd(ev))
	if err := askedBy(m, "stop", by); err != nil {
		return err
	}
	kind, err := m.askedStopKind(ctx, by)
	if err != nil {
		return err
	}
	if m.claim.ProjectReleased() {
		m.log.Info("supervise: the project release's end already stopped the claim's session; the stop ends it as stopped and reaches no runtime",
			"by", string(by))
		return m.ended(ctx, kind, stopMade)
	}
	return m.end(ctx, kind)
}

func treeClose(m *Machine, ctx context.Context, ev Event) error {
	if ev.(RequestTreeClose).IfUnstarted && !m.claim.Unstarted() {
		m.log.Info("supervise: the close of a claim no start had run against is left: a start has run against it since",
			"claim", m.claim.Token, "state", m.claim.State)
		return nil
	}
	m.askEnd(askedEnd(ev))
	return m.end(ctx, closeEnd)
}

func spawnRetire(m *Machine, ctx context.Context, ev Event) error {
	if m.claim.Locator != nil {
		name, _ := requestName(ev)
		return &RefusedError{State: m.claim.State, Request: name, Reason: "the claim already has a locator"}
	}
	m.askEnd(askedEnd(ev))
	return m.end(ctx, closeEnd)
}

func issueClose(m *Machine, ctx context.Context, event Event) error {
	if expected := event.(RequestIssueClose).ExpectedGeneration; expected != nil && *expected != m.claim.Generation {
		return ErrIssueCloseSuperseded
	}
	m.askEnd(askedEnd(event))
	return m.end(ctx, closeEnd)
}

func forgottenBy(by Asker) (string, error) {
	switch by {
	case AskedByOperator:
		return "an operator asked for a fresh session of this agent, or retried it in a new session, so it starts in a new session", nil
	case AskedByController:
		return "the project's controller asked for a fresh session of this agent, so it starts in a new session", nil
	case AskedByDaemon:
		return "this agent does not hold the session that its claim recorded, so the daemon starts it in a new session", nil
	}
	return "", fmt.Errorf("the forget names asker %q, and no sentence says why a forget it asked left the session", by)
}

func askedBy(m *Machine, request string, by Asker) error {
	switch by {
	case AskedByOperator, AskedByController, AskedByDaemon:
		return nil
	}
	return fmt.Errorf("%s %s: the request names asker %q, not operator, controller or daemon", request, m.claim.Token, by)
}

func operatorClose(m *Machine, ctx context.Context, ev Event) error {
	if err := m.closeRefusal(ctx); err != nil {
		return err
	}
	m.askEnd(askedEnd(ev))
	return m.end(ctx, closeEnd)
}

func (m *Machine) closeRefusal(ctx context.Context) error {
	if !m.claim.treeRoot() {
		return &RefusedError{State: m.claim.State, Request: "close",
			Err: fmt.Errorf("%s is not its tree's root claim; stop it instead", m.claim.Token)}
	}
	closable, err := m.treeClosable(ctx)
	if err != nil {
		return fmt.Errorf("close %s: %w", m.claim.Token, err)
	}
	if !closable {
		return &RefusedError{State: m.claim.State, Request: "close",
			Err: fmt.Errorf("%s is a workflow issue's tree, which closes when its linger expires", m.claim.Tree)}
	}
	return nil
}

func (m *Machine) treeClosable(ctx context.Context) (bool, error) {
	if m.deps.TreeClosable == nil {
		return true, nil
	}
	return m.deps.TreeClosable(ctx, m.claim)
}

func (m *Machine) end(ctx context.Context, kind endKind) error {
	if err := m.release(ctx); err != nil {
		return err
	}
	return m.ended(ctx, kind, stopMade)
}

func failSessionConflict(m *Machine, ctx context.Context, ev Event) error {
	return m.fail(ctx, CauseLaunchRefused, ev.(SessionConflict).Reason)
}

func exit(m *Machine, ctx context.Context, ev Event) error {
	reason := ev.(RequestExit).Reason
	m.log.Info("supervise: the agent reported its exit", "reason", reason)
	m.askEnd(askedEnd(ev))
	switch m.exitLeaves(ctx) {
	case exitLeavesNothing:
		return m.unproductiveExit(ctx, reason)
	case exitLeavesWork:
		m.forgetUnproductiveExits()
	case exitReadFailed:
		m.claim.ArchitectExitStep = ArchitectExitRead
		m.awaitRecord(afterRecord{architectExit: true})
	}
	return m.ended(ctx, exitEnd, releaseAfter)
}

// exitReadAgain reads again, at the probe interval, what an architect's exit left open after the read at the
// exit failed. The claim waits queued, so a start that comes meanwhile launches it as at any other time.
func exitReadAgain(m *Machine, ctx context.Context, _ Event) error {
	if m.claim.ArchitectExitStep != ArchitectExitRead {
		return nil
	}
	switch m.exitLeaves(ctx) {
	case exitLeavesNothing:
		m.chargeUnproductiveExit("")
		m.awaitRecord(afterRecord{architectExit: true})
		return m.persist(ctx)
	case exitLeavesWork:
		m.forgetUnproductiveExits()
		return m.persist(ctx)
	case exitReadFailed:
		m.arm(TimerExitRead, m.deps.Timeouts.Probe)
	}
	return nil
}

// UnproductiveExit is the start failure an architect's exit records when the exit leaves its issue with no
// task, child, ask or wait open: nothing would start the architect again, so the exit counts as a failed
// launch and the architect is launched again.
const UnproductiveExit = "the architect exited with no task, child, ask or wait open on its issue"

// ArchitectExitStep is the next decision owed after an architect reports an exit.
type ArchitectExitStep string

const (
	ArchitectExitRead     ArchitectExitStep = "read"
	ArchitectExitRelaunch ArchitectExitStep = "relaunch"
)

type exitLeft int

const (
	exitLeavesUnread exitLeft = iota
	exitReadFailed
	exitLeavesWork
	exitLeavesNothing
)

func (m *Machine) exitLeaves(ctx context.Context) exitLeft {
	if m.claim.Role != claim.RoleArchitect || m.deps.ExitAwaits == nil {
		return exitLeavesUnread
	}
	awaits, err := m.deps.ExitAwaits(ctx, m.claim)
	switch {
	case err != nil:
		m.log.Warn("supervise: the read of what the architect's exit leaves open on its issue failed; it is read again at the probe interval",
			"error", err, "retry", m.deps.Timeouts.Probe)
		return exitReadFailed
	case awaits:
		return exitLeavesWork
	}
	return exitLeavesNothing
}

func (m *Machine) unproductiveExit(ctx context.Context, reason string) error {
	m.chargeUnproductiveExit(reason)
	m.awaitRecord(afterRecord{architectExit: true})
	return m.ended(ctx, exitEnd, releaseAfter)
}

func (m *Machine) chargeUnproductiveExit(reason string) {
	m.claim.ArchitectExitStreak++
	m.claim.ArchitectExitStep = ArchitectExitRelaunch
	m.log.Warn("supervise: the architect exited with nothing open on its issue; the exit counts as a failed launch and the architect is launched again",
		"reason", reason, "launchFailures", m.claim.Budgets.LaunchFailures+1)
	m.claim.LastStartFailure, m.claim.LastStartFailureAt = UnproductiveExit, m.deps.Clock.Now()
	m.chargeLaunch(runtime.OutcomeLaunchFailed)
}

// ResumeArchitectExit arms the step recorded by a daemon that stopped after the exit.
func (m *Machine) ResumeArchitectExit() bool {
	m.mu.Lock()
	defer m.unlock()
	return m.resumeArchitectExit()
}

func (m *Machine) resumeArchitectExit() bool {
	c := m.claim
	if c.Role != claim.RoleArchitect || c.State != StateQueued || c.Locator != nil || c.Over || c.StopHolds() {
		return false
	}
	switch c.ArchitectExitStep {
	case ArchitectExitRead:
		if _, armed := m.timers[TimerExitRead]; !armed && m.deps.ExitAwaits != nil {
			m.arm(TimerExitRead, m.deps.Timeouts.Probe)
		}
	case ArchitectExitRelaunch:
		m.reviveAfterWindow(m.deps.Clock.Now(), "unproductive exit", false, true, StartWork{}, reviveSession{charged: true}, nil)
	default:
		return false
	}
	return true
}

// forgetUnproductiveExits ends a run of unproductive exits at an exit that leaves work open. An architect that
// reached ready counts failed launches only in such a run, so the count goes whether or not a restore cleared
// the run's start failure.
func (m *Machine) forgetUnproductiveExits() {
	m.claim.ArchitectExitStep, m.claim.ArchitectExitStreak = "", 0
	m.claim.Budgets.LaunchFailures = 0
	m.clearLaunchFailures()
	if m.claim.LastStartFailure == UnproductiveExit {
		m.claim.LastStartFailure, m.claim.LastStartFailureAt = "", time.Time{}
	}
}

func openPodUpdate(m *Machine, ctx context.Context, ev Event) error {
	open := ev.(PodUpdateOpen)
	if open.Restate {
		if m.claim.UpdateRound != open.Round || m.claim.UpdateReasons == open.Reasons {
			return nil
		}
		m.log.Info("supervise: this claim's open update round goes on at the daemon's boot over drift that breaks its pod; its reasons are written again",
			"round", open.Round, "was", m.claim.UpdateReasons, "reasons", open.Reasons)
		m.claim.UpdateReasons = open.Reasons
		return m.persist(ctx)
	}
	if m.claim.UpdateRound == open.Round {
		return nil
	}
	m.log.Info("supervise: an update round is open on this claim",
		"round", open.Round, "reasons", open.Reasons)
	opened := m.deps.Clock.Now()
	m.clearUpdate()
	m.claim.UpdateRound, m.claim.UpdateReasons, m.claim.UpdateOpenedAt = open.Round, open.Reasons, &opened
	m.claim.UpdateRepository = open.Repository
	// The daemon asks the claim's worker to answer the round only at a pod update walk that reads the round on
	// the claim, so it asks for that walk once the round is written rather than at its next sweep.
	m.wantPodRound()
	return m.persist(ctx)
}

func endPodUpdate(m *Machine, ctx context.Context, ev Event) error {
	ended := ev.(PodUpdateEnded)
	if m.claim.UpdateRound == "" {
		m.log.Info("supervise: this claim is in no update round; the end posted for it decides nothing")
		return nil
	}
	if ended.Round != m.claim.UpdateRound {
		m.log.Info("supervise: the end posted for this claim names a round it is not in; it decides nothing",
			"ended", ended.Round, "round", m.claim.UpdateRound)
		return nil
	}
	m.log.Info("supervise: the update round is over for this claim", "round", m.claim.UpdateRound)
	waited := m.awaitsPod != nil && (m.claim.Locator == nil || !m.claim.ProcessEndedAt().IsZero())
	if err := m.leaveRound(ctx); err != nil || !waited {
		return err
	}
	return m.startAfterPodRound(ctx)
}

// startAfterPodRound tries again, as its pod's update round ends, a start that waited for that round, rather
// than at its next retry or the next read of its task. The round replaced its pod or ended without it, so the
// start no longer waits for it: the daemon's task roster starts a task claim (TaskStartDue), and holds no start
// back for the pod that refused it once that wait is cleared.
func (m *Machine) startAfterPodRound(ctx context.Context) error {
	if m.podRoundWaiting && m.relaunch != nil {
		m.disarm(TimerRelaunch)
		return relaunchAgain(m, ctx, nil)
	}
	m.awaitsPod = nil
	if due := m.deps.TaskStartDue; due != nil && m.claim.State == StateQueued {
		// The roster's read of the task runs on its own goroutine and holds back a start that still waits for
		// the pod (View), so the view drops the wait before the roster is asked.
		m.publish()
		due(m.current(), func() {})
	}
	return nil
}

func (m *Machine) leaveRound(ctx context.Context) error {
	m.clearUpdate()
	if err := m.persist(ctx); err != nil {
		return err
	}
	m.wakeHeldTaskLaunch()
	return nil
}

// wakeHeldTaskLaunch tells the daemon that the live process of this claim is out of its update round.
// While the round was open, the daemon bound no new task to that process (the workflow's
// runSelectedTask), and only an end of the process would have woken that launch again. A round that
// ends with no replacement ends no process, so this report wakes the launch in the same step.
func (m *Machine) wakeHeldTaskLaunch() {
	c := m.current()
	if c.Locator == nil || !c.ProcessEndedAt().IsZero() || c.State != StateReady && c.State != StateIdle {
		return
	}
	m.report(c, StateIdle)
}

func (m *Machine) endCurrentPluginRound(ctx context.Context) error {
	if !m.claim.InPluginRound() {
		return nil
	}
	m.log.Info("supervise: the registration speaks this daemon's plugin contract; its plugin round is over",
		"round", m.claim.UpdateRound, "pluginContract", m.claim.PluginContract)
	return m.leaveRound(ctx)
}

func (m *Machine) clearUpdate() {
	m.claim.UpdateRound, m.claim.UpdateReasons, m.claim.UpdateHead = "", "", ""
	m.claim.UpdateRepository = ghrepo.Repository{}
	m.claim.UpdateOpenedAt, m.claim.UpdateTaskedAt = nil, nil
	m.claim.UpdateSignalledAt, m.claim.UpdateToldAt = nil, nil
	m.claim.UpdateLeftRound = ""
}

func podUpdateSignalled(m *Machine, ctx context.Context, ev Event) error {
	signal := ev.(PodUpdateSignalled)
	if signal.Round != m.claim.UpdateRound {
		m.log.Warn("supervise: the worker answered an update round this claim is not in; the answer is refused",
			"answered", signal.Round, "round", m.claim.UpdateRound, "head", signal.Head)
		return foreignRoundRefusal(m.claim, signal.Round)
	}
	if m.claim.LeftPodRound(m.claim.UpdateRound) {
		m.log.Warn("supervise: this claim left its update round when the daemon started it again in another pod; the answer is refused",
			"round", m.claim.UpdateRound, "answeredWhenItLeft", m.claim.UpdateSignalledAt != nil, "head", signal.Head)
		return leftPodRoundRefusal(m.claim)
	}
	at := m.deps.Clock.Now()
	m.claim.UpdateSignalledAt = &at
	m.claim.UpdateHead = signal.Head
	m.log.Info("supervise: the worker answered the update round; its work is pushed and its process may be replaced",
		"round", m.claim.UpdateRound, "head", signal.Head)
	m.wantPodRound()
	return m.persist(ctx)
}

func foreignRoundRefusal(c Claim, answered string) error {
	in, next := fmt.Sprintf("%q", c.UpdateRound), fmt.Sprintf(
		"The daemon asks each role one time in each update round. "+
			"The daemon sends that ask as a message on the role's own topic. "+
			"Answer with the round that the newest such message names. "+
			"If no such message names round %q, the daemon has nothing to ask you now. End your turn",
		c.UpdateRound)
	if c.UpdateRound == "" {
		in, next = "no update round", "The daemon asks this claim for no answer now"
	}
	return &RefusedError{State: c.State, Request: "ready_for_update", Err: fmt.Errorf(
		"%w. It answers %q, and this claim is in %s. %s", ErrForeignUpdateRound, answered, in, next)}
}

func leftPodRoundRefusal(c Claim) error {
	return &RefusedError{State: c.State, Request: "ready_for_update", Err: fmt.Errorf(
		"%w. It answers %q. The daemon started this claim in another pod than that round's own. Do not answer %q again. The daemon asks this claim for no answer now",
		ErrLeftPodRound, c.UpdateLeftRound, c.UpdateLeftRound)}
}

func nothingToDo(*Machine, context.Context, Event) error { return nil }

func (m *Machine) streaming(ctx context.Context, conn runtime.Conn) (streaming, answered bool) {
	asking, cancel := context.WithTimeout(ctx, m.deps.Timeouts.RPC)
	defer cancel()
	state, err := conn.GetState(asking)
	if err != nil {
		m.log.Warn("supervise: the agent could not say whether it is in a turn", "error", err)
		return false, false
	}
	return state.IsStreaming, true
}

func freshSession(ev Event) (bool, string) {
	asked := false
	switch ev := ev.(type) {
	case RequestRetry:
		asked = ev.FreshSession
	case RequestAskedRetry:
		asked = ev.FreshSession
	}
	if asked {
		return true, "the retry asked for a new session"
	}
	return false, ""
}
