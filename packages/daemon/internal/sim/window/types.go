package window

import (
	"fmt"
	"slices"
	"strconv"
	"time"
)

// Format is the version of the window file format this package reads and writes: format 3 holds
// each entry's tree as the entry named it and each tree the daemon's lines moved it into after
// (Entry.Trees), where format 2 held the last tree alone in place of the first; format 2 held
// each path set as the differences between neighbouring indices (deltaSet), where format 1 held
// every index whole.
// Read refuses any file whose format field differs from Format, so a file of an earlier format
// is built again rather than read.
const Format = 3

// Duration is a time.Duration written in JSON as Go's duration text (for example "24h0m0s").
type Duration time.Duration

// MarshalText writes d as time.Duration.String does.
func (d Duration) MarshalText() ([]byte, error) {
	return []byte(time.Duration(d).String()), nil
}

// UnmarshalText reads text as time.ParseDuration does.
func (d *Duration) UnmarshalText(text []byte) error {
	parsed, err := time.ParseDuration(string(text))
	if err != nil {
		return err
	}
	*d = Duration(parsed)
	return nil
}

// Span is the half-open time span [From, To).
type Span struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

// Holds reports whether at falls in [From, To).
func (s Span) Holds(at time.Time) bool {
	return !at.Before(s.From) && at.Before(s.To)
}

// Window is the complete input file of one recorded window of a Legion project.
type Window struct {
	Format           int                    `json:"format"`
	Project          string                 `json:"project"`
	From             time.Time              `json:"from"`
	To               time.Time              `json:"to"`
	Before           Duration               `json:"before,omitempty"`
	After            Duration               `json:"after,omitempty"`
	Parts            []Part                 `json:"parts"`
	Caps             []CapAt                `json:"caps"`
	P0Bounds         []BoundAt              `json:"p0Bounds,omitempty"`
	TickInterval     Duration               `json:"tickInterval"`
	GateSteps        []string               `json:"gateSteps,omitempty"`
	Boots            []Boot                 `json:"boots,omitempty"`
	DownSpans        []Span                 `json:"downSpans,omitempty"`
	Pauses           []PauseSpan            `json:"pauses,omitempty"`
	RankReads        []RankRead             `json:"rankReads,omitempty"`
	DefaultAssignee  string                 `json:"defaultAssignee,omitempty"`
	DefaultAssignees []AssigneeAt           `json:"defaultAssignees,omitempty"`
	Issues           map[string]*Issue      `json:"issues"`
	Repositories     map[string]*Repository `json:"repositories,omitempty"`
	// Paths holds every distinct repository file path once, and PathSets holds every distinct
	// sorted set of path indices once. Base commits and pull request heads reference a PathSet
	// by index (-1 where unread), so no path list is duplicated anywhere in the file.
	Paths            []string          `json:"paths,omitempty"`
	PathSets         [][]int           `json:"pathSets,omitempty"`
	Signals          SignalSeries      `json:"signals,omitempty"`
	Unreadable       []UnreadableInput `json:"unreadable,omitempty"`
	MissingAncestors []string          `json:"missingAncestors,omitempty"`
	// AgreedReadings is how many readings before the window's first part two or more candidate
	// builds of the release record decided by agreeing on the answer to the question asked there:
	// whether a slot stays in a phase, goes back at a merger's ready mark or goes back for a wait,
	// whether a move proves its run started, whether a line, or a turn open at the check's close,
	// is the production check's, whether a tree is live when a child is recorded under it or
	// re-enters, and whether readmit records the tree an orphan left, each issue, instant and
	// question once. Their whole rules need not agree. It is 0 where no such reading was made, and
	// in a window built before the field.
	AgreedReadings int `json:"agreedReadings,omitempty"`
	// StoppedSpanLines counts the instants of native lines inside the release record's stopped
	// spans before the window's first part that a reading asked a rule at, each instant once, by
	// who may have written the line (StoppedSpanLines). It is zero where no such instant was asked
	// at, and in a window built before the field.
	StoppedSpanLines StoppedSpanLines `json:"stoppedSpanLines,omitzero"`
	// RawFiles is the sha256 of every input the window was built from: each file of the raw
	// directory by its slash-separated path in it, and each input beside it by the name of the
	// flag that gave it (raw.RemovalReasonsInput).
	RawFiles map[string]string `json:"rawFiles,omitempty"`
	// Collector is the commit the collection that finished the raw directory ran from, and
	// Collectors every commit that wrote part of it, in order, where a resume by another
	// collector carried it on; a directory one collector wrote whole names that one in Collector
	// alone, and a window file written before Collectors was recorded holds none.
	Collector  string   `json:"collector,omitempty"`
	Collectors []string `json:"collectors,omitempty"`
	// Validation holds ground-truth data (such as GraphQL removal reasons) read only by
	// validation/forecast reporting, never by a simulation run.
	Validation *Validation `json:"validation,omitempty"`
	// Expect holds the values a hand-written fixture window's author worked out by hand, which
	// `legion-sim expect` reads and no simulation run does; a collected window holds none.
	Expect *Expect `json:"expect,omitempty"`
}

// End returns where the window's inputs end: To plus After.
func (w Window) End() time.Time {
	return w.To.Add(time.Duration(w.After))
}

// ForRun returns a shallow copy of w with the sections no simulation run may read cleared: its
// validation data and its hand-worked values.
func (w Window) ForRun() Window {
	w.Validation = nil
	w.Expect = nil
	return w
}

// Part is one stretch of a window under one daemon release and admission rule.
type Part struct {
	From    time.Time `json:"from"`
	To      time.Time `json:"to"`
	Release string    `json:"release"`
	Commit  string    `json:"commit"`
	Rule    string    `json:"rule"`
}

// CapAt is the admission cap in force from At on.
type CapAt struct {
	At  time.Time `json:"at"`
	Cap int       `json:"cap"`
}

// BoundAt is the P0 slot bound in force from At on.
type BoundAt struct {
	At    time.Time `json:"at"`
	Bound int       `json:"bound"`
}

// AssigneeAt is the project's default assignee in Dispatch from At on.
type AssigneeAt struct {
	At       time.Time `json:"at"`
	Assignee string    `json:"assignee"`
}

// StoppedSpanLines counts instants of native lines inside the release record's stopped spans, each
// once. Unread is each instant where the window keeps an unreadable input that rests on a reading
// left unread there: a slot rule's input; a run start's workflow-start input, for every unproved
// visit that start rests on; a turn's turn-end input; or the contrary-activity input of a
// root's done exit, whose detail names the line and why whether it is the check's cannot be read.
// Otherwise an instant where some reading answered its question, even one the reader later
// discarded, counts by the daemon processes that may have written its line: one that was shutting
// down (Old), one that was starting (New), one with neither boundary at the line (Running), or
// several whose builds agreed (Several). An instant that neither answered nor left a kept input,
// and a line that asks no rule, count nowhere.
type StoppedSpanLines struct {
	Old     int `json:"old,omitempty"`
	New     int `json:"new,omitempty"`
	Running int `json:"running,omitempty"`
	Several int `json:"several,omitempty"`
	Unread  int `json:"unread,omitempty"`
}

// Boot is one daemon process lifetime observed in the log.
type Boot struct {
	At       time.Time `json:"at"`
	Started  time.Time `json:"started,omitzero"`
	Stopped  time.Time `json:"stopped,omitzero"`
	Holding  time.Time `json:"holding,omitzero"`
	CaughtUp time.Time `json:"caughtUp,omitzero"`
}

// PauseSpan is one project pause observed in the log.
type PauseSpan struct {
	Pause  int64     `json:"pause"`
	Reason string    `json:"reason,omitempty"`
	From   time.Time `json:"from"`
	To     time.Time `json:"to,omitzero"`
}

// PriorityAt is a Dispatch priority ("P0".."P3", or "" for none) from At on.
type PriorityAt struct {
	At       time.Time `json:"at"`
	Priority string    `json:"priority"`
}

// ResolvedAt is the priority Dispatch resolves for an issue from At on, and where that value
// comes from: Recorded where the issue's own Dispatch events carry it, and otherwise the reader's
// walk of the issue's ancestors (R10). One stretch of a course is of one source, so a value
// Dispatch begins to record opens a stretch of its own.
type ResolvedAt struct {
	At       time.Time `json:"at"`
	Priority string    `json:"priority"`
	Recorded bool      `json:"recorded,omitempty"`
}

// RankAt is a Dispatch fractional rank key from At on.
type RankAt struct {
	At   time.Time `json:"at"`
	Rank string    `json:"rank"`
}

// StatusAt is a Dispatch issue status from At on.
type StatusAt struct {
	At     time.Time `json:"at"`
	Status string    `json:"status"`
}

// LabelsAt is an issue's Dispatch labels from At on.
type LabelsAt struct {
	At     time.Time `json:"at"`
	Labels []string  `json:"labels"`
}

// ParentLink is a Dispatch parent relationship with its lifetime [From, To).
// To is zero while the link stands at the end of the window's reach.
type ParentLink struct {
	Parent string    `json:"parent"`
	From   time.Time `json:"from"`
	To     time.Time `json:"to,omitzero"`
}

// ChildFiling is a child issue filed or moved under this issue at At.
type ChildFiling struct {
	Child string    `json:"child"`
	At    time.Time `json:"at"`
	Moved bool      `json:"moved,omitempty"`
}

// BlockLink is a Dispatch blocked_by dependency with its lifetime [From, To).
// To is zero while the link stands at the end of the window's reach.
type BlockLink struct {
	Blocker string    `json:"blocker"`
	From    time.Time `json:"from"`
	To      time.Time `json:"to,omitzero"`
}

// PredecessorLink is an explicit merge_after predecessor with its lifetime [From, To).
// No real Dispatch release records these yet; hand-written windows populate this field.
type PredecessorLink struct {
	Predecessor string    `json:"predecessor"`
	From        time.Time `json:"from"`
	To          time.Time `json:"to,omitzero"`
}

// GateEvent is one fact of an issue's design gate (registration, opening, closing, or verdict).
type GateEvent struct {
	At               time.Time `json:"at"`
	Kind             string    `json:"kind"`
	Artifact         string    `json:"artifact,omitempty"`
	Step             string    `json:"step,omitempty"`
	Version          int       `json:"version,omitempty"`
	Open             bool      `json:"open,omitempty"`
	ChangesRequested bool      `json:"changesRequested,omitempty"`
	Event            string    `json:"event,omitempty"`
	Seq              int64     `json:"seq,omitempty"`
}

// HoldSpan is one hold on an issue's phase, from Start to End (zero while still held).
type HoldSpan struct {
	Start   time.Time `json:"start"`
	End     time.Time `json:"end,omitzero"`
	EndedBy string    `json:"endedBy,omitempty"`
	From    string    `json:"from,omitempty"`
	Role    string    `json:"role,omitempty"`
	Reason  string    `json:"reason,omitempty"`
}

// Ask is one Dispatch ask on an issue, with who it waits on and when it was answered.
type Ask struct {
	ID         string    `json:"id"`
	Kind       string    `json:"kind,omitempty"`
	Artifact   string    `json:"artifact,omitempty"`
	AskedOf    string    `json:"askedOf,omitempty"`
	Opened     time.Time `json:"opened"`
	Answered   time.Time `json:"answered,omitzero"`
	State      string    `json:"state,omitempty"`
	AnsweredBy string    `json:"answeredBy,omitempty"`
}

// Issue holds an issue's Dispatch facts over time and its recorded daemon timeline.
type Issue struct {
	Key              string            `json:"key"`
	Project          string            `json:"project"`
	Repo             string            `json:"repo,omitempty"`
	Priority         []PriorityAt      `json:"priority,omitempty"`
	ResolvedPriority []ResolvedAt      `json:"resolvedPriority,omitempty"`
	Rank             []RankAt          `json:"rank,omitempty"`
	Status           []StatusAt        `json:"status,omitempty"`
	Labels           []LabelsAt        `json:"labels,omitempty"`
	Parents          []ParentLink      `json:"parents,omitempty"`
	Children         []ChildFiling     `json:"children,omitempty"`
	BlockedBy        []BlockLink       `json:"blockedBy,omitempty"`
	Predecessors     []PredecessorLink `json:"predecessors,omitempty"`
	Gates            []GateEvent       `json:"gates,omitempty"`
	Holds            []HoldSpan        `json:"holds,omitempty"`
	Asks             []Ask             `json:"asks,omitempty"`
	Timeline         IssueTimeline     `json:"timeline,omitempty"`
}

// IssueTimeline holds the daemon's recorded execution timeline of one issue.
type IssueTimeline struct {
	Entries         []Entry             `json:"entries,omitempty"`
	Slots           []SlotSpan          `json:"slots,omitempty"`
	Moves           []PhaseMove         `json:"moves,omitempty"`
	Segments        []WorkSegment       `json:"segments,omitempty"`
	Turns           []Turn              `json:"turns,omitempty"`
	Waits           []Wait              `json:"waits,omitempty"`
	Pods            []PodSpan           `json:"pods,omitempty"`
	Leaves          []Leave             `json:"leaves,omitempty"`
	Lingers         []Linger            `json:"lingers,omitempty"`
	Ready           []time.Time         `json:"ready,omitempty"`
	MergeForwards   []MergeForwardRound `json:"mergeForwards,omitempty"`
	MergeStateReads []MergeStateRead    `json:"mergeStateReads,omitempty"`
	QueueDrops      []QueueDrop         `json:"queueDrops,omitempty"`
	FreshRetries    []FreshRetry        `json:"freshRetries,omitempty"`
	Handovers       []RootHandover      `json:"handovers,omitempty"`
	RetroLines      []RunRetroLine      `json:"retroLines,omitempty"`
	TaskMoves       []TaskPhaseMove     `json:"taskMoves,omitempty"`
	// Workflow retains positive pre-start evidence and intervals whose start/lifecycle
	// history is unavailable. Neither state supplies executable work.
	Workflow        []WorkflowSpan   `json:"workflow,omitempty"`
	QueuedDecisions []QueuedDecision `json:"queuedDecisions,omitempty"`
}

// Entry is one entry (or reopen) of an issue into the workflow at admitted: Tree is the tree root
// the entry named, and Trees each tree the daemon's lines moved the issue into while the entry
// stood, in time order, such as the tree a queued root joins or the tree of its own a handed-over
// child becomes the root of. The tree the entry stands in at a moment is TreeAt's.
type Entry struct {
	At    time.Time `json:"at"`
	Tree  string    `json:"tree"`
	Trees []TreeAt  `json:"trees,omitempty"`
	// Generation is the entry's initial run number. Zero with
	// GenerationState unanchored/error is no number, not a real generation.
	Generation uint64 `json:"generation"`
	Reopen     bool   `json:"reopen,omitempty"`
	// Source and EventSeq identify a reconstructed entry: "dispatch" with the event's
	// sequence, "promotion" for a stranded member its root's native promotion re-entered,
	// or "native-next-change" for the committed native next-change opening. NativeLines
	// counts issue-subject generation lines confirming it; no tree-only line counts.
	Source          string `json:"source,omitempty"`
	EventSeq        int64  `json:"eventSeq,omitempty"`
	NativeLines     uint64 `json:"nativeLines,omitempty"`
	GenerationState string `json:"generationState,omitempty"`
}

// TreeAt is a tree an entry stands in from At on.
type TreeAt struct {
	At   time.Time `json:"at"`
	Tree string    `json:"tree"`
	// Adoption changes the member's generation without another workflow entry.
	Generation      uint64 `json:"generation,omitempty"`
	NativeLines     uint64 `json:"nativeLines,omitempty"`
	GenerationState string `json:"generationState,omitempty"`
}

// TreeAt is the tree the entry stands in at at: the last tree the daemon's lines moved it into at
// or before at, and the tree the entry named where none, before the entry's own moment among
// them. It is the one reading of an entry's tree over time, so a handover in the middle of an
// entry moves none of the work before it into the tree it hands the issue to.
func (e Entry) TreeAt(at time.Time) string {
	tree := e.Tree
	for _, moved := range e.Trees {
		if moved.At.After(at) {
			break
		}
		tree = moved.Tree
	}
	return tree
}

// GenerationAt is the issue's run number at at, including a native membership
// transition that made no new workflow entry. Zero remains explicitly unknown
// or erroneous in the corresponding entry's or tree move's GenerationState.
func (e Entry) GenerationAt(at time.Time) uint64 {
	generation := e.Generation
	for _, moved := range e.Trees {
		if moved.At.After(at) {
			break
		}
		if moved.Generation > 0 || moved.GenerationState != "" {
			generation = moved.Generation
		}
	}
	return generation
}

// PreviousEntry is the last entry before at, or nil where none precedes it.
// Entries follow the recorded generation order.
func PreviousEntry(entries []Entry, at time.Time) *Entry {
	var previous *Entry
	for place := range entries {
		if each := &entries[place]; each.At.Before(at) {
			previous = each
		}
	}
	return previous
}

// EntryAt is the last entry at or before at, or nil where none is at or before it.
// Entries follow the recorded generation order.
func EntryAt(entries []Entry, at time.Time) *Entry {
	for place := len(entries) - 1; place >= 0; place-- {
		if !entries[place].At.After(at) {
			return &entries[place]
		}
	}
	return nil
}

// OwnershipHandover identifies a possible legacy handover from membership alone.
// It establishes neither a native mark nor when promotion cleared that mark.
func OwnershipHandover(subject string, entries []Entry, entry *Entry, until time.Time) RootHandover {
	var handover RootHandover
	if previous := PreviousEntry(entries, entry.At); previous != nil && entry.Tree == subject {
		if from := previous.TreeAt(entry.At); from != "" && from != subject {
			handover = RootHandover{At: entry.At, From: from}
		}
	}
	tree := entry.Tree
	for _, moved := range entry.Trees {
		if moved.At.After(until) {
			break
		}
		if tree != subject && moved.Tree == subject {
			handover = RootHandover{At: moved.At, From: tree}
		}
		tree = moved.Tree
	}
	return handover
}

// HandoverCleared says whether native evidence proves promotion by until.
// A queued-root grant clears the mark in the tree that owned the issue at the
// grant, even if a later self-readmission began another generation.
func HandoverCleared(subject string, handover RootHandover, entries []Entry, slots []SlotSpan, until time.Time) bool {
	if !handover.RunningBy.IsZero() && !handover.RunningBy.After(until) {
		return true
	}
	for _, slot := range slots {
		if slot.Kind != "queued_root" || slot.Start.Before(handover.At) || slot.Start.After(until) {
			continue
		}
		tree := subject
		if entry := EntryAt(entries, slot.Start); entry != nil {
			tree = entry.TreeAt(slot.Start)
		}
		if tree == subject {
			return true
		}
	}
	return false
}

// RootHandover is a native readmission from another tree into the issue's own tree. It sets the
// HandedOverFrom mark at At; a root re-admitting itself keeps it, and only promotion clears it.
// RunningBy is the first later native own-tree phase move, which proves that promotion cleared
// the mark. It is an upper bound, not the promotion time. Zero means no such proof.
// A pre-window handover needs initial evidence: an earlier RunningBy bound or a native
// queued-root grant. Missing proof is unknown, not a root assumed to have waited since.
type RootHandover struct {
	At        time.Time `json:"at"`
	From      string    `json:"from"`
	RunningBy time.Time `json:"runningBy,omitzero"`
	// Source identifies how an orphan's former tree was resolved: "native-leave",
	// "native-line" or "stored-tree", a pre-reach orphan's included; "native-handover" names an
	// explicit hand-over line. Empty is a window built before the field.
	Source string `json:"source,omitempty"`
}

// WorkflowSpan describes a generation-fenced interval independently of work segments.
// Unknown history is not a negative startedness or liveness observation. To is zero
// while the interval remains open; Field identifies the missing native predicate.
type WorkflowSpan struct {
	From       time.Time `json:"from"`
	To         time.Time `json:"to,omitzero"`
	Generation uint64    `json:"generation"`
	State      string    `json:"state"`
	Field      string    `json:"field,omitempty"`
	// Phase is a physical phase established independently of startedness.
	Phase string `json:"phase,omitempty"`
}

const (
	WorkflowPreStart      = "pre-workflow"
	WorkflowUnknown       = "unknown"
	WorkflowAnchorUnknown = "unknown-run-anchor"
)

// WorkflowReentryField is the Field of an unknown span the reader adds where it could not decide
// a run's transitions or number before the reach: a re-entry after a leave it applied among them,
// so the leave settles nothing about that span.
const WorkflowReentryField = "run generation and transition history"

// QueuedDecision retains the identities of a native WaitsForSlot observation.
// The issue an answer is on need not be the root whose queued state it proves.
type QueuedDecision struct {
	At       time.Time `json:"at"`
	Issue    string    `json:"issue"`
	Root     string    `json:"root"`
	Ask      string    `json:"ask"`
	Decision string    `json:"decision"`
	Ref      string    `json:"ref"`
	Actor    string    `json:"actor"`
}

// SlotSpan is one admission slot held by an issue from Start to End (zero while still held).
type SlotSpan struct {
	Start    time.Time `json:"start"`
	End      time.Time `json:"end,omitzero"`
	Before   bool      `json:"before,omitempty"`
	Inferred bool      `json:"inferred,omitempty"`
	Kind     string    `json:"kind,omitempty"`
	Reason   string    `json:"reason,omitempty"`
	ForWait  bool      `json:"forWait,omitempty"`
	// Unknown says the reader cannot establish whether the issue held a slot from Start to End:
	// no slot rule it can read decides the slot it would infer there. The span is no held slot and
	// no missing one. Reason names the instant and why. End is where a rule the reader reads, or
	// every rule, gives the slot back, or the issue's next slot line, leave or move into done,
	// whichever comes first, zero where none comes; every reader of slot holdings withholds or
	// refuses what needs that time (UnplacedSlotInput). False in a window built before the field.
	Unknown bool `json:"unknown,omitempty"`
}

// UnplacedSlotInput is the input kind of a slot the reader cannot place: a slot line it cannot
// read in order, or a holding it cannot establish (SlotSpan.Unknown), which the measures withhold
// and a run refuses under where it needs that holding.
const UnplacedSlotInput = "unplaced-slot"

// PhaseMove is one recorded phase move of an issue, with its send-back cause where it moves back.
type PhaseMove struct {
	At            time.Time      `json:"at"`
	From          string         `json:"from"`
	To            string         `json:"to"`
	Task          string         `json:"task,omitempty"`
	RecordedFrom  string         `json:"recordedFrom,omitempty"`
	RecordedTo    string         `json:"recordedTo,omitempty"`
	Trigger       string         `json:"trigger"`
	Cause         string         `json:"cause,omitempty"`
	Drop          string         `json:"drop,omitempty"`
	ConflictEntry *ConflictEntry `json:"conflictEntry,omitempty"`
}

// WorkSegment is one phase visit's work segment, with its role and outcome.
type WorkSegment struct {
	Phase      string    `json:"phase"`
	Role       string    `json:"role,omitempty"`
	Start      time.Time `json:"start"`
	End        time.Time `json:"end,omitzero"`
	EndedBy    string    `json:"endedBy"`
	Outcome    string    `json:"outcome,omitempty"`
	Workerless bool      `json:"workerless,omitempty"`
}

// Turn is one worker turn of a role on an issue.
type Turn struct {
	Role string `json:"role"`
	// Generation is the claim's generation at the turn, which the turn's lines carry: the count
	// of the claim's launches (supervise's Claim.Generation), not the issue's run generation
	// (Entry.Generation). No reader compares the two: a turn is tied to a run by its times alone.
	Generation uint64    `json:"generation,omitempty"`
	Start      time.Time `json:"start"`
	End        time.Time `json:"end,omitzero"`
	EndedBy    string    `json:"endedBy"`
	// EndUnknown says the record cannot show where the turn ended: it stood open at a production
	// check's close where the reader cannot read whether that close retires it, under an unread
	// build or candidate builds that disagree on whether the check runs as the turn's role, so that
	// close may have retired it. End stays zero, and every reader of the turn's length or end
	// refuses or withholds what needs it, rather than running the turn to the window's end. False
	// in a window built before the field.
	EndUnknown bool `json:"endUnknown,omitempty"`
}

// Wait is one wait of an issue on blockers, open children, a person, or a hold.
type Wait struct {
	Kind     string    `json:"kind"`
	Start    time.Time `json:"start"`
	End      time.Time `json:"end,omitzero"`
	EndedBy  string    `json:"endedBy"`
	On       []string  `json:"on,omitempty"`
	Ask      string    `json:"ask,omitempty"`
	Artifact string    `json:"artifact,omitempty"`
	Version  int       `json:"version,omitempty"`
	SinceSeq int64     `json:"sinceSeq,omitempty"`
	From     string    `json:"from,omitempty"`
	Role     string    `json:"role,omitempty"`
	Reason   string    `json:"reason,omitempty"`
	Told     bool      `json:"told,omitempty"`
}

// The kinds of recorded wait (Wait.Kind). The simulator names the first four as admission
// holds; WaitPerson remains the raw protocol's explicit person wait, run as an awaiting_person
// piece, not as a hold inferred from every standing ask. WaitGate is read from the tree's gate.
const (
	WaitHeld     = "held"
	WaitGate     = "gate"
	WaitLink     = "link"
	WaitChildren = "children"
	WaitPerson   = "person"
)

// The words a run's scorecard counts a wait by (Wait.EndedBy, sim's EndedBy*): the blocker is
// done, its link is gone, the children closed, the gate closed, the issue left the workflow, its
// phase visit advanced, or the window's end cut a wait that never ended. The reader of a raw
// directory writes each of them but EndedByChildrenClosed and EndedByWindowEnd: it writes
// child_done or child_moved_out where the children closed, and open where the window's end cut
// the wait, which a run reads as those two (sim's timeline.go).
const (
	EndedByBlockerDone    = "blocker_done"
	EndedByLinkRemoved    = "link_removed"
	EndedByChildrenClosed = "children_closed"
	EndedByGateClosed     = "gate_closed"
	EndedByLeftWorkflow   = "left_workflow"
	EndedByMovedOn        = "moved_on"
	EndedByWindowEnd      = "window_end"
	EndedByChildDone      = "child_done"
	EndedByChildMovedOut  = "child_moved_out"
)

// PodSpan is one lifetime of an issue's pod: from the first launch of a role in it to the
// teardown of the pod (Released), to the first launch in another pod, which replaced it, or to
// the issue's leave, and open, a zero End, where the record shows none of them. Pod is the pod's
// UID, which a launch names, or its name where only the start line of a role's process named it.
type PodSpan struct {
	Pod      string    `json:"pod,omitempty"`
	Start    time.Time `json:"start"`
	End      time.Time `json:"end,omitzero"`
	Released bool      `json:"released,omitempty"`
}

// Leave is an issue leaving the workflow at Status. Source is "" for a native leave line inside
// the reach, "carried" for one the history carry holds from before it, and "dispatch" for a
// Dispatch exit the reader applied before the reach, with the Rule and EventSeq that applied it.
type Leave struct {
	At       time.Time `json:"at"`
	Status   string    `json:"status"`
	Source   string    `json:"source,omitempty"`
	Rule     string    `json:"rule,omitempty"`
	EventSeq int64     `json:"eventSeq,omitempty"`
}

// Linger is a tree's linger period after its work completes.
type Linger struct {
	At     time.Time `json:"at"`
	Until  time.Time `json:"until"`
	Closed time.Time `json:"closed,omitzero"`
}

// MergeForwardRound is one conflict round handled by merging the base forward without moving phase.
type MergeForwardRound struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end,omitzero"`
	Phase string    `json:"phase"`
}

// MergeStateRead is one read of a pull request's merge state: one the daemon's log holds, and,
// for a window whose log holds none, one the reader built at the end of a stretch of work in
// which the head could conflict with its base, which Built marks (R2).
type MergeStateRead struct {
	At          time.Time `json:"at"`
	ReadAt      time.Time `json:"readAt,omitzero"`
	Repo        string    `json:"repo"`
	PullRequest int       `json:"pullRequest"`
	// Task identifies the native task of a supplied conflict state; empty is the
	// native unnamed task, not permission to borrow another task's state.
	Task         string `json:"task,omitempty"`
	HeadSHA      string `json:"headSha"`
	RecordedHead string `json:"recordedHead,omitempty"`
	Base         string `json:"base,omitempty"`
	BaseSHA      string `json:"baseSha,omitempty"`
	Mergeable    string `json:"mergeable,omitempty"`
	MergeState   string `json:"mergeState,omitempty"`
	Built        bool   `json:"built,omitempty"`
	// Conflict retains independently matched native decision inputs for this read.
	// Nil is absent history, not a native unread rollup or unread base rules.
	Conflict *ConflictRead `json:"conflict,omitempty"`
}

// The answers GitHub gives a read of a pull request's merge state (MergeStateRead.Mergeable)
// that the reader writes for a read it built and a run reads: a head GitHub could merge, and one
// it could not.
const (
	MergeableMergeable   = "MERGEABLE"
	MergeableConflicting = "CONFLICTING"
)

// QueueDrop is a daemon log line of an issue's pull request leaving the merge queue.
type QueueDrop struct {
	At   time.Time `json:"at"`
	Line string    `json:"line"`
	Why  string    `json:"why,omitempty"`
}

// FreshRetry is an operator fresh-session retry of a phase's worker where no hold stood.
type FreshRetry struct {
	At    time.Time `json:"at"`
	Phase string    `json:"phase"`
	Role  string    `json:"role"`
}

// Repository holds all GitHub, merge-queue and git facts for one owner/repo.
//
// BaseBranch is the repository's default branch, as the recorded pull requests give it
// (base.repo.default_branch): the branch of its merge queue and of that queue's settings. It is
// "" where no pull request records one, and the window then lists the base branch among the
// inputs it lacks (Unreadable, kind base-branch); no merge names it.
type Repository struct {
	BaseBranch    string          `json:"baseBranch,omitempty"`
	BaseCommits   []BaseCommit    `json:"baseCommits,omitempty"`
	QueueSettings []QueueSettings `json:"queueSettings,omitempty"`
	// MostGroupsAtOnce is the evidence of the build limit that ran, one entry for each base
	// branch whose queue the window holds settings of.
	MostGroupsAtOnce []GroupsAtOnce `json:"mostGroupsAtOnce,omitempty"`
	MergeGroups      []MergeGroup   `json:"mergeGroups,omitempty"`
	PullRequests     []PullRequest  `json:"pullRequests,omitempty"`
	// HeadSHAs interns the commit SHAs referenced by PairVerdicts by index.
	HeadSHAs     []string      `json:"headShas,omitempty"`
	PairVerdicts []PairVerdict `json:"pairVerdicts,omitempty"`
}

// BaseCommit is one first-parent commit of one of the repository's base branches, the one Branch
// names: a commit that stands on several branches, as a stack branch repeats the history of the
// branch it was cut from, stands once for each. A commit that names no branch is one of every
// branch, as each commit of a window written by hand for its one base branch is (OnBranch).
// PathSet is an index into Window.PathSets (-1 where git did not read the commit).
type BaseCommit struct {
	SHA       string    `json:"sha"`
	At        time.Time `json:"at"`
	Committed time.Time `json:"committed,omitzero"`
	Branch    string    `json:"branch,omitempty"`
	PR        int       `json:"pr,omitempty"`
	Event     bool      `json:"event,omitempty"`
	PathSet   int       `json:"pathSet"`
}

// QueueParams is a merge queue rule's parameters as GitHub defines them.
type QueueParams struct {
	MergeMethod                  string `json:"mergeMethod"`
	MaxEntriesToBuild            int    `json:"maxEntriesToBuild"`
	MinEntriesToMerge            int    `json:"minEntriesToMerge"`
	MaxEntriesToMerge            int    `json:"maxEntriesToMerge"`
	MinEntriesToMergeWaitMinutes int    `json:"minEntriesToMergeWaitMinutes"`
	GroupingStrategy             string `json:"groupingStrategy"`
	CheckResponseTimeoutMinutes  int    `json:"checkResponseTimeoutMinutes"`
}

// QueueSettings is one base branch's merge queue settings from From on, with their source
// ("history" or "taken"). A repository holds the settings of each base branch its pull requests
// and its merge groups name, and a queue is the queue of one branch: the settings of another
// branch's queue are no settings of this one.
type QueueSettings struct {
	Branch         string       `json:"branch,omitempty"`
	From           time.Time    `json:"from,omitzero"`
	Params         *QueueParams `json:"params,omitempty"`
	Source         string       `json:"source"`
	ReadAt         time.Time    `json:"readAt,omitzero"`
	UnchangedSince time.Time    `json:"unchangedSince,omitzero"`
}

// GroupsAtOnce is the maximum number of merge groups of one base branch whose runs overlapped,
// as evidence beside taken settings.
type GroupsAtOnce struct {
	Branch string    `json:"branch,omitempty"`
	Count  int       `json:"count"`
	At     time.Time `json:"at,omitzero"`
}

// MergeGroup is one merge queue group built on a gh-readonly-queue/ branch.
type MergeGroup struct {
	PullRequest int        `json:"pullRequest"`
	Base        string     `json:"base"`
	BaseSHA     string     `json:"baseSha"`
	HeadBranch  string     `json:"headBranch"`
	Start       time.Time  `json:"start"`
	End         time.Time  `json:"end,omitzero"`
	Conclusion  string     `json:"conclusion,omitempty"`
	Runs        []CheckRun `json:"runs,omitempty"`
}

// PullRequest holds all recorded facts of one pull request in a repository.
// Issue is "" and OtherProject is true for queue entries that belong to another project.
type PullRequest struct {
	Number       int         `json:"number"`
	Issue        string      `json:"issue,omitempty"`
	OtherProject bool        `json:"otherProject,omitempty"`
	State        string      `json:"state,omitempty"`
	Author       string      `json:"author,omitempty"`
	Base         string      `json:"base,omitempty"`
	Created      time.Time   `json:"created,omitzero"`
	Closed       time.Time   `json:"closed,omitzero"`
	Merged       time.Time   `json:"merged,omitzero"`
	MergeCommit  string      `json:"mergeCommit,omitempty"`
	BaseChanges  []time.Time `json:"baseChanges,omitempty"`
	Heads        []PRHead    `json:"heads,omitempty"`
	Reviews      []Review    `json:"reviews,omitempty"`
	Checks       []CheckRun  `json:"checks,omitempty"`
	QueueStays   []QueueStay `json:"queueStays,omitempty"`
}

// PRHead is one head commit of a pull request over time.
// PathSet is an index into Window.PathSets (-1 where git did not read the head).
// Verdicts stores git's merge verdict against later base commits by BaseCommit index.
type PRHead struct {
	SHA       string        `json:"sha"`
	At        time.Time     `json:"at"`
	From      string        `json:"from,omitempty"`
	Tip       string        `json:"tip,omitempty"`
	MergeBase string        `json:"mergeBase,omitempty"`
	PathSet   int           `json:"pathSet"`
	Verdicts  []HeadVerdict `json:"verdicts,omitempty"`
}

// HeadVerdict is git's merge verdict of a head against BaseCommits[Base], a commit of the branch
// its pull request's chain was read on: of the pull request's own base branch wherever that branch
// holds the commit.
type HeadVerdict struct {
	Base      int  `json:"base"`
	Conflict  bool `json:"conflict,omitempty"`
	PathCount int  `json:"pathCount,omitempty"`
}

// PairVerdict is git's merge verdict between two pull requests' heads (Repository.HeadSHAs[Head1]
// and Repository.HeadSHAs[Head2]).
type PairVerdict struct {
	PR1       int  `json:"pr1"`
	Head1     int  `json:"head1"`
	PR2       int  `json:"pr2"`
	Head2     int  `json:"head2"`
	Conflict  bool `json:"conflict,omitempty"`
	PathCount int  `json:"pathCount,omitempty"`
}

// Review is one GitHub pull request review on a specific head commit: its id, when it was
// submitted, its reviewer, the head and its state, and when it was dismissed. A review dismissed
// later holds the state it was given in, approved or changes_requested, and the time of its
// dismissal, and stands as that state from its submission until then. A review GitHub calls
// dismissed whose dismissal the record holds no time of, as every window written before that time
// was kept, holds the state dismissed and no time, and is dismissed from its submission on.
type Review struct {
	ID        int64     `json:"id,omitempty"`
	At        time.Time `json:"at"`
	Actor     string    `json:"actor,omitempty"`
	Head      string    `json:"head"`
	State     string    `json:"state"`
	Dismissed time.Time `json:"dismissed,omitzero"`
}

// CheckRun is one GitHub Actions workflow run for a pull request or merge group.
type CheckRun struct {
	ID         int64     `json:"id,omitempty"`
	Name       string    `json:"name"`
	HeadSHA    string    `json:"headSha,omitempty"`
	Status     string    `json:"status,omitempty"`
	Conclusion string    `json:"conclusion,omitempty"`
	Attempt    int       `json:"attempt,omitempty"`
	Created    time.Time `json:"created,omitzero"`
	Started    time.Time `json:"started,omitzero"`
	Ended      time.Time `json:"ended,omitzero"`
}

// QueueStay is one stay of a pull request in a repository's merge queue.
// ExitCauseSource is ExitCauseGitHub when ExitCause came from GitHub's GraphQL removal reason
// (--removal-reasons), and ExitCauseClassifier when it came from the REST classifier.
type QueueStay struct {
	Entered         time.Time `json:"entered"`
	Exited          time.Time `json:"exited,omitzero"`
	EventID         int64     `json:"eventId,omitempty"`
	ExitCause       string    `json:"exitCause,omitempty"`
	ExitCauseSource string    `json:"exitCauseSource,omitempty"`
	GitHubReason    string    `json:"githubReason,omitempty"`
	Merged          bool      `json:"merged,omitempty"`
	MergeCommit     string    `json:"mergeCommit,omitempty"`
}

// The sources a stay's exit cause comes from (QueueStay.ExitCauseSource).
const (
	ExitCauseGitHub     = "github"
	ExitCauseClassifier = "classifier"
)

// SignalSeries holds the recorded time series of the signals of R11.
type SignalSeries struct {
	Recorded  map[string][]Span `json:"recorded,omitempty"`
	Provider  []ProviderMinute  `json:"provider,omitempty"`
	Kills     []GuardKill       `json:"kills,omitempty"`
	KillMatch *KillMatchSummary `json:"killMatch,omitempty"`
	Asks      []SignalAsk       `json:"asks,omitempty"`
}

// ProviderMinute is one minute of the deployment's model provider record.
type ProviderMinute struct {
	Minute      time.Time `json:"minute"`
	Uncached    int64     `json:"uncached"`
	Limit       *int64    `json:"limit,omitempty"`
	LimitSource *string   `json:"limitSource,omitempty"`
	LimitScope  *string   `json:"limitScope,omitempty"`
	Own         int64     `json:"own,omitempty"`
	Provider    int64     `json:"provider,omitempty"`
}

// GuardKill is one process kill by an issue pod's memory guard.
type GuardKill struct {
	At     time.Time `json:"at"`
	Pod    string    `json:"pod"`
	Role   string    `json:"role"`
	PID    int       `json:"pid"`
	Source string    `json:"source,omitempty"`
}

// KillMatchSummary counts how the launcher's and daemon's kill records matched.
type KillMatchSummary struct {
	Both         int `json:"both"`
	LauncherOnly int `json:"launcherOnly"`
	DaemonOnly   int `json:"daemonOnly"`
}

// SignalAsk is a flattened ask record for reading the approvals signal.
type SignalAsk struct {
	Issue    string    `json:"issue"`
	ID       string    `json:"id"`
	Kind     string    `json:"kind,omitempty"`
	AskedOf  string    `json:"askedOf,omitempty"`
	Opened   time.Time `json:"opened"`
	Answered time.Time `json:"answered,omitzero"`
	State    string    `json:"state,omitempty"`
}

// UnreadableInput records an input the collector or reader could not read, with its reason.
type UnreadableInput struct {
	Kind    string `json:"kind"`
	Subject string `json:"subject,omitempty"`
	Reason  string `json:"reason"`
	Detail  string `json:"detail,omitempty"`
}

// The input kinds whose missing handover history prevents native promotion.
const (
	QueuedRootInput         = "queued-root"
	UnplacedQueuedRootInput = "unplaced-" + QueuedRootInput
)

// TurnEndInput is the input kind of a turn whose end the record cannot show (Turn.EndUnknown):
// the reader reports each such turn under it, and a run refuses under it what needs that end.
const TurnEndInput = "turn-end"

// UnknownInitialHandover records the interval with no established promotion clear.
func UnknownInitialHandover(subject string, since, until time.Time) UnreadableInput {
	return UnreadableInput{Kind: QueuedRootInput, Subject: subject,
		Reason: "unknown-initial-handover",
		Detail: fmt.Sprintf("HandedOverFrom clear/promotion is unestablished between %s and %s",
			since.Format(time.RFC3339Nano), until.Format(time.RFC3339Nano))}
}

// Validation holds ground-truth data kept apart from every simulation run.
type Validation struct {
	RemovalReasons []ValidationRemovalReason `json:"removalReasons,omitempty"`
}

// ValidationRemovalReason records GitHub's GraphQL removal reason beside the REST classifier's
// class for measuring classifier agreement.
type ValidationRemovalReason struct {
	Repo            string    `json:"repo"`
	PR              int       `json:"pr"`
	EventID         int64     `json:"eventId,omitempty"`
	At              time.Time `json:"at"`
	GitHubReason    string    `json:"githubReason"`
	GitHubClass     string    `json:"githubClass"`
	ClassifierClass string    `json:"classifierClass"`
}

// Expect is what a hand-written fixture window's author worked out by hand from the window's
// own events: the seeds to run it with, one run for each rule of each kind it is run under with
// the measures of the spec's R4 that run must give, and the measures the window's own record
// gives with no run. `legion-sim expect` reads it; no simulation run does (Window.ForRun).
//
// A measure a Measures map does not name stands at 0: a window names the measures its own
// events make and no others, and its README.md says which facts make them.
type Expect struct {
	Seeds  []uint64           `json:"seeds"`
	Runs   []ExpectRun        `json:"runs"`
	Record map[string]float64 `json:"record,omitempty"`
}

// ExpectRun is one run of a fixture window: one rule of each kind picked by name, with the
// parameters the name carries, the scenario and the slowdown factor it runs under, and each
// measure of R4 the run must give.
type ExpectRun struct {
	Admission string `json:"admission"`
	Merge     string `json:"merge"`
	Priority  string `json:"priority"`
	// Scenario is the work of an issue the record never started ("", "none", "drawn" or
	// "drawn-done"), and Slowdown the factor f of R3, 0 standing for 1; a run refuses a
	// factor that is not a finite number above 0, which `legion-sim expect` reports.
	Scenario string             `json:"scenario,omitempty"`
	Slowdown float64            `json:"slowdown,omitempty"`
	Measures map[string]float64 `json:"measures"`
}

// PathSetPaths expands pathSetIndex into its sorted list of path strings, or nil for -1. A path
// set names its paths by index, in index order, so the expansion is sorted again by path.
func (w Window) PathSetPaths(pathSetIndex int) []string {
	if pathSetIndex < 0 || pathSetIndex >= len(w.PathSets) {
		return nil
	}
	indices := w.PathSets[pathSetIndex]
	paths := make([]string, len(indices))
	for i, idx := range indices {
		if idx >= 0 && idx < len(w.Paths) {
			paths[i] = w.Paths[idx]
		}
	}
	slices.Sort(paths)
	return paths
}

// PathSetSharesPath reports whether two interned path sets share at least one path. Each set's
// indices stand in increasing order (Intern), which this walks in step.
func (w Window) PathSetSharesPath(a, b int) bool {
	if a < 0 || b < 0 || a >= len(w.PathSets) || b >= len(w.PathSets) {
		return false
	}
	sa, sb := w.PathSets[a], w.PathSets[b]
	for i, j := 0, 0; i < len(sa) && j < len(sb); {
		switch {
		case sa[i] == sb[j]:
			return true
		case sa[i] < sb[j]:
			i++
		default:
			j++
		}
	}
	return false
}

// PathInterner deduplicates file paths and sorted path sets into Window.Paths and Window.PathSets.
type PathInterner struct {
	pathIndex map[string]int
	setIndex  map[string]int
	Paths     []string
	PathSets  [][]int
}

// NewPathInterner creates an empty PathInterner.
func NewPathInterner() *PathInterner {
	return &PathInterner{
		pathIndex: make(map[string]int),
		setIndex:  make(map[string]int),
	}
}

// Intern returns the PathSet index for paths (deduplicated), as a set of path indices in
// increasing order, whatever order the paths were first read in: PathSetSharesPath walks two
// sets in step, and one key names one set.
// A nil slice returns -1, the index of no set; an empty slice that is not nil interns as the
// empty set.
func (p *PathInterner) Intern(paths []string) int {
	if paths == nil {
		return -1
	}
	sorted := slices.Clone(paths)
	slices.Sort(sorted)
	sorted = slices.Compact(sorted)
	indices := make([]int, len(sorted))
	for i, path := range sorted {
		idx, ok := p.pathIndex[path]
		if !ok {
			idx = len(p.Paths)
			p.Paths = append(p.Paths, path)
			p.pathIndex[path] = idx
		}
		indices[i] = idx
	}
	slices.Sort(indices)
	key := encodeIntKey(indices)
	if idx, ok := p.setIndex[key]; ok {
		return idx
	}
	idx := len(p.PathSets)
	p.PathSets = append(p.PathSets, indices)
	p.setIndex[key] = idx
	return idx
}

func encodeIntKey(indices []int) string {
	if len(indices) == 0 {
		return ""
	}
	buf := make([]byte, 0, len(indices)*4)
	for i, v := range indices {
		if i > 0 {
			buf = append(buf, ',')
		}
		buf = strconv.AppendInt(buf, int64(v), 10)
	}
	return string(buf)
}
