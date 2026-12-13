package raw

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// Phase is a phase of the workflow as a log line names it. A line is read as written, so a phase
// of a recorded release that today's workflow lacks (awaiting_merge) is kept for the reader to
// fold, never refused.
type Phase string

// PhaseAwaitingChildren is the phase a started parent waits in while its children are open, which
// the two lines of that wait name by their msg alone.
const PhaseAwaitingChildren Phase = "awaiting_children"

// Trigger is what moved an issue from one phase to another, as a `workflow: phase changed` line
// names it (gate_opened, planner_completed, …, and a recorded release's ready).
type Trigger string

// TriggerChildrenOpen and TriggerChildrenDone are the reader's names of the moves of a started
// parent into awaiting_children and back out of it, which the daemon writes under lines of their
// own and no `workflow: phase changed`.
const (
	TriggerChildrenOpen Trigger = "children_open"
	TriggerChildrenDone Trigger = "children_done"
)

// Role is the role of a claim (architect, planner, implementer, …, or the controller).
type Role string

// RoleController is the project controller's role: its claim names no issue.
const RoleController Role = "controller"

// CauseUnrecorded is the cause a `supervise: claim failed` line of a release that wrote none is
// read with: the word the daemon's hold of a failure that names no cause carries.
const CauseUnrecorded = "unrecorded"

// DesignStepSpec is the design step of a gate registration that names none: every gate was of the
// spec alone before the releases that wrote the step.
const DesignStepSpec = "spec"

// LineHead is what every daemon log line the reader keeps carries whatever its kind: the msg the
// daemon wrote it under, the time the daemon wrote it, the line's own time attribute, and the
// observation the line records, its `observation` attribute as the line writes it, "" for a line
// that carries none or whose msg names no observation (observingMsgs). A Cloud Logging export's
// timestamp is when the log store took the line in, a moment later, and is not read.
type LineHead struct {
	Msg         string
	Time        time.Time
	Observation string
}

// Head is h. Every line type embeds its head, so a reader of a LogLine of any kind reads the
// line's msg and time through it.
func (h LineHead) Head() LineHead { return h }

// logLine seals LogLine: a type is one only by embedding LineHead.
func (LineHead) logLine() {}

// LogLine is one daemon log line of a kind the reader keeps, as the type of its kind
// (ParseLogLine). Each kind is a type that embeds LineHead and holds the attributes the reader
// takes from it.
type LogLine interface {
	Head() LineHead
	logLine()
}

// ClaimRef is the claim a supervise: line is about, read from its claim token: the token, and the
// issue and role it names. A supervise: line names its issue and role through the token alone, so
// the reader joins a turn to its issue and role by these. Issue is the key as Dispatch writes it,
// ACME-37 for legion-acme-acme-37-tester; the controller's token names no issue.
type ClaimRef struct {
	Token string
	Issue string
	Role  Role
}

// PhaseChanged is a `workflow: phase changed` line: an issue of a tree moved from one phase to
// another by a trigger, Status being the issue's Dispatch status then. A started parent's move
// into awaiting_children (`workflow: a parent waits on its open children`) and back out of it
// (`workflow: a parent's open children are finished, …`) is read as one too, by
// TriggerChildrenOpen and TriggerChildrenDone, with no status.
type PhaseChanged struct {
	LineHead
	Issue, Tree string
	From, To    Phase
	Task        string
	IssuePhase  Phase
	Trigger     Trigger
	Status      string
}

// PhysicalPhase is the issue's aggregate standing, not a task's destination. A task line
// with no issuePhase leaves that physical fact missing; it never falls back to the task.
func (l PhaseChanged) PhysicalPhase() Phase {
	if l.Task != "" {
		return l.IssuePhase
	}
	return l.To
}

// SlotTaken is an `admission: slot taken` line: the admission pass gave an issue a slot, after
// which the project held Slots of its Cap.
type SlotTaken struct {
	LineHead
	Issue string
	Slots int
	Cap   int
}

// SlotReleased is an `admission: slot released` line: the admission pass took an issue's slot
// back, after which the project held Slots of its Cap.
type SlotReleased struct {
	LineHead
	Issue string
	Slots int
	Cap   int
}

// PassMovedSlots is an `admission: a pass moved slots` line, the record of one admission pass that
// gave out or took back at least one slot: the slots in use after the pass, the cap it ran with,
// each slot it gave out with the kind of entry its issue stood as, each slot it took back with the
// path that took it, and each candidate of the line it passed over with its kind, place and
// reason, in the order the pass moved them.
type PassMovedSlots struct {
	LineHead
	Slots  int
	Cap    int
	Given  []PassGiven
	Taken  []PassTaken
	Passed []PassPassed
}

// PassGiven is one slot a pass gave out: the issue and the kind of entry of the line it stood as
// (queued_root, …).
type PassGiven struct {
	Issue string `json:"issue"`
	Kind  string `json:"kind"`
}

// PassTaken is one slot a pass took back: the issue and the path that took it (past_review,
// link_wait, children_wait, out_of_work, tree_lingers, root_readmitted, …).
type PassTaken struct {
	Issue  string `json:"issue"`
	Reason string `json:"reason"`
}

// PassPassed is one candidate the pass went past: the issue, the kind of entry it stood as, its
// place in the line counted from 1, and why (cap, p0_bound, waits, held_key, signal, …).
type PassPassed struct {
	Issue  string `json:"issue"`
	Kind   string `json:"kind"`
	Place  int    `json:"place"`
	Reason string `json:"reason"`
}

// WaitsOnIssues is an `admission waits for what this issue waits on` line: the pass went past a
// member of its line because it waits on the issues Blockers names, in that order.
type WaitsOnIssues struct {
	LineHead
	Issue    string
	Blockers []string
}

// SlotBackWorkReturned is an `admission gives a slot back to an issue whose work came back` line:
// the pass gave a slot to an issue whose work a move sent back to it while it held none, standing
// in Phase.
type SlotBackWorkReturned struct {
	LineHead
	Issue string
	Phase Phase
}

// SlotBackWaitEnded is an `admission gives a slot back to an issue whose wait ended` line: the pass
// gave a slot back to an issue that had given its own up to wait on another, standing in Phase.
type SlotBackWaitEnded struct {
	LineHead
	Issue string
	Phase Phase
}

// WaitsForChildren is an `admission: an issue waits for the Dispatch children under it` line: an
// issue's own first phase is held while Children of its Dispatch children are open, in its tree
// at the tree's generation.
type WaitsForChildren struct {
	LineHead
	Issue, Tree string
	Generation  uint64
	Children    int
}

// WaitsOnPerson is a `workflow: root waits on a person and keeps its admission slot` line: a root
// entered a wait on a person for Reason, standing since its Dispatch event of seq SinceSeq.
type WaitsOnPerson struct {
	LineHead
	Issue, Tree string
	Reason      string
	SinceSeq    int64
}

// RootHandedOver is a native root-admission notice. The orphan wording is shared by first
// admission and readmission; only an earlier membership in another tree sets HandedOverFrom.
type RootHandedOver struct {
	LineHead
	Issue string
	// From is the hand-over line's tree attribute, empty on an orphan line.
	From string
}

// QueuedDecision is a native observation emitted only when record.WaitsForSlot
// holds. The decision's issue need not be the root whose queued state it proves.
type QueuedDecision struct {
	LineHead
	Issue, Root, Ask, Decision, Ref, Actor string
}

// GateOpened is a `workflow: design gate opened` line: an issue's design gate opened at an event
// of kind Event (approved, version, …) of its document's artifact, at Version.
type GateOpened struct {
	LineHead
	Issue    string
	Artifact string
	Event    string
	Version  int
}

// GateClosed is a `workflow: design gate closed` line: an issue's design gate closed at an event
// of kind Event of its document's artifact, at Version.
type GateClosed struct {
	LineHead
	Issue    string
	Artifact string
	Event    string
	Version  int
}

// GateRegistered is a `workflow: design gate registered` line: an issue's architect registered
// version Version of its design document Artifact at the design step Step, Open whether that
// version stood approved and ChangesRequested whether a changes request stood on it, under the
// gated steps GatedSteps. A line of an older release lacks some members and is read as that
// release meant it (ParseLogLine).
type GateRegistered struct {
	LineHead
	Issue            string
	Artifact         string
	Step             string
	Version          int
	Open             bool
	ChangesRequested bool
	GatedSteps       []string
}

// HoldReleased is a `workflow: a held phase is released` line: an issue was put back in Phase for
// Reason (the operator's retry of a phase's worker among them).
type HoldReleased struct {
	LineHead
	Issue  string
	Phase  Phase
	Reason string
}

// LeftWorkflow is a `workflow: issue left the workflow` line: an issue of a tree left the workflow
// at the Dispatch status Status.
type LeftWorkflow struct {
	LineHead
	Issue, Tree string
	Status      string
}

// TreeLingers is a `workflow: tree lingers` line: a tree whose work is done lingers, at its
// generation, until Until.
type TreeLingers struct {
	LineHead
	Tree       string
	Generation uint64
	Until      time.Time
}

// LingerClosed is a `workflow: linger closed the tree` line: a tree's linger ended at its
// generation and closed Issues of its issues.
type LingerClosed struct {
	LineHead
	Tree       string
	Generation uint64
	Issues     int
}

// TurnStarted is a `supervise: a turn started` line: a claim's session began a turn at the claim's
// generation. Delivery is the task the turn is the turn of (outbox:<id>), "" for a turn that is
// no task's, whose line carries none.
type TurnStarted struct {
	LineHead
	Claim      ClaimRef
	Generation uint64
	Delivery   string
}

// TurnEnded is a `supervise: a turn ended` line. The daemon writes the msg in two lines: the
// turn's own end, and the line of the turn's outcome, which carries the turn's sequence (Outcome).
type TurnEnded struct {
	LineHead
	Claim      ClaimRef
	Generation uint64
	Outcome    bool
}

// Launched is a `supervise: launched` line: the runtime launched a claim's session at the claim's
// generation, resuming the session the claim recorded where Resumed. Incarnation is the address of
// the process the launch started, as every recorded release writes it (runtime.Locator): a
// sandbox process's `<pod UID>/<generation>`, which names the issue pod it runs in, or a tmux
// pane's `<pid>:<start ticks>`, which names none.
type Launched struct {
	LineHead
	Claim       ClaimRef
	Generation  uint64
	Resumed     bool
	Incarnation string
}

// PodUID is the UID of the issue pod the launched process runs in, read from its sandbox
// incarnation, and "" for a process in no pod.
func (l Launched) PodUID() string {
	if match := sandboxIncarnation.FindStringSubmatch(l.Incarnation); match != nil {
		return match[1]
	}
	return ""
}

// Suspended is a `supervise: suspended` line: a claim's session was suspended by the act By names
// (released, …) for Reason.
type Suspended struct {
	LineHead
	Claim  ClaimRef
	By     string
	Reason string
}

// ClaimFailed is a `supervise: claim failed` line: a claim's worker ran out of a budget for Cause
// (died, launch_refused, …), Why being the error it gives. A line of a release that recorded no
// cause carries none, and its Cause is CauseUnrecorded.
type ClaimFailed struct {
	LineHead
	Claim ClaimRef
	Cause string
	Why   string
}

// ProcessEnd is how one of the lines the end of a claim's process writes ends the turn that process
// ran (ProcessEnded).
type ProcessEnd string

const (
	// ProcessDied is `supervise: process died`.
	ProcessDied ProcessEnd = "died"
	// ProcessDisplaced is the process found gone, or another runtime's, through no fault of its
	// own (`supervise: the process was displaced through no fault of its own, …`).
	ProcessDisplaced ProcessEnd = "displaced"
	// ProcessLetGo is the let-go of a process that ran work (`supervise: the relaunch ended work
	// the agent had running`).
	ProcessLetGo ProcessEnd = "let_go"
)

// ProcessEnded is one of the lines the end of a claim's process writes, each of which ends the
// turn the process ran with no `supervise: a turn ended` of its own. DeathCause is a death's
// observed verdict and its detail, as the line writes them joined by ": ", where the line names
// one.
type ProcessEnded struct {
	LineHead
	Claim      ClaimRef
	By         ProcessEnd
	DeathCause string
}

// StartFailure is a `supervise: launch failed` line: the runtime refused one attempt to launch a
// claim's session, for Error. It is an attempt, not a failed claim.
type StartFailure struct {
	LineHead
	Claim ClaimRef
	Error string
}

// GuardKill is a `workflow: the role whose process the memory guard ended is told why` line: the
// daemon's line of a kill an issue pod's launcher reported, of the process PID of the claim of
// the role whose process was ended, Cause "" for the memory guard's own.
type GuardKill struct {
	LineHead
	Issue string
	Claim ClaimRef
	PID   int
	Cause string
}

// CheckClosed is a `workflow: production check closed` line: the production check of an issue's
// merge closed, the last line the record holds of that check.
type CheckClosed struct {
	LineHead
	Issue, MergeCommit string
}

// DaemonStarted is a `legion daemon started` line: a daemon process of Project finished its boot
// and serves under the admission cap AdmissionCap.
type DaemonStarted struct {
	LineHead
	Project      string
	AdmissionCap int
}

// ProcessStart is one of the lines a daemon process writes once as it starts, before it opens its
// store: the deployment leak check's line, `daemon: stale-plugin relaunches install` and
// `daemon: opening the store; …`. A release that predates some of them starts with the others, so
// the reader reads a process's start at the first of them.
type ProcessStart struct {
	LineHead
}

// BootStage is a `legion workflow boot stage` line: a booting daemon reached Stage (prompts,
// store, launcher, admission, api).
type BootStage struct {
	LineHead
	Stage string
}

// ProcessStop is `legion daemon stopping` or `legion daemon stopped`, the lines a daemon process
// writes as it begins to stop and as its last.
type ProcessStop struct {
	LineHead
	Project string
}

// QueueLeftNothingRead is a `workflow: a pull request left the merge queue where its issue does
// not merge at that head; nothing is read` line: an issue's pull request left GitHub's merge
// queue at the head HeadSHA for Why.
type QueueLeftNothingRead struct {
	LineHead
	Issue       string
	PullRequest int
	HeadSHA     string
	Why         string
}

// QueueLeftReadOnce is a `workflow: a pull request in merging left the merge queue; the daemon
// reads it from GitHub once` line: the pull request of an issue in merging left the queue at the
// head HeadSHA.
type QueueLeftReadOnce struct {
	LineHead
	Issue       string
	PullRequest int
	HeadSHA     string
}

// MergeForwardAsked is a `workflow: merge forward asked` line: the engine asked the role of Issue
// standing in Phase to merge the base forward onto a head that conflicts with it.
type MergeForwardAsked struct {
	LineHead
	Issue string
	Phase Phase
}

// MergeForwardLanded is a `workflow: the merge forward landed` line: the first head after the one
// a merge forward was asked of arrived on Issue's pull request.
type MergeForwardLanded struct {
	LineHead
	Issue string
}

// MergedCloseWaits is a `workflow: a merged issue's close waits for the issues beneath it` line:
// the pull request PullRequest of Issue, of Tree, merged while the issues WaitingFor were still in
// the workflow. The daemon writes it at the merge and again at each later read of the wait, so the
// first one of a visit to merging is the merge's moment. The line writes WaitingFor as one string
// of keys joined by ", ".
type MergedCloseWaits struct {
	LineHead
	Issue, Tree string
	PullRequest int
	WaitingFor  []string
}

// MergeStateRead is a `workflow: GitHub's merge state of a pull request was read` line: a read of
// the merge state of the pull request PullRequest of Repo, Issue's, whose fact committed. HeadSHA
// is the head GitHub answered for and RecordedHead the one the record stood at; Base is the base
// branch GitHub named, else the record's, and BaseSHA the base commit GitHub's answer names, ""
// where it names none; Mergeable and MergeState are GitHub's answer; ReadAt is when the reader had
// the answer, zero for a fact that carries none.
type MergeStateRead struct {
	LineHead
	Issue, Repo           string
	PullRequest           int
	HeadSHA, RecordedHead string
	Base, BaseSHA         string
	Mergeable, MergeState string
	ReadAt                time.Time
}

// The sites a `workflow: the conflict rule was evaluated` line names (ConflictRuleEvaluated.Site):
// the read of GitHub's merge state that decides a confirmed conflict, and the phase entry that
// reconsiders a recorded one.
const (
	conflictSiteMergeStateRead = "merge-state-read"
	conflictSitePhaseEntry     = "phase-entry"
)

// ConflictRuleEvaluated is a `workflow: the conflict rule was evaluated` line: one evaluation of the
// daemon's conflict rule (classify.ConflictNeedsMerge) whose fact committed, at Site. Its
// ConflictSubject is the issue and the pull request as the evaluation held them. Read is the
// merge-state answer it read, which only a merge-state read has; Rules the base's rules it was
// passed, nil where it had none; HeadChecks what the read showed of the head's checks, "" where it
// gave no rollup; CheckRuns and Statuses the record's check runs and commit statuses; Green the
// contexts green on the head, which only a merge-state read computes; and Reviewer the reviewer's
// row, nil where the evaluation read none, as it reads none outside reviewing. The reader takes no
// other attribute of the line: its answer (`why`) decides no run.
type ConflictRuleEvaluated struct {
	LineHead
	Site string
	ConflictSubject
	Read       *MergeStateAnswer
	Rules      *window.ConflictRules
	HeadChecks string
	CheckRuns  []ConflictCheckRun
	Statuses   []ConflictStatus
	Green      []string
	Reviewer   *window.ConflictReviewer
}

// PhaseEntryConflict is a `workflow: the conflict state at a phase entry` line: a write that changed
// the phase of an issue a task of which has a pull request committed. The line carries the moment
// of that commit, which the line of the move it made carries too, and its ConflictSubject names
// the phase the issue entered (held where a hold stands) and the conflict state of the entered
// task's pull request.
type PhaseEntryConflict struct {
	LineHead
	ConflictSubject
}

// ConflictSubject is what both conflict lines name of an issue and its pull request, as the record
// held them: the issue, its run's generation, the task of the plan the pull request is of ("" for
// a run with no plan rows), the phase it stands in, the phase its hold is from ("" where it is not
// held) and whether it is held for its children; the pull request, nil where a phase entry's task
// has none while another task of the issue has one; the phases the task walks; where it stands on
// them, nil where it stands at no act; and whether its tree lingers.
type ConflictSubject struct {
	Issue           string
	Generation      uint64
	Task            string
	Phase           Phase
	HeldFrom        Phase
	HeldForChildren bool
	PullRequest     *ConflictPullRequest
	Line            []string
	Place           *window.ConflictPlace
	TreeLingers     bool
}

// ConflictPullRequest is the pull request a conflict line names, with the conflict state its record
// holds: its repository, number, state and head; its base branch, "" where the record holds none;
// the head held conflicting, "" where none is; the first conflicting read that waits for its
// confirmation, nil where none waits; the merge forward asked, nil where none is on record; and
// when GitHub's merge state was last read, zero where never.
type ConflictPullRequest struct {
	Repo            string
	Number          int
	State           string
	Head            string
	Base            string
	ConflictingHead string
	ConflictRead    *window.ConflictFirstRead
	MergeForward    *window.ConflictAsk
	StateReadAt     time.Time
}

// MergeStateAnswer is the merge-state answer a conflict rule line names (`read`): the head GitHub
// answered for, the base commit it named and when the answer was read, each "" or the zero time
// where the answer carried none.
type MergeStateAnswer struct {
	Head    string    `json:"head"`
	BaseSHA string    `json:"baseSha"`
	ReadAt  time.Time `json:"readAt"`
}

// ConflictCheckRun is one of the record's check runs a conflict rule line names: its name and the
// head it ran on, "" for a run the record keeps no head of.
type ConflictCheckRun struct {
	Name string `json:"name"`
	Head string `json:"head"`
}

// ConflictStatus is one of the record's commit statuses a conflict rule line names: its context and
// the head whose settlement named it, "" for a status the record stamped with none.
type ConflictStatus struct {
	Context string `json:"context"`
	Head    string `json:"head"`
}

// RankTaken is an `admission: a delivery rank decision was taken` line: the daemon of Project took
// Dispatch's answer as its current decision at TakenAt, Decision as it stored it.
type RankTaken struct {
	LineHead
	Project  string
	TakenAt  time.Time
	Decision window.RankDecision
}

// RankUnread is an `admission: the delivery rank is unread` line: at At the daemon of Project held
// its delivery rank unread for Reason. Written is false for a line that changed no stored state:
// an answer set aside for the reason that already stood.
type RankUnread struct {
	LineHead
	Project string
	At      time.Time
	Reason  string
	Written bool
}

// RankAtStart is an `admission: the delivery rank state at the daemon's start` line: the delivery
// rank state the record of Project held at At, as an earlier daemon left it, before the start
// writes it unread. Decision is a stored decision that stood with no unread state, and Unread the
// reason of a stored unread state; neither is set where the record held neither.
type RankAtStart struct {
	LineHead
	Project  string
	At       time.Time
	Decision *window.RankDecision
	Unread   string
}

// ReconcileHolding is an `admission reconcile: holding roots for the Dispatch consumer to reach a
// stream position` line: a boot's listing found Count issues ahead of the record while the
// Dispatch consumer stood at AckFloor, below the stream's Target.
type ReconcileHolding struct {
	LineHead
	Count    int
	Target   int64
	AckFloor int64
}

// ConsumerCaughtUp is an `admission: the Dispatch consumer has caught up; releasing held roots`
// line: the consumer reached the position a boot's hold waited for, and the pass applied the Count
// held summaries, admitting Admitted of them.
type ConsumerCaughtUp struct {
	LineHead
	Count    int
	AckFloor int64
	Idle     bool
	Admitted int
}

// PauseBegan is a `pause: the project is paused` line: the project's pause Pause began for Reason,
// and no admission pass promotes anything until it ends.
type PauseBegan struct {
	LineHead
	Pause  int64
	Reason string
}

// PauseEnded is a `pause: the project is resumed` line: the pause Pause ended.
type PauseEnded struct {
	LineHead
	Pause int64
}

// RootJoined is a `workflow: a queued root joined a live tree` line: Issue, recorded as a root of
// its own, joined Tree at Generation.
type RootJoined struct {
	LineHead
	Issue, Tree string
	Generation  uint64
}

// NativeRunObservation retains issue-naming native activity that ParseLogLine does not
// classify. Generation is read only from source-qualified emitters. Other qualifiers
// keep issue/tree runs, roles, retro identities, check openings and matched status
// writes distinct; missing or malformed optional facts remain zero, never guessed.
// Only parseTraceLogLine makes these; the collector's ordinary filter keeps none.
type NativeRunObservation struct {
	LineHead
	Issue, Tree string
	Generation  uint64
	// Op and Role qualify a newer outbox supervise row's current generation:
	// a root architect start can name the tree run instead of the issue run.
	// Run carries openRetroOn's issue run; NextGeneration carries StartNextChange's.
	Op              string
	Role            Role
	Run             uint64
	NextGeneration  uint64
	MergeCommit     string
	CheckGeneration uint64
	Agent           string
	Write           string
	Seq, WriteSeq   int64
}

// runGenerationAttrs is each unkept msg whose attribute, read in the source that writes it, is
// the issue's own run at the line, with that attribute. Every other generation an unkept line
// carries is read as none: a launch count (supervise:), an obsolete row's or start's own
// generation (`admission: finished a held start whose issue has moved past it`, v19.57.3
// admit/admit.go:2226-2250, v22.16.2 :3341-3365), or a superseded catch-up's.
var runGenerationAttrs = map[string]string{
	// issue.Generation of the released root: v19.57.3 admit/admit.go:1749, v22.16.2 :2357.
	"admission: released a root no tree of which runs and nothing would ever start": "generation",
	// stall.root.Generation: v22.16.2 admit/architect_stall.go:293-295.
	"admission: the controller was told a root's architect has stalled": "generation",
	// current is issue.Generation; generation is the obsolete row's: v19.57.3
	// daemon/outbox.go:1254-1255 and 2307-2308, v22.16.2 :2351-2352 and 3810-3811.
	"outbox supervise row serves an earlier generation; finished without acting": "current",
	"outbox issue branch serves an earlier generation; finished without acting":  "current",
}

// PodStarted is a `supervise: started a role's process in its issue pod` line: a claim's role
// process started in the issue pod Pod, by the pod's name, at the claim's generation. The release
// that writes it writes it of every start, right after the Launched line of the same process,
// which names the pod's UID.
type PodStarted struct {
	LineHead
	Claim      ClaimRef
	Generation uint64
	Pod        string
}

// PodReleased is a line of the outbox's teardown of an issue's pod: the pod of Issue, of Tree at
// Generation, is gone. The recorded releases write it as `outbox: released the idle pod of an
// issue; …` for an idle release and `outbox: released the pod of an issue no role can use; the
// release suspended no role, so …` for the release of a pod whose every claim has stopped, and
// later releases write the two as `outbox: released the idle pod of an issue, whose workspace held
// no unpushed commit …` and `outbox: released the pod of an issue no role can use; the release
// suspended no role, and a role …`. A release that does not finish writes none of them: its roles
// go on in the same pod.
type PodReleased struct {
	LineHead
	Issue, Tree string
	Generation  uint64
}

// PodGone is a UID-specific observation that an issue's pod is absent or replaced.
// A round-ending line names the ended pod in its round, not necessarily in its pod field:
// the latter can name the replacement. The runtime's replacement line names the ended UID
// directly, and the issue through its claim, or as issue where the pod it replaced was an issue's
// that no claim recorded a process in.
type PodGone struct {
	LineHead
	Issue string
	Pod   string
}

// ParseLogLine reads one daemon log line as the daemon's JSON handler writes it (one JSON object of
// time, level, msg and the attributes; a Cloud Logging export's jsonPayload) as the type of its
// kind. A line of a msg the reader does not keep (logKindOf) is nil with no error. A line that is
// not one JSON object, or has no time, is refused, and so is a line of a kind it keeps that lacks
// an attribute its type reads or carries one of another JSON type. The attributes whose absence a
// field's doc gives a meaning are the exceptions: TurnStarted.Delivery, TurnEnded.Outcome and
// GuardKill.Cause, ProcessEnded.DeathCause, and each value the daemon's conflict and delivery-rank
// lines leave out where the record holds none (ConflictRuleEvaluated, PhaseEntryConflict,
// RankAtStart). A nested value is decoded by its own keys, and a key it lacks is an absent value.
//
// So are the other shapes of three kinds, each read as the release that wrote it meant it:
//
//   - `workflow: design gate registered`: the oldest releases wrote issue, artifact, version, open
//     and policy, later ones added changes_requested, and later ones replaced policy with step and
//     gated_steps. A line with no step and no gated_steps is of a gate of the spec alone
//     (DesignStepSpec) and names no gated steps; one with no changes_requested either applied
//     none.
//   - `supervise: claim failed`: a line of a release that wrote no cause is read with
//     CauseUnrecorded.
//   - `sandbox runtime: the pod of a finished update round is replaced`: a line with no claim names
//     its issue as issue.
//
// A line of a shape no release wrote — step or gated_steps without the other, or the two without
// changes_requested — is refused as any line lacking a member it reads is.
func ParseLogLine(line []byte) (LogLine, error) { return parseLogLine(line, false) }

// parseTraceLogLine is ParseLogLine for the trace's own reading of the raw log: it also reads the
// kinds of traceLogKinds, and a line of a msg it keeps no kind of that names an issue is a
// NativeRunObservation instead of nil. Such an observation is never refused for an attribute: one
// that is not what runGenerationAttrs reads is no number.
func parseTraceLogLine(line []byte) (LogLine, error) { return parseLogLine(line, true) }

func parseLogLine(line []byte, observe bool) (LogLine, error) {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(line, &raw); err != nil || raw == nil {
		return nil, fmt.Errorf("a log line is not one JSON object: %s", line)
	}
	attrs := &lineAttrs{raw: raw}
	at, msg := attrs.at("time"), attrs.str("msg")
	if attrs.err != nil {
		return nil, fmt.Errorf("the log line %s %w", line, attrs.err)
	}
	head := LineHead{Msg: msg, Time: at}
	id, keyed := raw[observationKey]
	keyed = keyed && observingMsgs[msg]
	if keyed && !isNull(id) {
		head.Observation = string(id)
	}
	kind := logKindOf(msg)
	if kind == nil && observe {
		if i := slices.IndexFunc(traceLogKinds, func(k logKind) bool { return k.msg == msg }); i >= 0 {
			kind = &traceLogKinds[i]
		}
	}
	if kind == nil {
		if !observe {
			return nil, nil
		}
		var observation NativeRunObservation
		if json.Unmarshal(raw["issue"], &observation.Issue) != nil || observation.Issue == "" {
			return nil, nil
		}
		observation.LineHead = head
		if tree, ok := raw["tree"]; ok && json.Unmarshal(tree, &observation.Tree) != nil {
			observation.Tree = ""
		}
		// Missing or wrongly typed qualifiers are retained as missing facts, never
		// a reason to drop this issue's native activity.
		optional := func(key string, target any) {
			if value, present := raw[key]; present {
				_ = json.Unmarshal(value, target)
			}
		}
		switch msg {
		case "outbox supervise row serves an earlier generation; finished without acting":
			optional("op", &observation.Op)
			optional("role", &observation.Role)
		case "workflow: production check opened", "workflow: production check look started":
			optional("role", &observation.Role)
			optional("mergeCommit", &observation.MergeCommit)
			if msg == "workflow: production check opened" {
				optional("generation", &observation.CheckGeneration)
			}
		case "workflow: the next change of an issue starts":
			optional("generation", &observation.NextGeneration)
		case "workflow: the event of a next change's own todo write moves nothing":
			optional("write", &observation.Write)
			optional("seq", &observation.Seq)
			optional("write_seq", &observation.WriteSeq)
		case "workflow: a listing of a next change's own todo write past its matched event moves nothing":
			optional("write", &observation.Write)
			optional("seq", &observation.Seq)
			optional("matched_seq", &observation.WriteSeq)
		default:
			if strings.HasPrefix(msg, "workflow: the retro ") ||
				msg == "workflow: a todo ended the open retro after the close" ||
				msg == "workflow: the issue's new run ended the open retro of the run before it" ||
				msg == "workflow: the merger's return ended the open retro beside the merge" {
				optional("run", &observation.Run)
				optional("agent", &observation.Agent)
			}
		}
		if name, ok := runGenerationAttrs[msg]; ok && json.Unmarshal(raw[name], &observation.Generation) != nil {
			observation.Generation = 0
		}
		return observation, nil
	}
	if keyed && head.Observation == "" {
		return nil, fmt.Errorf("the %q line at %s has a null %s", msg, at.Format(time.RFC3339Nano), observationKey)
	}
	parsed := kind.read(head, attrs)
	if attrs.err != nil {
		return nil, fmt.Errorf("the %q line at %s %w", msg, at.Format(time.RFC3339Nano), attrs.err)
	}
	return parsed, nil
}

// logKind is one kind of daemon log line the reader keeps: the msg the daemon writes it under, or
// the start every msg of the kind shares (prefix), and the reader of its attributes.
type logKind struct {
	msg    string
	prefix bool
	read   func(LineHead, *lineAttrs) LogLine
}

// logKinds is every kind of daemon log line the reader keeps: the one place the msgs and the
// attribute names of the daemon's lines are read, and the log part of Routes. Each kind has a line
// under testdata/captured/log. A kind the daemon has written no line of in the record's reach has
// none, and no reader here (testdata/captured/CAPTURED.md, "Kinds with no line").
var logKinds = []logKind{
	{msg: "workflow: phase changed", read: func(h LineHead, a *lineAttrs) LogLine {
		return PhaseChanged{LineHead: h, Issue: a.str("issue"), Tree: a.str("tree"), From: Phase(a.str("from")), To: Phase(a.str("to")),
			Task: a.optionalStr("task"), IssuePhase: Phase(a.optionalStr("issuePhase")), Trigger: Trigger(a.str("trigger")), Status: a.str("status")}
	}},
	{msg: "workflow: a parent waits on its open children", read: func(h LineHead, a *lineAttrs) LogLine {
		return PhaseChanged{LineHead: h, Issue: a.str("issue"), Tree: a.str("tree"), From: Phase(a.str("from")), To: PhaseAwaitingChildren,
			Trigger: TriggerChildrenOpen}
	}},
	{msg: "workflow: a parent's open children are finished, so it goes back to the step its return takes", read: func(h LineHead, a *lineAttrs) LogLine {
		return PhaseChanged{LineHead: h, Issue: a.str("issue"), Tree: a.str("tree"), From: PhaseAwaitingChildren, To: Phase(a.str("to")),
			Trigger: TriggerChildrenDone}
	}},
	{msg: "admission: slot taken", read: func(h LineHead, a *lineAttrs) LogLine {
		return SlotTaken{LineHead: h, Issue: a.str("issue"), Slots: a.count("slots"), Cap: a.count("cap")}
	}},
	{msg: "admission: slot released", read: func(h LineHead, a *lineAttrs) LogLine {
		return SlotReleased{LineHead: h, Issue: a.str("issue"), Slots: a.count("slots"), Cap: a.count("cap")}
	}},
	{msg: passMovedSlotsMsg, read: readPassMovedSlots},
	{msg: "admission waits for what this issue waits on", read: func(h LineHead, a *lineAttrs) LogLine {
		return WaitsOnIssues{LineHead: h, Issue: a.str("issue"), Blockers: a.strs("blockers")}
	}},
	{msg: "admission gives a slot back to an issue whose work came back", read: func(h LineHead, a *lineAttrs) LogLine {
		return SlotBackWorkReturned{LineHead: h, Issue: a.str("issue"), Phase: Phase(a.str("phase"))}
	}},
	{msg: "admission gives a slot back to an issue whose wait ended", read: func(h LineHead, a *lineAttrs) LogLine {
		return SlotBackWaitEnded{LineHead: h, Issue: a.str("issue"), Phase: Phase(a.str("phase"))}
	}},
	{msg: "admission: an issue waits for the Dispatch children under it", read: func(h LineHead, a *lineAttrs) LogLine {
		return WaitsForChildren{LineHead: h, Issue: a.str("issue"), Tree: a.str("tree"), Generation: a.generation("generation"),
			Children: a.count("children")}
	}},
	{msg: "workflow: root waits on a person and keeps its admission slot", read: func(h LineHead, a *lineAttrs) LogLine {
		return WaitsOnPerson{LineHead: h, Issue: a.str("issue"), Tree: a.str("tree"), Reason: a.str("reason"), SinceSeq: a.seq("since_seq")}
	}},
	{msg: "admission hand-over", read: func(h LineHead, a *lineAttrs) LogLine {
		return RootHandedOver{LineHead: h, Issue: a.str("issue"), From: a.str("tree")}
	}},
	{msg: "admission orphan", read: func(h LineHead, a *lineAttrs) LogLine {
		return RootHandedOver{LineHead: h, Issue: a.str("issue")}
	}},
	{msg: "workflow: a person's decision on a tree waiting for its slot is kept for its architect's start", read: readQueuedDecision},
	{msg: "workflow: a session's decision on a tree waiting for its slot is not kept", read: readQueuedDecision},
	{msg: gateOpenedMsg, read: func(h LineHead, a *lineAttrs) LogLine {
		return GateOpened{LineHead: h, Issue: a.str("issue"), Artifact: a.str("artifact"), Event: a.str("event"), Version: a.count("version")}
	}},
	{msg: gateClosedMsg, read: func(h LineHead, a *lineAttrs) LogLine {
		return GateClosed{LineHead: h, Issue: a.str("issue"), Artifact: a.str("artifact"), Event: a.str("event"), Version: a.count("version")}
	}},
	{msg: "workflow: design gate registered", read: readGateRegistered},
	{msg: "workflow: a held phase is released", read: func(h LineHead, a *lineAttrs) LogLine {
		return HoldReleased{LineHead: h, Issue: a.str("issue"), Phase: Phase(a.str("phase")), Reason: a.str("reason")}
	}},
	{msg: "workflow: issue left the workflow", read: func(h LineHead, a *lineAttrs) LogLine {
		return LeftWorkflow{LineHead: h, Issue: a.str("issue"), Tree: a.str("tree"), Status: a.str("status")}
	}},
	{msg: "workflow: tree lingers", read: func(h LineHead, a *lineAttrs) LogLine {
		return TreeLingers{LineHead: h, Tree: a.str("tree"), Generation: a.generation("generation"), Until: a.at("until")}
	}},
	{msg: "workflow: linger closed the tree", read: func(h LineHead, a *lineAttrs) LogLine {
		return LingerClosed{LineHead: h, Tree: a.str("tree"), Generation: a.generation("generation"), Issues: a.count("issues")}
	}},
	{msg: "supervise: a turn started", read: func(h LineHead, a *lineAttrs) LogLine {
		return TurnStarted{LineHead: h, Claim: a.claim("claim"), Generation: a.generation("generation"), Delivery: a.optionalStr("delivery")}
	}},
	{msg: "supervise: a turn ended", read: func(h LineHead, a *lineAttrs) LogLine {
		outcome := a.has("sequence")
		if outcome {
			a.seq("sequence")
		}
		return TurnEnded{LineHead: h, Claim: a.claim("claim"), Generation: a.generation("generation"), Outcome: outcome}
	}},
	{msg: "supervise: launched", read: func(h LineHead, a *lineAttrs) LogLine {
		return Launched{LineHead: h, Claim: a.claim("claim"), Generation: a.generation("generation"), Resumed: a.flag("resumed"),
			Incarnation: a.incarnation("incarnation")}
	}},
	{msg: "supervise: suspended", read: func(h LineHead, a *lineAttrs) LogLine {
		return Suspended{LineHead: h, Claim: a.claim("claim"), By: a.str("by"), Reason: a.str("reason")}
	}},
	{msg: "supervise: claim failed", read: func(h LineHead, a *lineAttrs) LogLine {
		failed := ClaimFailed{LineHead: h, Claim: a.claim("claim"), Cause: CauseUnrecorded}
		if a.has("cause") {
			failed.Cause = a.str("cause")
		}
		failed.Why = a.str("why")
		return failed
	}},
	{msg: "supervise: process died", read: func(h LineHead, a *lineAttrs) LogLine {
		cause := a.optionalStr("observed")
		if detail := a.optionalStr("detail"); cause != "" && detail != "" {
			cause += ": " + detail
		}
		return ProcessEnded{LineHead: h, Claim: a.claim("claim"), By: ProcessDied, DeathCause: cause}
	}},
	{msg: "supervise: the process was displaced through no fault of its own, its pod replaced by the daemon or it another runtime's process this daemon takes over; relaunching it uncharged",
		read: func(h LineHead, a *lineAttrs) LogLine {
			return ProcessEnded{LineHead: h, Claim: a.claim("claim"), By: ProcessDisplaced}
		}},
	{msg: "supervise: the relaunch ended work the agent had running", read: func(h LineHead, a *lineAttrs) LogLine {
		return ProcessEnded{LineHead: h, Claim: a.claim("claim"), By: ProcessLetGo}
	}},
	{msg: "supervise: launch failed", read: func(h LineHead, a *lineAttrs) LogLine {
		return StartFailure{LineHead: h, Claim: a.claim("claim"), Error: a.str("error")}
	}},
	{msg: "workflow: the role whose process the memory guard ended is told why", read: func(h LineHead, a *lineAttrs) LogLine {
		return GuardKill{LineHead: h, Issue: a.str("issue"), Claim: a.claim("role"), PID: a.count("pid"), Cause: a.optionalStr("cause")}
	}},
	{msg: "workflow: production check closed", read: func(h LineHead, a *lineAttrs) LogLine {
		return CheckClosed{LineHead: h, Issue: a.str("issue"), MergeCommit: a.optionalStr("mergeCommit")}
	}},
	{msg: "legion daemon started", read: func(h LineHead, a *lineAttrs) LogLine {
		return DaemonStarted{LineHead: h, Project: a.str("project"), AdmissionCap: a.count("admissionCap")}
	}},
	{msg: "daemon: the deployment leak check is ", prefix: true, read: readProcessStart},
	{msg: "daemon: stale-plugin relaunches install", read: readProcessStart},
	{msg: "daemon: opening the store; a connection error that the next attempt can clear is tried again", read: readProcessStart},
	{msg: "legion workflow boot stage", read: func(h LineHead, a *lineAttrs) LogLine {
		return BootStage{LineHead: h, Stage: a.str("stage")}
	}},
	{msg: "legion daemon stopping", read: readProcessStop},
	{msg: "legion daemon stopped", read: readProcessStop},
	{msg: "workflow: a pull request left the merge queue where its issue does not merge at that head; nothing is read", read: func(h LineHead, a *lineAttrs) LogLine {
		return QueueLeftNothingRead{LineHead: h, Issue: a.str("issue"), PullRequest: a.count("pullRequest"), HeadSHA: a.str("head"), Why: a.str("why")}
	}},
	{msg: "workflow: a pull request in merging left the merge queue; the daemon reads it from GitHub once", read: func(h LineHead, a *lineAttrs) LogLine {
		return QueueLeftReadOnce{LineHead: h, Issue: a.str("issue"), PullRequest: a.count("pullRequest"), HeadSHA: a.str("head")}
	}},
	{msg: "workflow: merge forward asked", read: func(h LineHead, a *lineAttrs) LogLine {
		return MergeForwardAsked{LineHead: h, Issue: a.str("issue"), Phase: Phase(a.str("phase"))}
	}},
	{msg: "workflow: the merge forward landed", read: func(h LineHead, a *lineAttrs) LogLine {
		return MergeForwardLanded{LineHead: h, Issue: a.str("issue")}
	}},
	{msg: "workflow: a merged issue's close waits for the issues beneath it", read: func(h LineHead, a *lineAttrs) LogLine {
		return MergedCloseWaits{LineHead: h, Issue: a.str("issue"), Tree: a.str("tree"), PullRequest: a.count("pullRequest"),
			WaitingFor: strings.Split(a.str("waitingFor"), ", ")}
	}},
	{msg: "workflow: GitHub's merge state of a pull request was read", read: func(h LineHead, a *lineAttrs) LogLine {
		return MergeStateRead{LineHead: h, Issue: a.str("issue"), Repo: a.str("repo"), PullRequest: a.count("pullRequest"), HeadSHA: a.str("head"),
			RecordedHead: a.str("recordedHead"), Base: a.str("base"), BaseSHA: a.str("baseSha"), Mergeable: a.str("mergeable"),
			MergeState: a.str("mergeState"), ReadAt: a.at("readAt")}
	}},
	{msg: "workflow: the conflict rule was evaluated", read: readConflictRule},
	{msg: "workflow: the conflict state at a phase entry", read: func(h LineHead, a *lineAttrs) LogLine {
		return PhaseEntryConflict{LineHead: h, ConflictSubject: readConflictSubject(a, false)}
	}},
	{msg: "admission: a delivery rank decision was taken", read: func(h LineHead, a *lineAttrs) LogLine {
		taken := RankTaken{LineHead: h, Project: a.str("project"), TakenAt: a.at("takenAt")}
		a.read("decision", "a delivery rank decision", &taken.Decision)
		return taken
	}},
	{msg: "admission: the delivery rank is unread", read: func(h LineHead, a *lineAttrs) LogLine {
		return RankUnread{LineHead: h, Project: a.str("project"), At: a.at("at"), Reason: a.str("reason"), Written: a.flag("written")}
	}},
	{msg: "admission: the delivery rank state at the daemon's start", read: readRankAtStart},
	{msg: "admission reconcile: holding roots for the Dispatch consumer to reach a stream position", read: func(h LineHead, a *lineAttrs) LogLine {
		return ReconcileHolding{LineHead: h, Count: a.count("count"), Target: a.seq("target"), AckFloor: a.seq("ack_floor")}
	}},
	{msg: "admission: the Dispatch consumer has caught up; releasing held roots", read: func(h LineHead, a *lineAttrs) LogLine {
		return ConsumerCaughtUp{LineHead: h, Count: a.count("count"), AckFloor: a.seq("ack_floor"), Idle: a.flag("idle"), Admitted: a.count("admitted")}
	}},
	{msg: "pause: the project is paused", read: func(h LineHead, a *lineAttrs) LogLine {
		return PauseBegan{LineHead: h, Pause: a.seq("pause"), Reason: a.str("reason")}
	}},
	{msg: "pause: the project is resumed", read: func(h LineHead, a *lineAttrs) LogLine {
		return PauseEnded{LineHead: h, Pause: a.seq("pause")}
	}},
	{msg: "workflow: a queued root joined a live tree", read: func(h LineHead, a *lineAttrs) LogLine {
		return RootJoined{LineHead: h, Issue: a.str("issue"), Tree: a.str("tree"), Generation: a.generation("generation")}
	}},
	{msg: "supervise: started a role's process in its issue pod", read: func(h LineHead, a *lineAttrs) LogLine {
		return PodStarted{LineHead: h, Claim: a.claim("claim"), Generation: a.generation("generation"), Pod: a.str("pod")}
	}},
	{msg: "outbox: released the idle pod of an issue; its roles resume in the same sessions at the next wake", read: readPodReleased},
	{msg: "outbox: released the pod of an issue no role can use; the release suspended no role, so no session is waiting for a wake", read: readPodReleased},
	{msg: "outbox: released the idle pod of an issue, whose workspace held no unpushed commit on a working copy or a bookmark and no working-copy change; its roles resume in the same sessions at the next wake",
		read: readPodReleased},
	{msg: "outbox: released the pod of an issue no role can use; the release suspended no role, and a role that a pause or an earlier release stopped comes back at its own next wake, in a new pod",
		read: readPodReleased},
	{msg: "sandbox runtime: the pod of a finished update round is replaced", read: readRuntimePodReplaced},
	{msg: "supervise: the pod this issue's claims record is not there, and no update round is open over it; nothing is decided of this issue",
		read: func(h LineHead, a *lineAttrs) LogLine {
			return PodGone{LineHead: h, Issue: a.str("issue"), Pod: a.str("pod")}
		}},
	{msg: "supervise: every worker of this update round has answered; the pod is replaced and the round is over", read: readRoundPodGone},
	{msg: "supervise: the pod of this update round is replaced and the round is over", read: readRoundPodGone},
	{msg: "supervise: the pod this issue's update round was opened over is gone, and the pod in its place has drifted from nothing; the round is over", read: readRoundPodGone},
	{msg: "supervise: the pod this issue's update round was opened over is gone; the round is over", read: readRoundPodGone},
	{msg: "supervise: no claim of this issue records a pod, and the issue's Sandbox no longer holds the pod its update round was opened over", read: readRoundPodGone},
	{msg: "supervise: the pod of an open update round is gone; the roles that had not answered lost what they had not pushed", read: readRoundPodGone},
	{msg: "supervise: the pod of an open update round is gone; its disk is a kept volume, so what the roles that had not answered did not push is still on it", read: readRoundPodGone},
	{msg: "supervise: the pod of this issue's update round is not there, and every claim of the round had answered; nothing was lost and the round is over", read: readRoundPodGone},
}

// traceLogKinds is each kind of daemon log line only the trace's own read of the raw log reads
// (parseTraceLogLine). The collector keeps none of them: ParseLogLine reads each as nil, Routes
// holds none and no captured file does, so a collection's log.jsonl holds none, and what it keeps,
// discovers and refreshes is as it was. A raw directory written otherwise can hold one.
var traceLogKinds = []logKind{
	// Engine.AdoptMember: v20.42.5 workflow/adopt.go:341-342, the same call at v22.14.1 and v22.16.2.
	{msg: "workflow: a closed tree's member joined a live tree", read: func(h LineHead, a *lineAttrs) LogLine {
		return RootJoined{LineHead: h, Issue: a.str("issue"), Tree: a.str("tree"), Generation: a.generation("generation")}
	}},
}

// readPassMovedSlots reads an `admission: a pass moved slots` line. The daemon's JSON handler
// writes an empty list as null, so a null list is none; a slot or a candidate that names no issue
// is refused.
func readPassMovedSlots(h LineHead, a *lineAttrs) LogLine {
	moved := PassMovedSlots{LineHead: h, Slots: a.count("slots"), Cap: a.count("cap")}
	a.list("given", "a list of slots given out", &moved.Given)
	a.list("taken", "a list of slots taken back", &moved.Taken)
	a.list("passed", "a list of candidates passed over", &moved.Passed)
	if a.err == nil && (slices.ContainsFunc(moved.Given, func(g PassGiven) bool { return g.Issue == "" }) ||
		slices.ContainsFunc(moved.Taken, func(t PassTaken) bool { return t.Issue == "" }) ||
		slices.ContainsFunc(moved.Passed, func(p PassPassed) bool { return p.Issue == "" })) {
		a.err = errors.New("names a slot or a candidate without its issue")
	}
	return moved
}

func readQueuedDecision(h LineHead, a *lineAttrs) LogLine {
	return QueuedDecision{LineHead: h, Issue: a.str("issue"), Root: a.str("root"),
		Ask: a.str("ask"), Decision: a.str("decision"), Ref: a.str("ref"), Actor: a.str("actor")}
}

// readGateRegistered reads a `workflow: design gate registered` line in any of the shapes its
// releases wrote (ParseLogLine).
func readGateRegistered(h LineHead, a *lineAttrs) LogLine {
	stepped := a.has("step") || a.has("gated_steps")
	registered := GateRegistered{LineHead: h, Issue: a.str("issue"), Artifact: a.str("artifact"), Step: DesignStepSpec}
	if stepped {
		registered.Step = a.str("step")
	}
	registered.Version, registered.Open = a.count("version"), a.flag("open")
	if stepped || a.has("changes_requested") {
		registered.ChangesRequested = a.flag("changes_requested")
	}
	if stepped {
		registered.GatedSteps = a.strs("gated_steps")
	}
	return registered
}

// readProcessStart reads one of the lines a daemon process starts with, which carries nothing the
// reader takes but its head.
func readProcessStart(h LineHead, _ *lineAttrs) LogLine { return ProcessStart{LineHead: h} }

// readProcessStop reads one of the lines a daemon process stops with.
func readProcessStop(h LineHead, a *lineAttrs) LogLine {
	return ProcessStop{LineHead: h, Project: a.str("project")}
}

// readPodReleased reads a line of the outbox's teardown of an issue's pod, in any of the wordings
// its releases wrote (PodReleased).
func readPodReleased(h LineHead, a *lineAttrs) LogLine {
	return PodReleased{LineHead: h, Issue: a.str("issue"), Tree: a.str("tree"), Generation: a.generation("generation")}
}

// readRuntimePodReplaced reads the runtime's replacement of the pod of a finished update round,
// whose pod is the UID it ended. The replacement of a claim's pod names the issue through its
// claim, and that of an issue's pod that no claim records a process in, which legion-v22.21.1
// first writes, names it as issue.
func readRuntimePodReplaced(h LineHead, a *lineAttrs) LogLine {
	var issue string
	if a.has("claim") {
		issue = a.claim("claim").Issue
	} else {
		issue = a.str("issue")
	}
	return PodGone{LineHead: h, Issue: issue, Pod: a.str("pod")}
}

// readRoundPodGone reads the round's own UID, even when pod or sandboxPod names its replacement.
func readRoundPodGone(h LineHead, a *lineAttrs) LogLine {
	issue, round := a.str("issue"), a.str("round")
	uid, podRound := strings.CutPrefix(round, "pod:")
	if a.err == nil && (!podRound || uid == "") {
		a.err = fmt.Errorf("has round %q, where a pod:<UID> round is read", round)
	}
	return PodGone{LineHead: h, Issue: issue, Pod: uid}
}

// readConflictRule reads a `workflow: the conflict rule was evaluated` line (ConflictRuleEvaluated).
// A merge-state read's line names the answer it read and the green contexts it computed, and a
// phase entry's line names neither; a line of another site is refused.
func readConflictRule(h LineHead, a *lineAttrs) LogLine {
	rule := ConflictRuleEvaluated{LineHead: h, Site: a.str("site")}
	rule.ConflictSubject = readConflictSubject(a, true)
	switch rule.Site {
	case conflictSiteMergeStateRead:
		rule.Read = new(MergeStateAnswer)
		a.read("read", "a merge-state answer", rule.Read)
	case conflictSitePhaseEntry:
	default:
		if a.err == nil {
			a.err = fmt.Errorf("has site %q, where %s or %s is read", rule.Site, conflictSiteMergeStateRead, conflictSitePhaseEntry)
		}
	}
	rule.Rules = optionalObject[window.ConflictRules](a, "rules", "the base's rules")
	rule.HeadChecks = a.str("headChecks")
	a.read("checkRuns", "a list of check runs", &rule.CheckRuns)
	a.read("statuses", "a list of commit statuses", &rule.Statuses)
	if rule.Site == conflictSiteMergeStateRead {
		rule.Green = a.strs("green")
	}
	if a.has("reviewer") {
		var row struct {
			HandoffRecord string `json:"handoffRecord"`
			HandoffCommit string `json:"handoffCommit"`
			Decision      *struct {
				State string `json:"state"`
			} `json:"decision"`
		}
		a.read("reviewer", "the reviewer's phase row", &row)
		rule.Reviewer = &window.ConflictReviewer{HandoffRecord: row.HandoffRecord, HandoffCommit: row.HandoffCommit}
		if row.Decision != nil {
			rule.Reviewer.Decision = row.Decision.State
		}
	}
	return rule
}

// readConflictSubject reads what both conflict lines name of an issue and its pull request
// (ConflictSubject). A rule line names the pull request always, and a phase entry's line only where
// the entered task has one, so there its keys are read where `repo` is.
func readConflictSubject(a *lineAttrs, rule bool) ConflictSubject {
	subject := ConflictSubject{Issue: a.str("issue"), Generation: a.generation("generation"), Task: a.optionalStr("task"),
		Phase: Phase(a.str("phase")), HeldFrom: Phase(a.optionalStr("heldFrom")), HeldForChildren: a.flag("heldForChildren")}
	if rule || a.has("repo") {
		subject.PullRequest = &ConflictPullRequest{Repo: a.str("repo"), Number: a.count("pullRequest"), State: a.str("state"),
			Head: a.str("head"), Base: a.optionalStr("base"), ConflictingHead: a.optionalStr("conflictingHead"),
			ConflictRead: optionalObject[window.ConflictFirstRead](a, "conflictRead", "a conflicting read"),
			MergeForward: optionalObject[window.ConflictAsk](a, "mergeForward", "a merge forward"), StateReadAt: a.optionalAt("stateReadAt")}
	}
	subject.Line = a.strs("line")
	subject.Place = optionalObject[window.ConflictPlace](a, "place", "a place on the task's line")
	subject.TreeLingers = a.flag("treeLingers")
	return subject
}

// readRankAtStart reads an `admission: the delivery rank state at the daemon's start` line
// (RankAtStart) by the state it names: `decision` names the stored decision, `unread` the stored
// unread state, whose reason it takes, and `none` neither. A line of another state is refused.
func readRankAtStart(h LineHead, a *lineAttrs) LogLine {
	start := RankAtStart{LineHead: h, Project: a.str("project"), At: a.at("at")}
	switch state := a.str("state"); state {
	case "decision":
		start.Decision = new(window.RankDecision)
		a.read("decision", "a delivery rank decision", start.Decision)
	case "unread":
		var unread struct {
			Reason string `json:"reason"`
		}
		a.read("unread", "an unread rank state", &unread)
		if a.err == nil && unread.Reason == "" {
			a.err = errors.New("names an unread rank state with no reason")
		}
		start.Unread = unread.Reason
	case "none":
	default:
		if a.err == nil {
			a.err = fmt.Errorf("has state %q, where decision, unread or none is read", state)
		}
	}
	return start
}

// logKindOf is the kind of the lines of msg, nil for a msg the reader does not keep.
func logKindOf(msg string) *logKind {
	for i := range logKinds {
		if kind := &logKinds[i]; msg == kind.msg || (kind.prefix && strings.HasPrefix(msg, kind.msg)) {
			return kind
		}
	}
	return nil
}

// lineAttrs is the attributes of one log line, read by name and JSON type. The first attribute
// that is missing, null or of another type is kept in err and every read after it answers a zero
// value, so a reader reads its type's attributes in one expression and the line is refused once.
type lineAttrs struct {
	raw map[string]json.RawMessage
	err error
}

// has says whether the line carries the attribute name at all.
func (a *lineAttrs) has(name string) bool {
	_, ok := a.raw[name]
	return ok
}

// read decodes the attribute name into into, which what names for a refusal.
func (a *lineAttrs) read(name, what string, into any) {
	if a.err != nil {
		return
	}
	raw, ok := a.raw[name]
	switch {
	case !ok:
		a.err = fmt.Errorf("has no %s", name)
	case isNull(raw):
		a.err = fmt.Errorf("has a null %s, where %s is read", name, what)
	default:
		if err := json.Unmarshal(raw, into); err != nil {
			a.err = fmt.Errorf("has %s %s, where %s is read", name, raw, what)
		}
	}
}

func (a *lineAttrs) str(name string) (value string) {
	a.read(name, "a string", &value)
	return value
}

// optionalStr is the string attribute name, "" where the line carries none.
func (a *lineAttrs) optionalStr(name string) string {
	if !a.has(name) {
		return ""
	}
	return a.str(name)
}

// optionalAt is the time attribute name, the zero time where the line carries none.
func (a *lineAttrs) optionalAt(name string) time.Time {
	if !a.has(name) {
		return time.Time{}
	}
	return a.at(name)
}

// optionalObject is the object attribute name decoded by its own keys, nil where the line carries
// none; what names it for a refusal.
func optionalObject[T any](a *lineAttrs, name, what string) *T {
	if !a.has(name) {
		return nil
	}
	value := new(T)
	a.read(name, what, value)
	return value
}

func (a *lineAttrs) strs(name string) (value []string) {
	a.read(name, "a list of strings", &value)
	return value
}

// list decodes the list attribute name into into, which what names for a refusal. The daemon's
// JSON handler writes an empty list it holds as nil as null, so a null reads as no element; the
// attribute itself must be there.
func (a *lineAttrs) list(name, what string, into any) {
	if a.err != nil {
		return
	}
	if raw, ok := a.raw[name]; ok && isNull(raw) {
		return
	}
	a.read(name, what, into)
}

func (a *lineAttrs) count(name string) (value int) {
	a.read(name, "a whole number", &value)
	return value
}

func (a *lineAttrs) seq(name string) (value int64) {
	a.read(name, "a whole number", &value)
	return value
}

func (a *lineAttrs) generation(name string) (value uint64) {
	a.read(name, "a whole number not below zero", &value)
	return value
}

func (a *lineAttrs) flag(name string) (value bool) {
	a.read(name, "true or false", &value)
	return value
}

// at is the attribute name as a time, written as RFC 3339 with or without a fraction of a second.
func (a *lineAttrs) at(name string) time.Time {
	text := a.str(name)
	if a.err != nil {
		return time.Time{}
	}
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		a.err = fmt.Errorf("has %s %q, where an RFC 3339 time is read", name, text)
	}
	return at
}

// claim is the claim token in the attribute name, with the issue and role it names (ClaimRef).
func (a *lineAttrs) claim(name string) ClaimRef {
	token := a.str(name)
	if a.err != nil {
		return ClaimRef{}
	}
	ref, err := claimRefOf(token)
	if err != nil {
		a.err = fmt.Errorf("has %s %q: %w", name, token, err)
	}
	return ref
}

// incarnation is the incarnation of a launched process in the attribute name: a sandbox
// process's `<pod UID>/<generation>` or a tmux pane's `<pid>:<start ticks>` (Launched). One of
// neither shape is refused.
func (a *lineAttrs) incarnation(name string) string {
	text := a.str(name)
	if a.err == nil && !sandboxIncarnation.MatchString(text) && !paneIncarnation.MatchString(text) {
		a.err = fmt.Errorf("has %s %q, where a pod's `<pod UID>/<generation>` or a pane's `<pid>:<start ticks>` is read", name, text)
	}
	return text
}

// isNull says whether raw is JSON's null.
func isNull(raw json.RawMessage) bool { return bytes.Equal(bytes.TrimSpace(raw), []byte("null")) }

// The shapes of a claim token, as the daemon writes them: a role claim's
// `legion-<project>-<issue project, lower-cased>-<number>-<role>`, whose role may hold a "-" of
// its own; the controller's `legion-<project>-controller`; a role's name; a project as a token
// spells it; and an issue key as Dispatch writes one. And the two shapes of a launched process's
// incarnation (Launched), a sandbox process's, whose first part is its pod's UID, and a tmux
// pane's.
var (
	roleToken          = regexp.MustCompile(`^legion-[a-z0-9]+-([a-z][a-z0-9]*-[0-9]+)-(.+)$`)
	roleName           = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	projectToken       = regexp.MustCompile(`^[a-z0-9]+$`)
	issueKey           = regexp.MustCompile(`^[A-Z][A-Z0-9]*-[0-9]+$`)
	sandboxIncarnation = regexp.MustCompile(`^([0-9a-f-]+)/[0-9]+$`)
	paneIncarnation    = regexp.MustCompile(`^[0-9]+:[0-9]+$`)
)

// claimRefOf reads the issue and role a claim token names: the role it ends in and the issue
// between the project's part and the role, upper-cased as Dispatch writes a key; or the
// controller's role and no issue for the controller's token. A token of neither shape is refused,
// and so is a role claim's whose role is the controller's or the sub-owner's, which hold no issue.
func claimRefOf(token string) (ClaimRef, error) {
	if match := roleToken.FindStringSubmatch(token); match != nil {
		role := match[2]
		if role == string(RoleController) || role == "sub-owner" || !roleName.MatchString(role) {
			return ClaimRef{}, errors.New("it names no role of a claim of an issue")
		}
		key := strings.ToUpper(match[1])
		if !issueKey.MatchString(key) {
			return ClaimRef{}, errors.New("it names no issue key between its project and its role")
		}
		return ClaimRef{Token: token, Issue: key, Role: Role(role)}, nil
	}
	project, prefixed := strings.CutPrefix(token, "legion-")
	project, suffixed := strings.CutSuffix(project, "-"+string(RoleController))
	if prefixed && suffixed && projectToken.MatchString(project) {
		return ClaimRef{Token: token, Role: RoleController}, nil
	}
	return ClaimRef{}, errors.New("it names no role of a claim")
}
