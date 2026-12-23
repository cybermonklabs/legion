// Package supervise is process supervision: one state machine per role claim, and the only place
// the runtime's process facts, the worker stream's agent facts, the machine's own timers, and the
// API's requests meet.
//
// A machine is the claim's one serialised decision owner. Every event enters through Handle,
// which holds the machine's lock for the whole decision — including the runtime call a decision
// makes (a spawn, a stop, a probe). That is what makes the fences work: an event that arrives
// while a relaunch is in the runtime waits, and is then judged against the claim the relaunch
// left, not the one it replaced. The one thing a decision never waits on is a prompt: a send runs
// on its own goroutine and posts its outcome back as PromptAcked or PromptRefused, so a slow agent
// cannot hold the claim. (The only agent round trip a decision does wait on is the get_state a
// restored claim asks once, bounded by the RPC timeout.)
//
// The package reads no configuration and knows neither the worker stream nor any runtime's
// implementation: its limits and timeouts are constructor parameters, the connection directory is
// runtime.Conns, and the runtime is runtime.Runtime.
package supervise

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/backoff"
	"github.com/sjawhar/legion/daemon/internal/claim"
	worksession "github.com/sjawhar/legion/daemon/internal/core/workflow/session"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

// ClaimState is where a claim is in its life.
type ClaimState string

const (
	// StateQueued: the claim exists and nothing has been launched for it.
	StateQueued ClaimState = "queued"
	// StateLaunchUncertain: the previous daemon started a pane but crashed before recording its
	// locator, and this daemon cannot yet reconcile that pane. It survives a restart and refuses a
	// new spawn until reconciliation proves the old pane absent or reaped.
	StateLaunchUncertain ClaimState = "launch_uncertain"
	// StateLaunching: a process was started (or is being started) and its shim has not said hello.
	StateLaunching ClaimState = "launching"
	// StateShimConnected: the shim said hello with this launch's boot token. Under always-dial the
	// shim connects before it starts Oh My Pi, so this says nothing about the agent yet.
	StateShimConnected ClaimState = "shim_connected"
	// StateRegistered: the agent registered — the session is recorded and its secret issued.
	StateRegistered ClaimState = "registered"
	// StateReady: the agent finished booting and can be prompted.
	StateReady ClaimState = "ready"
	// StateWorking: a turn is in flight or a compaction is in progress (compact.go's compactStart).
	StateWorking ClaimState = "working"
	// StateIdle: the agent finished a turn and can be prompted.
	StateIdle ClaimState = "idle"
	// StateSuspended: the process was stopped and the session kept; the claim resumes on demand.
	StateSuspended ClaimState = "suspended"
	// StateFailed: a budget ran out, or a launch was refused in a way no try changes (a system
	// prompt past the start frame, promptRefused). Nothing relaunches the claim on its own.
	StateFailed ClaimState = "failed"
	// StateRetired: the claim is over — stopped by the operator, or ended by its agent.
	StateRetired ClaimState = "retired"
)

var allStates = []ClaimState{
	StateQueued, StateLaunchUncertain, StateLaunching, StateShimConnected, StateRegistered, StateReady,
	StateWorking, StateIdle, StateSuspended, StateFailed, StateRetired,
}

// States is every state a claim can be in, in the order they are declared: the one list a test
// outside this package walks to cover each state, and the list a project release's words for how
// a claim ended are built from (api.ReleasedClaimEnds). It is a copy, so no caller changes the
// package's own list.
func States() []ClaimState {
	return slices.Clone(allStates)
}

// SuspendSource is who suspended a claim. The daemon resumes a suspended claim by rule on the
// triggers main had — its phase's start, a workflow delivery, the controller keeper
// (RequestRuleResume) — unless an operator or the project's controller suspended its agent: that
// suspension holds until a resume lifts it (SuspendSource.Holds).
// The boot's resume by rule, which main did not have, acts only on a source ByRule names, so it
// never overrides a drain recorded before the source existed, and it leaves a released claim to
// the wake that brings its pod back. A claim the project release stopped has a boot step of its
// own (workflow's booted).
type SuspendSource string

const (
	// SuspendedByUnknown is the source migration 0038 assigns every claim that was already
	// suspended before the source existed: most such rows are the daemon's own (a lingering tree, a
	// parked child, a re-entry's interrupted worker), and main's triggers resume them as before.
	SuspendedByUnknown SuspendSource = "unknown"
	// SuspendedByOperator: the operator's suspend route.
	SuspendedByOperator SuspendSource = "operator"
	// SuspendedByController: the project's controller's suspend, through its `legion` tool (api's
	// suspendAgent). It holds as the operator's does, and its resume lifts it as the operator's
	// does; it ranks below the operator's, so the controller can neither take over nor lift a
	// suspension the operator holds (suspensionRank, ErrOperatorHolds).
	SuspendedByController SuspendSource = "controller"
	// SuspendedByDaemon: the workflow's own suspend — the issue left the workflow, or its tree
	// lingers.
	SuspendedByDaemon SuspendSource = "daemon"
	// SuspendedByExit: the tree root's agent reported its own exit, which suspends a root.
	SuspendedByExit SuspendSource = "exit"
	// SuspendedByReleased: the daemon released the claim's idle issue pod, whose disk and Sandbox
	// went with it; a release takes no pod whose workspace holds a commit on a working copy or a
	// bookmark that origin does not hold, or a working-copy change. The
	// claim keeps its phase and its pending task, and the next wake for its role resumes the same
	// session; the boot's resume by rule resumes no such claim, since only that wake brings the pod
	// back (workflow's booted).
	// Two other steps can start such a claim: admission's pass sends the work of an entry to a
	// released claim behind the entry its phases row names (admit's owedEntryRoles), and, once per
	// project at a boot, the cutover repair owes a start to each merger the `awaiting_merge`
	// cutover left released with no wake to come (workflow's cutoverMergerRepair). It is no source
	// ByRule names: the rules that act on a released claim name it themselves — the wake that brings
	// its pod back, the stranded report once a wake has run out with no turn, and that cutover
	// repair.
	SuspendedByReleased SuspendSource = "released"
	// SuspendedByProjectRelease: the project release stopped the claim and deleted its pod, so the
	// project's pods can move to another cluster. The claim keeps its phase, its session and its
	// pending task, as a released claim does, and the daemon's next boot starts it again where its
	// issue still runs it (workflow's booted, its step for these claims; the controller keeper for
	// the controller's): any claim, whatever its role, of an issue in the workflow whose tree runs,
	// except a claim the boot leaves to its stopped task's restart (workflow's LeftToTaskRestart),
	// and of an issue the workflow has taken out only the claim workflow's OutOfWorkflowStartOf
	// answers, the role of an open production check look, the agent of an open retro after the
	// close or a closed tree root's architect while its tree takes a retro's wake. The boot leaves
	// any other such claim as the release stopped it. A claim it leaves to its stopped task's
	// restart gets its work when the task, started again, reaches the step it stood stopped at. The
	// release holds every start of the project until that boot, so nothing before it resumes such a
	// claim. It is no source ByRule names: the boot's resume by rule starts only the owner of a
	// phase, and these claims are every role's.
	SuspendedByProjectRelease SuspendSource = "project_release"
)

var allSuspendSources = []SuspendSource{
	SuspendedByUnknown, SuspendedByOperator, SuspendedByController,
	SuspendedByDaemon, SuspendedByExit, SuspendedByReleased, SuspendedByProjectRelease,
}

// SuspendSources is every source a suspended claim can record, in the order they are declared:
// the one list a test outside this package walks to cover each source, and the list a project
// release's words for how a claim ended are built from (api.ReleasedClaimEnds). They are the
// values the store's check constraint allows beside the empty source of a claim that is not
// suspended. It is a copy, so no caller changes the package's own list.
func SuspendSources() []SuspendSource {
	return slices.Clone(allSuspendSources)
}

// ByRule is whether the source is one the daemon itself recorded as a stop of its own — its own
// suspend, or a root's exit: the sources a daemon rule resumes with no operator, and the only
// suspended phase workers the stranded report leaves out. A release is not one of them. It is a
// stop the daemon recorded too, but no rule here acts on it: the boot's resume by rule leaves it to
// its role's wake (workflow's booted), and the stranded report holds it to R6's one fact
// (workflow's stranded). Nor is the project release's, which the next boot starts by a step of
// its own for every role rather than by this one, which starts phase owners alone.
func (s SuspendSource) ByRule() bool {
	return s == SuspendedByDaemon || s == SuspendedByExit
}

// Holds is whether a suspension by this source holds against the daemon's rules: an operator's or
// the project's controller's, each a decision a person or another agent made about the suspended
// agent, which no start, delivery or resume the daemon queues gets past (Claim.RuleHolds,
// Claim.RuleMayResume). Only a resume lifts it: the operator's lifts both, and the controller's
// its own (Claim.HeldAgainst).
func (s SuspendSource) Holds() bool {
	return s == SuspendedByOperator || s == SuspendedByController
}

// RetiresPhaseTask is whether a suspension by this source ends the claim's phase, so a task queued
// for that phase goes with it (settle): a suspension of the daemon's own does — the workflow's (a
// park, a linger, a close), a root's exit, and one recorded before sources existed (unknown, or
// none). Every other source does not — the two that hold (Holds), an operator's and the
// controller's, an idle release's and a project release's. Each of those has this same agent
// resumed in the same phase — the first two by their holder's resume, a released agent at its
// role's next wake, a project release's at the daemon's next boot — so the pending task waits
// through the suspension and is sent on that resume: the task of a turn the project release cut
// is sent again that way.
func (s SuspendSource) RetiresPhaseTask() bool {
	return !s.Holds() && s != SuspendedByReleased && s != SuspendedByProjectRelease
}

// SessionLoss is why a launch forgot the session its claim recorded and started a fresh agent
// (startFresh), and "" for a launch that lost nothing (Claim.SessionLost).
type SessionLoss string

const (
	// SessionLossGone: no session store holds the session any more. The runtime looked for it and
	// did not find it (runtime.ErrSessionFileMissing).
	SessionLossGone SessionLoss = "gone"
	// SessionLossNotResumedByID: the pod's launcher could not look the session up by its id, and
	// Oh My Pi did not resume it by that id: the start that had Oh My Pi resolve the id itself did
	// not register as the session (dispatch://INFRA-4108 R3). Nothing of the session was deleted.
	SessionLossNotResumedByID SessionLoss = "not-resumed-by-id"
	// SessionLossClaudeNoFile: a Claude Code claim records a session with no transcript file.
	SessionLossClaudeNoFile SessionLoss = "claude-no-file"
	// SessionLossProfileChanged: a Claude Code claim records a transcript whose own profile
	// (SessionRun.Profile) differs from this launch's (runtime.SpawnSpec.RoleProfile).
	// A resumed Claude Code session keeps the system prompt of its earlier launch whatever
	// `--append-system-prompt-file` names, so a resume would run the other profile's roles.
	// Nothing of the session was deleted.
	SessionLossProfileChanged SessionLoss = "profile-changed"
	// SessionLossResumeDirectoryUnknown: the runtime refused the Oh My Pi resume, having started
	// nothing, because the pod it would keep cannot show that its Oh My Pi takes --resume-in-cwd
	// (runtime.ErrResumeDirectoryUnknown): a pod an earlier release made on another image. Without
	// the flag the session could run in the directory it was saved in. Nothing of the session was
	// deleted, and its store still holds it.
	SessionLossResumeDirectoryUnknown SessionLoss = "resume-directory-unknown"

	// SessionLossBackendChanged leaves the transcript for the backend that wrote it.
	// SessionLossClaudeRoleChanged avoids resuming with the earlier role's system prompt.
	SessionLossBackendChanged    = SessionLoss(worksession.BackendChanged)
	SessionLossClaudeRoleChanged = SessionLoss(worksession.ClaudeRoleChanged)
)

// Claim is one role claim as the supervisor holds and persists it.
type Claim struct {
	Token                   claim.Token
	Project                 string
	Tree                    string
	Issue                   string
	Role                    claim.Role
	Generation              uint64
	TreeEpoch               uint64
	WakePlace               *wakepace.SavedPlace `json:"-"`
	Session                 string
	SessionFile             string
	AnsweredModel           string `json:"-"`
	CompletedPhase          PhaseCompletion
	WorkRevision            WorkRevision
	WorkRevisionOp          string
	WorkAdvance             WorkAdvance
	CompletionWrite         PhaseCompletion
	SessionAgent            plan.AgentID
	StepSuspended           bool
	Abandoned               AbandonedSession
	SessionRun              SessionRun
	EndedWork               EndedWork
	ServingGeneration       uint64
	GivenEntry              int64
	ServedEntry             int64
	RoleEntries             RoleEntries
	Handshake               EntryHandshake
	ServingCheckLook        CheckLook
	ServingRetroRun         RetroRun
	LastStartRow            int64
	Start                   StartWork
	DeliveredRows           []int64
	Locator                 *runtime.Locator
	WorkingRepository       *ghrepo.Repository
	Enrollment              *Enrollment
	PodSessionRegistered    string
	State                   ClaimState
	Budgets                 Budgets
	LaunchFailureTimes      []time.Time
	Readmissions            Readmissions
	Failure                 string
	PodEnd                  string
	FailureCause            FailureCause
	FailedAt                time.Time
	LeakCheckCause          string
	PendingCause            FailureCause
	Pending                 *Delivery
	LastTurnStart           time.Time
	LastTurnEnd             time.Time
	TurnOutcomes            []TurnOutcome
	LastDeathCause          string
	LastDeathAt             time.Time
	LastStartFailure        string
	LastStartFailureAt      time.Time
	LastReady               time.Time
	BootTokenHash           []byte
	CapabilityHash          []byte
	UncertainStreak         int
	SuspendedBy             SuspendSource
	SuspensionHeld          bool
	SuspensionHeldBy        SuspendSource
	SuspensionHeldStep      bool
	SessionLost             SessionLoss
	Compacting              bool
	ProcessGone             bool
	DeathCharged            bool
	ProcessEnded            EndedProcess
	StartOwedSince          time.Time
	StartOwedGeneration     uint64
	PodReplacement          PodReplacementHold `json:"-"`
	MessageMarkAt           time.Time
	SignOffMarkRow          int64
	SignOffMarkAt           time.Time
	SignOffMarkEntry        int64
	AwaitsPod               *runtime.Locator
	AwaitsPodSince          time.Time
	RegisteredPods          RegisteredPods
	PluginContract          int
	PluginRelaunchFor       int
	AgentResumeGeneration   uint64
	ReviewLaunchHead        string
	ReviewLaunchGeneration  uint64
	LaunchProfile           string
	UpdateRound             string
	UpdateReasons           string
	UpdateRepository        ghrepo.Repository
	UpdateOpenedAt          *time.Time
	UpdateTaskedAt          *time.Time
	UpdateSignalledAt       *time.Time
	UpdateHead              string
	UpdateToldAt            *time.Time
	UpdateLeftRound         string
	ProviderErrorRun        int
	Step                    StepRecord
	ActivityAt              time.Time
	ActivityBackground      bool
	ActivityBackgroundSince time.Time
	ActivityKinds           []string
	ActivityNextReminderAt  time.Time
}

// EntryHandshake is the handshake between the daemon and a claim's worker over one phase entry:
// the entry, the issue generation the entry's task was of (Delivery.Generation), when a task of
// that entry was first queued to the claim (the first such Delivery.QueuedAt) and when a turn of
// the claim's worker first confirmed a task of it (the first such Delivery.ConfirmedAt). The zero
// value names no entry, and a zero ConfirmedAt is an entry no turn has confirmed a task of.
type EntryHandshake struct {
	Entry       int64
	Generation  uint64
	QueuedAt    time.Time
	ConfirmedAt time.Time
}

func (h EntryHandshake) queued(entry int64, generation uint64, at time.Time) EntryHandshake {
	if h.Entry == entry && h.Generation == generation {
		return h
	}
	return EntryHandshake{Entry: entry, Generation: generation, QueuedAt: at}
}

func (h EntryHandshake) confirmed(d Delivery) EntryHandshake {
	if d.Entry == 0 || d.Role != "" || d.Entry != h.Entry || d.Generation != h.Generation ||
		d.ConfirmedAt.IsZero() || !h.ConfirmedAt.IsZero() {
		return h
	}
	h.ConfirmedAt = d.ConfirmedAt
	return h
}

func (h EntryHandshake) unconfirmed(d Delivery) (EntryHandshake, bool) {
	if d.Entry == 0 || d.Role != "" || d.Entry != h.Entry || d.Generation != h.Generation ||
		d.ConfirmedAt.IsZero() || !d.ConfirmedAt.Equal(h.ConfirmedAt) {
		return h, false
	}
	h.ConfirmedAt = time.Time{}
	return h, true
}

// StepRecord is the claim's record of its agent's last step: the last call the agent made, when
// the daemon saw it, and when the turn that call belongs to began (INFRA-1274). The backstop that
// ends a turn whose agent has stopped stepping reads this and guesses nothing. The call it names
// is replaced by the next call and cleared by nothing, so after a recovery — the hung process
// ended, the claim relaunched, a turn begun on the replacement — it still names the call that
// was open when the agent stopped.
//
// It is no part of a machine's state. The frames it is built from arrive between a machine's
// writes, and a machine's in-memory claim does not carry them, so one write of the whole claim
// would erase every step seen since that machine read it. The store writes these columns through
// a narrow call of their own for that reason.
type StepRecord struct {
	At            time.Time
	TurnStartedAt time.Time
	Tool          string
	CallID        string
	ArgsBytes     int
	ArgsHash      string
	StartedAt     time.Time
	EndedAt       time.Time
}

// The two kinds of round Claim.UpdateRound spells, each with what identifies it: a pod's, which
// every role claim of one issue shares, and one claim's own plugin round. They are here, beside
// the field, because a round is matched in this package and written in internal/daemon's sweep
// (openPodUpdate), which recognises the rounds it must carry by them.
//
// The round's id is the one record of its kind: PodRound is how a pod's is written, the prefix
// above all that is left of how a plugin round was written, since nothing of this release writes
// one, InPodRound and InPluginRound how a claim's round is read, and IsPodRound and IsPluginRound
// how a round id is read on its own. Nothing else carries the kind beside the id, so nothing can
// disagree with it.
//
// No daemon on this release writes a plugin round: the stale-plugin lane relaunches a stale
// process and asks its worker nothing (plugin.go's refreshPlugin). The plugin half of this is
// how a claim a daemon of an earlier release left in such a round is found and taken out of it
// (endCurrentPluginRound, the end the sweep posts), and it stays until no daemon that can write
// one is left to restart from.
const (
	PodRoundPrefix    = "pod:"
	PluginRoundPrefix = "plugin:"
)

// PodRound is the round id of the drift round of the pod with this uid, which every claim of that
// pod shares.
func PodRound(pod string) string { return PodRoundPrefix + pod }

// InPodRound and InPluginRound say which kind of round this claim is in; both are false for a
// claim in no round at all. IsPodRound and IsPluginRound ask the same of a round id on its own,
// so the words and the claim's own reading can never part company. IsPodRound is the one with
// callers that have a round before any claim holds it (LeftPodRound, asked about a round the
// claim may not record and answering for a pod round alone, so the empty round nobody is in is
// no round it left; the workflow's idle rule, reading a round it was handed); IsPluginRound
// is reached through InPluginRound alone, since the deletion of the plugin round left no caller
// holding such an id on its own.
//
// The number a plugin round's id carries after `plugin:` is the daemon's contract number and not
// the worker's: the round was opened by a daemon over a claim whose plugin spoke something else,
// and the id records the contract that daemon spoke, which is what the claim's process had to
// reach rather than what it had. So `plugin:59` in a claims row or a log line names a daemon at
// 59 and says nothing of the worker's own contract, and a reader who takes it for the worker's
// reads it backwards. No case asserts this wording: a test that pins prose goes red at every
// rewording and proves nothing of behaviour (dispatch://INFRA-2694).
func (c Claim) InPodRound() bool { return IsPodRound(c.UpdateRound) }

func (c Claim) InPluginRound() bool { return IsPluginRound(c.UpdateRound) }

func IsPodRound(round string) bool { return strings.HasPrefix(round, PodRoundPrefix) }

func IsPluginRound(round string) bool { return strings.HasPrefix(round, PluginRoundPrefix) }

// LeftPodRound is whether this claim left the pod round named: that round's pod died and the
// claim was started again in another one while the round was still recorded on it. The work the
// round asks about went with the dead pod's disk, so the process now running takes no part in
// that round at all: it cannot answer for that work. The claim's part stands as the dead pod
// left it, answered or not, until the round ends.
//
// It takes the round rather than reading the claim's own, because the two are not always the
// same question and the difference decides whether a disk is deleted. A claim that left round X
// and that round Y's own open has not reached yet still records X, and it is no claim of Y that
// has left: Y has asked it nothing, and it holds Y's pod until Y does. Read of the claim's own
// round instead, such a claim would stop holding Y's pod, and Y could delete a disk the claim
// still had unpushed work on. UpdateLeftRound is written for a pod round alone
// (leftPodRoundAt), so the two equalities here are the whole question.
//
// It is read from the round's own record and from nothing else (UpdateLeftRound, written by
// leftPodRoundAt where the launch records the pod its process came up in). Derived from the
// locator, it would be a fact about where the claim's process is now rather than about the
// round: a suspension clears the locator (letGo), the claim would read as one that had never
// left, and the answer its new pod's process gives late would be taken for the round.
//
// It is exported because internal/daemon's sweep asks the same question of the same record when
// it decides whom a replacement still waits for, and one predicate is what keeps the two from
// drifting apart.
func (c Claim) LeftPodRound(round string) bool {
	return IsPodRound(round) && c.UpdateRound == round && c.UpdateLeftRound == round
}

// HoldsSession is whether session is the one the claim holds. The claim holds its session as the
// store keeps it: register records the session of a registration Handle gave through the store's
// rule, and a restart reads it back so. A session is compared as the store would keep it
// (storetext.Text), because internal/api and internal/daemon ask this with a session of their own
// — an API request's, a notice's recipient — which no Handle has given through the rule, and an
// agent whose session id holds a NUL is the claim's own agent before a restart and after one.
func (c Claim) HoldsSession(session string) bool { return c.Session == storetext.Text(session) }

// Slot is the slot of its pod that the claim's process runs in (claim.Token.Slot): the name of
// its agent, which several claims of one role in one pod hold apart (`implementer`,
// `implementer-2`), and its role's own name where the token names no slot, as a start of an
// issue's role runs in its role's slot. It reads the role only then, since a claim's role changes
// as its agent re-roles and its slot does not.
func (c Claim) Slot() claim.Agent {
	if slot, ok := c.Token.Slot(); ok {
		return slot
	}
	return claim.Agent(c.Role)
}

// OpenTurnOf is the start of the turn two turn times show open, and whether they show one: the
// last turn began after the last turn ended (lastTurnStart, lastTurnEnd). A start and an end at
// the same moment read as closed. This is the one reading of the two times; Claim.OpenTurn reads a
// claim's own two through it, and the machine's own turnOpen adds the working state to it.
func OpenTurnOf(lastTurnStart, lastTurnEnd time.Time) (start time.Time, open bool) {
	return lastTurnStart, lastTurnStart.After(lastTurnEnd)
}

// OpenTurn is the start of the turn the claim's times show open, and whether they show one: it
// reads the claim's two times (Claim.LastTurnStart, Claim.LastTurnEnd) through OpenTurnOf.
func (c Claim) OpenTurn() (start time.Time, open bool) {
	return OpenTurnOf(c.LastTurnStart, c.LastTurnEnd)
}

// EndedProcess is a claim's record of the end of the process it records (Claim.ProcessEnded): At,
// when a report first found that process gone, and Generation, the launch the process was. The
// three turn times are the undo of the turn a decision on that end closed (closeEndedTurn): the
// start of that turn (TurnStart), the end the decision dated it at (TurnClosedAt) and the end the
// claim's last turn had before (TurnEndBefore). TurnClosedAt is zero where no decision closed a
// turn. A verdict that then finds the process running puts that end back, and only over that one
// turn as the decision left it (outlivedEnd): a turn begun since, or ended since, is its own.
type EndedProcess struct {
	At            time.Time
	Generation    uint64
	Incarnation   string
	TurnStart     time.Time
	TurnClosedAt  time.Time
	TurnEndBefore time.Time
}

// ProcessEndedAt is when a report first found gone the process the claim records, and the zero
// time where the claim records no process, or its record of an end is of another launch's
// (Claim.ProcessEnded). It is the one reading of the record, which the slots reading takes
// (record.HolderClaimsOf) and the store's read of a holder's claims takes in SQL
// (record.Store.HolderClaims).
func (c Claim) ProcessEndedAt() time.Time {
	if c.Locator == nil || c.ProcessEnded.Generation != c.Generation || c.ProcessEnded.Incarnation != c.Locator.Incarnation {
		return time.Time{}
	}
	return c.ProcessEnded.At
}

// OwedStartSince is the raise time of the start still owed at this launch, and zero for a stopped
// claim or a queue record an earlier writer left beside another launch (Claim.StartOwedGeneration).
func (c Claim) OwedStartSince() time.Time {
	if IsGone(c.State) || c.StartOwedGeneration != c.Generation {
		return time.Time{}
	}
	return c.StartOwedSince
}

// MessageMarked is whether the claim's message mark stands (Claim.MessageMarkAt): a wake for a
// waiting Envoy message marked it, and the role has started no turn since, which would have read
// that message. It is the one statement of when a mark stands; the queue a paced wake waits in
// reads it (WakeQueue), and so does the line a message wake writes as it runs (wakeRan).
func (c Claim) MessageMarked() bool {
	return !c.MessageMarkAt.IsZero() && c.MessageMarkAt.After(c.LastTurnStart)
}

// SignOffMarked is whether the claim's sign-off mark stands (Claim.SignOffMarkRow): it has not
// ended, the row that wrote it is still the newest start row run against the claim (LastStartRow),
// and the merger's session has been neither ready nor in a turn since the row was made. The next
// start of the merger, a held merge's retry or an unsigned re-entry into merging, runs a row of its
// own, which must not read that mark. A relaunch of the same launch runs no row, the boot's or the
// release of a launch a pause held, so it keeps the mark; a launch that failed or whose work the
// issue left ends it (endSignOffMark).
func (c Claim) SignOffMarked() bool {
	return c.SignOffMarkRow != 0 && !c.SignOffMarkAt.IsZero() && c.SignOffMarkRow == c.LastStartRow &&
		c.SignOffMarkAt.After(c.LastReady) && c.SignOffMarkAt.After(c.LastTurnStart)
}

func (c *Claim) endSignOffMark() {
	c.SignOffMarkAt = time.Time{}
}

// EndSignOffMark ends the sign-off mark of start row row (endSignOffMark) where the claim holds
// it, and writes the claim: the outbox's end of a start whose work the issue left before the
// claim was brought back, which reaches no decision that ends it (startLeft).
func (m *Machine) EndSignOffMark(ctx context.Context, row int64) error {
	m.mu.Lock()
	defer m.unlock()
	if err := m.rereadWait(); err != nil {
		return err
	}
	if row == 0 || m.claim.SignOffMarkRow != row || m.claim.SignOffMarkAt.IsZero() {
		return nil
	}
	m.claim.endSignOffMark()
	return m.persist(ctx)
}

// RuleMayResume says whether the rule may resume this suspended claim: every suspension but one
// that holds (SuspendSource.Holds), which holds until a resume lifts it — the operator's, or for
// the controller's suspension the controller's (HeldAgainst). A claim the project release stopped
// is among them, so the boot's start of it and the controller keeper both resume it.
func (c Claim) RuleMayResume() bool {
	return c.State == StateSuspended && !c.SuspendedBy.Holds()
}

// PassedOverByRound is whether a pod update round passes over this claim by R1's rule, read of
// the claim alone. The round does not ask such a claim, does not wait for it, and does not wake or
// resume it (dispatch://INFRA-4109 R1). It is every suspension the rule may resume
// (RuleMayResume): a suspension by the daemon, by a root's exit, by an idle release, by the
// project release, or by an unknown source. Such a claim runs no process and no turn in the pod,
// so an ask reaches no session. A wake or a resume for the ask would override the reason the
// daemon stopped the claim. An idle-released pod is not woken to be asked, because it holds no turn
// to interrupt. A claim the project release stopped comes back only at the daemon's next boot
// (SuspendedByProjectRelease), so a round that waited for its answer would wait for that boot; its
// stop also takes it out of the round it was in (leaveRoundForRelease).
//
// The round makes one exception that the claim does not carry: a claim a project's pause stopped
// is suspended released too, and the round asks it once its agent is ready and waits for it while
// the daemon's podHolds.owes in internal/daemon holds (internal/daemon's roundClock.passesOver,
// which reads this method and that rule). PublishUpdateAsk still refuses an ask to every claim this
// method names, a claim the pause stopped included: a publish to a role with no holder raises a
// role wake, and the sweep asks a claim only once its agent is ready, when the claim is no longer
// suspended.
//
// A suspension that holds (SuspendSource.Holds: the operator's or the controller's) is not passed
// over. A person's suspend route and the boot's session-conflict suspension record the operator's.
// A fresh session records its caller's: the operator's for the operator's `legion claims retry
// --fresh-session` (api's retryClaim), and the controller's for the fresh_session of its `legion`
// tool (api's claimFreshSession). The controller's suspend through that tool records its own.
// Each holds the round until a resume lifts it (dispatch://INFRA-2981 R5, RuleHolds).
// internal/daemon's roundAsks (through roundClock.passesOver) and PublishUpdateAsk both read this
// method, so the ask, the wait and the publish state R1's rule once.
func (c Claim) PassedOverByRound() bool {
	return c.RuleMayResume()
}

// Released is whether the claim is the one suspension a wake brings back: the daemon released its
// idle issue pod, so the claim keeps its session, its phase and its pending task, and the next
// wake for its role resumes it (SuspendedByReleased). Every rule that acts on a released claim —
// the wakes, the notice routing, a reader in a transaction and the role-holder publication (each
// through HoldsRole), the stranded report, a release the store cancelled — reads it here rather
// than spelling the pair out again. A claim the project release stopped is not one: the daemon's
// next boot starts it (ProjectReleased), and no wake brings it back but one, the wake of a closed
// tree root's architect for a retro's finding (workflow's retroWake), whose start the release
// holds until that boot; it holds its role as a released claim does (HoldsRole).
func (c Claim) Released() bool {
	return c.State == StateSuspended && c.SuspendedBy == SuspendedByReleased
}

// ProjectReleased is whether the project release stopped the claim and the claim waits, as it
// left it, for the daemon's next boot, which starts it where its issue still runs it, except a
// claim the boot leaves to its stopped task's restart (workflow's LeftToTaskRestart)
// (SuspendedByProjectRelease). The rules that read it treat it as they treat a released claim
// where the claim's role is concerned — the notice routing, a reader in a transaction and the
// role-holder publication keep its role (HoldsRole) — and do not wake it, since the boot is what
// brings it back, but for one wake: a message to the role topic of a closed tree root's architect
// while its tree takes a retro's wake queues that wake's start (workflow's retroWake), which the
// release holds until the boot, and which the boot finds queued and takes as the claim's one start.
func (c Claim) ProjectReleased() bool {
	return c.State == StateSuspended && c.SuspendedBy == SuspendedByProjectRelease
}

// ExitSuspended is whether the claim is one its agent's own exit suspended (SuspendedByExit): a
// tree root's architect, the one role an exit suspends rather than retires, which a delivery, a
// role message or a task resumes by rule. The outbox's wake for a delivery (internal/daemon's
// claimWakeOf) and the workflow's wake on a listener's report (listenerWake) each read it here
// rather than spelling the pair out again.
func (c Claim) ExitSuspended() bool {
	return c.State == StateSuspended && c.SuspendedBy == SuspendedByExit
}

// RuleHolds is whether a suspension that holds blocks a daemon rule: the claim is suspended by the
// operator or the controller, or such a suspension is held for its agent's turn. Holder says which
// of the two.
func (c Claim) RuleHolds() bool {
	return c.Holder().Holds()
}

// StepSuspends is whether a step preparation's suspension stands over this claim now: the claim is
// suspended for its step's own agent with the mark (Claim.StepSuspended), or such a suspension is
// held for its agent's turn (SuspensionHeldStep), which the claim reads StepSuspended false for
// while the turn runs. A start that names no agent reads it from one snapshot to leave the claim for
// its step's own agent rather than resuming the session another agent holds (the daemon's outbox).
func (c Claim) StepSuspends() bool {
	return c.StepSuspended && c.State == StateSuspended || c.SuspensionHeldStep
}

// HeldAgainst is the refusal of a request the project's controller asks (by) that the operator's
// own suspension stands over, held for the agent's turn or landed: ErrOperatorHolds, since only
// the operator lifts that suspension. Such a request would lift the hold (a resume), take it over
// or change nothing (a suspend), or end or restart the agent under it (a stop, a retry, a fresh
// session), so it is refused with nothing of the claim changed. It is nil for every other asker:
// the operator, whom nothing outranks, and the daemon and a release, whose request suspendRequest
// hands a held suspension's own source.
func (c Claim) HeldAgainst(by SuspendSource) error {
	if by == SuspendedByController && c.Holder() == SuspendedByOperator {
		return ErrOperatorHolds
	}
	return nil
}

// Holder is who the suspension over this claim's agent is for: the held one's asker while one is
// held, the recorded source while the claim is suspended, and "" otherwise. It is exported for the readers
// that name a hold to whoever must lift it (the daemon's pod-update notice, a production check's
// look), so each names the holder this machine decides by.
func (c Claim) Holder() SuspendSource {
	if c.SuspensionHeld {
		return c.SuspensionHeldBy
	}
	if c.State == StateSuspended {
		return c.SuspendedBy
	}
	return ""
}

// RuleHoldError says why a start or outbox delivery waits: the suspension that holds, which only
// a resume ends — the operator's for the operator's suspension, and the controller's or the
// operator's for the controller's. A holder neither of those two is no wait this names: the error
// names that holder rather than the resume of some other one.
func (c Claim) RuleHoldError() error {
	switch holder := c.Holder(); holder {
	case SuspendedByController:
		return fmt.Errorf("the claim is suspended by %s; its agent waits for the controller's or the operator's resume: %w", SuspendedByController, ErrHeldByController)
	case SuspendedByOperator:
		return fmt.Errorf("the claim is suspended by %s; its agent waits for the operator's resume: %w", SuspendedByOperator, ErrHeldByOperator)
	default:
		return fmt.Errorf("the claim is held by %q, which is no source whose suspension holds, so no resume its agent waits for can be named", holder)
	}
}

// ClaimView is a claim as its machine last published it (Machine.View), with what only the decision
// in flight knows.
type ClaimView struct {
	Claim
	Stopping    bool
	OwedStops   []PauseStop
	WakeWaiting *WakeWaiting
}

func (c Claim) treeRoot() bool { return claim.IsTreeArchitect(c.Role, c.Issue, c.Tree) }

// Event is everything that reaches a machine: RuntimeObservation, StreamHello, StreamTurnStart,
// StreamTurnEnd, StreamPromptResult, StreamClosed, StreamLateRefusal,
// PromptAcked, PromptRefused, Timer, StalePlugin, PodUpdateOpen, PodUpdateEnded,
// PodUpdateSignalled, ResumePause, and the requests. The transition table has a row or a named
// ignore for every one in every state.
type Event interface{ isEvent() }

// Store is the persistence a machine writes through. A claim and its pending delivery are
// written separately: the delivery changes on every send, the claim far less often.
type Store interface {
	AdmitClaim(ctx context.Context, c Claim) (Claim, error)
	CheckLaunch(ctx context.Context, c Claim) error
	PutClaim(ctx context.Context, c Claim) error
	PutDelivery(ctx context.Context, token claim.Token, d Delivery) error
	PutClaimAndDelivery(ctx context.Context, c Claim, d Delivery) error
	RetireDelivery(ctx context.Context, c Claim, deliveryID string) error
	MarkDeliveryRan(ctx context.Context, token claim.Token, deliveryID string) error
	PutClaimStep(ctx context.Context, token claim.Token, step StepRecord) (bool, error)
	HoldPodReplacement(ctx context.Context, token claim.Token, round string, opened time.Time, hold PodReplacementHold) (bool, error)
	ReleasePodReplacement(ctx context.Context, token claim.Token, hold PodReplacementHold) error
	HoldSessions(ctx context.Context, project string, token claim.Token, holds []Hold) ([]claim.Token, error)
	ClaimHolds(ctx context.Context, project string, token claim.Token) ([]Hold, error)
	ReleaseHolds(ctx context.Context, c Claim, holds []Hold) ([]Hold, error)
	ReadClaim(ctx context.Context, token claim.Token) (Claim, bool, error)
}

// LaunchCaller is the caller kind (githubrate.WithCaller) of every GitHub call a launch makes
// (Machine.start): its spec's reads, a reviewer's base among them, and the runtime's mints of the
// launch's credentials. The daemon's rate reading counts a launch's calls on each installation by
// it; a read inside the launch that names a narrower kind (the role file's) keeps that one.
const LaunchCaller = "launch"

// Specs builds the part of a launch the claim does not carry — the pane's environment, its
// secrets, its prompt, its workspace. The machine fills in who the launch is for: the claim's
// identity, the generation, the boot token, and the session file a resume continues.
type Specs interface {
	SpawnSpec(ctx context.Context, c Claim) (runtime.SpawnSpec, error)
}

// EngineSpecs builds the runtime launch for a reserved engine session.
type EngineSpecs interface {
	EngineSpawnSpec(ctx context.Context, claim Claim, start runtime.SessionStart) (runtime.SpawnSpec, error)
}

// Clock is time as a machine sees it.
type Clock interface {
	Now() time.Time
	AfterFunc(d time.Duration, f func()) Cancel
	At(at time.Time, f func()) Cancel
	Sleep(ctx context.Context, d time.Duration) error
}

// KindClock is a Clock that is also told the kind of each timer a machine arms on it (arm,
// armAt), for a test's clock: two kinds can be armed for one wait or one moment, so a clock that
// fires one kind must be told it. A machine whose Clock is not one arms through AfterFunc and At.
type KindClock interface {
	AfterFuncKind(kind TimerKind, d time.Duration, f func()) Cancel
	AtKind(kind TimerKind, at time.Time, f func()) Cancel
}

// Cancel stops a scheduled callback.
type Cancel interface{ Stop() bool }

// RealClock is the wall clock.
type RealClock struct{}

func (RealClock) Now() time.Time { return time.Now() }

func (RealClock) AfterFunc(d time.Duration, f func()) Cancel { return time.AfterFunc(d, f) }

func (RealClock) At(at time.Time, f func()) Cancel { return time.AfterFunc(time.Until(at), f) }

func (RealClock) Sleep(ctx context.Context, d time.Duration) error { return backoff.Sleep(ctx, d) }

// Timeouts are every wait a machine times.
type Timeouts struct {
	Boot                  time.Duration
	RegistrationIntervals int
	RPC                   time.Duration
	Probe                 time.Duration
	Stop                  time.Duration
	LaunchBackoff         time.Duration
	ClaimWrite            time.Duration
}

// PendingTaskHold is the hold source a claim's machine names its pending task by when it asks
// Deps.DeliveryWaits whether that task waits, and when it ends that hold (Deps.DeliveryHoldEnds).
// A machine holds at most one pending task, so one source serves it, whatever id the task carries.
const PendingTaskHold = "the claim's pending task"

type ClaimEndKind uint8

const (
	ClaimEndFailed ClaimEndKind = iota + 1
	ClaimEndExited
	ClaimEndStopped
)

// Deps is what a machine is built from.
type Deps struct {
	Runtime  runtime.Runtime
	Conns    runtime.Conns
	Store    Store
	Specs    Specs
	Clock    Clock
	Log      *slog.Logger
	Limits   Limits
	Timeouts Timeouts

	PrepareEngineLaunch func(context.Context, Claim) (runtime.SessionStart, error)
	EngineSpecs         EngineSpecs
	RecordEngineEnd     func(context.Context, Claim, string, string) error
	RecordEngineReceipt func(context.Context, Claim) error
	EngineOwnsIssue     func(context.Context, string) (bool, error)
	RecordClaimEnd      func(context.Context, Claim, ClaimEndKind) error

	ControllerSessionMaxAge time.Duration
	WakePace                WakePace
	RefreshGate             RefreshAdmitter
	PodStarts               *PodStarts
	PhaseRole               func(ctx context.Context, issue string) (claim.Role, error)
	Secrets                 Enroller
	Registrar               Registrar
	Registered              func(ctx context.Context, c Claim)
	RoleCommits             plan.RoleCommits
	DeliveryWaits           func(c Claim, reviews bool, source string) error
	DeliveryHoldEnds        func(c Claim, source string)
	ReviewHead              func(ctx context.Context, issue string, role claim.Role, token claim.Token) (string, error)
	FirstMessageKeepEnds    func(ctx context.Context, c Claim) (time.Time, error)
	StepStands              func(ctx context.Context, c Claim, d Delivery) (bool, error)
	WaitHolds               func(ctx context.Context, c Claim, d Delivery) (bool, error)
	WaitTaskCurrent         func(ctx context.Context, c Claim, id string) (bool, error)
	LookHolds               func(ctx context.Context, issue string, role claim.Role, look CheckLook, lookID string) (bool, error)
	RetroWakeHolds          func(ctx context.Context, issue string) (bool, error)
	RetroAfterCloseHolds    func(ctx context.Context, issue string, run RetroRun) (bool, error)
	RootHears               func(ctx context.Context, c Claim, d Delivery) (bool, error)
	RootTask                func(ctx context.Context, c Claim, d Delivery) (task string, kept, news []byte, err error)
	DesignNews              func(ctx context.Context, c Claim, d Delivery) (task string, news []byte, err error)
	TaskText                func(ctx context.Context, c Claim, d Delivery) (task string, news []byte, err error)
	WorkingCopy             func(ctx context.Context, c Claim, d Delivery) (task string, news []byte, err error)
	TreeClosable            func(ctx context.Context, c Claim) (bool, error)
	ClaimActivity           func(ctx context.Context, token claim.Token, generation uint64) (ActivityReport, bool, error)
	PluginContract          int
	PluginRelaunchable      bool
	NoPluginInstall         func(ctx context.Context, c Claim) (bool, error)
	ProjectReleaseHolds     func() bool
	PaneDataDirs            func(c Claim) []string
	TaskConfirmed           func(c Claim)
	RecordStartFailure      func(context.Context, claim.Token, StartObligation, uint64, string) (bool, error)
	LaunchStarted           func(c Claim) bool
	SessionLost             func(c Claim, cause SessionLoss, detail string)
	SessionStoreFault       func(c Claim, detail string)
	SessionGone             func(session string)
	RoleHolder              func(ctx context.Context, role string) (holder, state string, err error)
	StallBackstopped        func(c Claim, stop StallBackstopStop)
	ProviderErrorRunReached func(c Claim, reason string)
	ClaimWriteRefused       func(WriteRefusal)
	Paused                  func() (int64, bool)
	PauseStopped            func(ctx context.Context, c Claim, stop PauseStop) error
	WakeLetOut              func(token claim.Token, issue string, role claim.Role, at time.Time)
	WakeQueued              func(token claim.Token, issue string, role claim.Role)
	Worker                  func(context.Context) context.Context
	BoundWrite              func(ctx context.Context, acquire, write time.Duration) (context.Context, context.CancelFunc)
}

func (d Deps) check() error {
	for _, bound := range []struct {
		name  string
		value int
	}{
		{"Limits.LaunchFailures", d.Limits.LaunchFailures},
		{"Limits.PromptFailures", d.Limits.PromptFailures},
		{"Limits.PromptRetires", d.Limits.PromptRetires},
		{"Timeouts.RegistrationIntervals", d.Timeouts.RegistrationIntervals},
		{"PluginContract", d.PluginContract},
	} {
		if bound.value < 1 {
			return fmt.Errorf("supervise: %s must be at least 1, got %d", bound.name, bound.value)
		}
	}
	for _, wait := range []struct {
		name  string
		value time.Duration
	}{
		{"Timeouts.Boot", d.Timeouts.Boot},
		{"Timeouts.RPC", d.Timeouts.RPC},
		{"Timeouts.Probe", d.Timeouts.Probe},
		{"Timeouts.Stop", d.Timeouts.Stop},
		{"Timeouts.LaunchBackoff", d.Timeouts.LaunchBackoff},
	} {
		if wait.value <= 0 {
			return fmt.Errorf("supervise: %s must be positive, got %s", wait.name, wait.value)
		}
	}
	return nil
}

const defaultClaimWrite = 5 * time.Second

const defaultClaimAcquire = 30 * time.Second

func (d *Deps) claimWrite() time.Duration {
	if d.Timeouts.ClaimWrite <= 0 {
		return defaultClaimWrite
	}
	return d.Timeouts.ClaimWrite
}

// RefusedError is a request the claim does not allow — the answer an API route gives its caller
// instead of pretending the request happened. A refusal the transition table makes is the claim's
// state refusing the request, and says which state and why (Reason). One an action makes is about
// something else — a delivery already pending, the claim being its tree's root — and carries the
// sentinel a caller can act on (Err: ErrDeliveryPending, ErrRootStop), which is what it says.
type RefusedError struct {
	State   ClaimState
	Request string
	Reason  string
	Err     error
}

func (e *RefusedError) Error() string {
	if e.Err != nil {
		return fmt.Sprintf("%s refused: %v", e.Request, e.Err)
	}
	return fmt.Sprintf("%s refused: the claim is %s (%s)", e.Request, e.State, e.Reason)
}

func (e *RefusedError) Unwrap() error { return e.Err }

// ErrDeliveryPending is a delivery refused because the claim already holds one: a wait, not a
// fault — the claim takes the next task once its pending delivery's turn is over, so the caller
// asks again later.
var ErrDeliveryPending = wait.New("a delivery is already pending")

// ErrRootStop is a stop of the tree's root claim that is not its tree's close, refused in every
// state: the root ends only with its tree. The refusal adds what stops the root's process instead,
// where one runs.
var ErrRootStop = errors.New("the tree's root claim ends only when its tree closes")

// ErrForeignUpdateRound is a ready_for_update that names a round the claim is not in: the round
// it answers for was replaced while its worker worked, or the claim is in no round at all. The
// answer counts for the round whose task the worker read and for no other, so it is refused
// rather than recorded against a round nobody asked this worker about (podUpdateSignalled). The
// refusal adds both rounds and what the worker does next.
var ErrForeignUpdateRound = errors.New("the answer names an update round this claim is not in")

// ErrLeftPodRound is a ready_for_update from a claim the daemon started again in another pod
// than the one its round was opened over (Claim.LeftPodRound). The answer says the round's work
// is pushed, and the process that gives it never held that work: it came up in a pod the round
// asks nothing of. It is refused rather than counted for a pod nobody pushed for. The refusal
// adds the round the claim left and what the worker does next.
var ErrLeftPodRound = errors.New("the answer comes from a process in another pod than the update round's own")

// ErrRetryNotTheController is the operator's retry of the daemon's own controller, which the
// controller keeper retries instead (askedRetry). The refusal adds who retries that agent.
var ErrRetryNotTheController = errors.New("the operator's retry does not relaunch the daemon's controller")

// ErrHeldByOperator is the daemon's start or task meeting an operator's suspension, which no rule
// overrides (Claim.RuleHolds): a wait, ended only by the operator's resume. RuleHoldError wraps it
// for the outbox log.
var ErrHeldByOperator = wait.New("the suspension holds until the operator resumes the agent")

// ErrHeldByController is ErrHeldByOperator for the project's controller's suspension, which holds
// as the operator's does (SuspendSource.Holds): a wait, ended by the controller's resume or the
// operator's. RuleHoldError wraps it for the outbox log.
var ErrHeldByController = wait.New("the suspension holds until the controller or the operator resumes the agent")

// ErrOperatorHolds is a request of the project's controller's refused because the operator's own
// suspension is over the agent (Claim.HeldAgainst): the resume would lift it, the suspension would
// take it over, and the stop would end the agent under it, which a retry then relaunches. Each
// overrides a decision the operator made and only the operator undoes, so each is refused, and
// nothing of the claim changes. The refusal is no wait: nothing the daemon does ends it, and the
// controller asks the operator instead.
var ErrOperatorHolds = errors.New("the operator's suspension holds the agent, and only the operator's resume lifts it")

// ErrNoSuchDelivery is the store's refusal of a write fenced on a delivery's id — a retirement
// (Store.RetireDelivery) or the mark of a prompt's clean result (Store.MarkDeliveryRan) — where
// the claim's row holds no delivery at all. It is named here, rather than matched as a string
// where the refusal is read, because internal/store imports this package and so cannot be
// imported back: the store's refusals can only carry an identity this package owns. It is a
// sentinel so that a caller can tell a retirement the store has already made — a commit whose
// answer a broken connection lost, made again and finding nothing left to delete — apart from any
// other failure of that write, which is the difference between a claim that is settled and one
// whose write is still owed. The mark meets it where the store retired the delivery before the
// result came, and writes nothing then: the retirement that follows reads the refusal
// (markDeliveryRan, retirePending).
var ErrNoSuchDelivery = errors.New("the claim holds no such delivery")

// ErrOtherDelivery is the store's refusal of a write fenced on a delivery's id — a retirement, or
// the mark of a prompt's clean result (Store.MarkDeliveryRan) — whose claim row holds a delivery
// under another id than the one the write names. Because pending_task_deliveries is keyed on the
// claim, a delete that removes no row says one of two things, and they call for opposite answers:
// the row holds nothing, which is the retirement this daemon already made (ErrNoSuchDelivery), or
// it holds another delivery, put there by a write whose answer the claim-write bound cut off and
// which committed all the same, so the store holds B where memory holds A. The mark meets it in
// the same case, and writes nothing over B: the retirement of A that follows is what reads the
// refusal (markDeliveryRan, retirePending).
//
// The two are told apart because reading the second as a retirement already made would drop A
// from memory and leave B stored: a delivery no machine holds, unconfirmed and never retired,
// whose kept decisions nothing releases. So it is a failure of the write like any other, and it
// is a sentinel of its own that does not wrap ErrNoSuchDelivery, so that a caller asking
// errors.Is for the retirement already made never catches this instead. It is named in this
// package for the reason ErrNoSuchDelivery is: internal/store imports this package and so
// cannot be imported back.
var ErrOtherDelivery = errors.New("the claim's row holds another delivery")

// ErrEvicted means the retired machine is no longer allowed to make decisions.
var ErrEvicted = errors.New("the retired claim machine was evicted")

// Machine is one claim's decision owner.
type Machine struct {
	mu              sync.Mutex
	ctx             context.Context
	deps            Deps
	log             *slog.Logger
	claim           Claim
	onDurableState  func(Claim, ClaimState)
	evicted         atomic.Bool
	evictionWaiting atomic.Bool
	onQuiescent     func(*Machine)

	keptPlace wakepace.KeptPlace

	timers                map[TimerKind]armed
	seq                   uint64
	send                  *sending
	lastSend              *sending
	helloDuringSend       bool
	heldSend              string
	unansweredPrompt      unansweredSend
	unsaved               bool
	owedWrite             *owedClaimWrite
	rowState              ClaimState
	refusal               *claimRefusal
	rereadOwed            string
	rereadDropped         map[eventKind]int
	writesWaitUntil       time.Time
	askDelivered          string
	awaitingRecord        afterRecord
	sentThrough           uint64
	markedThrough         uint64
	prompts               sentPrompts
	openCalls             map[string]openCall
	steppedAt             time.Time
	answer                atomic.Pointer[sessionAnswer]
	sessionFrom           uint64
	lostCause             SessionLoss
	launchProfiles        atomic.Pointer[launchProfileAt]
	reviewRaising         bool
	reviewRaisedFor       reviewAt
	reviewRefused         string
	committing            rolePhase
	refusedEarlierRelease uint64
	outstanding           *awaitedPrompt
	answeredBusy          string
	waitedOut             waitedOut
	shimCopy              shimCopy
	ranTask               string
	completedTask         string
	workAdvance           WorkAdvance
	restoredDoubt         restoredDoubt
	carryPending          bool
	turnOutcomeFailed     bool
	turnOutcomeDecided    func()
	askFirst              bool
	unansweredAsks        int
	held                  *RequestSuspend
	heldLaunch            bool
	staleRelaunch         *string
	turnRepoint           *runtime.Observation
	busyTurn              bool
	turnsDelivery         string
	turnStartRead         bool
	cutTurnOf             string
	replaced              string
	carried               sentences
	compacting            *compacting
	lostCompaction        *compacting
	heldStopBack          ClaimState
	processGone           bool
	goneDeath             runtime.Observation
	previous              *runtime.Locator
	stopUnconfirmed       bool
	relaunch              *waitingRelaunch
	launchCheckWaiting    bool
	bootRelaunchOwed      bool
	startMu               sync.Mutex
	cancelStart           context.CancelCauseFunc
	startStopped          bool
	storeFaultTold        time.Time
	podRoundWaiting       bool
	awaitsPod             *podRoundWait
	registeredPods        RegisteredPods
	podLoad               *podHold
	podPark               *podHold
	wake                  *wake
	queueTold             bool
	parkedWake            parkedWake
	pluginRelaunch        *pluginIntent
	refreshCredit         *RefreshCredit
	identity              *heldIdentity
	enrollmentSent        bool
	heldNames             map[Hold]bool
	unheldDelivery        string
	refusalLogged         string
	unagedSession         string
	admitted              atomic.Pointer[admittedSession]
	registration          *podRegistration
	registrationRefused   registrationKey
	helloKey              helloKey
	stale                 map[string]bool
	goroutines            int
	idle                  *sync.Cond
	registrationEvents    atomic.Int64
	view                  atomic.Pointer[publishedView]
	stopping              bool
	decidingMu            sync.Mutex
	deciding              Event
	section               string
	launchWritten         chan struct{}
	answering             *answering
}

type answering struct {
	answer  chan error
	written chan struct{}
}

type sending struct {
	id         string
	generation uint64
	resulted   bool
}

type awaitedPrompt struct {
	id   string
	held bool
}

// LogValue logs the prompt by its id, "" for none: what it carried of news is the delivery's to
// show.
func (p *awaitedPrompt) LogValue() slog.Value {
	if p == nil {
		return slog.StringValue("")
	}
	return slog.StringValue(p.id)
}

type restoredDoubt struct {
	delivery string
	event    string
	due      time.Time
}

type unansweredSend struct{ delivery, request string }

const (
	doubtEventRefusedWrite = "refused claim write"
	doubtEventRestart      = "daemon restart"
	doubtEventQuestion     = "restart question"
	doubtEventUnanswered   = "unanswered prompt"
)

type armed struct {
	seq        uint64
	deliveryID string
	cancel     Cancel
	due        time.Time
}

// NewMachine builds the machine for one claim: a new one the spawn route just stored, or one the
// daemon read back at boot (build, which names a confirmation it finds in doubt there by the event
// "daemon restart"). A new claim holds no confirmed delivery, so its build finds none. A retired
// claim's row starts the machine with the answer its retirement kept (Claim.AnsweredModel), the one
// the machine that retired it named. ctx bounds the machine's own work — its timers and its sends.
func NewMachine(ctx context.Context, deps Deps, c Claim) (*Machine, error) {
	if err := deps.check(); err != nil {
		return nil, err
	}
	if deps.Log == nil {
		deps.Log = slog.Default()
	}
	m := &Machine{ctx: ctx, deps: deps, log: deps.Log.With("claim", string(c.Token))}
	m.idle = sync.NewCond(&m.mu)
	m.build(c, doubtEventRestart)
	if c.WakePlace != nil && deps.WakePace.Pacer != nil {
		var err error
		m.keptPlace, err = deps.WakePace.Pacer.Restore(*c.WakePlace)
		if err != nil {
			return nil, fmt.Errorf("restore claim %s wake position: %w", c.Token, err)
		}
	}
	if c.State == StateRetired && c.AnsweredModel != "" {
		m.answer.Store(&sessionAnswer{Answer: Answer{Model: c.AnsweredModel}, session: c.Session})
	}
	return m, nil
}

func (m *Machine) build(c Claim, event string) {
	m.claim, m.rowState, m.sessionFrom = copyClaim(c), c.State, c.Generation
	m.registeredPods = m.registeredPods.join(bootRegisteredPods(c))
	m.timers, m.stale = map[TimerKind]armed{}, map[string]bool{}
	m.send, m.helloDuringSend, m.heldSend, m.unansweredPrompt, m.unsaved, m.owedWrite = nil, false, "", unansweredSend{}, false, nil
	m.lostCause, m.refusedEarlierRelease, m.awaitingRecord = "", 0, afterRecord{}
	m.outstanding, m.answeredBusy, m.waitedOut, m.ranTask, m.carryPending = nil, "", waitedOut{}, "", false
	m.markedThrough = 0
	m.prompts = restoredPrompts(c.Pending)
	m.shimCopy = restoredShimCopy(c)
	m.completedTask = ""
	m.workAdvance = WorkAdvance{}
	m.askFirst, m.unansweredAsks = false, 0
	m.held, m.heldLaunch, m.staleRelaunch, m.turnRepoint, m.busyTurn = nil, false, nil, nil, false
	m.turnsDelivery, m.turnStartRead, m.cutTurnOf, m.replaced, m.carried = "", false, "", "", sentences{}
	m.compacting, m.lostCompaction, m.heldStopBack = nil, nil, ""
	m.processGone, m.goneDeath = false, runtime.Observation{}
	m.relaunch, m.launchCheckWaiting, m.podRoundWaiting, m.awaitsPod = nil, false, false, nil
	m.wake, m.pluginRelaunch = nil, nil
	if !IsStarting(m.claim.State) && m.claim.ProcessEndedAt().IsZero() {
		m.claim.StartOwedSince, m.claim.StartOwedGeneration = time.Time{}, 0
	}
	m.heldNames, m.unheldDelivery, m.refusalLogged, m.unagedSession = nil, "", "", ""
	m.admitted.Store(nil)
	m.restoredDoubt = restoredDoubt{}
	if p := c.Pending; p != nil && !p.ConfirmedAt.IsZero() && !p.Ran {
		switch c.State {
		case StateReady, StateIdle, StateWorking:
			m.doubtConfirmation(p.ID, event)
		}
	}
	switch c.State {
	case StateLaunching, StateShimConnected:
		m.armBoot()
		if m.podLoad == nil {
			m.adoptPodLoad()
		}
	case StateRegistered:
		m.armRegistration()
	case StateReady, StateIdle:
		m.askFirst = c.Pending != nil && c.Pending.ConfirmedAt.IsZero() && !c.openRoundHoldsTask()
	case StateWorking:
		m.askFirst = true
	}
	m.publish()
}

// Handle is one event: fenced, then looked up in the transition table, then acted on. A request
// the claim's state does not allow is refused with a RefusedError; a fenced request is refused
// with the claim refusal it violates (claim.StaleGeneration, claim.SameAgentRefusal). Any other
// event that is stale is logged once and dropped. A suspension of a claim whose agent is in a turn
// answers ErrSuspendHeld (holdSuspension). A request the wake pacing never makes wait, reaching a
// claim a paced wake parked with no process, drops that wake before the lookup and is then
// decided against the state the gate found (dropWakeFor); an operator's retry no row of that state
// decides — queued, suspended, or launching for a try the pause held after its write or a start
// whose pod grant the pause met — runs the dropped launch itself (runDroppedLaunchForRetry); an
// operator's task the claim can take, over a launch parked above a process the claim still records,
// runs that launch first, so the row that queues the task is the row of the claim that launch
// leaves (runParkedLaunchNow).
//
// Handle returns when the decision is made, which includes the runtime call it makes: a stop
// waits out its grace, a resume waits out the previous incarnation. A caller feeding many claims
// from one source hands each machine its events on its own goroutine, so one claim's stop does
// not hold another's hello. Meanwhile Deciding names ev, whoever the caller.
//
// A suspension is the one event that acts before it takes the lock: it cancels the start in
// flight, if one is running (stopStart), and then waits for the decision that start belongs to as
// every event does. Without that, suspending a worker whose pod is coming up waited out the whole
// launch — minutes under Kubernetes, and 120 seconds was not enough for an operator's
// `legion claims suspend` to be answered at all (dispatch://INFRA-714 R10). The cancelled start
// has charged nothing, and the row this suspension then runs finds a claim launching with no
// process to stop (holdSuspendUntilReady). A project pause's stop whose pause has ended cancels
// nothing, since it stops nothing (pauseStopEnded, ErrPauseEnded): the start it would cut short
// may be the very launch the resume let out.
//
// The controller's suspension that its row refuses — the operator's suspension holds the agent
// (suspendRequest, Claim.HeldAgainst) — cancels nothing, and a refusal changes nothing of the
// claim, the start in flight included. The hold is read off the published view (View), since the
// lock is the very thing a start in flight holds. A view a decision then moves past is harmless
// either way: a resume published after it leaves an agent this suspension is held over until it
// is ready, rather than one whose start it cut short, and a suspension published after it stops
// that start itself, at its own arrival.
//
// No decision waits for another role's session load in the claim's issue pod: a launch the pod's
// start gate cannot grant at once parks on the machine as a wake that carries its podHold and its
// decision ends (askPod, wake.park), so a suspension, a retirement and every read of the claim
// find the lock free, and the row each of them runs drops that wake, and the end of its decision
// takes the start out of the gate and names that row's end: a suspension's or a retirement's
// (endPodPark, dispatch://INFRA-5297).
//
// Handle gives ev through the store's rule first; the comment that opens handle's body says why.
func (m *Machine) Handle(ctx context.Context, ev Event) error {
	return m.handle(ctx, ev, nil, nil, nil)
}

// TurnOutcomeAnswer is what one turn-outcome report's decision left, read under that decision's
// own lock (HandleTurnOutcome): the claim's run of refused turns (Claim.RefusedRun), and whether
// this report failed the claim, which only the report of a turn that ran no prompt of the
// daemon's does, refused with a status that cannot clear (unpromptedTurnEnded,
// classifyProviderError). One with the class of OpenAI's cyber-policy refusal
// (RequestTurnOutcome.Code) fails nothing, whatever its status.
type TurnOutcomeAnswer struct {
	RefusedRun int
	Failed     bool
}

// HandleTurnOutcome is Handle for one turn-outcome report, answering what that decision left. The
// answer is read before the lock is let go, so a decision of another event that runs next — a
// prompt result's 400, or a death that spends the launch budget — cannot make a clean or prompted
// report answer that it failed the claim, as a read of the claim after Handle returned could.
func (m *Machine) HandleTurnOutcome(ctx context.Context, r RequestTurnOutcome) (TurnOutcomeAnswer, error) {
	var answer TurnOutcomeAnswer
	err := m.handle(ctx, r, func() {
		c := &m.claim
		if m.rereadOwed != "" {
			published := m.Published()
			c = &published
		}
		answer = TurnOutcomeAnswer{RefusedRun: c.RefusedRun(), Failed: m.turnOutcomeFailed}
		m.turnOutcomeFailed = false
	}, nil, nil)
	if m.turnOutcomeDecided != nil {
		m.turnOutcomeDecided()
	}
	return answer, err
}

// HandleStart is Handle on a goroutine of its own for a request that starts the claim — a resume,
// an operator's retry, an operator's task that revives a suspended claim — so its caller can
// answer once the start is under way rather than when it ends: a start under Kubernetes waits
// minutes on a pod, and a caller that waited all of it timed out (dispatch://INFRA-5649 R4).
// launched is closed once this decision writes the claim launching and the store has taken that
// write (writeTry), which is the moment the published view shows the launch (View); it is never
// closed for a decision that writes no launch — one refused, one whose launch the wake pacing
// parks, one that fails its write. done receives what Handle answers once the decision ends, the
// start included, and is buffered, so a caller that answered at launched and never reads it holds
// nothing up.
//
// The decision runs on ctx, the caller's: a context that outlives the caller's request, ends at
// the daemon's drain and carries a store mark of its own, since the goroutine runs beside the
// caller (api's startUnderWay). A suspension cancels the start the decision runs, as it cancels
// every start (stopStart).
func (m *Machine) HandleStart(ctx context.Context, ev Event) (launched <-chan struct{}, done <-chan error) {
	written, answer := make(chan struct{}), make(chan error, 1)
	go func() { answer <- m.handle(ctx, ev, nil, written, nil) }()
	return written, answer
}

// HandleAnswering is Handle on a goroutine of its own for a request whose decision can settle its
// answer before it ends: a stale registration is refused before its relaunch stops the process
// that registered (staleRegistration). answered receives that answer, once, where the decision
// settles one early, and nothing where it settles none. The caller calls written once it has
// written that answer out, and the decision waits for that call, for earlyAnswerWait or for ctx's
// end, whichever comes first, before it stops the process, so the agent in it is sent the refusal
// before it is stopped rather than stopped while its request waits. done receives what Handle
// answers once the decision ends. Both channels are buffered, so a caller that answered at
// answered and never reads done holds nothing up; written may be called more than once, and need
// not be called for a decision that settled no answer early. The decision runs on ctx, the
// caller's, as HandleStart's does.
func (m *Machine) HandleAnswering(ctx context.Context, ev Event) (answered <-chan error, written func(), done <-chan error) {
	a := &answering{answer: make(chan error, 1), written: make(chan struct{})}
	answer := make(chan error, 1)
	go func() { answer <- m.handle(ctx, ev, nil, nil, a) }()
	return a.answer, sync.OnceFunc(func() { close(a.written) }), answer
}

const earlyAnswerWait = 5 * time.Second

func (m *Machine) answerEarly(ctx context.Context, err error) {
	a := m.answering
	if a == nil {
		return
	}
	m.answering = nil
	a.answer <- err
	m.awaitWritten(ctx, a)
}

func (m *Machine) awaitWritten(ctx context.Context, a *answering) {
	bound := make(chan struct{})
	timer := m.deps.Clock.AfterFunc(earlyAnswerWait, func() { close(bound) })
	defer timer.Stop()
	select {
	case <-a.written:
	case <-bound:
	case <-ctx.Done():
	}
}

func askedByHolder(ev Event) bool {
	switch r := ev.(type) {
	case RequestStop:
		return r.By.Holds()
	case RequestSuspend:
		return r.By.Holds()
	case RequestResume:
		return r.By.Holds()
	case RequestAskedRetry:
		return r.By.Holds()
	}
	return false
}

func (m *Machine) handle(ctx context.Context, ev Event, read func(), launched chan struct{}, answered *answering) (err error) {
	if m.evicted.Load() {
		return ErrEvicted
	}
	ev = storetext.Strings(ev)
	if request, suspending := ev.(RequestSuspend); suspending && !m.pauseStopEnded(request) && m.View().HeldAgainst(request.By) == nil {
		if err := judgeStanding(ctx, claimOf(ev), false); err != nil {
			return err
		}
		if m.stopStart("a suspension of the claim is waiting for its start", nil) {
			startCancelled(ctx)
		}
	}
	if request, stopping := ev.(RequestStop); stopping && request.Asked && request.By.Holds() {
		if view := m.View(); !view.Claim.treeRoot() && view.Claim.Role != claim.RoleController && view.HeldAgainst(request.By) == nil {
			if err := judgeStanding(ctx, claimOf(ev), false); err != nil {
				return err
			}
			if m.stopStart("a stop of the claim is waiting for its start", ErrStartStopped) {
				startCancelled(ctx)
			}
		}
	}
	if !m.mu.TryLock() {
		if name, asked := requestName(ev); asked && askedByHolder(ev) {
			deciding := "an event"
			if d := m.Deciding(); d != nil {
				deciding = fmt.Sprintf("%T", d)
			}
			m.log.Info("supervise: this request waits for the decision the claim's machine is making; it acts once that decision ends",
				"claim", claimOf(ev), "request", name, "deciding", deciding)
		}
		m.mu.Lock()
	}
	if m.evicted.Load() {
		m.mu.Unlock()
		return ErrEvicted
	}
	defer m.unlock()
	if read != nil {
		defer read()
	}
	m.launchWritten = launched
	defer func() { m.launchWritten = nil }()
	m.answering = answered
	defer func() { m.answering = nil }()
	if stale, ok := ev.(StalePlugin); ok && stale.Credit != nil {
		defer m.settleUntakenCredit(stale.Credit)
	}
	if carried := carriedPlace(ev); carried != nil {
		defer m.leaveUntaken(carried)
	}
	if _, moved := ev.(ReviewHeadMoved); moved {
		defer func() { m.reviewRaising = false }()
	}
	if request, ok := ev.(RequestSpawn); ok && request.Unfinished {
		defer func() { m.bootRelaunchOwed = false }()
	}
	defer func() {
		if m.refusal != nil && !errors.Is(err, m.refusal.err) {
			err = errors.Join(err, m.refusal.err)
		}
		m.settleRefusal(ctx)
	}()
	m.decide(ev)
	if token := claimOf(ev); token != m.claim.Token {
		return fmt.Errorf("supervise: %T for claim %s reached the machine of %s", ev, token, m.claim.Token)
	}
	if m.rereadOwed != "" {
		return m.awaitRead(ctx, ev)
	}
	if err := judgeStanding(ctx, m.claim.Token, true); err != nil {
		return err
	}
	m.repair(ctx)
	if m.refusal != nil {
		return m.refusal.err
	}
	if timer, ok := ev.(Timer); ok && timer.Kind == TimerWindowEnd {
		m.windowEnded(timer)
		return nil
	}
	m.dropEndedPauseHold()
	if err := m.settle(ctx); err != nil {
		return err
	}
	if pass, err := m.fence(ctx, ev); !pass {
		return err
	}
	if hello, ok := ev.(StreamHello); ok && hello.AgentSecrets != nil && m.claim.Locator != nil && m.deps.Secrets != nil {
		identity := *hello.AgentSecrets
		if e := m.claim.Enrollment; e != nil && e.Incarnation == m.claim.Locator.Incarnation {
			identity.PodToken = ""
		}
		m.identity = &heldIdentity{incarnation: m.claim.Locator.Incarnation, AgentSecretsIdentity: identity}
		m.enrollmentSent = false
		if m.registers() {
			m.pinHelloKey(m.claim.Locator.Incarnation, identity.Thumbprint)
		}
	}
	dropped := m.dropWakeFor(ev)
	if err := m.runParkedLaunchNow(ctx, ev); err != nil {
		return err
	}
	if decided, err := m.retryHeldLaunch(ctx, ev); decided {
		if m.refusal == nil {
			err = errors.Join(err, m.settle(ctx))
		}
		return err
	}
	k := key{m.claim.State, kindOf(ev)}
	r, ok := table[k]
	if !ok {
		return fmt.Errorf("supervise: no row for %s in %s", k.kind, k.state)
	}
	if r.act == nil {
		if ran, err := m.runDroppedLaunchForRetry(ctx, ev, dropped); ran {
			return err
		}
		var refusal error
		if name, ok := requestName(ev); ok {
			refusal = &RefusedError{State: m.claim.State, Request: name, Reason: r.ignore}
		}
		m.reparkWake(ctx, dropped)
		return refusal
	}
	from, held := m.claim.State, m.held != nil
	err = r.act(m, ctx, ev)
	if m.refusal == nil {
		err = errors.Join(err, m.settle(ctx))
	}
	if m.refusal != nil {
		if dropped != nil {
			dropped.leave()
		}
		return err
	}
	if to := m.claim.State; to != from && !slices.Contains(r.to, to) && (!held || to != StateSuspended) {
		err = errors.Join(err, fmt.Errorf("supervise: row %q moved %s from %s to %s, %w %v",
			r.name, m.claim.Token, from, to, errOutsideRow, r.to))
	}
	m.reparkWake(ctx, dropped)
	return err
}

var errOutsideRow = errors.New("outside the states its row names")

// ReleaseUncertainLaunch is the only path out of the persisted uncertain-launch state. The daemon
// calls it only after reconciliation proves the unrecorded predecessor absent or reaped; concurrent
// old-pane hellos move the state first, so the caller does not open a second pane. The release is
// written, queued at the generation the claim had, so the store and memory agree whatever the
// relaunch then meets: a refused admission leaves both queued. A stop between the release and the
// launch's own write leaves the claim stored queued at that generation, which ReleasedLaunch tells
// apart.
//
// A release whose write the policy owes (fault.ClaimWrite) stands, as every decision whose
// write is owed stands: the claim stays queued in memory, the write is owed, and the call answers
// true with no error, so its caller launches. The launch's own write makes the owed one good, or is
// owed with it, and the repair at the head of the launch's decision makes it first. A release the
// rule refuses is undone, the claim left launch_uncertain in memory as in the store, and the call
// answers false with the refusal, so nothing launches on a release no restart would find. A
// release that stands marks the boot's relaunch of it owed until that relaunch is decided
// (bootRelaunchOwed).
//
// A release in the window after a refused claim write's read is not made: it answers a wait until
// the window's end (writesHeldUntil) and leaves the claim launch_uncertain, in memory as in the
// store. The boot keeps a claim whose release answered an error, with the place it took for it in
// the pacing, and tries the release again at each orphan sweep (internal/daemon's
// launchUnfinished), so a sweep after the window releases it and launches it at that place; the
// sweep's minute is longer than the shipped probe interval's 30 seconds, so that is the next one.
// Answered released over an owed write, as an owed write is otherwise answered, the release would
// send the boot's spawn into the window too: its launch would wait for the window's end
// (reviveAfterWindow), giving up the place the boot took for it, and the owed release would reach
// the store as the repair at the head of that launch's decision, written launching before any
// admission had bound the claim.
func (m *Machine) ReleaseUncertainLaunch(ctx context.Context) (bool, error) {
	m.mu.Lock()
	defer m.unlock()
	m.section = "ReleaseUncertainLaunch"
	if err := m.rereadWait(); err != nil {
		return false, err
	}
	if m.claim.State != StateLaunchUncertain || m.claim.Locator != nil {
		return false, nil
	}
	if until, waits := m.writesWait(); waits {
		return false, writesHeldUntil(until)
	}
	m.claim.State = StateQueued
	if err := m.persist(ctx); err != nil && writeFailureOf(err) == WriteRefused {
		m.claim.State = StateLaunchUncertain
		return false, err
	}
	m.bootRelaunchOwed = true
	return true, nil
}

// PodUpdateTold marks this claim's open update round as told to the controller, so the daemon's
// sweep (internal/daemon's reconcilePodUpdates) tells one round once however many ticks find it
// still open. It is no event: the sweep is what decides a round is stalled, and the mark is
// bookkeeping of that decision, as StartedBy is of the row running against the claim.
//
// It stamps nothing and reports false when the claim is no longer in round — the round ended, or
// another opened — or when this round was already told: both are decisions already taken, not
// faults, since the sweep posts over the same claims at every tick. A stamp whose write the rule
// owes stands and is owed, and is reported true with no error, so the sweep tells the round once:
// a restart before the repair loses the stamp with the mark and tells it once more, as a restart
// before any owed write loses it. A write the rule refuses takes the stamp back and is returned
// with false, and the sweep tells the round again at the next tick rather than lose the notice.
func (m *Machine) PodUpdateTold(ctx context.Context, round string) (bool, error) {
	return m.markRound(ctx, round, &m.claim.UpdateToldAt)
}

// ErrMachineBusy is PublishUpdateAsk finding the machine's lock held — a decision in flight, or
// another locked section — or the claim's writes held back after a claim write the store refused,
// so it published nothing and marked nothing. The caller asks again later, at the moment the answer
// names where it names one (wait.UntilAt); nothing of the ask happened.
var ErrMachineBusy = errors.New("the claim's machine is busy")

// UpdateAskOutcome is what PublishUpdateAsk did with one ask of an update round.
type UpdateAskOutcome int

const (
	// UpdateAskDelivered is a publish that reached a session: the claim is marked asked.
	UpdateAskDelivered UpdateAskOutcome = iota + 1
	// UpdateAskUndelivered is a publish no live session took, the role's topic having no holder
	// (notify.ErrNoHolder): nothing is marked, so the sweep asks the claim again.
	UpdateAskUndelivered
	// UpdateAskAlreadyDelivered is an ask of a round an earlier ask of which reached a session:
	// nothing is published.
	UpdateAskAlreadyDelivered
	// UpdateAskOutOfRound is an ask of a round the claim is not in: nothing is published.
	UpdateAskOutOfRound
	// UpdateAskSuspended is an ask of a claim R1 passes over, one the daemon suspended
	// (Claim.PassedOverByRound): nothing is published and nothing is marked. The sweep asks no
	// suspended claim (internal/daemon's askRound asks a claim only once its agent is ready), so
	// the row was enqueued before the suspension.
	UpdateAskSuspended
	// UpdateAskAnswered is an ask of a round the claim has already answered (UpdateSignalledAt):
	// nothing is published and nothing is marked. The sweep reads the claims before the ask is
	// published, so a role that answers in between was read as unanswered; under the claim's own
	// lock its answer is read as it stands, and the agent is not asked what it has done.
	UpdateAskAnswered
)

// PublishUpdateAsk publishes one ask of the claim's update round through publish, and marks the
// claim asked (UpdateTaskedAt) when, and only when, that publish reached a session. publish
// answers true for a publish a session of the role took, false for a topic no live session holds
// (notify.ErrNoHolder), and an error for every other failure; it must not call into this machine,
// whose lock it runs under. The outbox's update-ask row is the one caller (internal/daemon's
// updateAsk). The sweep only enqueues the row and marks nothing (internal/daemon's askRound): an
// ask counts once it reached a session, and an ask that reached none is lost, not given, so the
// claim stays unasked and a later sweep asks it again (dispatch://INFRA-4109 R4,
// dispatch://INFRA-4131 R4).
//
// The order is what keeps an ask from being lost or given twice, and every step of it is inside
// one locked section of this machine:
//
//  1. The lock is taken without waiting. A decision in flight holds it — a Sandbox relaunch for
//     minutes while the runtime waits out the pod — and the caller runs on the outbox's
//     role-message lane of this claim's issue, one row at a time (record.LaneKey), so a caller
//     that waited would hold every role message of that issue behind that decision. Held, the
//     call answers ErrMachineBusy having published nothing, and the row's next attempt is still
//     the first publish. So it answers, with a wait until the claim's writes reach the store
//     again, while they are held after a claim write the store refused: a read of the claim's
//     row owed (rereadWait), the window after a read that landed (writesWait), and a repair the
//     store refuses at the head of this section, before anything is read. A publish then would be
//     marked by no write the store takes.
//  2. The claim is read under the lock: a claim no longer in round is published nothing, and so
//     is one an earlier ask of round already reached. Two rows of one round — a row left by an
//     older daemon beside the sweep's own — therefore deliver one ask between them, whichever
//     order they run in and whichever of them finds a holder. A claim that holds an answer of
//     round (UpdateSignalledAt) is published nothing, and the call answers UpdateAskAnswered: the
//     sweep reads the claims before the row runs, so a role can answer in between, and its agent
//     is not asked what it has done. That check comes before the next one, so a claim that
//     answered and was then suspended answers UpdateAskAnswered too. A claim the daemon suspended
//     (PassedOverByRound) is published nothing either, and the call answers UpdateAskSuspended:
//     the round does not ask such a claim (dispatch://INFRA-4109 R1). The sweep can enqueue a
//     row before the suspension and the row can run after it, an idle release's included. Its
//     publish would then go to a role with no holder, and the Envoy listener raises a role wake
//     for every publish to a role with no holder (packages/envoy/cmd/listener/confirmed.go,
//     roleSend.noHolder). That wake would bring back the pod the release took.
//  3. The publish runs under the lock, so nothing else of this claim reads or writes the mark
//     between the publish and the mark. The section holds the lock for at most the owed write's
//     repair, the publish and the mark's write: each write up to two tries of the claim-write
//     deadline (write), notify's request timeout once, about 30 seconds, and longer when a
//     write's second try waits in the pool's queue (defaultClaimWrite); the claim's other
//     decisions wait that long.
//  4. The mark is set in memory and written before the section ends, and before the row can end.
//     The write runs under context.WithoutCancel, still bounded by the claim-write deadline
//     (write), so a daemon stop that cancels the lane during or just after a delivered publish
//     does not leave the mark unwritten; the outbox's own settle takes a fresh context for the
//     same reason (outboxSettleTimeout). A write the store does not take, for a reason that judged
//     no statement, is owed (persist) and the mark stays in memory, and the call answers
//     UpdateAskDelivered with the store's error: the row stays queued, its next attempt makes the
//     owed write at its head (repair), finds the mark and publishes nothing, and it answers an
//     error for as long as the write stays owed. A write the rule refuses is not owed
//     (fault.ClaimWrite): the section ends by building the machine again over the claim's
//     row read again (settleRefusal), which holds no mark, so the call answers UpdateAskDelivered
//     with no error, the publish having happened, and the row ends. The machine keeps that the
//     ask of round reached the role (Machine.askDelivered) across that rebuild, and a later ask of
//     round answers UpdateAskAlreadyDelivered and publishes nothing: the sweep queues a row at
//     each tick for a round whose stored mark is unset, so without it the role would read the ask
//     once a minute. A restart loses it, and the sweep asks the role once more under a new row's
//     dedupe key, as a restart before an owed write is made does.
//
// What is left is a daemon that dies between a delivered publish and the write of its mark, a
// crash rather than a stop, which the write outlives. It boots with the row still queued and the
// claim unmarked, so the row publishes once more, under the row's own dedupe key
// (record.UpdateAskKey), which the listener answers as a repeat, forwarding nothing, to a holder it
// already forwarded that key to within its dedupe window (ten minutes, in the listener's memory).
// Past that window, or across a listener restart, the role reads the ask twice: one message more,
// never an ask lost (dispatch://INFRA-4109 R4 accepts it).
//
// It is no event, as PodUpdateTold is none: the outbox's publish is what reaches the role, and the
// mark is bookkeeping of it.
func (m *Machine) PublishUpdateAsk(ctx context.Context, round string, publish func(context.Context) (bool, error)) (UpdateAskOutcome, error) {
	if !m.mu.TryLock() {
		return 0, ErrMachineBusy
	}
	defer m.unlock()
	m.section = "PublishUpdateAsk"
	if err := m.askHeld(); err != nil {
		return 0, err
	}
	m.repair(ctx)
	if m.refusal != nil {
		return 0, fmt.Errorf("%w: %w", ErrMachineBusy, writesHeldUntil(m.deps.Clock.Now().Add(m.deps.Timeouts.Probe)))
	}
	switch {
	case m.claim.UpdateRound != round:
		return UpdateAskOutOfRound, nil
	case m.askDelivered == round:
		return UpdateAskAlreadyDelivered, nil
	case m.claim.UpdateTaskedAt != nil && m.owedWrite != nil:
		return UpdateAskAlreadyDelivered, fmt.Errorf("the mark of the ask of round %s that reached the role waits on a claim write the store has not taken", round)
	case m.claim.UpdateTaskedAt != nil:
		return UpdateAskAlreadyDelivered, nil
	case m.claim.UpdateSignalledAt != nil:
		return UpdateAskAnswered, nil
	case m.claim.PassedOverByRound():
		return UpdateAskSuspended, nil
	}
	delivered, err := publish(ctx)
	if err != nil {
		return 0, err
	}
	if !delivered {
		return UpdateAskUndelivered, nil
	}
	at := m.deps.Clock.Now()
	m.claim.UpdateTaskedAt = &at
	err = m.persist(context.WithoutCancel(ctx))
	if m.refusal != nil {
		m.askDelivered = round
		return UpdateAskDelivered, nil
	}
	return UpdateAskDelivered, err
}

func (m *Machine) askHeld() error {
	if err := m.rereadWait(); err != nil {
		return fmt.Errorf("%w: %w", ErrMachineBusy, err)
	}
	if until, waits := m.writesWait(); waits {
		return fmt.Errorf("%w: %w", ErrMachineBusy, writesHeldUntil(until))
	}
	return nil
}

func writesHeldUntil(at time.Time) error {
	return wait.Until(at, fmt.Sprintf("its claim writes are held after a claim write the store refused, until %s",
		at.UTC().Format(time.RFC3339)))
}

func (m *Machine) markRound(ctx context.Context, round string, mark **time.Time) (bool, error) {
	m.mu.Lock()
	defer m.unlock()
	m.section = "PodUpdateTold"
	if err := m.rereadWait(); err != nil {
		return false, err
	}
	if m.claim.UpdateRound != round || *mark != nil {
		return false, nil
	}
	at := m.deps.Clock.Now()
	*mark = &at
	if err := m.persist(ctx); err != nil && writeFailureOf(err) == WriteRefused {
		*mark = nil
		return false, err
	}
	return true, nil
}

// ReleasedLaunch is whether a stored claim is an uncertain launch ReleaseUncertainLaunch released
// and no launch then recorded: queued after a launch (Launched), with no process. A claim is
// created queued at generation zero, and only a release makes one queued again after a launch, so
// the daemon's next boot counts such a claim as a launch to finish.
func (c Claim) ReleasedLaunch() bool {
	return c.State == StateQueued && c.Launched() && c.Locator == nil
}

// Launched is whether a launch of the claim was ever written: each launch raises the claim's
// generation (launchNow), and a claim is created at generation zero. A claim that never launched
// has run no process and holds no session, so no agent's work is in it.
func (c Claim) Launched() bool { return c.Generation > 0 }

// Unstarted is whether no start has run against the claim since it was stored: queued, never
// launched (Launched), and no start recorded against it (LastStartRow, StartedBy). A claim is
// stored so and the start records itself against it before it brings the claim back, so a claim
// still unstarted once the try that stored it has ended is one that try failed to bring back.
func (c Claim) Unstarted() bool {
	return c.State == StateQueued && !c.Launched() && c.LastStartRow == 0
}

// UnfinishedLaunch is whether a stored claim names a launch no process carries: live with no
// process recorded, or a released launch (ReleasedLaunch). It is the one reading of that shape:
// the daemon's boot restores such a claim as launch_uncertain (internal/daemon's
// supervisor.restore), and the rebuild after a refused claim write launches it again (rebuild).
func (c Claim) UnfinishedLaunch() bool {
	return (c.Locator == nil && slices.Contains(live, c.State)) || c.ReleasedLaunch()
}

// StartedBy records the outbox row of the start being run against this claim, so a stop written
// before it can be told apart from one written after. A stop is retried until the runtime takes
// it, and a retry that lands after this start would suspend the run this start began. That
// includes a held suspension (holdSuspension), which the start drops — unless it is one that
// holds: the claim of an agent the operator's or the controller's suspension holds records no
// start and answers that holder's wait (RuleHoldError), so the start waits for a resume to lift
// it. A project pause's hold whose pause is the open pause (Deps.Paused) is kept too, and the
// start is recorded beside it: a start leased before the pause began must not let the role it
// starts run past the pause's stop, which the outbox's pause rule would otherwise have held back
// (record's outboxPauseFree). Its task waits as every task does while the project is paused
// (sendPending). A pause's hold whose pause has ended is gone before the start reads the hold, as
// it is at the start of every decision (dropEndedPauseHold): this is one of the two decisions
// that do not go through Handle, beside the give-back a read of the claim's process makes
// (ReadProcess).
//
// It is also what releases a task held because its root had no architect to hear it (sendPending,
// Deps.RootHears): this start is the root running again, so the held task goes now, before the
// start's own work — including when that start carries no task of its own to deliver, where
// nothing else would ask.
//
// A task the start's own task supersedes is replaced before this method releases the claim lock
// (releaseHeld, queue). This includes a root architect's untaken task of an earlier run or entry,
// and a phase worker's untaken task of another plan task in the same run
// (Delivery.SupersededByPlanTask). Otherwise a ready between StartedBy and the outbox's later
// Handle could send the old task, even if this method skipped its immediate send. queue retires
// the old delivery and stores the replacement with its row, entry and handshake before any
// relaunch or ready can send it. An in-flight send or outstanding prompt keeps its delivery:
// that prompt can still start the session's next turn, which must not confirm a replacement.
// A start of no entry supersedes nothing. A held wake's task (workflow's wakeRow) names no phase
// and no entry, so no entry's task supersedes it and it is sent at the start.
func (m *Machine) StartedBy(ctx context.Context, row int64, task *RequestDeliver) error {
	m.mu.Lock()
	defer m.unlock()
	m.section = "StartedBy"
	if err := m.rereadWait(); err != nil {
		return err
	}
	m.dropEndedPauseHold()
	if m.current().RuleHolds() {
		return fmt.Errorf("start row %d of %s: %w", row, m.claim.Token, m.current().RuleHoldError())
	}
	if row <= m.claim.LastStartRow {
		return m.releaseHeld(ctx, row, task)
	}
	m.claim.LastStartRow = row
	switch {
	case m.held == nil:
	case m.held.Pause != 0:
		m.log.Info("supervise: a start keeps the held suspension of the open pause", "row", row,
			"pause", m.held.Pause, "reason", m.held.Reason)
	default:
		m.log.Info("supervise: a start drops the held suspension", "row", row, "reason", m.held.Reason)
		m.dropHeld()
	}
	if err := m.persist(ctx); err != nil {
		return err
	}
	return m.releaseHeld(ctx, row, task)
}

func (m *Machine) releaseHeld(ctx context.Context, row int64, task *RequestDeliver) error {
	if p := m.claim.Pending; p != nil && task != nil && m.supersedes(*p, *task) {
		m.log.Info("supervise: the start's own task supersedes the held task; installing the replacement before releasing the claim lock",
			"row", row, "held", p.ID, "heldGeneration", p.Generation, "heldEntry", p.Entry,
			"generation", task.Generation, "entry", task.Entry)
		return m.queue(ctx, storetext.Strings(*task))
	}
	return m.sendPending(ctx)
}

// EntryGiven records that this claim was given the work of phase entry entry of role
// (Claim.GivenEntryOf: Claim.GivenEntry for the claim's own role, its RoleEntries for another)
// where no delivery of that entry records it. Its one caller is the outbox, on the branch that
// holds a start's task back because the claim already holds its phase's task (internal/daemon's
// outbox): the task the claim holds is that entry's work, so the entry was given, and the
// difference the admission pass reads between the entry a role's phases row names
// (record.PhaseRow.Entry) and the entry its claim was given has to close here rather than
// through a second task of the same entry.
//
// The handshake is written with the number (Claim.Handshake), from the task the claim holds where
// that task carries entry and is of the claim's own role: its queued time is when that entry's
// work was first queued, and its confirmed time, where a turn has confirmed it, when the worker
// took it. A claim holding no task of entry has no handshake of it to record and keeps the one it
// holds, and an entry of another role has none: the handshake is the claim's own role's.
//
// A claim already at or above entry of role is left alone and written nothing: the number only
// rises, so a row run again after the claim was given a later entry's work cannot take it back.
// An entry of another role is weighed against that role's number alone, since each role numbers
// its entries apart.
//
// The raised number stands in memory while its write is owed, as the row StartedBy records does:
// the claim holds that entry's task either way, and a write the rule owes is made again at the
// claim's next decision (persist, claimWriteFailed). A write the rule refuses does not stand: the
// section ends by reading the claim's row and building the machine again over it (unlock,
// settleRefusal), so memory holds the number the store holds, and the call answers the refusal,
// which fails the outbox's row for its next attempt.
func (m *Machine) EntryGiven(ctx context.Context, role claim.Role, entry int64) error {
	m.mu.Lock()
	defer m.unlock()
	m.section = "EntryGiven"
	if err := m.rereadWait(); err != nil {
		return err
	}
	if entry <= m.claim.GivenEntryOf(role) {
		return nil
	}
	if other := m.claim.otherRole(role); other != "" {
		m.claim.RoleEntries = m.claim.RoleEntries.with(other, RoleEntry{Given: entry, Served: m.claim.RoleEntries[other].Served})
		return m.persist(ctx)
	}
	m.claim.GivenEntry = entry
	if p := m.claim.Pending; p != nil && p.Entry == entry && p.Role == "" {
		m.claim.Handshake = m.claim.Handshake.queued(entry, p.Generation, p.QueuedAt).confirmed(*p)
	}
	return m.persist(ctx)
}

// ServingRun is the issue generation of the run whose task this claim's worker took, and 0 for a
// claim that has taken none. It is the first answer to which run a completion belongs to, and the
// only one outside ServingAt's own fallback to a held task, which every reader that knows the
// issue reads: a completion names no run, the pane cannot say it (LEGION_GENERATION is the
// claim's launch counter, and a live worker is handed the next run's task without being
// relaunched), and the three sources serving reads are read for it.
//
// An operator's task belongs to no run and answers for none of them: it carries generation 0.
// The older work an unread task's run could be mistaken for is a run this claim was left
// serving, and nothing else (serving's rule 3).
func (c Claim) ServingRun() uint64 {
	return serving(c.Pending, deliveredRun, c.ServingGeneration, c.ServingGeneration != 0, c.openRoundHoldsTask())
}

// ServingEntry is the phase entry this claim's worker serves for role. Readers pass the role whose
// phases row they compare the entry with. Each role numbers its entries independently, so both
// sources are role-local: the held task, if it belongs to role (pendingOf), and the retired entry
// of role (servedEntryOf). The claim's own retired entry is ServedEntry; another role's is kept in
// RoleEntries. A tester serving its own entry 4 and a reviewer step at entry 2 therefore reads 4
// for the tester and 2 for the reviewer, including after the reviewer delivery retires.
// An empty role means the claim's own role (OwnRole).
//
// A task of no entry answers for none of them: an operator's own, every start of no entry
// (record.SuperviseRequest.Entry, which lists them), and every task a daemon older than the
// entry delivered — so a worker resumed by one of those is never refused an in-flight
// completion for an entry it was never given. The older work an unread task's entry could be
// mistaken for is an entry of role this claim was left serving, and nothing else: a worker whose
// last task of role carried none — one of those starts, a pre-entry daemon's delivery — is on its
// first entry still, and the fallback is what lets it complete.
func (c Claim) ServingEntry(role claim.Role) int64 {
	served := c.servedEntryOf(role)
	return serving(c.pendingOf(role), deliveredEntry, served, served != 0, c.openRoundHoldsTask())
}

// ServingAt is the run and the phase entry of role this claim serves while its issue stands at run
// generation in phase at. It is the one reading of them that every reader of what a claim owes its
// phase takes: the owed answer and the completion route (api's
// claimServes), the idle release's reminder hold, through the idle view
// (pods.IdleClaim.ReadServing, workflow's IdleRelease), and the three writers of a released or
// pause-stopped worker's backstop (internal/daemon's getsBackstop). Each of them knows the issue,
// and none of them reads ServingRun or ServingGeneration as the run a claim serves. Each asks with
// the role whose phases row it weighs the entry against: the two routes with the role of the step
// the claim works (api's completionPosition.stepRole), the idle view and the backstop with the
// claim's own role, whose row they read.
//
// It answers ServingRun and ServingEntry, with one fallback. A claim that has retired no run
// (ServingGeneration 0) and holds a task its agent neither confirmed nor was marked as reading is
// working that held task, or waiting for it: that is exactly the state a busy refusal, a late
// refusal, a lost prompt or a send that failed before any turn leaves behind,
// while the agent goes on and does the phase's work in a turn of its own or waits for its first
// task. So the run and the entry are taken from the task the claim holds, which names the
// generation and the phase itself, where that task is of the issue's run and phase (HoldsTaskOf):
// a task of run generation and of phase at. The entry is the task's where the task is of role,
// and otherwise the entry of role the claim was left serving, since a task of another role
// carries none of role's (pendingOf). A task of news alone (Delivery.NewsOnly) counts too:
// it names that run and phase and carries no entry, so a fresh claim that holds one unconfirmed
// serves the run at entry 0, which compares with no entry, as the completion route read such a
// claim before this fallback was every reader's. A task of another run, of another phase, or of
// no phase at all — an operator's own, which carries generation 0, or a wake's, which names no
// phase — is none of the work the claim could owe, and such a claim serves run 0 and entry 0, as
// one that holds no task does, whether serving's third rule read that task for it or not.
//
// The fallback reads the held task where serving's third rule may not: that rule passes over a
// task whose prompt came to nothing (Delivery.Prompted) or that an open update round holds back
// (openRoundHoldsTask), since it knows no issue to hold the task to. So a fresh claim whose first
// task's send failed before any turn serves that task's run and entry here, and owes its phase,
// while ServingRun answers 0 for it. A claim that has retired a run is read by ServingRun and
// ServingEntry alone: one kept across a new generation of its issue whose first task of the new
// run no turn has confirmed still serves the run and the entry it was left serving, and one whose
// turn confirmed that task serves the task's run and entry (serving's first rule).
func (c Claim) ServingAt(generation uint64, at phase.Phase, role claim.Role) (run uint64, entry int64) {
	if p := c.Pending; c.ServingGeneration == 0 && (p == nil || (p.ConfirmedAt.IsZero() && p.DeliveredAt.IsZero())) {
		if !HoldsTaskOf(p, generation, at) {
			return 0, 0
		}
		if c.pendingOf(role) == nil {
			return p.Generation, c.servedEntryOf(role)
		}
		return p.Generation, p.Entry
	}
	return c.ServingRun(), c.ServingEntry(role)
}

// HoldsTaskOf is whether pending, the delivery a claim holds, is a task (HoldsTask) of the issue
// run generation and of phase at, while the issue stands at that run in that phase. It is the one
// statement of that test. A task of news alone (Delivery.NewsOnly) counts, though it hands the
// worker no work of the phase (HoldsWork, StillWorked pass over it): it names the issue's run and
// phase, so a fresh claim whose news task no turn has confirmed serves that run at entry 0
// (ServingAt), as the completion route's fallback to a held task read it before ServingAt took
// that fallback over. ServingAt's fallback applies it, api's heldTaskNotCurrent, which says why a
// held task is not that run's and phase's, answers "" where it holds, and internal/daemon's
// holdsUndeliveredNewsTask reads it for the task of news alone it keeps a backstop for.
func HoldsTaskOf(pending *Delivery, generation uint64, at phase.Phase) bool {
	return HoldsTask(pending) && pending.Generation == generation && pending.Phase == at
}

// ServingCheck is the production check look this worker took, or zero if it took none. It serves
// the owed route (api/owed.go), which owes a claim the look the record holds open for it, and what
// the claim is left serving when its task retires (retirePending). A phase task leaves a served
// look in place, and so does the task of a retro of no phase (ServingRetro); a later look
// replaces it. No report reads it: a report's look id names its look (api/handoff.go's
// checkReport), and the look fence (lookHolds, Deps.LookHolds) holds a look's task to its look, so
// the task of a look that ended is retired and never sent.
//
// An unread look task is taken only on a claim that has served nothing at all (servedAnything).
// Otherwise the owed route could owe the worker a look it has not begun. An acknowledged prompt
// whose own turn starts confirms the task (Machine.outstanding, turnStarted); a turn of the agent's
// own confirms nothing. The look's two-hour bound is the backstop (workflow.CheckLookBound).
func (c Claim) ServingCheck() CheckLook {
	return serving(c.Pending, deliveredCheckLook, c.ServingCheckLook, c.servedAnything(), c.openRoundHoldsTask())
}

// ServingRetro is the run of the retro of no phase, after an issue's close or beside its merge,
// that the task this claim's worker took is of, and 0 for a claim that has taken none that carried
// one. It is what says a turn's completion that names no check is that retro's report
// (api/handoff.go), but for one that carries no rating once the record holds that retro's own
// report, which is no report of that retro: no field of the completion names the retro, so this
// accessor, unlike ServingCheck, decides which call it is. It reads the same three sources in the
// same order (serving), with the same older work: anything the claim has served at all
// (servedAnything), since the agent of a retro of no phase is the issue's own worker, which served
// the run's phases before it.
//
// Two tasks take the retro back once a turn has confirmed them: a task of a phase (a worker handed
// phase work again is back in the workflow), and the task of a look (so a report from that look's
// turn that names no check is no retro's report either). A phase task or a look's task that no turn
// has confirmed yet takes nothing back: it is queued behind the running retro turn (Machine.queue
// retired that turn's delivery onto the claim), and until its own turn starts, what the worker
// reports is still that turn's (so a late retro report during that turn is refused RETRO_NOT_OPEN
// rather than read as a phase completion). A retro's task takes no look back (ServingCheck), since
// only a completion's checkOpenedAt makes it a report on a look. A task that carries neither, an
// operator's own or a resume, leaves the retro the claim is serving alone.
func (c Claim) ServingRetro() RetroRun {
	retired := c.ServingRetroRun
	if c.Pending != nil && (c.Pending.takenAsPhase() || c.Pending.takenAsLook()) {
		retired = 0
	}
	return serving(c.Pending, deliveredRetroRun, retired, c.servedAnything(), c.openRoundHoldsTask())
}

func (d Delivery) takenAsPhase() bool { return d.Phase != "" && !d.ConfirmedAt.IsZero() }

func (d Delivery) takenAsLook() bool { return d.CheckLook != (CheckLook{}) && !d.ConfirmedAt.IsZero() }

func (c Claim) servedAnything() bool {
	return c.ServingGeneration != 0 || c.ServedEntry != 0 || c.ServingCheckLook != (CheckLook{}) || c.ServingRetroRun != 0
}

func deliveredRun(d Delivery) uint64          { return d.Generation }
func deliveredEntry(d Delivery) int64         { return d.Entry }
func deliveredCheckLook(d Delivery) CheckLook { return d.CheckLook }
func deliveredRetroRun(d Delivery) RetroRun   { return d.RetroRun }

func serving[T comparable](pending *Delivery, carried func(Delivery) T, retired T, servedOlder, held bool) T {
	var none T
	if pending == nil {
		return retired
	}
	value := carried(*pending)
	if value == none {
		return retired
	}
	if !pending.ConfirmedAt.IsZero() {
		return value
	}
	if !servedOlder && (!pending.DeliveredAt.IsZero() || (!pending.Prompted && !held)) {
		return value
	}
	return retired
}

// Claim is a copy of the claim as the machine holds it now. It waits for the decision in flight,
// so what it reports is what that decision left: a check a decision must not race reads it here.
// While a read of the claim's row is owed after a refused claim write, memory holds what that
// decision left, which no reader may read, and Claim answers the claim published before it
// (Machine.rereadOwed).
func (m *Machine) Claim() Claim {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.rereadOwed != "" {
		return copyClaim(m.Published())
	}
	return m.current()
}

// View is a copy of the claim as the machine last published it: as its latest decision left it, or
// as the decision in flight last tried to write it to the store. It never waits, where Claim waits
// out a decision that holds the machine through its runtime call — a Sandbox relaunch waits minutes
// for its pods — so a reader of every claim, like the operator's listing, reads View. The waiting
// wake's moment is the pacer's estimate for its place as of this read (publishedView.due), and the
// owed stops are a copy of the published ones (ClaimView.OwedStops).
func (m *Machine) View() ClaimView {
	p := m.view.Load()
	v := p.ClaimView
	v.Claim = copyClaim(v.Claim)
	if p.WakeWaiting != nil {
		v.WakeWaiting = &WakeWaiting{Kind: p.WakeWaiting.Kind, At: p.due()}
	}
	v.OwedStops = slices.Clone(p.OwedStops)
	return v
}

// Published is the claim as the machine last published it, as View reads it, shared rather than
// copied: publish stores a view built fresh and nothing writes a stored one again, so a reader
// that only reads the claim may share its slices and maps, as WaitingWake does. A reader that keeps
// the claim past its own read, or writes it, takes View. It never waits on the decision in flight.
// The daemon's refresh pass reads it for each claim it would post (internal/daemon's
// refreshStalePlugins), at a sweep of every claim, where a copy of each would be garbage.
func (m *Machine) Published() Claim {
	return m.view.Load().Claim
}

// SignOffLaunchOwed is whether the launch the sign-off mark is for is still owed, as the machine
// last published the claim; it never waits on the decision in flight, as Published does not. The
// mark stands and the claim has not reached its agent's ready (unready). That includes a launch the
// boot restores as launch_uncertain. A queued claim is owed its launch only while the boot's
// relaunch of the launch it released is still to be decided (bootRelaunchOwed). A claim that
// relaunch's decision leaves queued has nothing to launch it before the next boot, so a start row
// may then bring the merger back without the mark. Another start row run against a claim whose
// launch is owed (StartedBy) would end the mark before that launch reaches ready. The mark is
// what the boot's placement, the gate's queue and the let-out's logged reason read (wakeReason,
// wakeRan).
func (m *Machine) SignOffLaunchOwed() bool {
	p := m.view.Load()
	c := p.Claim
	if !c.SignOffMarked() || !slices.Contains(unready, c.State) {
		return false
	}
	return c.State != StateQueued || p.bootRelaunchOwed
}

// WaitingWake is the wake the pacing holds over this claim, or the launch held out of it for the
// claim's failed launches (WakeLaunchHeld), nil while neither waits: what the published view names
// (ClaimView.WakeWaiting) with the claim's token, issue and role beside it, for the reader of every
// claim the state route is (the daemon's waitingWakes, api.WakesWaitingOf), which lists a held
// launch on its claim's view alone (api.PacedWakes). It never waits on the decision in flight, as
// View does not, and it copies no claim: publish stores a view built fresh and mutates no stored
// one, so every field read here is one nothing writes again. A machine holding no wake allocates
// nothing, which is every machine outside a wave and a hold.
func (m *Machine) WaitingWake() *WaitingWake {
	p := m.view.Load()
	if p.WakeWaiting == nil {
		return nil
	}
	return &WaitingWake{Claim: p.Token, Issue: p.Issue, Role: p.Role, Kind: p.WakeWaiting.Kind, At: p.due()}
}

// AwaitsPod is the live pod the claim's launch waits on as the machine last published it
// (Claim.AwaitsPod), nil for none, and when that wait began (Claim.AwaitsPodSince), zero for none.
// Both are read from one load of the view, so a publish between two reads cannot pair a pod with
// the date of no wait. It never waits on the decision in flight, as View does not, and it copies
// the locator alone rather than the whole claim, since the daemon's pod-update sweep reads it of
// every claim it groups that records no process (internal/daemon's podUpdateGroups): publish
// stores a view built fresh and mutates no stored one.
func (m *Machine) AwaitsPod() (*runtime.Locator, time.Time) {
	view := m.view.Load()
	return cloneLocator(view.AwaitsPod), view.AwaitsPodSince
}

// RegisteredPods is the set of pods an agent of the claim registered a session in
// (Claim.RegisteredPods), as the machine last published it. The daemon's pod-update sweep reads it
// of every claim it groups (internal/daemon's reconcilePodUpdates), as it reads AwaitsPod, and for
// the same reasons it never waits on the decision in flight and copies the set alone.
func (m *Machine) RegisteredPods() RegisteredPods {
	return m.view.Load().RegisteredPods.clone()
}

// Deciding is the event the decision in flight handles (Handle), or nil when the machine decides
// nothing. It never waits on the decision.
func (m *Machine) Deciding() Event {
	m.decidingMu.Lock()
	defer m.decidingMu.Unlock()
	return m.deciding
}

func (m *Machine) decide(ev Event) {
	m.decidingMu.Lock()
	defer m.decidingMu.Unlock()
	m.deciding = ev
}

func (m *Machine) current() Claim {
	c := copyClaim(m.claim)
	if m.held != nil {
		c.SuspensionHeld, c.SuspensionHeldBy, c.SuspensionHeldStep = true, m.held.By, m.held.StepSuspend
	}
	c.Compacting = m.compacting != nil
	c.ProcessGone = m.processGone
	c.AwaitsPod, c.AwaitsPodSince = nil, time.Time{}
	if awaited := m.awaitsPod; awaited != nil {
		c.AwaitsPod, c.AwaitsPodSince = cloneLocator(&awaited.pod), awaited.since
	}
	c.RegisteredPods = m.registeredPods.clone()
	return c
}

// StoredClaim is c in the form a claim write hands the store. A pending delivery has a table of
// its own, and the store holds none of the fields current overlays on the claim the machine
// reports: a suspension held for its turn (SuspensionHeld, SuspensionHeldBy, SuspensionHeldStep), a compaction in
// flight (Compacting), a process the runtime reported gone (ProcessGone), the pod a launch waits
// on and since when (AwaitsPod, AwaitsPodSince) and the pods an agent of the claim registered in
// (RegisteredPods). Only the
// machine holds them, in memory, and internal/store writes none of them, so the one statement
// below clears every one, and no stored claim, nor a claim compared with one, carries any of
// them. A field that current comes to overlay belongs in that statement too.
//
// No caller needs one of them on the claim it hands the store: the machine's own writes hand it
// the claim the machine holds, which carries none of them (stored); the boot's repair hands it a
// claim the store read back (internal/daemon's supervisor.restore); and a project pause's stop
// hands it the claim one of those writes built (internal/daemon's projectPause.stopTx). Call
// NormalizeClaim before this when c will also construct a machine.
func StoredClaim(c Claim) Claim {
	c.Pending, c.SuspensionHeld, c.SuspensionHeldBy, c.SuspensionHeldStep, c.Compacting, c.ProcessGone, c.AwaitsPod, c.AwaitsPodSince, c.RegisteredPods =
		nil, false, "", false, false, false, nil, time.Time{}, RegisteredPods{}
	return c
}

func (m *Machine) publish() {
	view := &publishedView{ClaimView: ClaimView{Claim: m.current(), Stopping: m.stopping},
		bootRelaunchOwed: m.bootRelaunchOwed}
	if owed := m.owedStops(); len(owed) > 0 {
		view.OwedStops = slices.Clone(owed)
	}
	if w := m.pacedWake(); w != nil {
		view.place, view.WakeWaiting = w.place, &WakeWaiting{Kind: w.kind}
	} else if m.waitsOutLaunchFailures() {
		view.until, view.WakeWaiting = m.relaunch.until, &WakeWaiting{Kind: WakeLaunchHeld}
	}
	m.view.Store(view)
}

func (m *Machine) pacedWake() *wake {
	if w := m.wake; w != nil && w.pause == 0 && w.park == nil {
		return w
	}
	return nil
}

type publishedView struct {
	ClaimView
	place            *wakepace.Place
	until            time.Time
	bootRelaunchOwed bool
}

func (p *publishedView) due() time.Time {
	if p.place == nil {
		return p.until
	}
	return p.place.Estimate()
}

func (m *Machine) stoppingProcess() func() {
	m.stopping = true
	if m.refusal == nil {
		m.publish()
	}
	return func() { m.stopping = false }
}

func (m *Machine) unlock() {
	if m.evicted.Load() {
		m.section = ""
		m.mu.Unlock()
		return
	}
	if m.refusal != nil {
		m.settleRefusal(m.worker())
	}
	m.armWindowEnd()
	m.armRestoredResult()
	m.endRefreshLane()
	m.endPodPark()
	m.endPodLoad()
	m.endLoggedWake()
	m.tellWakeQueue()
	if m.rereadOwed == "" {
		m.publish()
	}
	m.decide(nil)
	m.section = ""
	callback := m.quiescentLocked()
	m.mu.Unlock()
	if callback != nil {
		callback(m)
	}
}

func (m *Machine) evictableLocked() bool {
	return m.claim.State == StateRetired && m.owedWrite == nil && !m.unsaved && m.rereadOwed == "" && m.goroutines == 0
}

func (m *Machine) quiescentLocked() func(*Machine) {
	if !m.evicted.Load() && m.evictableLocked() {
		return m.onQuiescent
	}
	return nil
}

func (m *Machine) finishGoroutine() {
	m.mu.Lock()
	m.goroutines--
	m.idle.Broadcast()
	callback := m.quiescentLocked()
	m.mu.Unlock()
	if callback != nil {
		callback(m)
	}
}

// OnQuiescent installs the callback invoked after an eligible retired decision releases its lock.
func (m *Machine) OnQuiescent(callback func(*Machine)) {
	m.mu.Lock()
	m.onQuiescent = callback
	m.mu.Unlock()
}

// Evict refuses while the machine is live, deciding, or still owes a durable write.
func (m *Machine) Evict() bool {
	if !m.mu.TryLock() {
		if m.Published().State == StateRetired && m.evictionWaiting.CompareAndSwap(false, true) {
			go m.retryEvictionAfterUnlock()
		}
		return false
	}
	defer m.mu.Unlock()
	if m.evicted.Load() {
		return true
	}
	if !m.evictableLocked() {
		return false
	}
	m.evicted.Store(true)
	return true
}

func (m *Machine) retryEvictionAfterUnlock() {
	m.mu.Lock()
	callback := m.quiescentLocked()
	m.evictionWaiting.Store(false)
	m.mu.Unlock()
	if callback != nil {
		callback(m)
	}
}

// OnDurableState installs the daemon callback for the durable transitions it acts on: ready,
// working and failed. Two of them are terminal for the workflow and one, working, is not: the
// daemon reads a turn starting to stamp a woken pod's first turn. The callback runs after the
// transition's claim write has succeeded, and a machine keeps one, so a daemon that observes
// more than one of them observes them in that one callback.
func (m *Machine) OnDurableState(callback func(Claim, ClaimState)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onDurableState = callback
}

func (m *Machine) report(c Claim, state ClaimState) {
	if m.onDurableState != nil {
		m.onDurableState(c, state)
	}
}

func (m *Machine) durableWrite(ctx context.Context, state ClaimState, write func(context.Context) error) error {
	if err := write(ctx); err != nil {
		m.oweDurableState(state)
		return err
	}
	m.report(copyClaim(m.claim), state)
	return nil
}

const turnStartedLine = "supervise: a turn started"

const turnEndedLine = "supervise: a turn ended"

func (m *Machine) logTurn(line, delivery string, attrs ...any) {
	if delivery != "" {
		attrs = append([]any{"delivery", delivery}, attrs...)
	}
	m.log.Info(line, append([]any{"generation", m.claim.Generation}, attrs...)...)
}

func (m *Machine) startTurn(delivery string) {
	m.clearTurnUndo()
	m.claim.LastTurnStart = m.deps.Clock.Now()
	m.turnsDelivery, m.turnStartRead = delivery, true
	m.logTurn(turnStartedLine, delivery)
	m.restoredDoubt.due = time.Time{}
	m.disarm(TimerRestoredResult)
}

func (m *Machine) endTurn() {
	m.logTurn(turnEndedLine, m.turnsDelivery)
	m.turnsDelivery, m.turnStartRead = "", false
}

func (m *Machine) disownTurn() {
	if m.claim.Pending.ConfirmedAt.IsZero() {
		m.turnsDelivery = ""
	}
}

// Wait blocks until every send and registration event the machine started has been handled,
// before the daemon closes the store. At shutdown it first drains the registration's write,
// whose Taken callback joins registrationEvents before that write returns.
func (m *Machine) Wait() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ctx.Err() != nil {
		m.stopRegistration()
	}
	for m.goroutines > 0 || m.registrationEvents.Load() > 0 {
		m.idle.Wait()
	}
}

func (m *Machine) fence(ctx context.Context, ev Event) (bool, error) {
	pending := m.claim.Pending
	switch ev := ev.(type) {
	case RuntimeObservation:
		held := ""
		if m.claim.Locator != nil {
			held = m.claim.Locator.Incarnation
		}
		if got := ev.Observation.Locator.Incarnation; held == "" || got != held {
			m.dropStale("RuntimeObservation", "incarnation", got, held)
			return false, nil
		}
	case StreamHello:
		if ev.Generation != m.claim.Generation {
			m.dropStale("StreamHello", "generation", fmt.Sprint(ev.Generation), fmt.Sprint(m.claim.Generation))
			return false, nil
		}
		if m.launchRecordsNoProcess() {
			m.dropStale("StreamHello", "process", fmt.Sprint(ev.Generation), "none")
			return false, nil
		}
	case StreamAnswered:
		if ev.Generation < m.sessionFrom || ev.Generation > m.claim.Generation {
			m.dropStale("StreamAnswered", "generation", fmt.Sprint(ev.Generation),
				fmt.Sprintf("%d..%d", m.sessionFrom, m.claim.Generation))
			return false, nil
		}
	case StreamTurnStart:
		if ev.DeliveryID != "" && (pending == nil || pending.ID != ev.DeliveryID || m.replaced == ev.DeliveryID) {
			m.dropStale("StreamTurnStart", "delivery", ev.DeliveryID, pendingID(pending))
			return false, nil
		}
	case StreamPromptResult:
		earlier := ev.Generation != 0 && ev.Generation != m.claim.Generation
		if pending == nil || pending.ID != ev.DeliveryID || m.replaced == ev.DeliveryID || earlier {
			m.dropStale("StreamPromptResult", "delivery", ev.DeliveryID, pendingID(pending))
			return false, nil
		}
	case StreamLateRefusal:
		superseded := ev.ConnSequence != 0 && ev.ConnSequence < m.markedThrough
		named := pending != nil && pending.MarkedBy != "" && pending.ID == ev.DeliveryID
		pendingNamed := pending != nil && pending.ID == ev.DeliveryID && !ev.Replayed
		if pending == nil || superseded || !(named || pendingNamed || m.takesBackConfirmed(ev)) {
			m.dropStale("StreamLateRefusal", "delivery", ev.DeliveryID, pendingID(pending))
			return false, nil
		}
	case PromptAcked:
		m.notePrompt(ev.DeliveryID, ev.Request, false)
		return m.fenceOutcome(ctx, "PromptAcked", ev.Generation, ev.DeliveryID, ev.send, false)
	case PromptRefused:
		m.notePrompt(ev.DeliveryID, ev.Request, false)
		return m.fenceOutcome(ctx, "PromptRefused", ev.Generation, ev.DeliveryID, ev.send, errors.Is(ev.Err, errSendAnswered))
	case Timer:
		a, ok := m.timers[ev.Kind]
		if !ok || a.seq != ev.Seq || ev.Generation != m.claim.Generation || a.deliveryID != ev.DeliveryID ||
			(timesADelivery(ev.Kind) && pendingID(pending) != ev.DeliveryID) {
			m.dropStale("Timer", "timer", fmt.Sprintf("%s#%d", ev.Kind, ev.Seq), fmt.Sprintf("%s#%d", ev.Kind, a.seq))
			return false, nil
		}
		delete(m.timers, ev.Kind)
	case RequestRegister:
		if pass, err := m.fenceRequest("register", ev.Generation, ev.Session); !pass {
			if errors.Is(err, claim.SameAgentRefusal) {
				m.markRollEdge(ev)
			}
			return false, err
		}
		if m.launchRecordsNoProcess() {
			m.log.Warn("supervise: refused a registration: the launch at its generation records no process",
				"generation", ev.Generation, "session", ev.Session)
			return false, &RefusedError{State: m.claim.State, Request: "register", Reason: "the launch records no process"}
		}
		return true, nil
	case RequestReady:
		return m.fenceRequest("ready", ev.Generation, ev.Session)
	case RequestExit:
		return m.fenceRequest("exit", ev.Generation, ev.Session)
	case PodUpdateSignalled:
		return m.fenceRequest("ready_for_update", ev.Generation, ev.Session)
	case CompactEnded:
		if !m.ownsCompaction(ev.Generation) {
			if lost := m.lostCompaction; lost != nil && lost.generation == ev.Generation {
				ended := ev
				lost.ended = &ended
			}
			m.log.Warn("supervise: the compaction's end reached a claim that no longer holds it; the claim was not given back and sent nothing",
				"generation", ev.Generation, "claimGeneration", m.claim.Generation, "state", m.claim.State)
			return false, ErrCompactProcessGone
		}
	}
	return true, nil
}

func timesADelivery(kind TimerKind) bool {
	switch kind {
	case TimerTurn, TimerPromptRetry, TimerRestoredResult:
		return true
	default:
		return false
	}
}

func (m *Machine) fenceOutcome(ctx context.Context, event string, generation uint64, deliveryID string, send *sending, unsent bool) (bool, error) {
	current := m.send
	if current == nil {
		current = m.lastSend
	}
	if send != nil && current != nil && send != current {
		m.dropStale(event, "send", deliveryID, current.id)
		return false, nil
	}
	own := m.send != nil && m.send.id == deliveryID && m.send.generation == generation
	resulted := own && m.send.resulted
	if own {
		m.send = nil
	}
	forgotUnsent := unsent && !own
	p := m.claim.Pending
	ran := p != nil && p.ID == deliveryID && !p.ConfirmedAt.IsZero() && p.Ran
	if !resulted && !ran && !forgotUnsent && generation == m.claim.Generation && pendingID(p) == deliveryID {
		return true, nil
	}
	if own {
		m.helloDuringSend = false
		return false, m.sendPending(ctx)
	}
	switch {
	case generation != m.claim.Generation:
		m.dropStale(event, "generation", fmt.Sprint(generation), fmt.Sprint(m.claim.Generation))
	case ran:
		m.dropStale(event, "result", deliveryID, "ran")
	case forgotUnsent:
		m.dropStale(event, "answered", deliveryID, pendingID(p))
	default:
		m.dropStale(event, "delivery", deliveryID, pendingID(p))
	}
	return false, nil
}

func (m *Machine) fenceRequest(request string, generation uint64, session string) (bool, error) {
	return fenceClaimRequest(&m.claim, request, generation, session)
}

func fenceClaimRequest(c *Claim, request string, generation uint64, session string) (bool, error) {
	if generation != c.Generation {
		return false, fmt.Errorf("%s for %s at generation %d, the claim is at %d: %w",
			request, c.Token, generation, c.Generation, claim.StaleGeneration)
	}
	if c.Session != "" && !c.HoldsSession(session) {
		return false, fmt.Errorf("%s for %s as session %q, the claim resumes %q: %w",
			request, c.Token, session, c.Session, claim.SameAgentRefusal)
	}
	return true, nil
}

// RetiredRegistrationRefusal answers what the machine would refuse for a retired claim.
// The bool is false for a claim that is not retired.
func RetiredRegistrationRefusal(c *Claim, generation uint64, session string) (error, bool) {
	if c.State != StateRetired {
		return nil, false
	}
	if pass, err := fenceClaimRequest(c, "register", generation, session); !pass {
		return err, true
	}
	return retiredRequestRefusal(c, onRegister, "register"), true
}

func retiredRequestRefusal(c *Claim, kind eventKind, request string) error {
	r, ok := table[key{StateRetired, kind}]
	if !ok || r.ignore == "" {
		return fmt.Errorf("the retired %s request has no refusal in the transition table", request)
	}
	return &RefusedError{State: c.State, Request: request, Reason: r.ignore}
}

func (m *Machine) markRollEdge(ev RequestRegister) {
	if m.claim.SessionFile != "" || m.deps.PluginContract <= 0 || ev.PluginContract >= m.deps.PluginContract ||
		m.claim.Generation == m.claim.AgentResumeGeneration || m.refusedEarlierRelease == m.claim.Generation {
		return
	}
	m.refusedEarlierRelease = m.claim.Generation
	m.log.Warn("supervise: refused the registration of a process an earlier release started for a claim with a session and no file; its end is charged nothing",
		"session", m.claim.Session, "registeringSession", ev.Session, "pluginContract", ev.PluginContract,
		"daemonContract", m.deps.PluginContract, "generation", m.claim.Generation)
}

func (m *Machine) launchRecordsNoProcess() bool {
	return m.claim.State == StateLaunching && m.claim.Locator == nil
}

func (m *Machine) dropStale(event, fence, got, held string) {
	seen := event + "/" + fence + "/" + got
	if m.stale[seen] {
		return
	}
	m.stale[seen] = true
	m.log.Warn("supervise: dropped a stale event", "event", event, "fence", fence, "got", got, "held", held)
}

func (m *Machine) launch(ctx context.Context, cause string) error {
	return m.launchAfter(ctx, false, false, false, nil, cause)
}

func (m *Machine) launchAfter(ctx context.Context, charged, exempt, requested bool, place *wakepace.Place, cause string) error {
	return m.launchGated(ctx, charged, exempt, requested, place, cause, nil)
}

func (m *Machine) launchGated(ctx context.Context, charged, exempt, requested bool, place *wakepace.Place, cause string,
	gate func(context.Context) (bool, error)) error {
	again := func(ctx context.Context) error { return m.launchGated(ctx, charged, exempt, false, nil, cause, gate) }
	if err := m.checkLaunch(ctx); err != nil {
		return m.relaunchRefused(ctx, m.pluginRelaunch.waitsUnder(), again, err)
	}
	m.launchCheckWaiting = false
	if left, err := m.startLeftWhileParked(ctx, m.pluginRelaunch.waitsUnder(), again); left {
		return err
	}
	if until, full := m.launchFailuresFull(); full {
		return m.waitOutLaunchFailures(ctx, until, cause, charged, exempt)
	}
	if gate != nil {
		if waits, err := gate(ctx); waits || err != nil {
			return err
		}
	}
	return m.reserveWake(ctx, exempt, place, func(ctx context.Context) error {
		return m.launchNow(ctx, charged, exempt, requested, cause)
	}, again)
}

func (m *Machine) startLeftWhileParked(ctx context.Context, kind WakeKind, again func(context.Context) error) (bool, error) {
	if m.claim.Locator != nil || (m.claim.State != StateLaunching && !m.claim.ReleasedLaunch()) {
		return false, nil
	}
	start := m.claim.Start
	switch err := m.startHolds(ctx, start); {
	case err == nil:
		return false, nil
	case errors.Is(err, ErrStartLeft):
		holds, read := m.pendingWorkHolds(ctx)
		if read != nil {
			return true, m.startReadFailed(ctx, kind, again, "supervise: the read of whether the task the claim holds is still its work failed, where the launch it waited for is of work its issue has left; trying the launch again at the probe interval", start, read)
		}
		if holds {
			p := m.claim.Pending
			m.log.Info("supervise: the launch this start waited for is of work its issue has left, but the claim holds a task of work its issue still holds; the launch goes on for that task",
				"error", err, "delivery", p.ID, "phase", string(p.Phase), "generation", p.Generation)
			return false, nil
		}
		return true, m.startLeft(ctx, err)
	default:
		return true, m.startReadFailed(ctx, kind, again, "supervise: the read of the phase of the start this launch waited for failed; trying the launch again at the probe interval", start, err)
	}
}

func (m *Machine) startReadFailed(ctx context.Context, kind WakeKind, again func(context.Context) error, line string, start StartWork, err error) error {
	m.log.Warn(line, "phase", string(start.Phase), "generation", start.Generation, "error", err)
	return m.retryLaunchAtProbe(ctx, kind, again, err)
}

func (m *Machine) pendingWorkHolds(ctx context.Context) (bool, error) {
	p := m.claim.Pending
	if !HoldsWork(p) || !p.ConfirmedAt.IsZero() {
		return false, nil
	}
	drop, err := m.pendingDrop(ctx, *p)
	return err == nil && drop == keepsTask, err
}

func (m *Machine) startLeft(ctx context.Context, err error) error {
	m.log.Info("supervise: the launch this start waited for is of work its issue has left; suspending the claim with no process started", "error", err)
	m.claim.Start = StartWork{}
	m.claim.endSignOffMark()
	return errors.Join(err, m.suspended(ctx, SuspendedByDaemon, nil, stopOwed))
}

func (m *Machine) launchNow(ctx context.Context, charged, exempt, requested bool, cause string) error {
	intent := m.pluginRelaunch
	m.commitPluginRelaunch()
	waiting, awaits := m.podRoundWaiting, m.awaitsPod
	m.awaitRecord(m.letGo(ctx, cause))
	m.awaitsPod = awaits
	m.refusedEarlierRelease = 0
	if !m.replaceEndedSession(ctx) {
		m.replaceAgedSession(ctx, exempt)
	}
	return m.launchTries(ctx, launchTry{intent: intent, charged: charged, exempt: exempt, requested: requested, waiting: waiting,
		stopFirst: stopsFirst(cause)}, nil)
}

type launchTry struct {
	intent                                                 *pluginIntent
	charged, exempt, requested, waiting, stopFirst, review bool
}

// ErrLaunchWaits is a launch whose spec builder (Deps.Specs) read an input that has not caught up
// yet or a service that did not answer: a reviewer's launch whose GitHub read of the pull request
// got no answer, an outage or a rate limit, or a head the store has not recorded yet. It says
// nothing about the claim, so launchTries charges nothing for it and tries the same launch again
// at the probe interval, capped for a reviewer waiting for its first pull request. A builder wraps
// it only for such a wait: a refusal the next try would meet again is charged to the launch budget.
var ErrLaunchWaits = wait.New("the launch waits for what its spec reads to catch up")

// ErrNoReviewPullRequest is a reviewer launch whose issue records no pull request
// (internal/daemon's reviewCommits): a reviewer reviews only commits the record holds. It
// is a refusal, which launchTries charges to the launch budget as every refusal, so the claim fails
// once that budget runs out and its architect is told. The one exception is the launch
// firstMessageWaits names, which waits for the pull request instead (ErrReviewPullRequestWaits).
var ErrNoReviewPullRequest = errors.New("a reviewer reviews only commits the record holds")

// ErrReviewPullRequestWaits is a reviewer launch whose issue records no pull request
// (ErrNoReviewPullRequest) that waits for one, charging nothing (launchTries): the launch of a
// reviewer that got its claim from its first message, before its step, while that message can
// still arrive (firstMessageWaits).
var ErrReviewPullRequestWaits = fmt.Errorf("the reviewer waits for a recorded pull request: %w", ErrLaunchWaits)

func (m *Machine) firstMessageWaits(ctx context.Context) (bool, error) {
	if m.deps.FirstMessageKeepEnds == nil {
		return false, nil
	}
	ends, err := m.deps.FirstMessageKeepEnds(ctx, m.current())
	if err != nil || ends.IsZero() {
		return false, err
	}
	return m.deps.Clock.Now().Before(ends), nil
}

func (m *Machine) reviewRefusal(ctx context.Context, err error) error {
	switch waits, read := m.firstMessageWaits(ctx); {
	case read != nil:
		return errors.Join(err, read)
	case waits:
		return fmt.Errorf("%w: %w", err, ErrReviewPullRequestWaits)
	}
	return err
}

const reviewPullRequestRetry = 30 * time.Second

// AssignedHeadMoved is the refusal of a reviewer's launch whose assigned pull request GitHub
// answers at another head than its architect assigned, past the bound of the launch's wait for a
// new assignment (the daemon's readReviewBase); Refusal is its sentence. A launch whose budget it
// spends fails under CauseAssignedHeadMoved (failLaunch): the cause is read off this type, which
// only that read builds, so no other refusal reads as it, whatever its text quotes.
type AssignedHeadMoved struct{ Refusal string }

func (e *AssignedHeadMoved) Error() string { return e.Refusal }

const launchWaitsLine = "supervise: the launch waits for what its spec reads; trying it again after retryAfter, charging nothing"

type podGrant struct {
	token string
	hold  *podHold
}

func (m *Machine) launchTries(ctx context.Context, l launchTry, granted *podGrant) (err error) {
	starting, started := m.startable(ctx)
	defer started()
	defer func() {
		if err != nil && !errors.Is(err, ErrStartStopped) && errors.Is(context.Cause(starting), ErrStartStopped) {
			err = errors.Join(err, ErrStartStopped)
		}
	}()
	stopAsked := false
	for {
		var token string
		var hold *podHold
		if granted != nil {
			token, hold, granted = granted.token, granted.hold, nil
		} else {
			var err error
			if token, err = m.writeTry(starting, l); err != nil {
				return err
			}
			if l.charged {
				if left, err := m.startLeftWhileParked(ctx, l.intent.waitsUnder(), m.launchFromTop(l)); left {
					return err
				}
			}
			if pause, holds := m.pauseHolds(); holds {
				return m.pauseHeldTry(starting, l, pause)
			}
			var parked bool
			if hold, parked = m.askPod(starting, l, token); parked {
				return nil
			}
			if l.stopFirst {
				l.stopFirst, stopAsked = false, true
				if err := m.stopPrevious(starting); err != nil {
					m.log.Warn("supervise: the runtime did not confirm the stop of the running process this launch replaces; its start waits that process out",
						"generation", m.claim.Generation, "error", err)
				}
			}
		}
		loc, way, specRepository, err := m.start(starting, token)
		if !errors.Is(err, runtime.ErrAwaitingPodRound) {
			m.awaitsPod = nil
		}
		m.claim.LeakCheckCause = ""
		if starting.Err() == nil {
			m.claim.LeakCheckCause = storetext.FarSideText(runtime.LeakCheckCause(err))
		}
		if err == nil {
			m.previous = nil
			m.stopUnconfirmed = false
			m.claim.Locator, m.claim.Start = &loc, StartWork{}
			m.claim.WorkingRepository = m.workingRepository(starting, loc, specRepository)
			profile := m.launchProfiles.Load()
			m.claim.LaunchProfile = profile.profile
			m.claim.SessionRun.Backend, m.claim.SessionRun.Role = profile.backend, m.claim.Role
			m.leftPodRoundAt(loc)
			m.armBoot()
			m.log.Info("supervise: launched", "generation", m.claim.Generation, "incarnation", loc.Incarnation,
				"resumed", way != wayNone, "resumedBy", string(way))
			m.podStarted(hold, loc)
			recorded := false
			if m.deps.LaunchStarted != nil {
				recorded = m.deps.LaunchStarted(m.current())
			}
			err := m.persist(starting)
			if recorded || err == nil {
				profile.recorded.Store(true)
			}
			return err
		}
		m.podStartFailed(hold)
		if starting.Err() != nil {
			if !stopAsked {
				m.stopUnconfirmed = true
			}
			m.log.Info("supervise: launch cut short; its context ended", "generation", m.claim.Generation, "error", err)
			return err
		}
		if errors.Is(err, errForgetUnwritten) {
			return m.tryUnwritten(starting, l, err)
		}
		if errors.Is(err, errHoldUnanswered) {
			err = errors.Join(err, m.stopPrevious(starting))
			m.log.Warn("supervise: the store did not answer the session's hold; trying the launch again at the probe interval, charging nothing",
				"generation", m.claim.Generation, "error", err)
			m.relaunchAtProbe(l)
			return errors.Join(err, m.persist(starting))
		}
		if errors.Is(err, ErrNoReviewPullRequest) {
			err = m.reviewRefusal(starting, err)
		}
		m.claim.LastStartFailure, m.claim.LastStartFailureAt = storetext.FarSideError(err.Error()), m.deps.Clock.Now()
		if errors.Is(err, runtime.ErrStaleHandle) {
			return errors.Join(err, m.failWithEngineCause(ctx, CauseLaunchRefused, err.Error(), "stale_handle"))
		}
		if errors.Is(err, runtime.ErrCheckoutMismatch) && m.deps.RecordEngineEnd != nil {
			return errors.Join(err, m.failCheckout(ctx, err.Error()))
		}
		if errors.Is(err, runtime.ErrRoleUnavailable) && m.deps.RecordEngineEnd != nil {
			return errors.Join(err, m.failWithEngineCause(ctx, CauseLaunchRefused, err.Error(), "role_unavailable"))
		}
		if errors.Is(err, runtime.ErrPreviousTreeInUse) {
			m.logFarSideError(ctx, slog.LevelWarn, "supervise: launch waits for the previous tree's Sandbox", err,
				"generation", m.claim.Generation, "retryAfter", m.deps.Timeouts.Probe)
			m.relaunchAtProbe(l)
			return m.persist(starting)
		}
		if errors.Is(err, ErrLaunchWaits) {
			err = errors.Join(err, m.stopPrevious(starting))
			delay := m.deps.Timeouts.Probe
			if errors.Is(err, ErrReviewPullRequestWaits) {
				delay, l.review = min(delay, reviewPullRequestRetry), true
			}
			m.logFarSideError(ctx, slog.LevelWarn, launchWaitsLine, err, "generation", m.claim.Generation, "retryAfter", delay)
			m.relaunchAfter(l, delay)
			return errors.Join(err, m.persist(starting))
		}
		if errors.Is(err, runtime.ErrSessionStore) {
			return m.startWaitsForStore(starting, err, l.charged, l.exempt)
		}
		if errors.Is(err, runtime.ErrProjectReleased) {
			return m.startWaitsForRelease(starting, err, l.charged, l.exempt)
		}
		if errors.Is(err, runtime.ErrAwaitingPodRound) {
			return m.startWaitsForPodRound(starting, err, l.charged, l.exempt, l.waiting)
		}
		var tooLarge *runtime.PromptTooLarge
		if errors.As(err, &tooLarge) {
			return m.promptRefused(ctx, starting, err)
		}
		if !errors.Is(err, wait.ErrWaiting) && m.claim.Start.Obligation.Valid() && m.deps.RecordStartFailure != nil {
			if _, recordErr := m.deps.RecordStartFailure(starting, m.claim.Token, m.claim.Start.Obligation, m.claim.Generation, err.Error()); recordErr != nil {
				m.log.Warn("supervise: the start-failure record did not commit", "claim", m.claim.Token)
			}
		}
		err = errors.Join(err, m.stopPrevious(starting))
		spent := m.chargeLaunch(runtime.OutcomeLaunchFailed)
		m.logFarSideError(ctx, slog.LevelWarn, "supervise: launch failed", err,
			"generation", m.claim.Generation, "launchFailures", m.claim.Budgets.LaunchFailures, "limit", m.deps.Limits.LaunchFailures)
		if spent {
			return m.failLaunch(ctx, err, fmt.Sprintf("launch failures ran out: %v", err))
		}
		if until, full := m.launchFailuresFull(); full {
			return errors.Join(err, m.waitOutLaunchFailures(starting, until, noEnd, true, l.exempt))
		}
		l.charged = true
		l.waiting = false
	}
}

func (m *Machine) heldTryWake(l launchTry, token string) *wake {
	held := &wake{kind: l.intent.waitsUnder(), state: m.claim.State, paid: true, ran: true, again: m.launchFromTop(l)}
	held.run = func(ctx context.Context) error {
		if held.park == nil {
			return m.launchTries(ctx, l, nil)
		}
		return m.launchTries(ctx, l, &podGrant{token: token, hold: held.park})
	}
	return held
}

func (m *Machine) stopLetGo(ctx context.Context, waitsFor string) {
	if stopped := m.stopPrevious(ctx); stopped != nil {
		m.log.Warn("supervise: the runtime did not confirm the stop of the process this launch let go; the launch waits for "+waitsFor+" all the same",
			"generation", m.claim.Generation, "error", stopped)
	}
}

func (m *Machine) writeTry(starting context.Context, l launchTry) (token string, err error) {
	m.claim.State = StateLaunching
	m.claim.StartOwedSince = m.claim.OwedStartSince()
	m.claim.Generation++
	if !m.claim.StartOwedSince.IsZero() {
		m.claim.StartOwedGeneration = m.claim.Generation
	} else {
		m.claim.StartOwedGeneration = 0
	}
	token = rand.Text()
	m.claim.BootTokenHash = HashBootToken(token)

	m.claim.Failure, m.claim.FailureCause, m.claim.FailedAt, m.claim.PodEnd = "", "", time.Time{}, ""
	if m.claim.SessionRun.Profile == "" && (m.claim.Session != "" || m.claim.SessionFile != "") {
		m.claim.SessionRun.Profile = cmp.Or(m.claim.LaunchProfile, runtime.LegacyRoleProfile)
	}
	if err = m.persist(starting); err != nil {
		return "", m.tryUnwritten(starting, l, err)
	}
	if m.launchWritten != nil {
		close(m.launchWritten)
		m.launchWritten = nil
	}
	if l.charged {
		if err = m.backOff(starting); err != nil {
			return "", err
		}
	}
	return token, nil
}

func (m *Machine) tryUnwritten(starting context.Context, l launchTry, err error) error {
	switch {
	case writeFailureOf(err) == WriteRefused:
		return err
	case errors.Is(err, errWritesWait):
		if m.previous != nil {
			m.stopUnconfirmed = true
			m.holdAfterRecord(afterRecord{stopPrevious: true})
		}
	default:
		err = errors.Join(err, m.stopPrevious(starting))
	}
	if starting.Err() == nil {
		m.log.Warn("supervise: the launch could not be written; trying it again at the probe interval",
			"generation", m.claim.Generation, "error", err)
		m.relaunchAtProbe(l)
	}
	return err
}

func (m *Machine) relaunchAtProbe(l launchTry) {
	m.relaunchAfter(l, m.deps.Timeouts.Probe)
}

func (m *Machine) relaunchAfter(l launchTry, delay time.Duration) {
	m.relaunchLater(delay, l.intent.waitsUnder(), m.launchFromTop(l))
}

func (m *Machine) launchFromTop(l launchTry) func(context.Context) error {
	return m.retryHolding(l.intent, func(ctx context.Context) error {
		var gate func(context.Context) (bool, error)
		if l.review {
			gate = func(ctx context.Context) (bool, error) { return m.reviewPullRequestWaits(ctx, l) }
		}
		return m.launchGated(ctx, l.charged, l.exempt, false, nil, noEnd, gate)
	})
}

func (m *Machine) reviewPullRequestWaits(ctx context.Context, l launchTry) (bool, error) {
	if m.deps.ReviewHead == nil {
		return false, nil
	}
	head, err := m.deps.ReviewHead(ctx, m.claim.Issue, m.claim.Role, m.claim.Token)
	if err != nil || head != "" {
		return false, nil
	}
	if waits, err := m.firstMessageWaits(ctx); err != nil || !waits {
		return false, nil
	}
	delay := min(m.deps.Timeouts.Probe, reviewPullRequestRetry)
	m.logFarSideError(ctx, slog.LevelWarn, launchWaitsLine,
		fmt.Errorf("no pull request is recorded for %s: %w", m.claim.Issue, ErrReviewPullRequestWaits),
		"generation", m.claim.Generation, "retryAfter", delay)
	m.relaunchAfter(l, delay)
	return true, m.persist(ctx)
}

func (m *Machine) promptRefused(ctx, starting context.Context, refusal error) error {
	err := errors.Join(refusal, m.stopPrevious(starting))
	m.log.Error("supervise: the role's system prompt is too large to launch; failing the claim, charging no launch failure",
		"generation", m.claim.Generation, "error", err, "launchFailures", m.claim.Budgets.LaunchFailures)
	return m.failLaunch(ctx, err, fmt.Sprintf("launch refused, charged no launch failure: %v", refusal))
}

func (m *Machine) failLaunch(ctx context.Context, err error, detail string) error {
	cause := m.claim.PendingCause
	var moved *AssignedHeadMoved
	switch {
	case errors.As(err, &moved):
		cause = CauseAssignedHeadMoved
	case cause == "":
		cause = failureCause(runtime.OutcomeLaunchFailed)
	}
	return errors.Join(err, m.fail(ctx, cause, detail))
}

func (m *Machine) startable(ctx context.Context) (context.Context, func()) {
	starting, cancel := context.WithCancelCause(ctx)
	m.startMu.Lock()
	m.cancelStart, m.startStopped = cancel, false
	m.startMu.Unlock()
	return starting, func() {
		m.startMu.Lock()
		m.cancelStart = nil
		m.startMu.Unlock()
		cancel(nil)
	}
}

// ErrStartStopped is the cause of a start a stop of its claim cut short (stopStart): the launch's
// error wraps it, so the caller that asked for the start reads it as one that ends with no launch
// owed, the claim the stop retired staying retired — the outbox's start row finishes rather than
// retrying (internal/daemon's outbox).
var ErrStartStopped = errors.New("a stop of the claim cut its start short")

func (m *Machine) stopStart(why string, cause error) bool {
	m.startMu.Lock()
	defer m.startMu.Unlock()
	if m.cancelStart == nil {
		return false
	}
	m.log.Info("supervise: cancelling the start in flight", "why", why)
	m.cancelStart(cause)
	m.startStopped = true
	return true
}

func (m *Machine) stoppedAStart() bool {
	m.startMu.Lock()
	defer m.startMu.Unlock()
	stopped := m.startStopped
	m.startStopped = false
	return stopped
}

const (
	sessionStoreRetry  = time.Minute
	sessionStoreReport = time.Hour
)

func (m *Machine) startWaitsForStore(ctx context.Context, cause error, charged, exempt bool) error {
	err := errors.Join(cause, m.stopPrevious(ctx))
	m.logFarSideError(ctx, slog.LevelError, "supervise: the session store could not answer this start; trying it again every minute, charging nothing",
		err, "generation", m.claim.Generation, "retry", sessionStoreRetry)
	m.tellStoreFault(cause)
	m.relaunchLater(sessionStoreRetry, WakeLaunch, func(ctx context.Context) error {
		return m.launchAfter(ctx, charged, exempt, false, nil, noEnd)
	})
	return errors.Join(err, m.persist(ctx))
}

func (m *Machine) startWaitsForRelease(ctx context.Context, cause error, charged, exempt bool) error {
	stopped := m.stopPrevious(ctx)
	m.log.Info("supervise: the project release holds every pod of the project; this start charges nothing and waits",
		"generation", m.claim.Generation, "retry", m.deps.Timeouts.Probe, "error", errors.Join(cause, stopped))
	m.relaunchLater(m.deps.Timeouts.Probe, WakeLaunch, func(ctx context.Context) error {
		return m.launchAfter(ctx, charged, exempt, false, nil, noEnd)
	})
	if failed := errors.Join(stopped, m.persist(ctx)); failed != nil {
		return errors.Join(cause, failed)
	}
	return wait.Routine(cause)
}

const podRoundRetry = time.Minute

const podRoundWaitLine = "supervise: this start waits for its pod's update round; trying it again every minute, charging nothing"

func (m *Machine) startWaitsForPodRound(ctx context.Context, cause error, charged, exempt, waiting bool) error {
	err := errors.Join(cause, m.stopPrevious(ctx))
	if !waiting {
		m.log.Warn(podRoundWaitLine, "generation", m.claim.Generation, "retry", podRoundRetry, "error", err)
	}
	m.relaunchLater(podRoundRetry, WakeLaunch, func(ctx context.Context) error {
		return m.launchAfter(ctx, charged, exempt, false, nil, noEnd)
	})
	m.podRoundWaiting = true
	prior := m.awaitsPod
	m.awaitsPod = nil
	var refusal *runtime.AwaitingPodRound
	if errors.As(cause, &refusal) {
		since := m.deps.Clock.Now()
		if prior != nil && locatorPod(&prior.pod) == locatorPod(&refusal.Pod) {
			since = prior.since
		}
		m.awaitsPod = &podRoundWait{pod: refusal.Pod, since: since}
	}
	return errors.Join(err, m.persist(ctx))
}

type podRoundWait struct {
	pod   runtime.Locator
	since time.Time
}

// RegisteredPods is the set of pods in which an agent of a claim registered a session, as its
// machine knows it (Claim.RegisteredPods).
type RegisteredPods struct {
	Pods    []string
	Unknown bool
}

func (s *RegisteredPods) add(pod string) {
	if pod != "" && !slices.Contains(s.Pods, pod) {
		s.Pods = append(s.Pods, pod)
	}
}

func (s RegisteredPods) join(o RegisteredPods) RegisteredPods {
	joined := s.clone()
	for _, pod := range o.Pods {
		joined.add(pod)
	}
	joined.Unknown = joined.Unknown || o.Unknown
	return joined
}

func (s RegisteredPods) clone() RegisteredPods {
	s.Pods = slices.Clone(s.Pods)
	return s
}

func bootRegisteredPods(c Claim) RegisteredPods {
	return RegisteredPods{Unknown: c.Session != "" || c.Abandoned.Session != ""}
}

func locatorPod(loc *runtime.Locator) string {
	if loc == nil || loc.Sandbox == nil {
		return ""
	}
	return loc.Sandbox.PodUID
}

func (m *Machine) tellStoreFault(cause error) {
	if m.deps.SessionStoreFault == nil {
		return
	}
	now := m.deps.Clock.Now()
	if !m.storeFaultTold.IsZero() && now.Sub(m.storeFaultTold) < sessionStoreReport {
		return
	}
	m.storeFaultTold = now
	m.deps.SessionStoreFault(m.current(), storetext.FarSideError(cause.Error()))
}

func (m *Machine) launchWaits() bool {
	return m.wake != nil && StartsProcess(m.wake.kind)
}

func (m *Machine) leftPodRoundAt(loc runtime.Locator) {
	if !m.claim.InPodRound() || m.claim.LeftPodRound(m.claim.UpdateRound) {
		return
	}
	if loc.Sandbox == nil || PodRound(loc.Sandbox.PodUID) == m.claim.UpdateRound {
		return
	}
	m.claim.UpdateLeftRound = m.claim.UpdateRound
	m.log.Warn("supervise: this claim's process came up in another pod than its update round's; its part in that round stands as the round's own pod left it",
		"round", m.claim.UpdateRound, "pod", loc.Sandbox.PodUID, "answered", m.claim.UpdateSignalledAt != nil)
}

func (m *Machine) backOff(ctx context.Context) error {
	wait := backoff.Wait(m.deps.Timeouts.LaunchBackoff, m.claim.Budgets.LaunchFailures)
	m.log.Info("supervise: waiting before the next launch", "after", wait, "launchFailures", m.claim.Budgets.LaunchFailures)
	if err := m.deps.Clock.Sleep(ctx, wait); err != nil {
		m.log.Info("supervise: the wait before the next launch was cut short; its context ended", "error", err)
		return err
	}
	return nil
}

type resumeWay string

const (
	wayFile        resumeWay = "file"
	wayID          resumeWay = "id"
	wayAgentLookup resumeWay = "agent-lookup"
	wayNone        resumeWay = "none"
)

func (m *Machine) start(ctx context.Context, token string) (runtime.Locator, resumeWay, ghrepo.Repository, error) {
	ctx = githubrate.WithCaller(ctx, LaunchCaller)
	launched := cmp.Or(m.claim.SessionRun.Profile, m.claim.LaunchProfile, runtime.LegacyRoleProfile)
	spec, err := m.spawnSpec(ctx, token, false)
	if err != nil {
		return runtime.Locator{}, wayNone, ghrepo.Repository{}, err
	}
	if m.claim.SessionFile == "" && m.claim.Session == "" {
		loc, err := m.spawn(ctx, spec)
		return loc, wayNone, spec.Repository, err
	}
	if m.claim.SessionFile != "" {
		if err := m.holdRecorded(ctx, m.claim.Session, m.claim.SessionFile); err != nil {
			return runtime.Locator{}, wayFile, ghrepo.Repository{}, err
		}
	}
	backend := runtime.Of(spec.Backend)
	claude := backend == runtime.BackendClaude
	recorded := worksession.Launch{Backend: string(m.claim.recordedSessionBackend()), Role: string(m.claim.SessionRun.Role)}
	next := worksession.Launch{Backend: string(backend), Role: string(spec.Role)}
	if change := worksession.ChangeOfLaunch(recorded, next, claude); change != "" {
		return m.startFresh(ctx, token, SessionLoss(change), nil,
			"sessionBackend", recorded.Backend, "launchBackend", next.Backend,
			"sessionRole", recorded.Role, "launchRole", next.Role)
	}
	switch {
	case m.claim.SessionFile == "" && claude:
		return m.startFresh(ctx, token, SessionLossClaudeNoFile, nil)
	case m.claim.SessionFile == "":
		return m.resumeByID(ctx, token, spec)
	}
	if profile := spec.RoleProfile(); claude && profile != launched {
		return m.startFresh(ctx, token, SessionLossProfileChanged, nil,
			"generation", m.claim.Generation, "sessionProfile", launched, "launchProfile", profile)
	}
	spec.ResumeSessionFile, spec.ResumeSessionID = m.claim.SessionFile, m.claim.Session
	loc, err := m.deps.Runtime.Resume(ctx, m.previous, spec)
	switch {
	case errors.Is(err, runtime.ErrSessionFileMissing):
		return m.startFresh(ctx, token, SessionLossGone, err)
	case errors.Is(err, runtime.ErrResumeDirectoryUnknown):
		return m.startFresh(ctx, token, SessionLossResumeDirectoryUnknown, err)
	}
	return loc, wayFile, spec.Repository, err
}

func (m *Machine) resumeByID(ctx context.Context, token string, spec runtime.SpawnSpec) (runtime.Locator, resumeWay, ghrepo.Repository, error) {
	if err := m.holdByID(ctx, m.claim.Session); err != nil {
		return runtime.Locator{}, wayID, ghrepo.Repository{}, err
	}
	spec.ResumeSession = m.claim.Session
	loc, err := m.deps.Runtime.Resume(ctx, m.previous, spec)
	switch {
	case errors.Is(err, runtime.ErrSessionFileMissing):
		return m.startFresh(ctx, token, SessionLossGone, err)
	case errors.Is(err, runtime.ErrResumeDirectoryUnknown):
		return m.startFresh(ctx, token, SessionLossResumeDirectoryUnknown, err)
	case !errors.Is(err, runtime.ErrSessionLookupUnavailable):
		return loc, wayID, spec.Repository, err
	case m.claim.AgentResumeGeneration != 0:
		return m.startFresh(ctx, token, SessionLossNotResumedByID, err)
	}
	spec, err = m.spawnSpec(ctx, token, true)
	if err != nil {
		return runtime.Locator{}, wayAgentLookup, ghrepo.Repository{}, err
	}
	spec.ResumeSession, spec.ResumeByAgent = m.claim.Session, true
	loc, err = m.deps.Runtime.Resume(ctx, m.previous, spec)
	if errors.Is(err, runtime.ErrResumeDirectoryUnknown) {
		return m.startFresh(ctx, token, SessionLossResumeDirectoryUnknown, err)
	}
	if err != nil {
		return loc, wayAgentLookup, spec.Repository, err
	}
	m.claim.AgentResumeGeneration = m.claim.Generation
	return loc, wayAgentLookup, spec.Repository, nil
}

func (m *Machine) spawnSpec(ctx context.Context, token string, byAgent bool) (runtime.SpawnSpec, error) {
	building := m.claim
	building.SessionLost = m.lostCause
	if byAgent {
		building.AgentResumeGeneration = m.claim.Generation
	}
	var start runtime.SessionStart
	var err error
	if m.deps.PrepareEngineLaunch != nil {
		start, err = m.deps.PrepareEngineLaunch(ctx, building)
		if err != nil {
			return runtime.SpawnSpec{}, fmt.Errorf("prepare the launch of %s: %w", m.claim.Token, err)
		}
	}
	var spec runtime.SpawnSpec
	if start.Mode == "a2" {
		if m.deps.EngineSpecs == nil {
			return runtime.SpawnSpec{}, errors.New("the runtime has no A2 launch builder")
		}
		spec, err = m.deps.EngineSpecs.EngineSpawnSpec(ctx, building, start)
		spec.Session = start
	} else {
		spec, err = m.deps.Specs.SpawnSpec(ctx, building)
	}
	if err != nil {
		return runtime.SpawnSpec{}, fmt.Errorf("build the launch of %s: %w", m.claim.Token, err)
	}
	spec.Claim, spec.Project, spec.Tree, spec.Issue, spec.Role = m.claim.Token, m.claim.Project, m.claim.Tree, m.claim.Issue, m.claim.Role
	spec.Generation, spec.BootToken = m.claim.Generation, token
	spec.ResumeSessionFile, spec.ResumeSessionID = "", ""
	spec.ResumeSession, spec.ResumeByAgent = "", false
	spec.InPlaceOfResume = m.lostCause == SessionLossResumeDirectoryUnknown
	m.tryOn(spec.RoleProfile(), runtime.Of(spec.Backend))
	if start.Mode == "a2" {
		return spec, nil
	}
	if spec.PhaseCommits.Known {
		m.committing = rolePhase{generation: m.claim.Generation, entry: m.roleEntry(), commits: spec.PhaseCommits.Commits, read: true}
	}
	commits, err := m.roleCommits(ctx)
	if err != nil {
		return runtime.SpawnSpec{}, fmt.Errorf("build the launch of %s: %w", m.claim.Token, err)
	}
	spec.PhaseCommits = runtime.PhaseCommits{Known: true, Commits: commits}
	if plan.ReviewWorker(m.claim.Role, commits) {
		m.claim.ReviewLaunchHead, m.claim.ReviewLaunchGeneration = spec.ReviewHead, m.claim.Generation
		if m.reviewRaisedFor.known && spec.ReviewHead != "" && spec.ReviewHead != m.reviewRaisedFor.head {
			m.reviewRaisedFor = reviewAt{}
		}
	}
	return spec, nil
}

type launchProfileAt struct {
	generation uint64
	profile    string
	backend    runtime.Backend
	previous   *launchProfileAt
	recorded   atomic.Bool
}

func (m *Machine) tryOn(profile string, backend runtime.Backend) {
	previous := m.launchProfiles.Load()
	for previous != nil && previous.recorded.Load() {
		previous = previous.previous
	}
	if previous != nil && previous.generation == m.claim.Generation {
		if previous.profile == profile && previous.backend == backend {
			return
		}
		previous = previous.previous
	}
	m.launchProfiles.Store(&launchProfileAt{generation: m.claim.Generation, profile: profile, backend: backend, previous: previous})
}

// LaunchProfileAt reads a private generation's spec without waiting on the runtime call.
// Only the keeper of an authenticated final frame uses it: that frame proves a process ran.
// Pruned generations already have immutable rows. Older unknown launches are never inferred
// from current settings.
func (m *Machine) LaunchProfileAt(generation uint64) string {
	for held := m.launchProfiles.Load(); held != nil; held = held.previous {
		if held.generation == generation {
			return held.profile
		}
	}
	return ""
}

var errForgetUnwritten = errors.New("the forget of a session another role profile ran was not written")

func (m *Machine) startFresh(ctx context.Context, token string, cause SessionLoss, answer error, fields ...any) (runtime.Locator, resumeWay, ghrepo.Repository, error) {
	line, kept := forgetLine(cause), ""
	fields = append([]any{"session", m.claim.Session, "sessionFile", m.claim.SessionFile}, fields...)
	if answer != nil {
		kept = m.logFarSideError(ctx, slog.LevelWarn, line, answer, fields...)
	} else {
		m.log.Warn(line, fields...)
	}
	why, detail := forgetWords(cause, m.claim.Session, kept)
	m.forgetSession(why)
	m.lostCause = cause
	if m.deps.SessionLost != nil {
		m.awaitRecord(afterRecord{lost: &lostSession{claim: m.current(), cause: cause, detail: detail}})
	}
	if cause == SessionLossProfileChanged {
		if err := m.persist(ctx); err != nil {
			return runtime.Locator{}, wayNone, ghrepo.Repository{}, fmt.Errorf("%w: %w", errForgetUnwritten, err)
		}
	}
	spec, err := m.spawnSpec(ctx, token, false)
	if err != nil {
		return runtime.Locator{}, wayNone, ghrepo.Repository{}, err
	}
	loc, err := m.spawn(ctx, spec)
	return loc, wayNone, spec.Repository, err
}

func (m *Machine) workingRepository(ctx context.Context, loc runtime.Locator, launched ghrepo.Repository) *ghrepo.Repository {
	named, err := m.deps.Runtime.PodRepository(ctx, runtime.Known{Claim: m.claim.Token, Locator: &loc})
	if err == nil && named == "" {
		return &launched
	}
	var place ghrepo.Repository
	if err == nil {
		place, err = ghrepo.Parse("the repository the launched process's place names", named)
	}
	if err != nil {
		m.log.Warn("supervise: the runtime did not say which repository the place of the launched process was built from; the claim records the repository its launch named",
			"incarnation", loc.Incarnation, "podRepository", named, "specRepository", launched.StringOrEmpty(), "error", err)
		return &launched
	}
	return &place
}

func forgetLine(cause SessionLoss) string {
	switch cause {
	case SessionLossNotResumedByID:
		return "supervise: the pod's launcher cannot look the recorded session up by its id, and Oh My Pi did not resume it by that id, so the claim forgets it and starts a fresh agent, charged nothing"
	case SessionLossClaudeNoFile:
		return "supervise: a Claude Code claim records a session and no transcript file, so the claim forgets it and starts a fresh agent, charged nothing"
	case SessionLossProfileChanged:
		return "supervise: this Claude Code claim's recorded session ran another role profile than this launch, and a resumed Claude Code session keeps the system prompt of its earlier launch, so the claim forgets the session and starts a fresh agent, charged nothing"
	case SessionLossResumeDirectoryUnknown:
		return "supervise: the pod cannot show that its Oh My Pi takes --resume-in-cwd, so the claim does not resume the recorded session there, forgets it and starts a fresh agent in the pod's launch directory, charged nothing"
	case SessionLossBackendChanged, SessionLossClaudeRoleChanged:
		return "supervise: the launch cannot continue the recorded session on its current backend or Claude Code role, so the claim forgets it"
	}
	return "supervise: the recorded session is found nowhere the runtime can resume it, so the claim starts a fresh agent, charged nothing"
}

func forgetWords(cause SessionLoss, session, answer string) (why, detail string) {
	switch cause {
	case SessionLossNotResumedByID:
		return fmt.Sprintf("the pod's launcher, which is older than this release, could not look the session %s up by its id, and Oh My Pi did not resume it by that id", session),
			fmt.Sprintf("the pod's launcher, which is older than this release, could not look the session %s this claim recorded up by its id, and Oh My Pi did not resume it by that id, so it runs a fresh agent that has read none of its own earlier work", session)
	case SessionLossClaudeNoFile:
		return fmt.Sprintf("a Claude Code claim recorded the session %s with no transcript file, so the launch cannot resume it", session),
			fmt.Sprintf("this Claude Code claim recorded the session %s with no transcript file, so the launch cannot resume it, and it runs a fresh agent that has read none of its own earlier work", session)
	case SessionLossProfileChanged:
		return "Legion's role instructions changed since this recorded session ran, and a resumed Claude Code session keeps the system prompt of its earlier launch, so the launch starts a new session on the role's current instructions",
			fmt.Sprintf("Legion's role instructions changed since this Claude Code session ran, and a resumed Claude Code session keeps the system prompt of its earlier launch, so the launch left the session %s behind, and it runs a fresh agent that has read none of its own earlier work", session)
	case SessionLossResumeDirectoryUnknown:
		return fmt.Sprintf("the pod, which an earlier release made on another worker image, cannot show that its Oh My Pi takes --resume-in-cwd, so the session %s was not resumed there: without that option it could run in the directory it was saved in rather than the workspace", session),
			fmt.Sprintf("the pod this claim runs in, which an earlier release made on another worker image, cannot show that its Oh My Pi takes --resume-in-cwd, so the session %s this claim recorded was not resumed there, since without that option it could run in the directory it was saved in rather than the workspace; the session and the workspace's files are kept, and it runs a fresh agent in the workspace that has read none of its own earlier turns", session)
	case SessionLossBackendChanged:
		why := "the next launch uses a different agent backend, which cannot resume this session"
		return why, why
	case SessionLossClaudeRoleChanged:
		why := "the session does not belong to this Claude Code role; resuming it would keep the earlier role's instructions"
		return why, why
	}
	return "no session store the runtime could resume it from holds it any more: " + answer,
		fmt.Sprintf("the session %s this claim recorded is in no session store the runtime could resume it from, so it runs a fresh agent that has read none of its own earlier work: %s", session, answer)
}

func (m *Machine) spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	m.sessionFrom = m.claim.Generation
	return m.deps.Runtime.Spawn(ctx, spec)
}

func (m *Machine) stopPrevious(ctx context.Context) error {
	if m.previous == nil {
		return nil
	}
	if err := m.deps.Runtime.Suspend(ctx, *m.previous); err != nil {
		m.stopUnconfirmed = true
		return fmt.Errorf("stop the process %s let go before its relaunch: %w", m.previous.Incarnation, err)
	}
	m.stopUnconfirmed = false
	return nil
}

func (m *Machine) died(ctx context.Context, observation runtime.Observation) error {
	m.log.Warn("supervise: process died", "incarnation", m.claim.Locator.Incarnation, "observed", string(observation.Kind),
		"detail", observation.Detail, "podEnd", observation.PodEnd, "chargedBefore", m.claim.DeathCharged)
	m.claim.LastDeathCause, m.claim.LastDeathAt = deathCause(observation), m.deps.Clock.Now()
	m.claim.PodEnd = storetext.FarSideText(observation.PodEnd)
	ended := endDied(observation)
	m.recordGoneEnd(ctx, ended, observation.Cause.Kind, false, false, true)
	if held := m.unjudgedRecord(); held != nil && !m.claim.DeathCharged {
		held.retype(m.deps.Clock.Now(), ended, observation.Cause.Kind)
		held.Died = true
		m.carried.ended = false
	}
	m.sessionGone(ctx)
	if err := m.interrupted(ctx, "the process died in the task's turn", observation.OutOfMemory); err != nil {
		return err
	}
	if m.held != nil {
		return m.endHeld(ctx, false, stopSent)
	}
	o := m.endOutcome(runtime.OutcomeProcessDied, "died")
	if m.claim.DeathCharged {
		return m.relaunchDeath(func() error { return m.relaunchAfterFailure(ctx, o, ended, nil) })
	}
	m.claim.DeathCharged = true
	if Charges(o) {
		m.sessionEnded(diedEnding(slices.Contains(unready, m.claim.State), m.claim.LastDeathCause))
	}
	if m.chargeDeath(o) {
		return m.fail(ctx, failureCause(o), "deaths with work outstanding ran out")
	}
	if Charges(o) {
		m.claim.PendingCause = ""
	}
	return errors.Join(m.persist(ctx), m.relaunchDeath(func() error { return m.relaunchAfterFailure(ctx, o, ended, nil) }))
}

func (m *Machine) relaunchDeath(raise func() error) error {
	before := m.wake
	err := raise()
	if w := m.wake; w != nil && w != before {
		w.deathRelaunch = true
	}
	return err
}

func relaunchRecordedDeath(m *Machine, ctx context.Context, ev Event) error {
	recorded := ev.(RecordedDeath)
	outside := m.claim.decidedFromOutside()
	relaunching := func() {
		attrs := []any{"incarnation", m.claim.Locator.Incarnation, "generation", m.claim.Generation}
		if !outside {
			attrs = append(attrs, "lastDeathCause", m.claim.LastDeathCause)
		}
		m.log.Warn("supervise: relaunching a process the previous daemon found dead; its relaunch did not survive the restart",
			append(attrs, "endedFromOutside", outside)...)
	}
	switch {
	case m.claim.Generation != recorded.Generation || !m.claim.DeathCharged || m.claim.Locator == nil:
		m.log.Info("supervise: the claim's record moved on from the death the boot read; nothing is relaunched for it",
			"generation", m.claim.Generation, "read", recorded.Generation, "deathCharged", m.claim.DeathCharged)
		return nil
	case m.takeEarlierPlace(recorded.Place):
		relaunching()
		return nil
	case m.launchMet() || m.held != nil:
		m.log.Info("supervise: the recorded death already has its relaunch, or a held suspension that its report ends; the boot raises nothing",
			"launchWaiting", m.launchMet(), "heldSuspension", m.held != nil)
		return nil
	}
	relaunching()
	if outside {
		return m.launchAfter(ctx, false, false, false, recorded.Place, endFromOutside)
	}
	return m.relaunchDeath(func() error {
		return m.relaunchAfterFailure(ctx, m.endOutcome(runtime.OutcomeProcessDied, "died"), noEnd, recorded.Place)
	})
}

func (m *Machine) endOutcome(named runtime.Outcome, ended string) runtime.Outcome {
	o := m.processOutcome(named)
	switch o {
	case runtime.OutcomeEarlierReleaseProcessEnded:
		m.log.Info("supervise: the process an earlier release started, whose registration was refused, ended; its end is charged nothing",
			"session", m.claim.Session, "generation", m.claim.Generation, "ended", ended)
	case runtime.OutcomeResumeByAgentUnregistered:
		m.log.Warn("supervise: a start that had Oh My Pi resume the recorded session by its id did not register; its end is charged nothing, and the next try forgets the session",
			"session", m.claim.Session, "generation", m.claim.Generation, "ended", ended)
	}
	return o
}

func (m *Machine) processOutcome(named runtime.Outcome) runtime.Outcome {
	g := m.claim.Generation
	switch {
	case g == 0 || m.claim.SessionFile != "":
		return named
	case g == m.refusedEarlierRelease:
		return runtime.OutcomeEarlierReleaseProcessEnded
	case g == m.claim.AgentResumeGeneration:
		return runtime.OutcomeResumeByAgentUnregistered
	}
	return named
}

func deathCause(observation runtime.Observation) string {
	account := deathAccount(observation)
	if plain := plainCause(observation.Cause); plain != "" {
		return plain + ". " + runtimeDetail + account
	}
	return account
}

func deathAccount(observation runtime.Observation) string {
	if observation.Detail == "" {
		return string(observation.Kind)
	}
	return storetext.FarSideText(fmt.Sprintf("%s: %s", observation.Kind, observation.Detail))
}

// AbandonedSession is a session a claim stopped resuming: the id and transcript path it recorded
// for it, why it was left behind, and when. Why is the sentence whoever abandoned it wrote — the
// failure of a retried claim whose provider refused the session's last turns, the reason an
// operator's retry gave, the runtime's account of a session no store holds — and it is what the
// agent that replaces the session is told, so it reads the daemon's own record of what happened
// rather than a sentence invented for the prompt.
type AbandonedSession struct {
	Session     string       `json:"session"`
	SessionFile string       `json:"sessionFile,omitempty"`
	Why         string       `json:"why"`
	At          time.Time    `json:"at"`
	Agent       plan.AgentID `json:"agent,omitempty"`
	Told        bool         `json:"told,omitempty"`
	ToldBy      string       `json:"toldBy,omitempty"`
	Released    time.Time    `json:"released,omitzero"`
	ReadyNamed  bool         `json:"readyNamed,omitempty"`
}

// Tells is whether a prompt to this claim's agent must still name the session the claim
// abandoned: one was abandoned and it has not been told yet.
func (a AbandonedSession) Tells() bool { return a.Session != "" && !a.Told }

// OfAnotherAgent is whether the session was another agent's than agent, the agent the claim
// records as its session's now (Claim.SessionAgent): both are recorded and they differ. That
// agent is new on its step and is told so (abandonedTask), not that a session of its own was
// lost. A claim that recorded no agent then, or records none now, tells the session as its
// agent's own.
func (a AbandonedSession) OfAnotherAgent(agent plan.AgentID) bool {
	return otherAgent(a.Agent, agent)
}

func (m *Machine) sessionGone(ctx context.Context) {
	m.sessionGoneOf(ctx, m.claim.Session, m.claim.SessionFile)
}

func (m *Machine) sessionGoneOf(ctx context.Context, session, file string) {
	if m.deps.SessionGone == nil || session == "" {
		return
	}
	if err := m.holdRecorded(context.WithoutCancel(ctx), session, file); err != nil {
		if errors.Is(err, errHoldUnanswered) {
			m.log.Warn("supervise: no clean stop of the Envoy session: the store did not answer whether the claim holds it",
				"session", session, "error", err)
			return
		}
		m.log.Info("supervise: no clean stop of the Envoy session of a claim that does not hold it",
			"session", session, "error", err)
		return
	}
	m.deps.SessionGone(session)
}

func (m *Machine) forgetSession(why string) {
	m.forget(m.abandonedSession(why))
}

func (m *Machine) forget(abandoned AbandonedSession) {
	m.forgetMemory(abandoned)
	forgetStored(&m.claim, abandoned)
}

func (m *Machine) abandonedSession(why string) AbandonedSession {
	if m.claim.Session == "" {
		return AbandonedSession{}
	}
	return AbandonedSession{
		Session: m.claim.Session, SessionFile: m.claim.SessionFile, Why: storetext.FarSideError(why), At: m.deps.Clock.Now(),
		Agent: m.claim.SessionAgent,
	}
}

func (m *Machine) forgetMemory(abandoned AbandonedSession) {
	if abandoned.Session != "" {
		m.lostCause = ""
		if e := m.claim.EndedWork; e.Tells() {
			m.log.Info("supervise: the claim abandons its session, so the record of what the old session's process ended is not told to the fresh agent; the abandoned session's sentence says that work is gone",
				"session", m.claim.Session, "cause", e.Cause, "ended", e.Generation)
		}
	}
	m.heldNames = nil
	m.admitted.Store(nil)
}

func forgetStored(c *Claim, abandoned AbandonedSession) {
	if abandoned.Session != "" {
		c.Abandoned = abandoned
		if e := &c.EndedWork; e.Tells() {
			e.Told, e.ToldBy = true, ""
		}
	}
	c.Session, c.SessionFile = "", ""
	c.AgentResumeGeneration = 0
	c.TurnOutcomes = nil
	c.ProviderErrorRun = 0
	c.SessionRun = SessionRun{}
}

func (m *Machine) fail(ctx context.Context, cause FailureCause, why string) error {
	return m.failWithEngineCause(ctx, cause, why, "")
}

func (m *Machine) failCheckout(ctx context.Context, detail string) error {
	m.claim.LastStartFailure, m.claim.LastStartFailureAt = storetext.FarSideError(detail), m.deps.Clock.Now()
	m.chargeLaunch(runtime.OutcomeLaunchFailed)
	return m.failWithEngineCause(ctx, CauseLaunchRefused, detail, "checkout_mismatch")
}

func (m *Machine) failWithEngineCause(ctx context.Context, cause FailureCause, why, engineCause string) error {
	why = storetext.FarSideError(why)
	loc := cloneLocator(m.claim.Locator)
	after := m.letGo(ctx, endFailed(why))
	if loc != nil {
		after.stops = []processStop{{loc: loc}}
	}
	m.claim.State, m.claim.Failure = StateFailed, why
	m.claim.FailureCause, m.claim.FailedAt = cause, m.deps.Clock.Now()
	m.claim.PendingCause = ""
	m.claim.endSignOffMark()
	m.log.Error("supervise: claim failed", "cause", string(cause), "why", why,
		"launchFailures", m.claim.Budgets.LaunchFailures,
		"deaths", m.claim.Budgets.Deaths, "promptFailures", m.claim.Budgets.PromptFailures,
		"promptRetires", m.claim.Budgets.PromptRetires)
	m.awaitRecord(after)
	var eventErr error
	if engineCause != "" {
		if m.deps.RecordEngineEnd != nil {
			eventErr = m.deps.RecordEngineEnd(ctx, m.current(), "failed", engineCause)
		}
	} else if m.deps.RecordClaimEnd != nil {
		eventErr = m.deps.RecordClaimEnd(ctx, m.current(), ClaimEndFailed)
	}
	return errors.Join(eventErr, m.durableWrite(ctx, StateFailed, m.persist))
}

const farSideErrorInFull = "supervise: a far side's error in full; the line it is of keeps its start"

func (m *Machine) logFarSideError(ctx context.Context, level slog.Level, msg string, err error, args ...any) string {
	text := err.Error()
	kept := storetext.FarSideError(text)
	args = slices.Clip(args)
	m.log.Log(ctx, level, msg, append(args, "error", kept)...)
	storetext.LogWhole(m.log, farSideErrorInFull, text, append([]any{"of", msg}, args...)...)
	return kept
}

func (m *Machine) release(ctx context.Context) error {
	defer m.stoppingProcess()()
	if err := m.deps.Runtime.Release(ctx, runtime.Known{Claim: m.claim.Token, Locator: m.claim.Locator}); err != nil {
		return fmt.Errorf("release %s: %w", m.claim.Token, err)
	}
	return nil
}

func (m *Machine) suspendProcess(ctx context.Context, cause string) error {
	if err := m.deps.Runtime.Suspend(ctx, *m.claim.Locator); err != nil {
		return err
	}
	m.awaitRecord(m.letGo(ctx, cause))
	return nil
}

func (m *Machine) retire(ctx context.Context, cause string, released bool) error {
	loc := cloneLocator(m.claim.Locator)
	after := m.letGo(ctx, cause)
	if !released {
		after.stops = []processStop{{loc: loc, release: true}}
	}
	m.awaitRecord(after)
	m.claim.State = StateRetired
	m.claim.StepSuspended = false
	drops := m.dropsUpdateTask()
	if drops {
		m.log.Info("supervise: the claim retires holding its round's ask, which nothing of it will answer; the ask goes with the round",
			"round", m.claim.UpdateRound, "delivery", m.claim.Pending.ID)
	}
	m.claim.MessageMarkAt = time.Time{}
	m.claim.endSignOffMark()
	if err := m.writeLeavingRound(ctx, drops); err != nil {
		return err
	}
	var eventErr error
	if m.deps.RecordClaimEnd != nil {
		kind := ClaimEndExited
		if released {
			kind = ClaimEndStopped
		}
		eventErr = m.deps.RecordClaimEnd(ctx, m.current(), kind)
	}
	return errors.Join(eventErr, m.answerAskFirstAfterDrop(ctx))
}

func (m *Machine) writeLeavingRound(ctx context.Context, drops bool) error {
	m.clearUpdate()
	if drops {
		return m.retirePending(ctx)
	}
	return m.persist(ctx)
}

const (
	releaseMade = true
	releaseOwed = false
)

func (m *Machine) letGo(ctx context.Context, cause string) afterRecord {
	if keepsWakePlace(cause) {
		m.keepWakePlace()
	}
	mayHaveLostBackground := m.recordEnd(ctx, cause, "", false, false, false)
	if m.claim.Locator != nil && mayHaveLostBackground {
		m.invalidateWork(fmt.Sprintf("loss:%d:%d:%s", m.claim.TreeEpoch, m.claim.Generation, m.claim.Locator.Incarnation))
	}
	m.disarmAll()
	m.relaunch, m.launchCheckWaiting, m.podRoundWaiting, m.awaitsPod = nil, false, false, nil
	m.wake = nil
	if m.sendUnproven() {
		cleared, _ := m.takeBackConfirmation(m.claim.Pending)
		m.unsaved = true
		m.carryTakeBack(cleared)
	}
	m.forgetSend()
	m.forgetOutstanding()
	m.clearRestoredDoubt()
	if p := m.claim.Pending; p != nil && m.copyTurnNews(p) {
		m.unsaved = true
	}
	m.held, m.heldLaunch = nil, false
	m.staleRelaunch, m.turnRepoint = nil, nil
	m.busyTurn = false
	m.turnsDelivery, m.turnStartRead, m.cutTurnOf, m.carried, m.claim.EndedWork.SentAgain = "", false, "", sentences{}, ""
	m.compacting, m.lostCompaction = nil, nil
	m.processGone, m.goneDeath, m.claim.DeathCharged = false, runtime.Observation{}, false
	m.claim.ProcessEnded = EndedProcess{}
	m.claim.PodReplacement = PodReplacementHold{}
	after := afterRecord{forgetProcess: true}
	if enrollment := ClearEnrollment(&m.claim); enrollment != nil {
		after.revoke = []Enrollment{*enrollment}
	}
	if m.claim.Locator != nil {
		m.previous, m.claim.Locator = m.claim.Locator, nil
	}
	m.claim.WorkingRepository = nil
	return after
}

func (m *Machine) judge(ctx context.Context, observation runtime.Observation, alive func(context.Context) error, again TimerKind, after time.Duration) (err error) {
	waitingRelaunch := m.launchWaits() && m.wake.deathRelaunch && m.claim.chargedDeath()
	cleared, delivery, outlived := m.recordProcessVerdict(observation)
	marked := processReadOf(observation.Kind) == ProcessGone && m.markProcessEnded()
	defer func() {
		if marked && err != nil && m.refusal == nil && !m.claim.ProcessEndedAt().IsZero() {
			err = errors.Join(err, m.persistEndedObservation(ctx))
		}
	}()
	if cleared || outlived {
		if cleared && waitingRelaunch {
			m.dropOutlivedRelaunch()
		} else if cleared {
			m.spendStart()
		}
		if err := m.writeCleared(ctx, delivery); err != nil {
			return err
		}
	}
	incarnation := m.claim.Locator.Incarnation
	if err := m.returnDroppedCompaction(ctx, observation.Kind, false); err != nil {
		return err
	}
	if loc := m.claim.Locator; loc == nil || loc.Incarnation != incarnation {
		return nil
	}
	if m.launchWaits() {
		m.log.Info("supervise: an observation of the process a waiting launch replaces decides nothing; its turn replaces that process",
			"incarnation", observation.Locator.Incarnation, "observed", string(observation.Kind),
			"detail", observation.Detail, "due", m.wake.due())
		if marked {
			return m.persist(ctx)
		}
		return nil
	}
	switch observation.Kind {
	case runtime.Alive:
		if m.claim.UncertainStreak > 0 {
			m.log.Info("supervise: process alive again", "after", m.claim.UncertainStreak)
			m.claim.UncertainStreak = 0
			if err := m.persist(ctx); err != nil {
				return err
			}
		}
		return alive(ctx)
	case runtime.Gone, runtime.NotRecordedProcess:
		m.compactionLostProcess()
		m.disarm(TimerTurn)
		if observation.CheckoutMismatch && m.claim.State == StateLaunching && m.deps.RecordEngineEnd != nil {
			return m.failCheckout(ctx, observation.Detail)
		}
		if observation.Displaced {
			return m.displaced(ctx, observation)
		}
		if (observation.EndReading == runtime.PodEndNotOurs || m.claim.recordedFromOutside()) && !m.claim.judgedDeath() {
			return m.endedFromOutside(ctx, observation)
		}
		if m.claim.recordedDisplaced() && !m.claim.judgedDeath() {
			return m.displaced(ctx, observation)
		}
		return m.died(ctx, observation)
	case runtime.StaleAddress:
		if observation.AfterTurn && m.claim.State == StateWorking {
			m.holdRepoint(observation)
			return nil
		}
		return m.repoint(ctx, observation)
	case runtime.Uncertain:
		m.claim.UncertainStreak++
		m.log.Warn("supervise: process uncertain", "streak", m.claim.UncertainStreak, "detail", observation.Detail)
		m.arm(again, after, "")
		return m.persist(ctx)
	}
	return fmt.Errorf("supervise: an observation of kind %q", observation.Kind)
}

func (m *Machine) recordProcessVerdict(observation runtime.Observation) (cleared, delivery, outlived bool) {
	cleared, delivery = m.reportedProcess(observation)
	if processReadOf(observation.Kind) == ProcessRuns {
		outlived = m.outlivedEnd()
	}
	return cleared, delivery, outlived
}

func (m *Machine) reportedProcess(observation runtime.Observation) (cleared, delivery bool) {
	switch processReadOf(observation.Kind) {
	case ProcessGone:
		m.processGone, m.goneDeath = true, observation
	case ProcessRuns:
		ended := &m.claim.EndedWork
		judged := ended.Died && ended.Generation == m.claim.Generation
		cleared = m.claim.DeathCharged || judged
		m.processGone, m.goneDeath, m.claim.DeathCharged = false, runtime.Observation{}, false
		sentAgain := ended.SentAgain
		if p := m.claim.Pending; judged && p != nil {
			taken := ended.TaskTurn && p.Interrupted && p.ConfirmedAt.IsZero()
			if ended.Earlier != nil {
				taken = p.ID == ended.TookBack
			}
			if taken {
				p.Interrupted, p.OutOfMemory, delivery = false, false, true
				if ended.TookBackEarlierTask {
					p.Interrupted, p.OutOfMemory = true, ended.TookBackEarlierOutOfMemory
				}
				sentAgain = p.ID
			}
		}
		if judged {
			if earlier := ended.Earlier; earlier != nil {
				*ended = *earlier
			} else {
				ended.Died, ended.Outlived, ended.Turn, ended.TaskTurn = false, true, false, false
				ended.Background, ended.Kinds, ended.Reported = false, nil, false
				ended.Told, ended.ToldBy = true, ""
			}
			ended.SentAgain = sentAgain
		}
		if cleared {
			m.cutTurnOf = ""
		}
	}
	return cleared, delivery
}

func (m *Machine) markProcessEnded() bool {
	if m.claim.Locator == nil || !m.claim.ProcessEndedAt().IsZero() {
		return false
	}
	if !m.launchMet() && !IsStarting(m.claim.State) {
		m.claim.StartOwedSince, m.claim.StartOwedGeneration = time.Time{}, 0
	}
	m.claim.ProcessEnded = EndedProcess{At: m.deps.Clock.Now(), Generation: m.claim.Generation,
		Incarnation: m.claim.Locator.Incarnation}
	return true
}

func (m *Machine) persistEndedObservation(ctx context.Context) error {
	observed, token := m.claim.ProcessEnded, m.claim.Token
	ended := EndedProcess{At: observed.At, Generation: observed.Generation, Incarnation: observed.Incarnation}
	owed, owedGeneration := m.claim.OwedStartSince(), m.claim.StartOwedGeneration
	err := m.writeClaim(ctx, func(ctx context.Context) error {
		stored, found, err := m.deps.Store.ReadClaim(ctx, token)
		if err != nil {
			return fmt.Errorf("read claim %s before recording its observed process end: %w", token, err)
		}
		if !found {
			return nil
		}
		recorded := stored.ProcessEnded
		already := !stored.ProcessEndedAt().IsZero()
		stored.ProcessEnded = ended
		if stored.ProcessEndedAt().IsZero() {
			return nil
		}
		if already {
			stored.ProcessEnded = recorded
		}
		stored.StartOwedSince, stored.StartOwedGeneration = owed, owedGeneration
		return m.deps.Store.PutClaim(ctx, StoredClaim(stored))
	})
	return m.claimWriteFailed("PutClaim", err)
}

func (m *Machine) outlivedEnd() bool {
	e := m.claim.ProcessEnded
	if e == (EndedProcess{}) {
		return false
	}
	if !m.claim.ProcessEndedAt().IsZero() && !e.TurnClosedAt.IsZero() &&
		m.claim.LastTurnStart.Equal(e.TurnStart) && m.claim.LastTurnEnd.Equal(e.TurnClosedAt) {
		m.claim.LastTurnEnd = e.TurnEndBefore
	}
	m.claim.ProcessEnded = EndedProcess{}
	return true
}

func (m *Machine) closeEndedTurn() {
	now := m.deps.Clock.Now()
	if e := &m.claim.ProcessEnded; !m.claim.ProcessEndedAt().IsZero() && e.TurnClosedAt.IsZero() {
		e.TurnStart, e.TurnClosedAt, e.TurnEndBefore = m.claim.LastTurnStart, now, m.claim.LastTurnEnd
	}
	m.claim.LastTurnEnd = now
}

func (m *Machine) clearTurnUndo() {
	e := &m.claim.ProcessEnded
	e.TurnStart, e.TurnClosedAt, e.TurnEndBefore = time.Time{}, time.Time{}, time.Time{}
}

func (m *Machine) writeCleared(ctx context.Context, delivery bool) error {
	if delivery {
		return m.saved(m.claimWriteFailed(m.pendingWriteMethod(), m.putClaimAndPending(ctx)))
	}
	return m.persist(ctx)
}

func (m *Machine) probe(ctx context.Context, alive func(context.Context) error, again TimerKind, after time.Duration) error {
	if m.claim.Locator == nil {
		m.log.Info("supervise: probed with no process to probe; nothing to do")
		return nil
	}
	if m.launchWaits() {
		m.log.Info("supervise: the process a waiting launch replaces is not probed; its turn replaces that process",
			"incarnation", m.claim.Locator.Incarnation, "due", m.wake.due())
		return nil
	}
	observation, err := m.deps.Runtime.Probe(ctx, *m.claim.Locator)
	if err != nil {
		m.log.Warn("supervise: the runtime could not probe the process; probing again", "error", err)
		m.arm(again, after, "")
		return nil
	}
	return m.judge(ctx, observation, alive, again, after)
}

func nothing(context.Context) error { return nil }

func (m *Machine) armBoot() {
	m.arm(TimerBoot, m.deps.Timeouts.Boot, "")
	m.armRegistration()
}

func (m *Machine) armRegistration() {
	grace := time.Duration(0)
	if m.claim.State == StateLaunching {
		grace = m.deps.Runtime.ProvisionBound()
	}
	m.arm(TimerRegistration, runtime.RegistrationDeadline(m.deps.Timeouts.Boot, m.deps.Timeouts.RegistrationIntervals, grace), "")
}

func (m *Machine) arm(kind TimerKind, after time.Duration, deliveryID string) {
	ev := m.nextTimer(kind, deliveryID)
	f := func() { m.fire(ev) }
	var cancel Cancel
	if clock, ok := m.deps.Clock.(KindClock); ok {
		cancel = clock.AfterFuncKind(kind, after, f)
	} else {
		cancel = m.deps.Clock.AfterFunc(after, f)
	}
	m.timers[kind] = armed{seq: ev.Seq, deliveryID: deliveryID, cancel: cancel, due: m.deps.Clock.Now().Add(after)}
}

func (m *Machine) armAt(kind TimerKind, at time.Time, deliveryID string) {
	ev := m.nextTimer(kind, deliveryID)
	f := func() { m.fire(ev) }
	var cancel Cancel
	if clock, ok := m.deps.Clock.(KindClock); ok {
		cancel = clock.AtKind(kind, at, f)
	} else {
		cancel = m.deps.Clock.At(at, f)
	}
	m.timers[kind] = armed{seq: ev.Seq, deliveryID: deliveryID, cancel: cancel, due: at}
}

func (m *Machine) nextTimer(kind TimerKind, deliveryID string) Timer {
	m.disarm(kind)
	m.seq++
	return Timer{Claim: m.claim.Token, Kind: kind, Generation: m.claim.Generation, Seq: m.seq, DeliveryID: deliveryID}
}

func (m *Machine) fire(ev Timer) {
	ctx := m.worker()
	switch err := m.Handle(ctx, ev); {
	case err == nil:
	case StartLeftAlone(err):
		m.log.Debug("supervise: a timer's decision ended its launch for a start its issue left", "timer", string(ev.Kind), "error", err)
	case errors.Is(err, ErrLaunchWaits):
		m.log.Warn("supervise: a timer's relaunch waits again", "timer", string(ev.Kind), "error", err)
	default:
		m.log.Log(ctx, DecisionErrorLevel(err), timerLine, "timer", string(ev.Kind), "error", err)
	}
}

const timerLine = "supervise: timer"

// DecisionErrorLevel is the level a decision's error is logged at where it goes back to no caller,
// held in one place because three packages log by it. Its callers are the goroutines the machine
// starts (fire, startSend), the daemon's feeder of a worker's events (internal/daemon's
// supervisor.decisionFailed), the end of a start whose route answered while it ran (api's
// logStartEnded), and the line of an outbox row whose run failed with an error that is no wait
// (internal/daemon's outbox.settle), the start, resume, retry and delivery wake rows carrying
// their decision's error. It is Debug for an error made of nothing but routine waits
// (wait.OnlyRoutine), which nobody has to act on, and Error for every other. A decision's error
// joins the table row's answer with what the machine's settle and the row-move check met
// (handle), so a routine wait joined to a fault — a store that did not answer, a row that moved
// outside its states — is logged at Error, as the fault alone would be. The routine wait such a
// decision answers is the project release's hold of every start until the daemon's next boot, met
// in the launch check (internal/daemon's errProjectReleased) by a decision that holds the claim's
// process rather than let it go — the registration deadline (registrationDeadline), which meets
// it again at each probe interval for as long as the release holds, a prompt retirement
// (chargePrompt), the stale-plugin lane's relaunch (refreshPlugin, relaunchStale), a parked
// launch's turn over a claim that records its process (runWake, relaunchRefused) — or met at the
// runtime by a start that passed the check (startWaitsForRelease).
func DecisionErrorLevel(err error) slog.Level {
	if wait.OnlyRoutine(err) {
		return slog.LevelDebug
	}
	return slog.LevelError
}

// StartLeftAlone says whether err says only that a start was of work its issue has left
// (ErrStartLeft): it is that error, or every error it joins is. An error that joins another fault
// to it — a write that failed beside a suspension, a row that moved the claim outside its end
// states — says more, and is read as that fault.
func StartLeftAlone(err error) bool {
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, e := range joined.Unwrap() {
			if !StartLeftAlone(e) {
				return false
			}
		}
		return len(joined.Unwrap()) > 0
	}
	return errors.Is(err, ErrStartLeft)
}

func (m *Machine) worker() context.Context {
	if m.deps.Worker == nil {
		return m.ctx
	}
	return m.deps.Worker(m.ctx)
}

func (m *Machine) disarm(kind TimerKind) {
	if a, ok := m.timers[kind]; ok {
		if a.cancel != nil {
			a.cancel.Stop()
		}
		delete(m.timers, kind)
	}
}

func (m *Machine) disarmAll() {
	for kind := range m.timers {
		m.disarm(kind)
	}
}

func (m *Machine) forgetSend() {
	m.send, m.helloDuringSend, m.askFirst, m.heldSend, m.unansweredPrompt = nil, false, false, "", unansweredSend{}
}

func (m *Machine) write(ctx context.Context, call func(context.Context) error) error {
	if err := m.refused(); err != nil {
		return err
	}
	for try := 1; ; try++ {
		writing, cancel := m.bounded(ctx)
		err := call(writing)
		cancel()
		if err == nil || try == claimWriteTries || !cutByBound(ctx, err) {
			return err
		}
		m.log.Warn(claimWriteAgainLine, "try", try, "bound", m.deps.claimWrite(), "error", err)
	}
}

const claimWriteTries = 2

func cutByBound(ctx context.Context, err error) bool {
	var begun pg.BegunWriteError
	return ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) && errors.As(err, &begun) && begun.WriteBegun()
}

func (m *Machine) bounded(ctx context.Context) (context.Context, context.CancelFunc) {
	return boundClaimWrite(ctx, &m.deps)
}

func boundClaimWrite(ctx context.Context, deps *Deps) (context.Context, context.CancelFunc) {
	if deps.BoundWrite == nil {
		return context.WithTimeout(ctx, deps.claimWrite())
	}
	return deps.BoundWrite(ctx, defaultClaimAcquire, deps.claimWrite())
}

func (m *Machine) putClaim(ctx context.Context) error {
	if m.carriesPending() {
		return m.putClaimAndPending(ctx)
	}
	c := m.stored()
	if len(m.owedStops()) > 0 {
		err := m.putStops(ctx, c)
		m.publishAnswered(err)
		m.recorded(ctx, err)
		return err
	}
	err := m.writeClaim(ctx, func(ctx context.Context) error { return m.deps.Store.PutClaim(ctx, c) })
	m.publishAnswered(err)
	if err == nil {
		m.confirmWork(c.WorkAdvance)
		m.rowState = c.State
		m.settleOwedWrite(ctx, "PutClaim")
	}
	m.recorded(ctx, err)
	return err
}

func (m *Machine) publishAnswered(err error) {
	if err == nil || writeFailureOf(err) != WriteRefused {
		m.publish()
	}
}

func (m *Machine) carriesPending() bool {
	return m.carryPending && m.claim.Pending != nil
}

func (m *Machine) wroteCarried() {
	m.unsaved, m.carryPending = false, false
}

func (m *Machine) writeCarried(ctx context.Context) error {
	if !m.carriesPending() {
		return nil
	}
	return m.writeFailed(m.pendingWriteMethod(), m.putClaimAndPending(ctx))
}

func (m *Machine) putDelivery(ctx context.Context, d Delivery) error {
	d.ShimRecord = m.shimRecord(d)
	return m.writeClaim(ctx, func(ctx context.Context) error { return m.deps.Store.PutDelivery(ctx, m.claim.Token, d) })
}

func (m *Machine) markDeliveryRan(ctx context.Context) error {
	if m.unsaved {
		return nil
	}
	token, id := m.claim.Token, m.claim.Pending.ID
	err := m.writeClaim(ctx, func(ctx context.Context) error { return m.deps.Store.MarkDeliveryRan(ctx, token, id) })
	if err == nil || errors.Is(err, ErrNoSuchDelivery) || errors.Is(err, ErrOtherDelivery) {
		return nil
	}
	return m.saved(m.writeFailed("MarkDeliveryRan", err))
}

func (m *Machine) putClaimAndDelivery(ctx context.Context, c Claim, d Delivery) error {
	d.ShimRecord = m.shimRecord(d)
	if err := m.writeClaim(ctx, func(ctx context.Context) error { return m.deps.Store.PutClaimAndDelivery(ctx, c, d) }); err != nil {
		return err
	}
	m.confirmWork(c.WorkAdvance)
	m.rowState = c.State
	return nil
}

func (m *Machine) putClaimAndPending(ctx context.Context) error {
	c, pending := m.stored(), *m.claim.Pending
	if len(m.owedStops()) > 0 {
		c.Pending = &pending
		err := m.putStops(ctx, c)
		m.publishAnswered(err)
		if err == nil {
			m.wroteCarried()
		}
		m.recorded(ctx, err)
		return err
	}
	err := m.putClaimAndDelivery(ctx, c, pending)
	m.publishAnswered(err)
	if err == nil {
		m.wroteCarried()
		m.settleOwedWrite(ctx, "PutClaimAndDelivery")
	}
	m.recorded(ctx, err)
	return err
}

func (m *Machine) persist(ctx context.Context) error {
	method := m.claimWriteMethod()
	return m.claimWriteFailed(method, m.putClaim(ctx))
}

func (m *Machine) claimWriteMethod() string {
	switch {
	case len(m.owedStops()) > 0:
		return "PauseStopped"
	case m.carriesPending():
		return "PutClaimAndDelivery"
	default:
		return "PutClaim"
	}
}

func (m *Machine) pendingWriteMethod() string {
	if len(m.owedStops()) > 0 {
		return "PauseStopped"
	}
	return "PutClaimAndDelivery"
}

func (m *Machine) registered(ctx context.Context) {
	if m.deps.Registered == nil {
		return
	}
	writing, cancel := m.bounded(ctx)
	defer cancel()
	m.deps.Registered(writing, StoredClaim(m.claim))
}

func (m *Machine) putStep(ctx context.Context, step StepRecord) error {
	if stepped := step.LastStep(); stepped.After(m.steppedAt) {
		m.steppedAt = stepped
	}
	known, err := m.deps.Store.PutClaimStep(ctx, m.claim.Token, step)
	if err != nil {
		return err
	}
	if !known {
		m.log.Warn("supervise: the store holds no claim for a step its agent reported", "tool", step.Tool, "call", step.CallID)
	}
	return nil
}

type openCall struct {
	argsBytes int
	argsHash  string
	startedAt time.Time
}

const openCallsHeld = 64

func (m *Machine) holdOpenCall(callID string, open openCall) {
	if m.openCalls == nil {
		m.openCalls = map[string]openCall{}
	}
	if _, held := m.openCalls[callID]; !held && len(m.openCalls) >= openCallsHeld {
		oldest, at := "", time.Time{}
		for id, call := range m.openCalls {
			if oldest == "" || call.startedAt.Before(at) {
				oldest, at = id, call.startedAt
			}
		}
		delete(m.openCalls, oldest)
		m.log.Warn("supervise: more tool calls are open than this claim holds starts for; the oldest is dropped",
			"dropped", oldest, "held", openCallsHeld)
	}
	m.openCalls[callID] = open
}

func (m *Machine) takeOpenCall(callID string) (openCall, bool) {
	open, held := m.openCalls[callID]
	delete(m.openCalls, callID)
	return open, held
}

// NormalizeClaim clears state a claim can hold only while it records a compatible running process,
// and the start's work, which it holds only while it records none (Claim.Start). It returns an
// enrollment that lost that process so callers can revoke it at the broker, and whether it changed
// anything of c, so a caller that read c from the store writes it back (internal/daemon's restore).
//
// The record of a process's end is of the process the claim records (Claim.ProcessEnded), so a
// claim that records none, or records a launch of another generation than the record's, carries
// none: a write that moved the generation or the locator by any road leaves no end of an earlier
// process to read the next one by. A stopped claim — suspended, failed or retired — is owed no
// start (Claim.StartOwedSince): what stopped it ended whatever launch it was owed, and a start
// that brings it back is raised afresh.
func NormalizeClaim(c *Claim) (enrollment *Enrollment, changed bool) {
	if !HoldsCapability(c.State) {
		if len(c.CapabilityHash) != 0 {
			changed = true
		}
		c.CapabilityHash = nil
	}
	if c.State != StateSuspended && c.SuspendedBy != "" {
		c.SuspendedBy, changed = "", true
	}
	if c.State != StateSuspended && c.StepSuspended {
		c.StepSuspended, changed = false, true
	}
	if c.Locator != nil && c.Start != (StartWork{}) {
		c.Start, changed = StartWork{}, true
	}
	if c.Locator == nil {
		if c.DeathCharged {
			c.DeathCharged, changed = false, true
		}
		if enrollment = ClearEnrollment(c); enrollment != nil {
			changed = true
		}
	}
	if c.ProcessEnded != (EndedProcess{}) && c.ProcessEndedAt().IsZero() {
		c.ProcessEnded, changed = EndedProcess{}, true
	}
	if c.PodReplacement != (PodReplacementHold{}) && !c.PodReplacement.Matches(c.Locator) {
		c.PodReplacement, changed = PodReplacementHold{}, true
	}
	if c.OwedStartSince().IsZero() &&
		(!c.StartOwedSince.IsZero() || c.StartOwedGeneration != 0) {
		c.StartOwedSince, c.StartOwedGeneration, changed = time.Time{}, 0, true
	}
	return enrollment, changed
}

// DropStaleStartFailure clears the start failure of a claim stored ready, working or idle, with
// its time, and answers whether it cleared one. That claim's agent said it was ready
// after the start failed, which ended the failure (table.go's ready), so the sentence is a refusal
// its running agent came after. A daemon of an earlier release keeps it past that ready, and
// several projects' daemons share one database, so a daemon still on that release, or a rollback
// and a roll-forward, writes such a row after migration 20261123212127 cleared the rest. The boot
// asks this of every claim it reads, before it repairs any state (internal/daemon's restore).
func DropStaleStartFailure(c *Claim) bool {
	if !SaidReady(c.State) || c.LastStartFailure == "" {
		return false
	}
	c.LastStartFailure, c.LastStartFailureAt = "", time.Time{}
	return true
}

// ClearEnrollment removes c's enrollment and returns the broker record that must be revoked.
func ClearEnrollment(c *Claim) *Enrollment {
	if c.Enrollment == nil {
		return nil
	}
	enrollment := *c.Enrollment
	c.Enrollment = nil
	return &enrollment
}

func (m *Machine) stored() Claim {
	if enrollment, _ := NormalizeClaim(&m.claim); enrollment != nil {
		m.awaitRecord(afterRecord{revoke: []Enrollment{*enrollment}})
	}
	m.claim.AnsweredModel = m.retiredAnswer()
	c := StoredClaim(m.claim)
	c.WorkAdvance = m.workAdvance
	if m.deps.WakePace.Pacer != nil {
		c.WakePlace = m.keptPlace.Save()
	}
	return c
}

// HoldsCapability says whether a claim in state has a registered agent with a running process.
func HoldsCapability(state ClaimState) bool {
	switch state {
	case StateRegistered, StateReady, StateWorking, StateIdle:
		return true
	default:
		return false
	}
}

// HoldsRole is whether a claim the store records in state, suspended by by, holds its role: this
// daemon supervises it (state is not ""), it has not failed or retired, and it is not suspended,
// unless the suspension is the idle release's (Claim's Released), which a project pause's stop
// makes too, or the project release's (Claim's ProjectReleased). A claim the outbox has not
// created yet has no state and holds none: a new child's architect is such a claim until the
// outbox runs the start its child's first phase start queued, and holds its role from that run
// on, queued or launching. A released claim keeps its session, its phase and its task, and the
// next wake for its role resumes the same session, so what it owns is still its own. A claim the
// project release stopped keeps them too, as the release left them, and the daemon's next boot
// starts it on that session where its issue still runs it (workflow's startReleaseStopped,
// OutOfWorkflowStartOf for a closed issue) rather than a wake: a delivery for it waits for that
// start (internal/daemon's bootStartComing). The controller is the one claim that
// boot may start on a fresh session (the controller keeper's rule), and it
// holds no issue's role in the set Dispatch reads (internal/store's holdsIssueRole). Any other
// suspension stops the agent until a rule or a resume starts it again, and one the operator or the
// controller holds (SuspendSource.Holds) until that holder's resume, or one that outranks it,
// lifts it. A claim launched again over the session it kept, a released or a stopped one's start
// among them, holds its role through the launch, so neither that start nor the stop before it
// moves a holder.
//
// It is the one rule for whether a claim holds its role, which HoldsCapability (a running process)
// is not: the owner walk reads it (record.ArchitectRuns, and the daemon's holdsRole over the
// machine's live view), and so does the role-holder publication, both the claim write that queues
// it (internal/store's roleHolder) and the set it sends (record.Postgres.RoleHolders). Were a
// released or stopped architect to lose its role here, a notice for it would walk up to the
// architect above it, which owns neither the issue nor the answer, and Dispatch would name no
// architect of its issue until the next wake or boot.
func HoldsRole(state ClaimState, by SuspendSource) bool {
	switch state {
	case "", StateFailed, StateRetired:
		return false
	case StateSuspended:
		held := Claim{State: state, SuspendedBy: by}
		return held.Released() || held.ProjectReleased()
	}
	return true
}

// SaidReady is whether a claim in state has an agent that said it can be prompted: ready, working
// or idle. A registered claim has not: the daemon records the registration before the agent's
// plugin reports ready, so a publish then still reaches the session that held the role before.
//
// Since INFRA-1573 the ready comes before the Envoy role as well — the plugin claims the role at
// its session's first turn, or at a bound if no turn comes — so a claim this answers true for may
// not answer to its name yet. The listener refuses a keep: false publish to a role no live session
// holds with 404 (notify.ErrNoHolder), and what that costs is the sending row's own, not one rule:
// noticeAnswered, mergeQueue and the merge forward's message each decide it for the rows they
// finish, and each kept role message publishes with keep, which a listener answers by keeping the
// message for the role's next live holder or, where it keeps nothing for a publish that names no
// source session, by leaving the row to wait for that holder (internal/daemon's publishKeptToRole).
//
// The window is bounded at both ends: the name is taken inside the session's first turn — the
// daemon's own task starts one, on either harness — and at the first-turn bound (30 s by
// default) for a session that is given no task at all.
func SaidReady(state ClaimState) bool {
	return state == StateReady || state == StateWorking || state == StateIdle
}

// StartedWithoutTurn is whether a claim in state has been started and its session may not hold
// its role yet: the claim is coming up (unready: queued, launch_uncertain, launching,
// shim_connected or registered), or it stands ready or idle (prompted), which its agent reports
// before its session takes the role at its first turn or at the first-turn bound (SaidReady). A
// working claim's session holds its role, and a suspended, failed or retired claim is not started.
// The daemon reads it of a claim the project release stopped, whose deliveries wait until its
// session holds its role again (internal/daemon's releaseStoppedClaims).
func StartedWithoutTurn(state ClaimState) bool {
	return slices.Contains(unready, state) || slices.Contains(prompted, state)
}

func claimOf(ev Event) claim.Token {
	switch ev := ev.(type) {
	case RuntimeObservation:
		return ev.Observation.Locator.Claim
	case StreamHello:
		return ev.Claim
	case StreamTurnStart:
		return ev.Claim
	case StreamTurnEnd:
		return ev.Claim
	case ProjectReleaseCleared:
		return ev.Claim
	case StreamToolStep:
		return ev.Claim
	case StreamAnswered:
		return ev.Claim
	case StreamPromptResult:
		return ev.Claim
	case StreamClosed:
		return ev.Claim
	case StreamLateRefusal:
		return ev.Claim
	case PromptAcked:
		return ev.Claim
	case PromptRefused:
		return ev.Claim
	case Timer:
		return ev.Claim
	case StalePlugin:
		return ev.Claim
	case RecordedDeath:
		return ev.Claim
	case StallBackstop:
		return ev.Claim
	case ReviewHeadMoved:
		return ev.Claim
	case TurnPastBound:
		return ev.Claim
	case PodUpdateOpen:
		return ev.Claim
	case PodUpdateEnded:
		return ev.Claim
	case RoundHoldReleased:
		return ev.Claim
	case PodUpdateSignalled:
		return ev.Claim
	case RequestSpawn:
		return ev.Claim
	case RequestRegister:
		return ev.Claim
	case RequestReady:
		return ev.Claim
	case RequestSuspend:
		return ev.Claim
	case RequestResume:
		return ev.Claim
	case RequestRuleResume:
		return ev.Claim
	case RequestStop:
		return ev.Claim
	case RequestTreeClose:
		return ev.Claim
	case RequestSpawnRetire:
		return ev.Claim
	case RequestIssueClose:
		return ev.Claim
	case RequestOperatorClose:
		return ev.Claim
	case RequestRetry:
		return ev.Claim
	case RequestAskedRetry:
		return ev.Claim
	case RequestForgetSession:
		return ev.Claim
	case RequestDeliver:
		return ev.Claim
	case RequestExit:
		return ev.Claim
	case RequestTurnOutcome:
		return ev.Claim
	case RequestCompact:
		return ev.Claim
	case CompactEnded:
		return ev.Claim
	case ResumePause:
		return ev.Claim
	case MessageMarked:
		return ev.Claim
	case SignOffMarked:
		return ev.Claim
	case PodSessionTaken:
		return ev.Claim
	}
	return ""
}

func copyClaim(c Claim) Claim {
	c.WorkAdvance.IDs = slices.Clone(c.WorkAdvance.IDs)
	c.Locator = cloneLocator(c.Locator)
	c.AwaitsPod = cloneLocator(c.AwaitsPod)
	c.RegisteredPods = c.RegisteredPods.clone()
	if c.WakePlace != nil {
		place := *c.WakePlace
		c.WakePlace = &place
	}
	if c.WorkingRepository != nil {
		repo := *c.WorkingRepository
		c.WorkingRepository = &repo
	}
	if c.Enrollment != nil {
		e := *c.Enrollment
		c.Enrollment = &e
	}
	if c.Pending != nil {
		d := *c.Pending
		c.Pending = &d
	}
	c.BootTokenHash = bytes.Clone(c.BootTokenHash)
	c.CapabilityHash = bytes.Clone(c.CapabilityHash)
	c.RoleEntries = maps.Clone(c.RoleEntries)
	c.LaunchFailureTimes = slices.Clone(c.LaunchFailureTimes)
	c.Readmissions = maps.Clone(c.Readmissions)
	c.TurnOutcomes = slices.Clone(c.TurnOutcomes)
	c.EndedWork = c.EndedWork.clone()
	c.SessionRun.Endings = slices.Clone(c.SessionRun.Endings)
	return c
}

func cloneLocator(loc *runtime.Locator) *runtime.Locator {
	if loc == nil {
		return nil
	}
	copied := *loc
	return &copied
}
