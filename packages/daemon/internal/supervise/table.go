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

type StreamTurnStart struct {
	Claim      claim.Token
	DeliveryID string
}

type StreamTurnEnd struct{ Claim claim.Token }

type ProjectReleaseCleared struct{ Claim claim.Token }

type StreamToolStep struct {
	Claim        claim.Token
	Tool         string
	CallID       string
	ArgsBytes    int
	ArgsHash     string
	End          bool
	ConnSequence uint64
}

type StreamAnswered struct {
	Claim      claim.Token
	Model      string
	Generation uint64
}

type StreamPromptResult struct {
	Claim        claim.Token
	DeliveryID   string
	SendID       string
	AgentInvoked bool
	Status       string
	Error        string
	Retryable    bool
	HTTPStatus   int
	Provider     string
	Model        string
	Code         string
	Outcome      runtime.Outcome
	TurnSequence uint64
	Generation   uint64
}

type StreamClosed struct{ Claim claim.Token }

type StreamLateRefusal struct {
	Claim        claim.Token
	DeliveryID   string
	SendID       string
	Error        string
	Outcome      runtime.Outcome
	Replayed     bool
	Unanswered   bool
	ConnSequence uint64
}

func (r StreamLateRefusal) unawaited() bool { return r.Replayed || r.Unanswered }

type PromptAcked struct {
	Claim      claim.Token
	Generation uint64
	DeliveryID string
	SendID     string
	send       *sending
}

type PromptRefused struct {
	Claim      claim.Token
	Generation uint64
	DeliveryID string
	SendID     string
	Err        error
	send       *sending
}

type TimerKind string

const (
	TimerBoot           TimerKind = "boot"
	TimerRegistration   TimerKind = "registration"
	TimerTurn           TimerKind = "turn"
	TimerProbe          TimerKind = "probe"
	TimerSuspend        TimerKind = "suspend"
	TimerRelaunch       TimerKind = "relaunch"
	TimerWake           TimerKind = "wake"
	TimerPromptRetry    TimerKind = "prompt_retry"
	TimerPause          TimerKind = "pause"
	TimerPodStart       TimerKind = "pod_start"
	TimerReread         TimerKind = "reread"
	TimerWindowEnd      TimerKind = "window_end"
	TimerRestoredResult TimerKind = "restored_result"
)

type Timer struct {
	Claim      claim.Token
	Kind       TimerKind
	Generation uint64
	Seq        uint64
	DeliveryID string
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

type StallBackstop struct {
	Claim    claim.Token
	Bound    time.Duration
	Deadline time.Time
	Step     StepRecord
}

type ReviewHeadMoved struct {
	Claim      claim.Token
	Generation uint64
	Head       string
	Turn       bool
}

type TurnPastBound struct {
	Claim     claim.Token
	Bound     time.Duration
	TurnStart time.Time
}

type PodUpdateOpen struct {
	Claim      claim.Token
	Round      string
	Reasons    string
	Repository ghrepo.Repository
	Restate    bool
}

func UpdateTask(round, reasons string, endsAt time.Time) string {
	if runtime.Breaks(reasons) {
		return updateTask(round, reasons, endsAt, breakingRead, heldToRelaunch)
	}
	return updateTask(round, reasons, endsAt, keepingRead, heldToRelaunchOrKeep)
}

// UnreadUpdateTask is UpdateTask for a round whose terms the daemon has not read yet: a round found
// open at the boot whose pod's drift no walk has read (internal/daemon's bootRoundUnread). That
// reading can mark the round's drift as one that breaks the pod, after which the pod goes whatever
// the workspace holds, or end the round. So the text promises no keep: it tells the role to do the
// steps as if the pod goes, which is safe whatever the reading finds.
func UnreadUpdateTask(round, reasons string, endsAt time.Time) string {
	return updateTask(round, reasons, endsAt, unreadRead, heldToRelaunchOrKeep)
}

const (
	keepingRead = "When the round ends, the daemon reads the workspace on the pod's disk before it replaces the pod. " +
		"If the read finds work that no branch or tag on origin holds, or the read fails, the daemon does not replace the pod: " +
		"the round ends with no replacement, the pod and its disk stay, and every role keeps working in the pod on its old image and settings. " +
		"This is also true when the pod's disk is a volume that the next pod of this issue mounts. " +
		"If the read finds no such work, the daemon replaces the pod. It deletes the pod and the disk, unless the disk is a volume that the next pod of this issue mounts."
	breakingRead = "This round is over a change that stops each role from working in this pod. So when the round ends, the daemon replaces the pod whatever the workspace holds. " +
		"Before it replaces the pod, the daemon reads the workspace on the pod's disk. If the read finds work that no branch or tag on origin holds, or the read fails, the daemon tells the issue's architect what the read found. " +
		"The daemon deletes the pod and the disk, unless the disk is a volume that the next pod of this issue mounts."
	unreadRead = "The daemon has not read yet if this change stops each role from working in this pod. If the change does, the daemon replaces the pod when the round ends, whatever the workspace holds. " +
		"So do the steps below as if the daemon replaces the pod. " +
		"When the daemon replaces the pod, it deletes the pod and the disk, unless the disk is a volume that the next pod of this issue mounts."
	heldToRelaunch       = "The daemon holds your next task until your process runs again."
	heldToRelaunchOrKeep = "The daemon holds your next task until your process runs again, or until the round ends with no replacement."
)

func updateTask(round, reasons string, endsAt time.Time, read, held string) string {
	ends := endsAt.UTC().Format(time.RFC3339)
	return "The daemon must replace the pod that runs this issue's roles. " +
		fmt.Sprintf("The reasons are: %s.", reasons) +
		fmt.Sprintf(`

The round is %[1]s. The round ends at %[2]s (UTC). %[3]s The disk holds your workspace. Only your own push keeps your work. Work that you do not push before the pod goes is lost.

If every role answers, the round can end before that moment. It then ends once each role's last report names no subagent and no background job that runs, and no role is in a turn. Your plugin sends that report at the end of each turn. If a role does not answer, the round still ends at %[2]s. A turn in progress does not delay that moment. A subagent or a background job that runs does not delay it either: when the daemon replaces the pod, the pod goes, whatever runs in it.

This message can arrive while you are in a turn. Do these five steps, in this order:

1. Push every commit that you want to keep to this issue's branch.
2. Let each subagent and each background job that you started finish. Stop one that cannot finish before %[2]s. Then commit and push what it made.
3. Put code and scripts on this issue's branch. Attach every other file that you want to keep to this issue in Dispatch. Put text that someone must find by search in a Markdown document, because search reads no other file. Put a file larger than 25 MiB in the storage that the deployment names, because Dispatch keeps no file of that size. Then link it from Dispatch.
4. Call the `+"`legion`"+` tool with op: "ready_for_update" and round: "%[1]s".
5. End your turn.

If a subagent or a background job finishes after you answer, commit and push what it made. Then call `+"`ready_for_update`"+` again with round: "%[1]s" before you end that turn.

A service that you started with a name is not in the report. It does not delay the round, and it goes with the pod.

If your `+"`legion`"+` tool has no "ready_for_update" operation, do steps 1, 2 and 3 now. Then end your turn. The round ends at %[2]s whatever you do.

These things go with the pod when the daemon replaces it:

- The turn that is in progress.
- Each subagent, each background job and each named service that still runs.
- Each commit and each file that you did not push.
- The pod's test database.
- The pod's caches.

The daemon starts your process again on the new pod, in this same session. %[4]s Do not start new work now.`, round, ends, read, held)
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
	Claim       claim.Token
	Exempt      bool
	Start       StartWork
	Readmission Readmission
	Unfinished  bool
	Place       *wakepace.Place
}

type RequestRegister struct {
	Claim          claim.Token
	Generation     uint64
	Session        string
	SessionFile    string
	CapabilityHash []byte
	PluginContract int
}

type RequestReady struct {
	Claim      claim.Token
	Generation uint64
	Session    string
}

type RequestSuspend struct {
	Claim          claim.Token
	Reason         string
	By             SuspendSource
	Deadline       time.Time
	NeverHold      bool
	Pause          int64
	Asked          bool
	StepSuspend    bool
	sessionNotHeld bool
}

func SuspendSessionNotHeld(token claim.Token, reason string) RequestSuspend {
	return RequestSuspend{Claim: token, Reason: reason, By: SuspendedByOperator, sessionNotHeld: true}
}

type RequestResume struct {
	Claim claim.Token
	By    SuspendSource
}

type ResumePause struct {
	Claim claim.Token
	Pause int64
}

type RequestRuleResume struct {
	Claim       claim.Token
	Reason      string
	Start       StartWork
	Readmission Readmission
}

type MessageMarked struct {
	Claim claim.Token
	At    time.Time
}

type SignOffMarked struct {
	Claim claim.Token
	Row   int64
	At    time.Time
	Entry int64
}

type RequestStop struct {
	Claim claim.Token
	By    SuspendSource
	Asked bool

	retirementMark int64
	markAttempted  bool
}

type RequestTreeClose struct {
	Claim       claim.Token
	IfUnstarted bool
	WriteMark   int64
}

type RequestSpawnRetire struct{ Claim claim.Token }

type RequestIssueClose struct {
	Claim     claim.Token
	WriteMark int64
}

type RequestOperatorClose struct{ Claim claim.Token }

type RequestRetry struct {
	Claim           claim.Token
	FreshSession    bool
	Readmission     Readmission
	OneAttemptLeft  bool
	Start           StartWork
	CheckRetirement func(context.Context) error
}

type RequestAskedRetry struct {
	Claim        claim.Token
	FreshSession bool
	By           SuspendSource
}

type RequestForgetSession struct {
	Claim   claim.Token
	Session string
	By      SuspendSource
}

type RequestDeliver struct {
	Claim                claim.Token
	Task                 string
	Reason               string
	MinPluginContract    int
	OwnerStep            *OwnerStepRun
	ID                   string
	Branch               string
	Phase                phase.Phase
	Generation           uint64
	Entry                int64
	Role                 claim.Role
	PhaseAssignment      bool
	PhaseAssignmentEntry int64
	ResendEntry          bool
	RoundNamed           bool
	CheckLook            CheckLook
	LookID               string
	RetroRun             RetroRun
	PlanTask             string
	WaitID               string
	Row                  int64
	Kept                 []byte
	Resume               []byte
	News                 []byte
	NewsOnly             bool
	StartAt              StartAt
	ResumesNothing       bool
	Agent                plan.AgentID
}

type RequestExit struct {
	Claim      claim.Token
	Generation uint64
	Session    string
	Reason     string
}

type RequestTurnOutcome struct {
	Claim      claim.Token
	Generation uint64
	Sequence   uint64
	Refused    bool
	Message    string
	HTTPStatus int
	Unprompted bool
	Code       string
	Carried    string
}

type RequestCompact struct{ Claim claim.Token }

type CompactEnded struct {
	Claim      claim.Token
	Generation uint64
	Compacted  bool
}

func (RuntimeObservation) isEvent()    {}
func (StreamHello) isEvent()           {}
func (StreamTurnStart) isEvent()       {}
func (StreamTurnEnd) isEvent()         {}
func (ProjectReleaseCleared) isEvent() {}
func (StreamToolStep) isEvent()        {}
func (StreamAnswered) isEvent()        {}
func (StreamPromptResult) isEvent()    {}
func (StreamClosed) isEvent()          {}
func (StreamLateRefusal) isEvent()     {}
func (PromptAcked) isEvent()           {}
func (PromptRefused) isEvent()         {}
func (Timer) isEvent()                 {}
func (StalePlugin) isEvent()           {}
func (RecordedDeath) isEvent()         {}
func (StallBackstop) isEvent()         {}
func (ReviewHeadMoved) isEvent()       {}
func (TurnPastBound) isEvent()         {}
func (PodUpdateOpen) isEvent()         {}
func (PodUpdateEnded) isEvent()        {}
func (RoundHoldReleased) isEvent()     {}
func (PodUpdateSignalled) isEvent()    {}
func (RequestSpawn) isEvent()          {}
func (RequestRegister) isEvent()       {}
func (RequestReady) isEvent()          {}
func (RequestSuspend) isEvent()        {}
func (RequestResume) isEvent()         {}
func (RequestRuleResume) isEvent()     {}
func (RequestStop) isEvent()           {}
func (RequestTreeClose) isEvent()      {}
func (RequestSpawnRetire) isEvent()    {}
func (RequestIssueClose) isEvent()     {}
func (RequestOperatorClose) isEvent()  {}
func (RequestRetry) isEvent()          {}
func (RequestAskedRetry) isEvent()     {}
func (RequestForgetSession) isEvent()  {}
func (RequestDeliver) isEvent()        {}
func (RequestExit) isEvent()           {}
func (RequestTurnOutcome) isEvent()    {}
func (RequestCompact) isEvent()        {}
func (CompactEnded) isEvent()          {}
func (ResumePause) isEvent()           {}
func (MessageMarked) isEvent()         {}
func (SignOffMarked) isEvent()         {}
func (PodSessionTaken) isEvent()       {}

type eventKind string

const (
	onObservation           eventKind = "runtime_observation"
	onHello                 eventKind = "stream_hello"
	onTurnStart             eventKind = "stream_turn_start"
	onTurnEnd               eventKind = "stream_turn_end"
	onProjectReleaseCleared eventKind = "project_release_cleared"
	onToolStep              eventKind = "stream_tool_step"
	onAnswered              eventKind = "stream_answered"
	onPromptResult          eventKind = "stream_prompt_result"
	onClosed                eventKind = "stream_closed"
	onLateRefusal           eventKind = "stream_late_refusal"
	onAcked                 eventKind = "prompt_acked"
	onRefused               eventKind = "prompt_refused"
	onBootTimer             eventKind = timerPrefix + eventKind(TimerBoot)
	onDeadline              eventKind = timerPrefix + eventKind(TimerRegistration)
	onTurnTimer             eventKind = timerPrefix + eventKind(TimerTurn)
	onProbeTimer            eventKind = timerPrefix + eventKind(TimerProbe)
	onSuspendTimer          eventKind = timerPrefix + eventKind(TimerSuspend)
	onRelaunchTimer         eventKind = timerPrefix + eventKind(TimerRelaunch)
	onWakeTimer             eventKind = timerPrefix + eventKind(TimerWake)
	onPromptRetryTimer      eventKind = timerPrefix + eventKind(TimerPromptRetry)
	onPauseTimer            eventKind = timerPrefix + eventKind(TimerPause)
	onPodStartTimer         eventKind = timerPrefix + eventKind(TimerPodStart)
	onRereadTimer           eventKind = timerPrefix + eventKind(TimerReread)
	onWindowEndTimer        eventKind = timerPrefix + eventKind(TimerWindowEnd)
	onRestoredResultTimer   eventKind = timerPrefix + eventKind(TimerRestoredResult)

	onSpawn         eventKind = "request_spawn"
	onRegister      eventKind = "request_register"
	onReady         eventKind = "request_ready"
	onSuspend       eventKind = "request_suspend"
	onResume        eventKind = "request_resume"
	onRuleResume    eventKind = "request_rule_resume"
	onStop          eventKind = "request_stop"
	onTreeClose     eventKind = "request_tree_close"
	onSpawnRetire   eventKind = "request_spawn_retire"
	onIssueClose    eventKind = "request_issue_close"
	onOperatorClose eventKind = "request_operator_close"
	onRetry         eventKind = "request_retry"
	onAskedRetry    eventKind = "request_asked_retry"
	onForgetSession eventKind = "request_forget_session"
	onDeliver       eventKind = "request_deliver"
	onExit          eventKind = "request_exit"
	onTurnOutcome   eventKind = "request_turn_outcome"
	onCompact       eventKind = "request_compact"

	onCompactEnded eventKind = "compact_ended"

	onStalePlugin   eventKind = "stale_plugin"
	onRecordedDeath eventKind = "recorded_death"
	onStallBackstop eventKind = "stall_backstop"
	onReviewHead    eventKind = "review_head_moved"
	onTurnPastBound eventKind = "turn_past_bound"

	onPodUpdateOpen      eventKind = "pod_update_open"
	onPodUpdateEnded     eventKind = "pod_update_ended"
	onRoundHoldReleased  eventKind = "round_hold_released"
	onPodUpdateSignalled eventKind = "pod_update_signalled"

	onResumePause eventKind = "resume_pause"

	onMessageMarked   eventKind = "message_marked"
	onSignOffMarked   eventKind = "sign_off_marked"
	onPodSessionTaken eventKind = "pod_session_taken"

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
	case ProjectReleaseCleared:
		return onProjectReleaseCleared
	case StreamToolStep:
		return onToolStep
	case StreamAnswered:
		return onAnswered
	case StreamPromptResult:
		return onPromptResult
	case StreamClosed:
		return onClosed
	case StreamLateRefusal:
		return onLateRefusal
	case PromptAcked:
		return onAcked
	case PromptRefused:
		return onRefused
	case Timer:
		return timerPrefix + eventKind(ev.Kind)
	case StalePlugin:
		return onStalePlugin
	case RecordedDeath:
		return onRecordedDeath
	case StallBackstop:
		return onStallBackstop
	case ReviewHeadMoved:
		return onReviewHead
	case TurnPastBound:
		return onTurnPastBound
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
	case RequestSuspend:
		return onSuspend
	case RequestResume:
		return onResume
	case RequestRuleResume:
		return onRuleResume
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
	case RequestForgetSession:
		return onForgetSession
	case RequestDeliver:
		return onDeliver
	case RequestExit:
		return onExit
	case RequestTurnOutcome:
		return onTurnOutcome
	case RequestCompact:
		return onCompact
	case CompactEnded:
		return onCompactEnded
	case ResumePause:
		return onResumePause
	case MessageMarked:
		return onMessageMarked
	case SignOffMarked:
		return onSignOffMarked
	case PodSessionTaken:
		return onPodSessionTaken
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
	case RequestSuspend:
		return "suspend", true
	case RequestResume, RequestRuleResume:
		return "resume", true
	case RequestStop:
		return "stop", true
	case RequestTreeClose, RequestOperatorClose, RequestIssueClose:
		return "close", true
	case RequestSpawnRetire:
		return "retire unlaunched spawn", true
	case RequestRetry, RequestAskedRetry:
		return "retry", true
	case RequestForgetSession:
		return "forget-session", true
	case RequestDeliver:
		return "deliver", true
	case RequestExit:
		return "exit", true
	case RequestTurnOutcome:
		return "turn outcome", true
	case RequestCompact:
		return "compact", true
	case PodUpdateSignalled:
		return "ready_for_update", true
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
	processless  = []ClaimState{StateQueued, StateLaunchUncertain, StateSuspended, StateFailed, StateRetired}
	unready      = []ClaimState{StateQueued, StateLaunchUncertain, StateLaunching, StateShimConnected, StateRegistered}
	gone         = []ClaimState{StateSuspended, StateFailed, StateRetired}
	runsNothing  = append([]ClaimState{StateQueued}, gone...)
	unregistered = []ClaimState{StateQueued, StateLaunchUncertain, StateLaunching, StateShimConnected}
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

func IsBooting(state ClaimState) bool { return slices.Contains(booting, state) }

func FailedOrRetired(state ClaimState) bool { return state == StateFailed || state == StateRetired }

func Unregistered(state ClaimState) bool { return slices.Contains(unregistered, state) }

func TakesCompaction(state ClaimState) bool {
	r, ok := table[key{state, onCompact}]
	return ok && r.act != nil
}

const (
	noProcess     = "no process of this claim is running"
	noSend        = "no prompt is sent in this state"
	failedClaim   = "the claim failed; what happens to it next is not the supervisor's decision"
	retiredClaim  = "the claim is retired"
	notRegistered = "the agent has not registered"
)

var table map[key]rule

func init() { table = build(fillTable) }

func fillTable(t *builder) {
	t.row(onObservation, "judge the process; alive and ready or idle, send what is waiting; working after an unanswered ask or a turn the agent reported, ask whether the turn is over", observe,
		[]ClaimState{StateLaunching, StateFailed, StateRetired, StateWorking, StateReady, StateIdle}, live...)
	t.ignore(onObservation, noProcess, processless...)

	turnEnd := []ClaimState{StateIdle, StateWorking, StateLaunching, StateFailed}
	t.row(onHello, "the shim connected", helloed, []ClaimState{StateShimConnected}, StateLaunching)
	t.row(onHello, "the shim reconnected before ready: hand it the enrollment if it lacks one", enrolledOnly, nil, StateShimConnected, StateRegistered)
	t.row(onHello, "the shim reconnected: send what is pending", reconnected, []ClaimState{StateWorking}, prompted...)
	t.row(onHello, "the shim reconnected mid-turn: after a restart, ask whether the turn is still running",
		reconnectedMidTurn, turnEnd, StateWorking)
	t.ignore(onHello, "no launch has minted a boot token", StateQueued)
	t.ignore(onHello, "the previous launch's pane is still uncertain", StateLaunchUncertain)
	t.ignore(onHello, noProcess, gone...)

	t.row(onClosed, "the connection closed: probe the process", closed, []ClaimState{StateLaunching, StateFailed, StateRetired, StateReady, StateIdle}, live...)
	t.ignore(onClosed, noProcess, processless...)

	t.row(onAcked, "the prompt was acknowledged: wait for its turn, or, for a task a turn has already confirmed, only record the prompt (takeAck)", acked, nil, prompted...)
	t.row(onAcked, "a turn already confirmed the delivery: the prompt is still outstanding until its result (under a compaction, the plain acknowledgement)", ackedInTurn, nil, StateWorking)
	t.ignore(onAcked, noSend, unready...)
	t.ignore(onAcked, noSend, gone...)

	t.row(onRefused, "the prompt was refused (an answer, charged nothing; a turn of the agent's own records the claim working) or lost: re-queue it", refused,
		[]ClaimState{StateLaunching, StateFailed, StateSuspended, StateWorking}, StateReady, StateIdle, StateWorking)
	t.ignore(onRefused, noSend, unready...)
	t.ignore(onRefused, noSend, gone...)

	t.row(onLateRefusal, "the agent refused an acknowledged prompt (in a turn of its own, which records the claim working)", lateRefused,
		[]ClaimState{StateLaunching, StateFailed, StateSuspended, StateWorking}, StateReady, StateIdle, StateWorking)
	t.row(onLateRefusal, "a prompt was refused while no process can be prompted: the mark it set goes",
		refusedUnprompted, nil, slices.Concat(unready, gone)...)

	t.row(onTurnStart, "a turn started", turnStarted, []ClaimState{StateWorking}, prompted...)
	t.row(onTurnStart, "a turn is already in flight; the start of a turn the agent reported is decided as any start is, and a turn under a compaction is recorded for its end", turnStartedWhileBusy, nil, StateWorking)
	t.ignore(onTurnStart, "the agent is not ready, so no delivery is in flight", unready...)
	t.ignore(onTurnStart, noProcess, gone...)

	t.row(onTurnEnd, "the turn ended", turnEnded, turnEnd, StateWorking)
	t.row(onTurnEnd, "a turn the daemon never saw begin ended: send the task it holds", blindTurnEnded,
		[]ClaimState{StateReady, StateIdle, StateWorking}, prompted...)
	t.ignore(onTurnEnd, "the agent is not ready, so no turn of a delivery is in flight", unready...)
	t.ignore(onTurnEnd, noProcess, gone...)

	t.row(onProjectReleaseCleared, "the project release mark cleared: reconsider a pending send",
		projectReleaseCleared, []ClaimState{StateWorking}, prompted...)
	t.ignore(onProjectReleaseCleared, "a turn still runs", StateWorking)
	t.ignore(onProjectReleaseCleared, noSend, unready...)
	t.ignore(onProjectReleaseCleared, noSend, gone...)

	t.row(onToolStep, "the agent stepped: record the call its stream reports", toolStepped, nil, live...)
	t.ignore(onToolStep, noProcess, processless...)

	t.row(onAnswered, "the agent's model answered: keep which model it was", answered, nil, live...)
	t.ignore(onAnswered, noProcess, processless...)

	t.row(onPromptResult, "the prompt's work ended: that names the turn it ran, and ends its delivery (busy, it records the claim working)", promptResulted,
		[]ClaimState{StateLaunching, StateFailed, StateSuspended, StateWorking}, StateReady, StateIdle, StateWorking)
	t.ignore(onPromptResult, noSend, unready...)
	t.ignore(onPromptResult, noSend, gone...)

	t.row(onBootTimer, "the boot interval: probe the unregistered process", bootInterval,
		[]ClaimState{StateLaunching, StateFailed, StateRetired}, booting...)
	t.ignore(onBootTimer, "the agent registered, so its process is no longer probed each interval", StateRegistered, StateReady, StateWorking, StateIdle)
	t.ignore(onBootTimer, "no boot is being watched", processless...)

	t.row(onDeadline, "the registration deadline: the agent never registered, or never said it was ready", registrationDeadline,
		[]ClaimState{StateLaunching, StateFailed, StateSuspended, StateRetired}, StateLaunching, StateShimConnected, StateRegistered)
	t.ignore(onDeadline, "the agent is ready, so the boot watch is over", StateReady, StateWorking, StateIdle)
	t.ignore(onDeadline, "no boot is being watched", processless...)

	t.row(onTurnTimer, "an outstanding prompt started no turn", noTurn, []ClaimState{StateLaunching, StateFailed, StateSuspended, StateWorking}, prompted...)
	t.ignore(onTurnTimer, "the turn started", StateWorking)
	t.ignore(onTurnTimer, noSend, unready...)
	t.ignore(onTurnTimer, noSend, gone...)

	t.row(onPromptRetryTimer, "the wait after a provider error is over: the task goes to the same session again", promptRetryDue,
		[]ClaimState{StateWorking}, StateReady, StateIdle, StateWorking)
	t.ignore(onPromptRetryTimer, noSend, unready...)
	t.ignore(onPromptRetryTimer, noSend, gone...)

	t.row(onProbeTimer, "probe the uncertain process again", reprobe, []ClaimState{StateLaunching, StateFailed, StateRetired, StateReady, StateIdle}, live...)
	t.ignore(onProbeTimer, noProcess, processless...)

	t.row(onSuspendTimer, "the held suspension's deadline stops the turn, or its stop is tried again", suspendAtTimeout,
		[]ClaimState{StateSuspended}, StateWorking, StateIdle, StateReady, StateLaunching, StateShimConnected, StateRegistered)
	t.ignore(onSuspendTimer, "no suspension is held", StateQueued, StateLaunchUncertain, StateSuspended, StateRetired, StateFailed)

	t.row(onRelaunchTimer, "the waiting relaunch is tried again, or a suspension held meanwhile ends it", relaunchAgain,
		[]ClaimState{StateFailed, StateSuspended, StateQueued, StateRetired}, StateLaunching)
	t.ignore(onRelaunchTimer, "no relaunch is waiting", StateQueued, StateLaunchUncertain, StateShimConnected, StateRegistered,
		StateReady, StateWorking, StateIdle, StateSuspended, StateFailed, StateRetired)

	t.row(onWakeTimer, "the wake the pacing held runs its launch now, or a suspension held meanwhile ends it instead", wakeNow,
		[]ClaimState{StateLaunching, StateFailed, StateSuspended, StateRetired}, live...)
	t.ignore(onWakeTimer, "no wake is waiting: a paced wake of a claim with no process is written launching before it waits, and a suspension, a failure, a retirement and an undecided pane each leave the claim without one",
		processless...)

	t.row(onPauseTimer, "the gate held this claim's launch while the project is paused: stop the claim for the pause, or let the launch out if the pause is over", pauseStopDue,
		[]ClaimState{StateSuspended, StateLaunching, StateFailed, StateRetired}, live...)
	t.ignore(onPauseTimer, "no launch is held by the pause's gate: a claim with no process it holds is written launching, and a suspension, a failure, a retirement and an undecided pane each leave the claim without one",
		processless...)

	t.row(onPodStartTimer, "the issue pod's gate granted this claim's parked launch its start: ask the runtime for its process now", podStartDue,
		[]ClaimState{StateLaunching, StateFailed, StateSuspended}, StateLaunching)
	t.ignore(onPodStartTimer, "no launch waits at the issue pod's gate: a parked launch keeps its claim launching, and every decision that moves the claim out of launching lets that launch go with its park",
		StateQueued, StateLaunchUncertain, StateShimConnected, StateRegistered, StateReady, StateWorking, StateIdle,
		StateSuspended, StateFailed, StateRetired)

	t.ignore(onRereadTimer, "no read of the claim is owed: a read after a refused claim write that landed built the machine again over the row, which leaves this timer disarmed",
		slices.Concat(live, processless)...)

	t.ignore(onWindowEndTimer, "the window's end is decided by the repair at the head of its decision, which makes the claim write the window held, and by nothing else",
		slices.Concat(live, processless)...)

	t.row(onRestoredResultTimer, "no result came within the bound for a task whose confirmation is in doubt: ask the agent about a prompt still outstanding, or take the task back to go out again", restoredResultDue,
		[]ClaimState{StateLaunching, StateFailed, StateSuspended, StateWorking}, prompted...)
	t.ignore(onRestoredResultTimer, "the claim is in a turn or a compaction: a turn that starts counts the bound again from its own end (startTurn), and the end of a compaction arms it again, due at once where it has passed (armRestoredResult)",
		StateWorking)
	t.ignore(onRestoredResultTimer, "the bound is armed only over a ready or idle claim, and nothing takes such a claim to one of these states without letting its process go, which disarms every timer (letGo)",
		unready...)
	t.ignore(onRestoredResultTimer, "the claim's process was let go, which disarmed the bound with every timer (letGo)", gone...)

	t.row(onStalePlugin, "the process speaks another plugin contract: relaunch it onto the current one", refreshStalePlugin,
		[]ClaimState{StateLaunching, StateFailed}, StateRegistered, StateReady, StateWorking, StateIdle)
	t.ignore(onStalePlugin, "a claim still launching is left to its registration, which decides it the moment it arrives",
		StateQueued, StateLaunchUncertain, StateLaunching, StateShimConnected, StateSuspended, StateFailed, StateRetired)

	t.row(onRecordedDeath, "the record says the process's end is decided: raise again the relaunch the end raised", relaunchRecordedDeath,
		[]ClaimState{StateLaunching, StateFailed, StateRetired}, live...)
	t.ignore(onRecordedDeath, "no process is recorded, so no death of one is", processless...)

	t.row(onStallBackstop, "the agent stopped stepping mid-turn: end the turn, keep the task owed, and bring the session back", backstopStall,
		[]ClaimState{StateLaunching, StateFailed, StateSuspended}, StateWorking)
	t.ignore(onStallBackstop, "the claim is in no turn, so its record names no turn to end",
		StateQueued, StateLaunchUncertain, StateLaunching, StateShimConnected, StateRegistered, StateReady, StateIdle)
	t.ignore(onStallBackstop, noProcess, gone...)

	t.row(onReviewHead, "the reviewer's process reads another head than its record's: start it again at the record's head", relaunchAtReviewHead,
		[]ClaimState{StateLaunching, StateFailed, StateSuspended}, prompted...)
	t.ignore(onReviewHead, "the claim is in a turn; the end of that turn asks again", StateWorking)
	t.ignore(onReviewHead, "a launch is under way or none is made, and the launch that starts its process reads the record's head itself", unready...)
	t.ignore(onReviewHead, noProcess, gone...)

	t.row(onTurnPastBound, "the turn stayed open past its bound: end the launch, keep the task owed, and bring the session back", turnPastBound,
		[]ClaimState{StateLaunching, StateFailed, StateSuspended}, StateWorking)
	t.ignore(onTurnPastBound, "the claim is in no turn, so no turn of it is open past the bound",
		StateQueued, StateLaunchUncertain, StateLaunching, StateShimConnected, StateRegistered, StateReady, StateIdle)
	t.ignore(onTurnPastBound, noProcess, gone...)

	inRound := []ClaimState{StateQueued, StateLaunchUncertain, StateLaunching, StateShimConnected,
		StateRegistered, StateReady, StateWorking, StateIdle, StateSuspended}
	t.row(onPodUpdateOpen, "record the update round, and send the task the old round's answer held; the sweep publishes the round's ask", openPodUpdate,
		[]ClaimState{StateWorking}, inRound...)
	t.ignore(onPodUpdateOpen, "the claim failed; what happens to it next is not the supervisor's decision, and no process of it would read the ask", StateFailed)
	t.ignore(onPodUpdateOpen, "the claim is retired; nothing of it runs on the pod being replaced", StateRetired)

	t.row(onPodUpdateEnded, "the update round is over: clear it, and relaunch the process or release the task it held", endPodUpdate,
		[]ClaimState{StateLaunching, StateFailed, StateSuspended, StateWorking}, append(slices.Clone(inRound), StateFailed)...)
	t.ignore(onPodUpdateEnded, "the claim is retired; its update round ended with it", StateRetired)
	t.row(onRoundHoldReleased, "the update round's replacement took nothing: release its hold, retire a task whose turn ended under it, and send the task that waits", roundHoldReleased,
		[]ClaimState{StateLaunching, StateFailed, StateSuspended, StateWorking}, slices.Concat(live, processless)...)

	answering := []ClaimState{StateRegistered, StateReady, StateWorking, StateIdle, StateSuspended}
	t.row(onPodUpdateSignalled, "the worker signalled that its work is pushed and its process may be replaced", podUpdateSignalled,
		nil, answering...)
	t.ignore(onPodUpdateSignalled, "a claim with no registered agent cannot have signalled", unregistered...)
	t.ignore(onPodUpdateSignalled, "the claim failed; the process that would have signalled is gone", StateFailed)
	t.ignore(onPodUpdateSignalled, "the claim is retired; its update round ended with it", StateRetired)

	t.row(onSpawn, "launch", spawn, []ClaimState{StateLaunching, StateFailed, StateSuspended}, StateQueued)
	t.ignore(onSpawn, "the previous launch's pane is still uncertain", StateLaunchUncertain)
	t.ignore(onSpawn, "the claim is already launched", live...)
	t.ignore(onSpawn, "a suspended claim is resumed, not spawned", StateSuspended)
	t.ignore(onSpawn, failedClaim, StateFailed)
	t.ignore(onSpawn, retiredClaim, StateRetired)

	t.row(onRegister, "the agent registered", register, []ClaimState{StateRegistered, StateLaunching, StateFailed}, booting...)
	t.row(onRegister, "the recorded session registered again", reregister, []ClaimState{StateLaunching, StateFailed, StateWorking},
		StateRegistered, StateReady, StateWorking, StateIdle)
	t.ignore(onRegister, "no launch has minted a boot token", StateQueued)
	t.ignore(onRegister, "the previous launch's pane is still uncertain", StateLaunchUncertain)
	t.ignore(onRegister, "the claim is suspended and its process stopped", StateSuspended)
	t.ignore(onRegister, failedClaim, StateFailed)
	t.ignore(onRegister, retiredClaim, StateRetired)

	t.row(onReady, "the agent is ready", ready, []ClaimState{StateReady, StateWorking, StateSuspended}, StateRegistered)
	t.row(onReady, "the agent said ready again", reready, []ClaimState{StateWorking}, StateReady, StateIdle, StateWorking)
	t.ignore(onReady, notRegistered, booting...)
	t.ignore(onReady, "no launch has minted a boot token", StateQueued)
	t.ignore(onReady, "the previous launch's pane is still uncertain", StateLaunchUncertain)
	t.ignore(onReady, "the claim is suspended and its process stopped", StateSuspended)
	t.ignore(onReady, failedClaim, StateFailed)
	t.ignore(onReady, retiredClaim, StateRetired)

	t.row(onSuspend, "suspend: stop the process, keep the session", suspend, []ClaimState{StateSuspended},
		StateRegistered, StateReady, StateIdle)
	t.row(onSuspend, "a suspension of a claim in a turn is held for that turn's end, since stopping the agent now would cut its turn off, unless no process stands behind the claim: that one is suspended here",
		holdSuspension, []ClaimState{StateSuspended}, StateWorking)
	t.row(onSuspend, "a suspension of a launch stops the start, and is otherwise held until the agent is ready, unless its paced wake, or its wait out of the hour of its failed launches, waits over no process: that one is suspended here", holdSuspendUntilReady,
		[]ClaimState{StateSuspended}, StateLaunching, StateShimConnected)
	t.row(onSuspend, "already suspended: an operator's suspend takes the suspension over", suspendedAgain, nil, StateSuspended)
	t.ignore(onSuspend, notRegistered,
		StateQueued, StateLaunchUncertain)
	t.ignore(onSuspend, failedClaim, StateFailed)
	t.ignore(onSuspend, retiredClaim, StateRetired)

	t.row(onResume, "resume the same session", resume, []ClaimState{StateLaunching, StateFailed}, StateSuspended)
	t.ignore(onResume, "the claim is not suspended", live...)
	t.ignore(onResume, "an agent whose claim is queued is spawned, not resumed", StateQueued)
	t.ignore(onResume, "the previous launch's pane is still uncertain", StateLaunchUncertain)
	t.ignore(onResume, failedClaim, StateFailed)
	t.ignore(onResume, retiredClaim, StateRetired)

	t.row(onRuleResume, "resume by rule, unless a suspension that holds is over it: the same session, or a new one for a step's agent whose session the claim does not hold", resumeByRule,
		[]ClaimState{StateLaunching, StateFailed}, StateSuspended)
	t.row(onRuleResume, "the claim runs: nothing to resume", nothingToDo, nil, live...)
	t.row(onRuleResume, "a queued claim is spawned by its start, not resumed", nothingToDo, nil, StateQueued)
	t.row(onRuleResume, "the previous launch's pane is still uncertain: the boot's reconciliation decides it", nothingToDo, nil, StateLaunchUncertain)
	t.row(onRuleResume, "a failed claim spent its launch budget or was refused in a way no try changes: only the workflow's retry relaunches it", nothingToDo, nil, StateFailed)
	t.row(onRuleResume, "the claim is retired", nothingToDo, nil, StateRetired)

	stoppable := []ClaimState{StateQueued, StateLaunchUncertain, StateLaunching, StateShimConnected, StateRegistered,
		StateReady, StateWorking, StateIdle, StateSuspended, StateFailed}
	t.row(onStop, "release the claim and retire it; the tree's root only at the tree's close", stop, []ClaimState{StateRetired}, stoppable...)
	t.row(onStop, "already retired: mark the retirement a stop where none marked it", stopRetired, []ClaimState{StateRetired}, StateRetired)

	t.row(onTreeClose, "the workflow's close of the tree: release the claim and retire it", treeClose, []ClaimState{StateRetired}, stoppable...)
	t.row(onTreeClose, "already retired", nothingToDo, nil, StateRetired)

	t.row(onSpawnRetire, "release and retire the claim the operator's spawn stored but did not launch", spawnRetire, []ClaimState{StateRetired}, StateQueued)
	t.ignore(onSpawnRetire, "only a queued claim without a locator can be retired by its spawn",
		StateLaunchUncertain, StateLaunching, StateShimConnected, StateRegistered, StateReady,
		StateWorking, StateIdle, StateSuspended, StateFailed, StateRetired)

	t.row(onIssueClose, "the workflow's close of the issue as done: release the claim and retire it, its session kept for a reopen", issueClose,
		[]ClaimState{StateRetired}, stoppable...)
	t.row(onIssueClose, "already retired, with its session kept for a reopen", nothingToDo, nil, StateRetired)

	t.row(onOperatorClose, "the operator's close of the tree, if no workflow issue backs it", operatorClose, []ClaimState{StateRetired}, stoppable...)
	t.row(onOperatorClose, "the tree is already closed", operatorCloseRetired, nil, StateRetired)

	t.row(onRetry, "retry: fresh budgets, and the same session relaunched unless the retry asked for a new one, is for a step's agent whose session the claim does not hold, or no store holds it", retry, []ClaimState{StateLaunching, StateFailed, StateSuspended}, StateFailed, StateRetired)
	t.ignore(onRetry, "an agent whose claim is queued is spawned, not retried", StateQueued)
	t.ignore(onRetry, "the previous launch's pane is still uncertain", StateLaunchUncertain)
	t.ignore(onRetry, "the claim has not failed", live...)
	t.ignore(onRetry, "a suspended agent is resumed, not retried", StateSuspended)

	t.row(onAskedRetry, "the retry the operator or the controller asks of an architect or a phase worker, failed or stopped: fresh budgets, and the same session relaunched unless the retry asked for a new one or no store holds it", askedRetry,
		[]ClaimState{StateLaunching, StateFailed}, StateFailed, StateRetired)
	t.ignore(onAskedRetry, "an agent whose claim is queued is spawned, not retried", StateQueued)
	t.ignore(onAskedRetry, "the previous launch's pane is still uncertain", StateLaunchUncertain)
	t.ignore(onAskedRetry, "the claim has not failed", live...)
	t.ignore(onAskedRetry, "a suspended agent is resumed, not retried", StateSuspended)

	t.row(onForgetSession, "drop the session so the next launch is fresh", forgetSession, nil,
		StateQueued, StateSuspended, StateFailed, StateRetired)
	t.ignore(onForgetSession, "the claim has a live process or launch", StateLaunchUncertain, StateLaunching,
		StateShimConnected, StateRegistered, StateReady, StateWorking, StateIdle)

	t.row(onDeliver, "queue the task; it goes when the claim is next ready or idle", deliverLater, nil,
		StateQueued, StateLaunching, StateShimConnected, StateRegistered, StateWorking)
	t.ignore(onDeliver, "the previous launch's pane is still uncertain", StateLaunchUncertain)
	t.row(onDeliver, "queue the task and send it", deliverNow, []ClaimState{StateWorking}, prompted...)
	t.row(onDeliver, "queue the task and resume the claim for it", deliverResuming,
		[]ClaimState{StateLaunching, StateFailed}, StateSuspended)
	t.ignore(onDeliver, failedClaim, StateFailed)
	t.ignore(onDeliver, retiredClaim, StateRetired)

	t.row(onExit, "the agent reported its exit: release a worker's claim, suspend the tree's root", exit,
		[]ClaimState{StateRetired, StateSuspended}, StateRegistered, StateReady, StateWorking, StateIdle)
	t.row(onExit, "the exit of a process the daemon already ended", nothingToDo, nil, gone...)
	t.ignore(onExit, notRegistered, StateQueued, StateLaunchUncertain, StateLaunching, StateShimConnected)

	t.row(onTurnOutcome, "record the turn's outcome, and judge a turn that ran no prompt of the daemon's from it: a refusal that cannot clear fails the claim",
		turnOutcome, []ClaimState{StateFailed}, live...)
	t.ignore(onTurnOutcome, "no launch has minted a boot token", StateQueued)
	t.ignore(onTurnOutcome, "the previous launch's pane is still uncertain", StateLaunchUncertain)
	t.ignore(onTurnOutcome, "the claim is suspended and its process stopped", StateSuspended)
	t.ignore(onTurnOutcome, failedClaim, StateFailed)
	t.ignore(onTurnOutcome, retiredClaim, StateRetired)

	t.row(onCompact, "take the claim for a compaction of its session", compactStart, []ClaimState{StateWorking}, prompted...)
	t.ignore(onCompact, "the claim is busy: a turn is running, or its session is already being compacted", StateWorking)
	t.ignore(onCompact, "the agent is not ready, so it has no session to compact", unready...)
	t.ignore(onCompact, "no process of this claim is running, so it has no session to compact", gone...)

	t.row(onCompactEnded, "the compaction is over: reset the run of provider errors it cleared, and send the owed task", compactEnded,
		[]ClaimState{StateReady, StateIdle, StateWorking, StateLaunching, StateFailed}, StateWorking)
	t.ignore(onCompactEnded, "the claim is not in a compaction: the process it ran on was let go first", prompted...)
	t.ignore(onCompactEnded, "the agent is not ready, so the compaction's process is gone", unready...)
	t.ignore(onCompactEnded, "no process of this claim is running, so the compaction's own is gone", gone...)

	t.row(onResumePause, "the project's pause is over: drop that pause's held suspension, let out the launch its gate held, and send the task that waits", resumePause,
		[]ClaimState{StateLaunching, StateFailed, StateSuspended, StateWorking, StateRetired}, slices.Concat(live, processless)...)

	t.row(onMessageMarked, "a wake for a waiting message marks the claim: its paced wake goes to the message queue", messageMarked,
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
	for _, state := range states {
		b.put(key{state, kind}, rule{name: name, to: to, act: act})
	}
}

func (b *builder) ignore(kind eventKind, reason string, states ...ClaimState) {
	for _, state := range states {
		b.put(key{state, kind}, rule{ignore: reason})
	}
}

func observe(m *Machine, ctx context.Context, ev Event) error {
	return m.judge(ctx, ev.(RuntimeObservation).Observation, func(ctx context.Context) error {
		if err := m.ensureEnrolled(ctx); err != nil {
			return err
		}
		m.tellAnsweredFailures(ctx)
		if m.claim.State == StateWorking {
			return m.askTurnOver(ctx, ev)
		}
		return m.sendPending(ctx)
	}, TimerProbe, m.deps.Timeouts.Probe)
}

func helloed(m *Machine, ctx context.Context, _ Event) error {
	m.claim.State = StateShimConnected
	m.armRegistration()
	if err := m.persist(ctx); err != nil {
		return err
	}
	return m.ensureEnrolled(ctx)
}

func enrolledOnly(m *Machine, ctx context.Context, _ Event) error { return m.ensureEnrolled(ctx) }

func reconnected(m *Machine, ctx context.Context, _ Event) error {
	if m.send != nil {
		m.helloDuringSend = true
	}
	if err := m.ensureEnrolled(ctx); err != nil {
		return err
	}
	return m.sendPending(ctx)
}

func reconnectedMidTurn(m *Machine, ctx context.Context, ev Event) error {
	if err := m.ensureEnrolled(ctx); err != nil {
		return err
	}
	if !m.askFirst {
		return nil
	}
	return m.askTurnOver(ctx, ev)
}

const unansweredAsksWarn = 3

func (m *Machine) askTurnOver(ctx context.Context, ev Event) error {
	reconcile := !m.askFirst && !m.busyTurn
	if reconcile {
		p := m.claim.Pending
		if p == nil || p.Phase == "" || !p.ConfirmedAt.IsZero() || !p.DeliveredAt.IsZero() ||
			m.compacting != nil || m.awaitsResult() {
			return nil
		}
		if _, open := m.claim.OpenTurn(); !m.turnStartRead && !open {
			return nil
		}
	}
	conn, ok := m.deps.Conns.Conn(m.claim.Token)
	if !ok {
		return nil
	}
	streaming, answered := m.streaming(ctx, conn)
	if !answered {
		if m.askFirst || m.busyTurn {
			m.unansweredAsks++
			level := slog.LevelInfo
			if m.unansweredAsks >= unansweredAsksWarn {
				level = slog.LevelWarn
			}
			unanswered := "supervise: the agent did not say whether the turn an earlier daemon saw start is over; the claim stays working and the next sweep asks again"
			if m.busyTurn {
				unanswered = "supervise: the agent did not say whether the turn it reported is over; the claim stays working and the next sweep asks again"
			}
			m.log.Log(ctx, level, unanswered, "unanswered", m.unansweredAsks)
		}
		return nil
	}
	m.unansweredAsks = 0
	if streaming {
		m.askFirst = false
		return nil
	}
	if reconcile {
		p := m.claim.Pending
		m.log.Info("supervise: the agent is in no prompt; a turn that held an unread phase task is over",
			"delivery", p.ID, "phase", string(p.Phase))
	} else {
		over := "supervise: the turn an earlier daemon saw start is over"
		if m.busyTurn {
			over = "supervise: the agent is in no prompt; the turn it reported is over"
		}
		if m.awaitsResult() {
			m.log.Info(over, "outstanding", m.outstanding)
		} else {
			m.log.Info(over)
		}
	}
	m.forgetOutstanding()
	return turnEnded(m, ctx, ev)
}

func closed(m *Machine, ctx context.Context, _ Event) error {
	return m.probe(ctx, nothing, TimerProbe, m.deps.Timeouts.Probe)
}

func reprobe(m *Machine, ctx context.Context, _ Event) error {
	return m.probe(ctx, nothing, TimerProbe, m.deps.Timeouts.Probe)
}

func acked(m *Machine, ctx context.Context, ev Event) (err error) {
	defer m.readRefusedEarly(ctx, m.takeRefusedEarly(ev.(PromptAcked).SendID), &err)
	again := m.waitedOutOf(m.claim.Pending.ID) && m.acknowledgedPrompt()
	p := m.takeAck(ev)
	if !p.ConfirmedAt.IsZero() {
		_, err := m.recordSessionAgent(ctx, p)
		return err
	}
	if again {
		if conn, ok := m.deps.Conns.Conn(m.claim.Token); ok {
			if streaming, _ := m.streaming(ctx, conn); streaming {
				return m.recordAgentTurn(ctx, waitedOutTurnLog)
			}
		}
	}
	m.markRead(p)
	m.copyTurnNews(p)
	if !m.processGone {
		m.arm(TimerTurn, m.deps.Timeouts.RPC, p.ID)
	}
	if recorded, err := m.recordSessionAgent(ctx, p); recorded || err != nil {
		return err
	}
	return m.putPending(ctx)
}

func (m *Machine) recordSessionAgent(ctx context.Context, p *Delivery) (recorded bool, err error) {
	if !m.recordSessionAgentMemory(p) {
		return false, nil
	}
	return true, m.saved(m.claimWriteFailed(m.pendingWriteMethod(), m.putClaimAndPending(ctx)))
}

func (m *Machine) recordSessionAgentMemory(p *Delivery) bool {
	if m.claim.SessionAgent != "" || p.Agent == "" {
		return false
	}
	m.claim.SessionAgent = p.Agent
	return true
}

func (m *Machine) takeAck(ev Event) *Delivery {
	m.helloDuringSend, m.heldSend, m.unansweredPrompt = false, "", unansweredSend{}
	p := m.claim.Pending
	m.awaitResult(p.ID)
	if a, ok := ev.(PromptAcked); ok {
		m.notePrompt(p.ID, a.SendID, true)
	}
	return p
}

func ackedInTurn(m *Machine, ctx context.Context, ev Event) (err error) {
	defer m.readRefusedEarly(ctx, m.takeRefusedEarly(ev.(PromptAcked).SendID), &err)
	if m.compacting != nil && m.claim.Pending.ConfirmedAt.IsZero() {
		return acked(m, ctx, ev)
	}
	p := m.takeAck(ev)
	_, err = m.recordSessionAgent(ctx, p)
	return err
}

func refused(m *Machine, ctx context.Context, ev Event) (err error) {
	r := ev.(PromptRefused)
	defer m.readRefusedEarly(ctx, m.takeRefusedEarly(r.SendID), &err)
	held := m.heldSend == r.DeliveryID && errors.Is(r.Err, runtime.ErrPromptUnanswered)
	m.heldSend = ""
	if held {
		m.keepHeldPrompt(r)
		return nil
	}
	resend := m.helloDuringSend
	m.helloDuringSend = false
	p := m.claim.Pending
	unanswered := p.ID == r.DeliveryID && errors.Is(r.Err, runtime.ErrPromptUnanswered)
	earlier := p.ID == r.DeliveryID && !unanswered && m.unansweredPrompt.delivery == p.ID &&
		!agentAnswered(sendOutcome(r.Err))
	kept := (unanswered || earlier) && !p.ConfirmedAt.IsZero() && !m.awaitsResult()
	if unanswered {
		m.unansweredPrompt = unansweredSend{delivery: r.DeliveryID, request: r.SendID}
	}
	untold, cleared, handshakeMoved := false, false, false
	switch {
	case kept:
		m.doubtConfirmation(p.ID, doubtEventUnanswered)
	case !m.awaitsResult():
		cleared, handshakeMoved = m.takeBackConfirmation(p)
		untold = m.untellBy(p.ID)
		m.disownTurn()
	}
	outcome := m.agentRefusalOutcome(ctx, sendOutcome(r.Err))
	if agentAnswered(outcome) {
		if m.unansweredPrompt.delivery == r.DeliveryID {
			m.unansweredPrompt = unansweredSend{}
		}
	}
	level, msg := slog.LevelWarn, "supervise: the agent refused the prompt"
	args := []any{"delivery", r.DeliveryID}
	switch outcome {
	case runtime.OutcomeAgentBusy:
		msg = "supervise: the agent refused the prompt; it is in a turn of its own, whose end sends the task again"
		if m.awaitsResult() {
			level, msg = slog.LevelInfo, "supervise: the agent refused the prompt; it is busy with the turn of an earlier prompt of this task, whose result settles the task"
			args = append(args, "outstanding", m.outstanding)
		}
	case runtime.OutcomeWorkerEventUnavailable:
		level, msg = m.storeFailureLine(r.Err, level, laneUnavailable)
	case runtime.OutcomeTransportLost:
		msg = "supervise: the prompt was lost to the transport; the delivery waits"
	default:
		args = append(args, "outcome", string(outcome))
	}
	p.failedSend(m.deps.Clock.Now(), m.logFarSideError(ctx, level, msg, r.Err, args...))
	var written error
	if untold || handshakeMoved {
		written = m.saved(m.writeFailed(m.pendingWriteMethod(), m.putClaimAndPending(ctx)))
	} else {
		written = m.putPending(ctx)
	}
	if written != nil {
		m.carryTakeBack(cleared)
		m.log.Warn("supervise: the failed send was not recorded on the delivery; settle writes it again",
			"delivery", r.DeliveryID, "error", written)
	}
	if !agentAnswered(outcome) {
		if resend {
			return m.sendPending(ctx)
		}
		return nil
	}
	a, repeat := m.answerOf(r.DeliveryID, r.SendID)
	a.failed = outcome != runtime.OutcomeAgentBusy
	var turn error
	if !a.failed {
		turn = m.recordBusyTurn(ctx)
	}
	if repeat {
		return turn
	}
	return errors.Join(turn, m.settleAnswer(ctx, a))
}

var laneUnavailable = storeFailureLines{
	failed:  "supervise: the daemon's store could not record the prompt on the worker lane; the prompt was never sent and the delivery waits",
	stopped: "supervise: the daemon's stop cut short the record of the prompt on the worker lane; the prompt was never sent and the delivery waits",
}

func refusedElsewhere(m *Machine, ctx context.Context, r StreamLateRefusal, a taskAnswer, outcome runtime.Outcome) (bool, error) {
	held := m.refusesHeldSend(r)
	late := a
	late.why = "refused: " + r.Error
	switch {
	case !held && r.Unanswered:
		return true, m.unansweredRefused(ctx, r, a)
	case !held && m.answersAnotherSend(r):
		m.log.Info("supervise: a late refusal names another send of the task than the one acknowledged last; that send's mark and wait stand",
			"delivery", r.DeliveryID, "send", r.SendID, "outcome", string(r.Outcome), "error", r.Error)
		if m.waitedOut.request == r.SendID {
			m.waitedOut = waitedOut{}
		}
		return true, m.settleAnswer(ctx, late)
	case m.takesBackConfirmed(r):
		m.log.Warn("supervise: a replayed refusal names the prompt a foreign turn confirmed; the task goes back unread",
			"delivery", r.DeliveryID, "outcome", string(r.Outcome), "error", r.Error)
		m.answered(r.DeliveryID)
		err := m.takeBackPending(ctx, taskUnread)
		m.disownTurn()
		return true, errors.Join(err, m.settleAnswer(ctx, late))
	case !held && m.waitedOutOf(r.DeliveryID):
		return true, m.waitedOutAnswer(ctx, a, taskUnread, outcome, "refused: "+r.Error)
	case !held && m.answersAnEarlierSend(r):
		return true, m.earlierSendRefused(ctx, r, late)
	}
	return false, nil
}

func (m *Machine) earlierSendRefused(ctx context.Context, r StreamLateRefusal, a taskAnswer) error {
	p := m.claim.Pending
	if a.failed && m.answersOutstanding(a) {
		m.log.Warn("supervise: a replayed refusal answers the acknowledged prompt whose turn the daemon waits for; it is an answer, and the task waits for the next send",
			"delivery", r.DeliveryID, "send", r.SendID, "outcome", string(r.Outcome), "error", r.Error)
		m.answered(r.DeliveryID)
		a.why = ""
		return m.promptAnswered(ctx, taskUnread, r.Error, a)
	}
	if _, awaiting := m.timers[TimerTurn]; awaiting && r.DeliveryID == p.ID && !a.failed {
		m.answeredBusy = p.ID
	}
	m.log.Warn("supervise: a refused prompt had marked the task as read; the mark is cleared",
		"delivery", r.DeliveryID, "unawaited", r.unawaited(), "outcome", string(r.Outcome), "error", r.Error)
	return errors.Join(m.markUnread(ctx), m.settleAnswer(ctx, a))
}

func (m *Machine) unansweredRefused(ctx context.Context, r StreamLateRefusal, a taskAnswer) error {
	mark := m.unansweredPrompt
	if mark.delivery == r.DeliveryID {
		if r.SendID != "" && mark.request != "" && r.SendID != mark.request {
			return m.settleAnswer(ctx, a)
		}
		m.unansweredPrompt = unansweredSend{}
	}
	p := m.claim.Pending
	doubted := p != nil && p.ID == r.DeliveryID && m.send == nil && !m.awaitsResult() &&
		m.restoredDoubtStands() && m.restoredDoubt.event == doubtEventUnanswered
	if !doubted {
		m.log.Info("supervise: the agent refused a prompt after its send's wait ran out; no turn is taken for it",
			"delivery", r.DeliveryID, "send", r.SendID, "outcome", string(r.Outcome), "error", r.Error)
		return m.settleAnswer(ctx, a)
	}
	m.log.Warn("supervise: the agent refused a prompt after its send's wait ran out; the turn taken for it was not its own, and the task goes back unread",
		"delivery", r.DeliveryID, "send", r.SendID, "outcome", string(r.Outcome), "error", r.Error)
	m.answered(r.DeliveryID)
	err := m.takeBackPending(ctx, taskUnread)
	m.disownTurn()
	return errors.Join(err, m.settleAnswer(ctx, a))
}

func (m *Machine) takesBackConfirmed(r StreamLateRefusal) bool {
	p := m.claim.Pending
	return r.Replayed && p != nil && r.DeliveryID == p.ID && !p.ConfirmedAt.IsZero() &&
		m.send == nil && m.sentThrough < r.ConnSequence
}

func (m *Machine) answersAnEarlierSend(r StreamLateRefusal) bool {
	return r.unawaited() || r.ConnSequence != 0 && r.ConnSequence < m.sentThrough
}

type sentPrompts struct {
	delivery string
	read     map[string]bool
	acked    string
}

func (m *Machine) notePrompt(delivery, request string, acked bool) {
	if request == "" || pendingID(m.claim.Pending) != delivery {
		return
	}
	if m.prompts.delivery != delivery {
		m.prompts = sentPrompts{delivery: delivery, read: map[string]bool{}}
	}
	m.prompts.read[request] = true
	if acked {
		m.prompts.acked = request
	}
}

func (m *Machine) readSend(r StreamLateRefusal) bool {
	return r.SendID != "" && m.prompts.delivery == r.DeliveryID && m.prompts.read[r.SendID]
}

func (m *Machine) answersAnotherSend(r StreamLateRefusal) bool {
	p := m.prompts
	if r.SendID == "" || p.delivery != r.DeliveryID || p.acked == "" || r.SendID == p.acked {
		return false
	}
	return p.read[r.SendID] || m.send == nil
}

func restoredPrompts(p *Delivery) sentPrompts {
	if p == nil || p.MarkedBy == "" || p.MarkedBy == p.ID {
		return sentPrompts{}
	}
	return sentPrompts{delivery: p.ID, read: map[string]bool{p.MarkedBy: true}, acked: p.MarkedBy}
}

func refusedUnprompted(m *Machine, ctx context.Context, ev Event) error {
	r := ev.(StreamLateRefusal)
	a, repeat := m.answerOf(r.DeliveryID, r.SendID)
	if repeat {
		return nil
	}
	outcome := m.agentRefusalOutcome(ctx, r.Outcome)
	a.failed = outcome != runtime.OutcomeAgentBusy
	if done, err := refusedElsewhere(m, ctx, r, a, outcome); done {
		return err
	}
	m.log.Warn("supervise: a prompt was refused while no process can be prompted; the task goes back unread",
		"delivery", r.DeliveryID, "state", string(m.claim.State), "outcome", string(r.Outcome), "error", r.Error)
	m.answered(r.DeliveryID)
	a.why = "refused: " + r.Error
	return errors.Join(m.takeBackPending(ctx, taskUnread), m.settleAnswer(ctx, a))
}

func lateRefused(m *Machine, ctx context.Context, ev Event) error {
	r := ev.(StreamLateRefusal)
	a, repeat := m.answerOf(r.DeliveryID, r.SendID)
	if repeat {
		return nil
	}
	outcome := m.agentRefusalOutcome(ctx, r.Outcome)
	a.failed = outcome != runtime.OutcomeAgentBusy
	m.noteSendAnswered(a, m.answersAnEarlierSend(r) || m.readSend(r))
	if done, err := refusedElsewhere(m, ctx, r, a, outcome); done {
		return err
	}
	m.answered(r.DeliveryID)
	if a.failed {
		m.log.Warn("supervise: the agent refused an acknowledged prompt and is in no turn; the task waits for the next send",
			"delivery", r.DeliveryID, "outcome", string(outcome), "error", r.Error)
		return m.promptAnswered(ctx, taskUnread, r.Error, a)
	}
	m.log.Warn("supervise: the agent refused an acknowledged prompt; it is in a turn of its own",
		"delivery", r.DeliveryID, "error", r.Error)
	return m.promptAnsweredBusy(ctx, a)
}

func (m *Machine) recordBusyTurn(ctx context.Context) error {
	return m.recordAgentTurn(ctx, "supervise: the agent's busy answer records the claim working; its task waits for the end of the turn the agent is in")
}

func (m *Machine) recordAgentTurn(ctx context.Context, line string) error {
	if state := m.claim.State; state != StateReady && state != StateIdle {
		return nil
	}
	m.claim.State = StateWorking
	m.busyTurn = true
	m.log.Info(line, "delivery", pendingID(m.claim.Pending), "outstanding", m.outstanding)
	m.startTurn("")
	if err := m.durableWrite(ctx, StateWorking, m.persist); err != nil {
		return err
	}
	return m.putStep(ctx, StepRecord{TurnStartedAt: m.deps.Clock.Now()})
}

func turnStarted(m *Machine, ctx context.Context, ev Event) error {
	m.lostCompaction = nil
	m.claim.State = StateWorking
	return m.beginTurn(ctx, ev.(StreamTurnStart), m.startTurn)
}

func (m *Machine) beginTurn(ctx context.Context, start StreamTurnStart, dateStart func(delivery string)) error {
	m.claim.Budgets.PromptFailures, m.claim.Budgets.PromptRetires = 0, 0
	p := m.claim.Pending
	m.askRetired = nil
	news, basis := m.turnAnswers(ctx)
	if basis == turnByAsk && start.DeliveryID == "" && !m.asked.carried {
		basis = turnNone
	} else {
		m.asked = askedTask{}
	}
	own := p != nil && p.ConfirmedAt.IsZero() && (start.DeliveryID == p.ID || (start.DeliveryID == "" && basis != turnNone))
	persist, task := m.persist, ""
	if own {
		confirm := m.confirmCarrying
		switch {
		case basis == turnByAsk:
			m.forgetOutstanding()
			m.askConfirmed = p.ID
		case start.DeliveryID == "" && basis == turnByQuestion:
			confirm = m.confirmByQuestion
		case start.DeliveryID == "" && basis == turnByUnansweredPrompt:
			confirm = func(ctx context.Context, news []byte) error {
				return m.confirmInDoubt(ctx, news, doubtEventUnanswered)
			}
		}
		if basis != turnBySend {
			m.unansweredPrompt = unansweredSend{}
		}
		persist, task = func(ctx context.Context) error { return confirm(ctx, news) }, p.ID
	}
	dateStart(task)
	err := m.durableWrite(ctx, StateWorking, persist)
	if err != nil {
		return err
	}
	return m.putStep(ctx, StepRecord{TurnStartedAt: m.deps.Clock.Now()})
}

func toolStepped(m *Machine, ctx context.Context, ev Event) error {
	s := ev.(StreamToolStep)
	now := m.deps.Clock.Now()
	step := StepRecord{At: now}
	if m.staleStep(s) {
		step.At = time.Time{}
	}
	switch {
	case s.CallID == "":
	case s.End:
		open, held := m.takeOpenCall(s.CallID)
		if !held {
			m.log.Info("supervise: a tool call ended whose start this daemon never read; its arguments are unmeasured",
				"tool", s.Tool, "call", s.CallID)
		}
		step.Tool, step.CallID = s.Tool, s.CallID
		step.ArgsBytes, step.ArgsHash, step.StartedAt = open.argsBytes, open.argsHash, open.startedAt
		step.EndedAt = now
	default:
		open := openCall{argsBytes: s.ArgsBytes, argsHash: s.ArgsHash, startedAt: now}
		m.holdOpenCall(s.CallID, open)
		step.Tool, step.CallID = s.Tool, s.CallID
		step.ArgsBytes, step.ArgsHash, step.StartedAt = open.argsBytes, open.argsHash, open.startedAt
	}
	return m.putStep(ctx, step)
}

func (m *Machine) staleStep(s StreamToolStep) bool {
	conn, connected := m.deps.Conns.Conn(m.claim.Token)
	return !connected || s.ConnSequence < conn.Sequence()
}

func turnStartedWhileBusy(m *Machine, ctx context.Context, ev Event) error {
	m.lostCompaction = nil
	if m.busyTurn {
		m.busyTurn = false
		return m.beginTurn(ctx, ev.(StreamTurnStart), m.busyTurnBegun)
	}
	if _, open := m.claim.OpenTurn(); m.compacting == nil && open {
		if m.turnStartRead && ev.(StreamTurnStart).DeliveryID == "" {
			m.logRunInOpenTurn()
		}
		m.turnStartRead = true
		return nil
	}
	if m.compacting != nil {
		if m.compacting.inTurn && m.turnStartRead && ev.(StreamTurnStart).DeliveryID == "" {
			m.logTurn(turnEndedLine, m.turnsDelivery, "endRead", false)
		}
		m.compacting.inTurn, m.compacting.back = true, StateIdle
	} else {
		m.askFirst = false
	}
	m.log.Info("supervise: a turn started while this claim works for a compaction; the claim is left working for it",
		"generation", m.claim.Generation, "compactionKnown", m.compacting != nil)
	return m.beginTurn(ctx, ev.(StreamTurnStart), m.startTurn)
}

func (m *Machine) logRunInOpenTurn() {
	m.logTurn(turnEndedLine, m.turnsDelivery, "endRead", false)
	m.turnsDelivery = ""
	m.logTurn(turnStartedLine, "", "inOpenTurn", true)
}

func (m *Machine) busyTurnBegun(delivery string) {
	m.clearTurnUndo()
	m.claim.LastTurnStart = m.deps.Clock.Now()
	if delivery != "" {
		m.turnsDelivery = delivery
	}
	m.turnStartRead = true
	m.logTurn("supervise: the turn the agent reported has begun", delivery)
}

func turnEnded(m *Machine, ctx context.Context, _ Event) error {
	m.clearTurnUndo()
	m.endTurn()
	m.asked = askedTask{}
	m.claim.LastTurnEnd = m.deps.Clock.Now()
	m.claim.Budgets.Deaths = 0
	m.claim.SessionRun.Ends, m.claim.SessionRun.Endings, m.claim.SessionRun.TurnFinished = 0, nil, true
	if m.compacting != nil {
		m.log.Info("supervise: a turn ended while this claim's session is being compacted; the claim stays working until the compaction ends")
		m.compacting.inTurn, m.compacting.back = false, StateIdle
		return nil
	}
	m.askFirst, m.busyTurn = false, false
	m.lostCompaction = nil
	if !m.resultWorking && m.hasPromptResults() {
		m.claim.State = StateIdle
		return m.persist(ctx)
	}
	if m.held != nil && !m.stopWaitsForResult() {
		if err := m.suspendHeldAtEnd(ctx, StateIdle); err != nil {
			if m.held == nil {
				return err
			}
			m.claim.State = StateIdle
			return errors.Join(err, m.persist(ctx))
		}
		return nil
	}
	m.claim.State = StateIdle
	if err := m.persist(ctx); err != nil {
		return err
	}
	if err := m.settle(ctx); err != nil {
		return err
	}
	if m.resultPending() {
		return nil
	}
	return m.afterTurn(ctx)
}

func (m *Machine) afterTurn(ctx context.Context) error {
	if held := m.staleRelaunch; held != nil {
		m.staleRelaunch = nil
		if err := m.refreshPlugin(ctx, *held, nil); err != nil {
			return err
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
	m.reviewTurnEnded(ctx)
	return m.sendPending(ctx)
}

func blindTurnEnded(m *Machine, ctx context.Context, _ Event) error {
	m.reviewTurnEnded(ctx)
	p := m.claim.Pending
	if p == nil || !p.ConfirmedAt.IsZero() || !p.DeliveredAt.IsZero() {
		return nil
	}
	m.log.Info("supervise: a turn this daemon never saw begin has ended; the task it holds unread is sent now",
		"delivery", p.ID, "phase", string(p.Phase), "generation", p.Generation)
	return m.sendPending(ctx)
}

func projectReleaseCleared(m *Machine, ctx context.Context, _ Event) error { return m.sendPending(ctx) }

func (m *Machine) noTurnResulted(ctx context.Context, r StreamPromptResult) error {
	a, repeat := m.answerOf(r.DeliveryID, r.SendID)
	if repeat {
		return nil
	}
	outcome := m.agentRefusalOutcome(ctx, r.Outcome)
	if m.ordinaryResult != nil {
		m.ordinaryResult.receipt.outcome = outcome
	}
	a.failed = outcome != runtime.OutcomeAgentBusy
	m.noteSendAnswered(a, false)
	if m.unansweredPrompt.delivery == r.DeliveryID {
		m.unansweredPrompt = unansweredSend{}
	}
	m.completedTask = ""
	if m.waitedOutOf(r.DeliveryID) {
		why := "acknowledged, and Oh My Pi ran no turn for it"
		if r.Error != "" {
			why += ": " + r.Error
		}
		return m.waitedOutAnswer(ctx, a, a.failed, outcome, why)
	}
	m.answered(r.DeliveryID)
	if a.failed {
		m.log.Warn("supervise: acknowledged, and Oh My Pi ran no turn for the prompt",
			"delivery", r.DeliveryID, "outcome", string(outcome), "error", r.Error)
		return m.promptAnswered(ctx, taskRead, r.Error, a)
	}
	m.log.Warn("supervise: Oh My Pi ran no turn for the prompt; it is in a turn of its own, whose end sends the task again",
		"delivery", r.DeliveryID, "error", r.Error)
	return m.promptAnsweredBusy(ctx, a)
}

func promptResulted(m *Machine, ctx context.Context, ev Event) error {
	r := ev.(StreamPromptResult)
	if !r.AgentInvoked {
		return m.noTurnResulted(ctx, r)
	}
	m.noteSendAnswered(taskAnswer{delivery: r.DeliveryID, request: r.SendID}, false)
	if m.unansweredPrompt.delivery == r.DeliveryID {
		m.unansweredPrompt = unansweredSend{}
	}
	ran, acknowledged := m.promptNews(r.DeliveryID)
	m.forgetOutstanding()
	m.waitedOut = waitedOut{}
	if _, err := m.recordSessionAgent(ctx, m.claim.Pending); err != nil {
		return err
	}
	m.completedTask = ""
	if r.Status == shimwire.PromptStatusCompleted && r.Error == "" {
		m.completedTask = m.claim.Pending.ID
	}
	if r.Error != "" {
		if err := m.providerErrored(ctx, r); err != nil {
			return err
		}
		return m.stopAtResult(ctx)
	}
	m.ranTask = m.claim.Pending.ID
	again := m.claim.EndedWork.SentAgain == m.ranTask
	if again {
		m.claim.EndedWork.SentAgain = ""
	}
	ended := false
	if !m.refusedTurnAfter(r.TurnSequence) {
		ended = m.providerErrorRunOver("supervise: a turn of this task ended with no provider error; the run of provider errors is over",
			"delivery", r.DeliveryID)
	}
	if ended || again {
		if err := m.persist(ctx); err != nil {
			return err
		}
	}
	if p := m.claim.Pending; p.ConfirmedAt.IsZero() {
		m.log.Info("supervise: the task's prompt ran a turn the daemon never matched to it; confirming it from the result",
			"delivery", r.DeliveryID)
		if !acknowledged {
			ran = m.acknowledgedNews(p)
		}
		if err := m.confirmCarrying(ctx, ran); err != nil {
			return err
		}
	}
	var unsaved error
	if p := m.claim.Pending; !p.Ran {
		p.Ran = true
		if unsaved = m.markDeliveryRan(ctx); unsaved != nil && m.refusal != nil {
			return unsaved
		}
	}
	var err error
	switch {
	case m.claim.State == StateWorking:
		err = m.sendPending(ctx)
	case m.pauseHoldAtResult():
		err = m.suspendHeld(ctx)
	default:
		if err = m.settle(ctx); err == nil {
			err = m.afterTurn(ctx)
		}
	}
	return errors.Join(unsaved, err)
}

type waitedOut struct {
	id         string
	generation uint64
	request    string
}

func (m *Machine) waitedOutOf(id string) bool {
	w := m.waitedOut
	return w.id != "" && w.id == id && w.generation == m.claim.Generation && pendingID(m.claim.Pending) == id
}

func (m *Machine) waitedOutAnswer(ctx context.Context, a taskAnswer, read bool, o runtime.Outcome, why string) error {
	m.answered(a.delivery)
	m.waitedOut = waitedOut{}
	m.disarm(TimerTurn)
	a.why = why
	settled := m.settleAnswer(ctx, a)
	return errors.Join(settled, m.waitedOutTask(ctx, a.delivery, read, o, why))
}

func (m *Machine) waitedOutTask(ctx context.Context, id string, read bool, o runtime.Outcome, why string) error {
	p := m.claim.Pending
	busy := o == runtime.OutcomeAgentBusy
	record := busy && p.ConfirmedAt.IsZero()
	if !p.ConfirmedAt.IsZero() && !m.sendUnanswered() {
		m.log.Warn("supervise: a prompt whose wait for its turn ran out was answered with no turn, so the turn taken for it was another's; the task goes back to waiting",
			"delivery", id, "pending", p.ID, "outcome", string(o), "why", why)
		err := m.takeBackPending(ctx, read)
		m.disownTurn()
		if err != nil {
			return err
		}
		if m.claim.State == StateIdle {
			return m.afterTurn(ctx)
		}
		if busy {
			return m.recordBusyTurn(ctx)
		}
		return nil
	}
	m.log.Info("supervise: a prompt whose wait for its turn ran out was answered with no turn; it was charged when the wait ran out, so nothing more is charged",
		"delivery", id, "outcome", string(o), "why", why)
	if read {
		return nil
	}
	if record {
		return errors.Join(m.markUnread(ctx), m.recordBusyTurn(ctx))
	}
	return m.markUnread(ctx)
}

func (m *Machine) resultPending() bool {
	if !m.resultWorking && m.hasPromptResults() {
		return true
	}
	p := m.claim.Pending
	if p == nil {
		return false
	}
	if m.sendUnanswered() && m.send.id == p.ID {
		return true
	}
	if !m.awaitsResult() && !m.restoredDoubtStands() {
		return false
	}
	switch m.claim.State {
	case StateReady, StateIdle, StateWorking:
		return true
	}
	return false
}

func (m *Machine) sendUnanswered() bool {
	return m.send != nil && !m.send.resulted
}

const restoredDoubtTurnLog = "supervise: the agent is in a prompt at the bound of a task whose confirmation is in doubt; the claim is recorded working for that prompt's turn, and the bound counts again from its end"

const waitedOutTurnLog = "supervise: the shim answered the send from its record of the task's prompt, whose wait for its turn ran out; the agent holds that prompt, and the claim is recorded working for its turn"

func (m *Machine) restoredResultWaits() bool {
	if m.rereadOwed != "" || !m.restoredDoubtStands() {
		return false
	}
	if state := m.claim.State; state != StateReady && state != StateIdle {
		return false
	}
	if m.sendUnanswered() && m.send.id == m.claim.Pending.ID {
		return false
	}
	_, connected := m.deps.Conns.Conn(m.claim.Token)
	return connected
}

func (m *Machine) armRestoredResult() {
	if !m.restoredResultWaits() {
		return
	}
	id := m.claim.Pending.ID
	if a, armed := m.timers[TimerRestoredResult]; armed && a.deliveryID == id {
		return
	}
	doubt := &m.restoredDoubt
	if doubt.due.IsZero() {
		doubt.due = m.deps.Clock.Now().Add(m.deps.Timeouts.RPC)
		if until, waits := m.writesWait(); waits && until.After(doubt.due) {
			doubt.due = until
		}
	}
	m.armAt(TimerRestoredResult, doubt.due, id)
}

func restoredResultDue(m *Machine, ctx context.Context, _ Event) error {
	if !m.restoredResultWaits() {
		return nil
	}
	if m.acknowledgedPrompt() {
		conn, _ := m.deps.Conns.Conn(m.claim.Token)
		if streaming, _ := m.streaming(ctx, conn); streaming {
			return m.recordAgentTurn(ctx, restoredDoubtTurnLog)
		}
	}
	m.forgetOutstanding()
	doubt, event := m.claim.Pending.ID, m.restoredDoubt.event
	err := m.takeBackPending(ctx, taskRead)
	m.log.Info(ResentInDoubtLine, "delivery", doubt, "event", event)
	if err != nil {
		return err
	}
	return m.afterTurn(ctx)
}

func bootInterval(m *Machine, ctx context.Context, _ Event) error {
	return m.probe(ctx, func(context.Context) error {
		m.arm(TimerBoot, m.deps.Timeouts.Boot, "")
		return nil
	}, TimerBoot, m.deps.Timeouts.Boot)
}

func registrationDeadline(m *Machine, ctx context.Context, _ Event) error {
	if m.held != nil && m.held.By.Holds() {
		return m.suspendHeld(ctx)
	}
	never := "never registered"
	if m.claim.State == StateRegistered {
		never = "registered and never said it was ready"
	}
	return m.probe(ctx, func(ctx context.Context) error {
		if err := m.checkLaunch(ctx); err != nil {
			m.arm(TimerRegistration, m.deps.Timeouts.Probe, "")
			return fmt.Errorf("retire %s, whose agent %s: %w", m.claim.Token, never, err)
		}
		incarnation := m.claim.Locator.Incarnation
		o := m.endOutcome(runtime.OutcomeNeverRegistered, "the registration deadline")
		fails := m.relaunchSpends(o)
		if !fails {
			if err := m.suspendProcess(ctx, endNeverReady(never)); err != nil {
				m.arm(TimerRegistration, m.deps.Timeouts.Probe, "")
				return fmt.Errorf("retire %s, whose agent %s: suspend: %w", m.claim.Token, never, err)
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

func noTurn(m *Machine, ctx context.Context, _ Event) error {
	if id, held := m.heldPrompt(); held {
		m.answeredBusy = ""
		m.answered(id)
		m.log.Warn("supervise: the prompt the handoff held started no turn; its task goes again under its id once nothing holds it, charged nothing",
			"delivery", id)
		return m.sendPending(ctx)
	}
	outcome, read := runtime.OutcomeNoTurnStarted, taskRead
	if p := m.claim.Pending; p != nil && m.answeredBusy == p.ID {
		outcome, read = runtime.OutcomeAgentBusy, taskUnread
	}
	m.log.Warn("supervise: acknowledged, and no turn started within the wait", "wait", m.deps.Timeouts.RPC,
		"delivery", pendingID(m.claim.Pending), "outcome", string(outcome))
	w := waitedOut{id: pendingID(m.claim.Pending), generation: m.claim.Generation}
	if m.prompts.delivery == w.id {
		w.request = m.prompts.acked
	}
	m.waitedOut = w
	return m.promptFailed(ctx, outcome, read)
}

func spawn(m *Machine, ctx context.Context, ev Event) error {
	spawn, start := ev.(RequestSpawn), m.claim.Start
	if !spawn.Unfinished {
		start = spawn.Start
		if err := m.startHolds(ctx, start); err != nil {
			return err
		}
	}
	return m.revive(ctx, "spawn", exemptWake(ev), true, spawn.Place, start, "", m.takingReadmission(spawn.Readmission))
}

func register(m *Machine, ctx context.Context, ev Event) error {
	r := ev.(RequestRegister)
	if err := checkSessionNames(r.Session, r.SessionFile, m.paneDataDirs()); err != nil {
		return err
	}
	if err := m.holdRecorded(ctx, r.Session, r.SessionFile); err != nil {
		return err
	}
	if reader, ok := m.deps.Runtime.(runtime.WorkerImageReader); ok && m.recordsWorkerEvents() {
		image, found := reader.WorkerImageReference(m.claim.Issue)
		if !found {
			m.log.Warn("supervise: the worker image of the registering process was not read; its launch names none",
				"issue", m.claim.Issue, "session", r.Session)
		}
		m.claim.SessionRun.WorkerImage = image
	}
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
	m.registered(ctx)
	if err := m.staleRegistration(ctx, r.PluginContract); err != nil {
		return err
	}
	return m.ensureEnrolled(ctx)
}

func reregister(m *Machine, ctx context.Context, ev Event) error {
	r := ev.(RequestRegister)
	if err := checkSessionNames(r.Session, r.SessionFile, m.paneDataDirs()); err != nil {
		return err
	}
	if err := m.holdRecorded(ctx, r.Session, r.SessionFile); err != nil {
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
	m.registered(ctx)
	return m.staleRegistration(ctx, r.PluginContract)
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
	m.claim.Budgets.LaunchFailures, m.claim.PendingCause = 0, ""
	m.clearLaunchFailures()
	m.claim.LastStartFailure, m.claim.LastStartFailureAt = "", time.Time{}
	if !m.launchMet() {
		m.claim.StartOwedSince, m.claim.StartOwedGeneration = time.Time{}, 0
	}
	m.disarm(TimerRegistration)
	if m.held != nil {
		return m.suspendHeld(ctx)
	}
	return finishReady(m, ctx)
}

func finishReady(m *Machine, ctx context.Context) error {
	if err := m.durableWrite(ctx, StateReady, m.persist); err != nil {
		return err
	}
	if err := m.queueRelaunch(ctx); err != nil {
		return err
	}
	return m.sendPending(ctx)
}

func reready(m *Machine, ctx context.Context, _ Event) error {
	if m.held != nil {
		return m.suspendHeld(ctx)
	}
	return finishReady(m, ctx)
}

func resume(m *Machine, ctx context.Context, ev Event) error {
	by := ev.(RequestResume).By
	if err := askedBy(m, "resume", by); err != nil {
		return err
	}
	if err := m.current().HeldAgainst(by); err != nil {
		return &RefusedError{State: m.claim.State, Request: "resume", Err: err}
	}
	if err := m.resumeRefusal(ctx, "resume", StartWork{}); err != nil {
		return err
	}
	return m.revive(ctx, "resume", exemptWake(ev), true, nil, StartWork{}, "", nil)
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
		"%s records session %s, which it does not hold (%w), so a relaunch that resumed its agent in that session would be refused at every try until the claim failed; leave that session behind first (the operator's `legion claims forget-session --claim %s --session %s`), then ask the %s again, or use the `fresh_session` of the controller's `legion` tool, which starts the agent in a new session",
		m.claim.Token, m.claim.Session, err, m.claim.Token, m.claim.Session, request)}
}

func resumeByRule(m *Machine, ctx context.Context, ev Event) error {
	resume := ev.(RequestRuleResume)
	rule := resume.Reason
	if !m.claim.RuleMayResume() {
		m.log.Info("supervise: not resumed by rule: its suspension holds until a resume lifts it", "rule", rule, "suspendedBy", m.claim.SuspendedBy)
		return nil
	}
	if err := m.startHolds(ctx, resume.Start); err != nil {
		return err
	}
	if err := m.resumeRefusal(ctx, "resume by rule", resume.Start); err != nil {
		m.log.Info("supervise: not resumed by rule: the claim records a session it does not hold", "rule", rule, "error", err)
		return nil
	}
	m.log.Info("supervise: resuming by rule", "rule", rule, "suspendedBy", m.claim.SuspendedBy)
	return m.revive(ctx, "resume by rule", exemptWake(ev), !m.claim.ProjectReleased(), nil, resume.Start, "", m.takingReadmission(resume.Readmission))
}

func retry(m *Machine, ctx context.Context, ev Event) error {
	var start StartWork
	if r, ok := ev.(RequestRetry); ok {
		start = r.Start
		if err := m.checkStartRetirement(ctx, r.CheckRetirement); err != nil {
			return err
		}
	}
	if err := m.startHolds(ctx, start); err != nil {
		return err
	}
	fresh, why := freshSession(ev)
	newSession := ""
	if fresh {
		newSession = cmp.Or(m.claim.Failure, why)
	} else if err := m.resumeRefusal(ctx, "retry", start); err != nil {
		return err
	}
	oneAttemptLeft := false
	if r, ok := ev.(RequestRetry); ok {
		oneAttemptLeft = r.OneAttemptLeft
	}
	leftSession, refusedRun, lastRefusal := m.claim.Session, m.claim.RefusedRun(), m.claim.LastRefusal()
	return m.revive(ctx, "retry", exemptWake(ev), true, nil, start, newSession, func() {
		if fresh {
			m.log.Info("supervise: retrying in a new session", "why", why, "session", leftSession,
				"refusedRun", refusedRun, "lastRefusal", lastRefusal)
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

var ErrRetryWaitsForRetirement = wait.Routine(wait.New("the claim's retirement has not been recorded yet"))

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
	request := ev.(RequestStop)
	by := request.By
	if err := askedBy(m, "stop", by); err != nil {
		return err
	}
	if err := m.current().HeldAgainst(by); err != nil {
		return &RefusedError{State: m.claim.State, Request: "stop", Err: err}
	}
	if !m.claim.treeRoot() {
		mark := request.retirementMark
		if !request.markAttempted {
			mark = m.reserveStopMark(ctx, request.Claim)
		}
		return m.end(ctx, endStopped, mark)
	}
	closable, err := m.treeClosable(ctx)
	if err != nil {
		return fmt.Errorf("stop %s: %w", m.claim.Token, err)
	}
	return &RefusedError{State: m.claim.State, Request: "stop", Err: rootStopRefusal(m.claim.State, closable)}
}

func stopRetired(m *Machine, ctx context.Context, ev Event) error {
	request := ev.(RequestStop)
	by := request.By
	if err := askedBy(m, "stop", by); err != nil {
		return err
	}
	if err := m.current().HeldAgainst(by); err != nil {
		return &RefusedError{State: m.claim.State, Request: "stop", Err: err}
	}
	var stamped bool
	if err := m.write(ctx, func(ctx context.Context) error {
		s, err := m.deps.Store.StampStop(ctx, m.claim.Token, request.retirementMark)
		stamped = stamped || s
		return err
	}); err != nil {
		return fmt.Errorf("stop %s: %w", m.claim.Token, err)
	}
	if stamped {
		m.log.Info("supervise: the stop of a claim whose retirement was no stop marks that retirement a stop")
	}
	return nil
}

func (m *Machine) reserveStopMark(ctx context.Context, token claim.Token) int64 {
	ordering, cancel := m.bounded(ctx)
	mark, err := m.deps.Store.NextRetirementMark(ordering)
	cancel()
	if err != nil {
		m.log.WarnContext(ctx, "supervise: could not reserve the stop's order; retirement will take its order when written",
			"claim", token, "error", err)
		return 0
	}
	return mark
}

func treeClose(m *Machine, ctx context.Context, ev Event) error {
	close := ev.(RequestTreeClose)
	if close.IfUnstarted && !m.claim.Unstarted() {
		m.log.Info("supervise: the close of a claim no start had run against is left: a start has run against it since",
			"claim", m.claim.Token, "state", m.claim.State)
		return nil
	}
	return m.end(ctx, noEnd, close.WriteMark)
}

func spawnRetire(m *Machine, ctx context.Context, ev Event) error {
	if m.claim.Locator != nil {
		name, _ := requestName(ev)
		return &RefusedError{State: m.claim.State, Request: name, Reason: "the claim already has a locator"}
	}
	return m.end(ctx, noEnd, 0)
}

func issueClose(m *Machine, ctx context.Context, ev Event) error {
	return m.end(ctx, noEnd, ev.(RequestIssueClose).WriteMark)
}

func forgetSession(m *Machine, ctx context.Context, ev Event) error {
	request := ev.(RequestForgetSession)
	if err := askedBy(m, "forget-session", request.By); err != nil {
		return err
	}
	if err := m.current().HeldAgainst(request.By); err != nil {
		return &RefusedError{State: m.claim.State, Request: "forget-session", Err: err}
	}
	if !m.claim.HoldsSession(request.Session) {
		return &RefusedError{Request: "forget-session", Err: fmt.Errorf(
			"%s records session %s; pass --session %s to start fresh", m.claim.Token, m.claim.Session, m.claim.Session,
		)}
	}
	reason, err := forgottenBy(request.By)
	if err != nil {
		return &RefusedError{State: m.claim.State, Request: "forget-session", Err: err}
	}
	if err := m.mayForget(ctx, "forget-session"); err != nil {
		return err
	}
	m.log.Info("supervise: forgetting the recorded session at the asker's request", "by", string(request.By),
		"session", m.claim.Session, "sessionFile", m.claim.SessionFile, "state", string(m.claim.State))
	m.forgetSession(reason)
	return m.persist(ctx)
}

func forgottenBy(by SuspendSource) (string, error) {
	switch by {
	case SuspendedByOperator:
		return "an operator cleared it with `legion claims forget-session` or `legion claims retry --fresh-session`, so this agent starts in a new session", nil
	case SuspendedByController:
		return "the project's controller asked for a fresh session of this agent, so it starts in a new session", nil
	}
	return "", fmt.Errorf("the forget names source %q, and no sentence says why a forget of that source left the session", by)
}

func askedBy(m *Machine, request string, by SuspendSource) error {
	if by.Holds() {
		return nil
	}
	return fmt.Errorf("%s %s: the request names source %q, not operator or controller", request, m.claim.Token, by)
}

func operatorClose(m *Machine, ctx context.Context, _ Event) error {
	if err := m.closeRefusal(ctx); err != nil {
		return err
	}
	return m.end(ctx, noEnd, 0)
}

func operatorCloseRetired(m *Machine, ctx context.Context, _ Event) error {
	return m.closeRefusal(ctx)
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

func (m *Machine) end(ctx context.Context, cause string, mark int64) error {
	if err := m.release(ctx); err != nil {
		return err
	}
	m.acceptPromptResults(ctx)
	return m.retire(ctx, cause, releaseMade, mark)
}

func rootStopRefusal(state ClaimState, closable bool) error {
	var err error
	switch {
	case slices.Contains(processless, state):
		err = fmt.Errorf("%w; %s", ErrRootStop, noProcess)
	case slices.Contains(booting, state):
		err = fmt.Errorf("%w; suspend it to stop its process once its agent has registered", ErrRootStop)
	default:
		err = fmt.Errorf("%w; suspend it to stop its process", ErrRootStop)
	}
	if closable {
		return fmt.Errorf("%w; no workflow issue backs its tree, so legion claims close ends it", err)
	}
	return err
}

func deliverLater(m *Machine, ctx context.Context, ev Event) error {
	return m.queue(ctx, ev.(RequestDeliver))
}

func deliverNow(m *Machine, ctx context.Context, ev Event) error {
	if err := m.queue(ctx, ev.(RequestDeliver)); err != nil {
		return err
	}
	return m.sendPending(ctx)
}

func deliverResuming(m *Machine, ctx context.Context, ev Event) error {
	d := ev.(RequestDeliver)
	if d.ResumesNothing {
		return &RefusedError{State: m.claim.State, Request: "deliver", Reason: "the claim is suspended, and the daemon's own task resumes nothing: the next launch's ready sends it again"}
	}
	if d.ID != "" && !m.claim.RuleMayResume() {
		return fmt.Errorf("deliver %s to %s: %w", d.ID, m.claim.Token, m.current().RuleHoldError())
	}
	if err := m.resumeRefusal(ctx, "deliver", StartWork{}); err != nil {
		return err
	}
	if err := m.queue(ctx, d); err != nil {
		return err
	}
	return m.revive(ctx, "deliver", d.ID == "", true, nil, StartWork{}, "", nil)
}

func exit(m *Machine, ctx context.Context, ev Event) error {
	m.log.Info("supervise: the agent reported its exit", "reason", ev.(RequestExit).Reason)
	if m.claim.treeRoot() {
		return m.suspended(ctx, SuspendedByExit, nil, stopOwed)
	}
	return m.retire(ctx, noEnd, releaseOwed, 0)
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
	m.log.Info("supervise: an update round is open on this claim; the sweep asks its role to do the steps of the update message (UpdateTask) and answer",
		"round", open.Round, "reasons", open.Reasons)
	if err := m.dropUpdateTask(ctx); err != nil {
		return err
	}
	opened := m.deps.Clock.Now()
	m.clearUpdate()
	m.claim.UpdateRound, m.claim.UpdateReasons, m.claim.UpdateOpenedAt = open.Round, open.Reasons, &opened
	m.claim.UpdateRepository = open.Repository
	if err := m.persist(ctx); err != nil {
		return err
	}
	return m.sendPending(ctx)
}

const updateTaskPrefix = "update:"

func updatesRound(d *Delivery, round string) bool {
	if d == nil || round == "" {
		return false
	}
	of, ok := updateRoundOf(d.ID)
	return ok && of == round
}

func updateRoundOf(id string) (string, bool) {
	rest, ok := strings.CutPrefix(id, updateTaskPrefix)
	if !ok {
		return "", false
	}
	cut := strings.LastIndex(rest, ":")
	if cut <= 0 {
		return "", false
	}
	return rest[:cut], true
}

func (m *Machine) dropsUpdateTask() bool {
	p := m.claim.Pending
	return updatesRound(p, m.claim.UpdateRound) && p.ConfirmedAt.IsZero()
}

func (m *Machine) dropUpdateTask(ctx context.Context) error {
	if m.dropsUpdateTask() {
		m.log.Info("supervise: the update round is over for this claim; the ask an older daemon queued as a task and nothing read is taken back",
			"round", m.claim.UpdateRound, "delivery", m.claim.Pending.ID)
		if err := m.retirePending(ctx); err != nil {
			return err
		}
	}
	return m.answerAskFirstAfterDrop(ctx)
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
	return m.leaveRound(ctx)
}

func (m *Machine) leaveRound(ctx context.Context) error {
	if err := m.dropUpdateTask(ctx); err != nil {
		return err
	}
	m.clearUpdate()
	if err := m.persist(ctx); err != nil {
		return err
	}
	return m.sendPending(ctx)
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
	if p := m.claim.Pending; p != nil && p.PhaseAssignment && (p.Prompted || !p.ConfirmedAt.IsZero()) {
		m.invalidateWork(fmt.Sprintf("update:%d:%d:%s%s", p.Generation, len(signal.Round), signal.Round, p.ID))
	}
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
