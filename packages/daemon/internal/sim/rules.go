package sim

import (
	"math/rand/v2"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// PassKind is why an admission pass runs: the kind of fact that changed what admission can
// decide. The loop runs a pass at each such fact, in the same instant as the fact, and a rule
// reads the kind to tell a pass a deadline of its own asked for from a pass the window's facts
// made. One kind of fact, a read of a pull request's merge state (PassMergeState), changes
// nothing an admission rule reads and makes no pass; the loop takes it in the same order as
// the rest.
type PassKind string

const (
	// PassBoot is the daemon coming up, at the end of a down span or at a boot of the record.
	PassBoot PassKind = "boot"
	// PassResume is the end of a pause of the project: the one admission pass the resume applies
	// of its own (daemon's applyResumePass), whether or not a boot or a tick falls then.
	PassResume PassKind = "resume"
	// PassArrival is an issue reaching the line: its arrival, or its reopen.
	PassArrival PassKind = "arrival"
	// PassLink is a blocked_by link of an issue taken up or taken off.
	PassLink PassKind = "link"
	// PassGate is a fact of a design gate: its registration, its opening or its closing.
	PassGate PassKind = "gate"
	// PassHold is a hold on an issue taken up or released.
	PassHold PassKind = "hold"
	// PassTree is a fact of an issue's tree at the moment its record shows: an entry into the
	// workflow, which begins the generation of the gate of the tree it roots, a move of an
	// entry into another tree, and a tree root leaving the workflow or lingering after its close
	// in a generation the run runs no work of. Each stops or restarts a tree, or moves an issue
	// between two. A root leaves a generation the run runs work of at that work's own moments,
	// which make passes of their own.
	PassTree PassKind = "tree"
	// PassPriority is a change of an issue's priority or of its board rank.
	PassPriority PassKind = "priority"
	// PassWaitEnd is the end of a wait on a person: the answer of an ask.
	PassWaitEnd PassKind = "wait-end"
	// PassWaitStart is the start of a wait on a person: the opening of an ask.
	PassWaitStart PassKind = "wait-start"
	// PassPull is a pull request of an issue opened, at the moment the work that holds it puts
	// it: a pull request of another number than the one an approval bound the issue's slot to
	// ends that binding (workflow's putPullRequest).
	PassPull PassKind = "pull"
	// PassDue is the moment an issue's next recorded work falls due, at its offset from the
	// start of the work the issue came back to.
	PassDue PassKind = "due"
	// PassSegment is the end of a work segment.
	PassSegment PassKind = "segment"
	// PassReady is the merger's ready mark on the work an issue runs in merging: the merger's
	// completion of its own work, which records the head it stands on, while the issue waits
	// in merging for the merge itself.
	PassReady PassKind = "ready"
	// PassMerge is an entry of a merge queue leaving it, merged or removed.
	PassMerge PassKind = "merge"
	// PassMergeState is a recorded read of a pull request's merge state, at the moment the
	// work that holds it puts it: the moment a run decides whether that head conflicts with
	// its base (R2). It makes no pass of its own.
	PassMergeState PassKind = "merge-state"
	// PassDeadline is the moment an admission rule asked for (AdmissionRule.NextDeadline): the
	// next moment a signal it reads would cross its limit.
	PassDeadline PassKind = "deadline"
	// PassTick is the deployment's controller wake, at the window's tick interval.
	PassTick PassKind = "tick"
)

// PassKinds is every kind of fact the loop takes, in the fixed order it takes two facts of one
// instant in: what the daemon was told first, then the work's own ends, then the deadline a
// rule asked for, then the tick. The order decides nothing but which fact of an instant the
// loop takes first, and it never changes, so one window and one seed give one run.
var PassKinds = []PassKind{
	PassBoot, PassResume, PassArrival, PassLink, PassGate, PassHold, PassTree, PassPriority,
	PassWaitEnd, PassWaitStart, PassPull, PassDue, PassSegment, PassReady, PassMerge, PassMergeState,
	PassDeadline, PassTick,
}

// IssueState is what a rule reads of one issue at a pass.
type IssueState struct {
	// Key is the issue's Dispatch key and Project the project that key stands in.
	Key     string
	Project string
	// Phase is where the issue stands: the phase of the work it is running, the phase of the
	// start it waits to make, or, once its work is over, the phase of the work it last ran.
	Phase phase.Phase
	// Priority is the priority admission reads: the priority Dispatch resolves for the issue
	// where the window holds one, and the issue's own otherwise ("P0" to "P3", "" for none).
	Priority string
	// Rank is the issue's board rank key.
	Rank string
	// Created is the issue's creation time, not its arrival or reopen in admission.
	Created time.Time
	// Generation is the current recorded generation, or the stage number for a fixture
	// without entries. Permitted is evidence of admission for that generation alone.
	Generation uint64
	Permitted  bool
	// Root is the root of the tree the daemon's record names the issue in, which the line orders
	// the work that never started by, and RootRank that root's board rank key.
	Root     string
	RootRank string
	// Blocking is each issue whose start waits on this one at the pass and whose work the run
	// has not finished, each with the issues waiting on it in turn: the chain of `blocked_by`
	// links read from the blocker's side. A rule under which a start prerequisite takes the
	// rank of the work it blocks reads it.
	Blocking []IssueState
	// Arrived is when the issue reached the line: its arrival, or the reopen that brought it
	// back.
	Arrived time.Time
	// Due is when the start it waits to make fell due, which for work that came back to the
	// line is the moment it came back; the zero time for an issue that waits to make no
	// start, one running work or one with none left to run.
	Due time.Time
	// Returned says the issue has run work since it arrived: its work came back to the line.
	Returned bool
	// Waiting says the issue waits on something outside it: a hold, a design gate, another
	// issue, its children or an accepted ancestor.
	Waiting bool
	// WaitKind is what it waits on (WaitHeld, WaitGate, WaitLink, WaitChildren or, under a
	// built-in rule, WaitAcceptedAncestor), "" where it waits on nothing.
	WaitKind string
	// Ready says the merger has marked the work the issue runs in merging ready: its own work
	// is over and the issue waits in merging for the merge itself. A rule that gives the slot
	// back at that mark reads it.
	Ready bool
	// Bound says the issue holds a live binding of the approving review of its head: the run
	// wrote one at the end of a review the record shows ending in that approval, and no merge,
	// leave, new generation or pull request of another number has ended it since (run.bindAt).
	// HeldForChildren says the issue stands before its merge and its retro while a child of it
	// stands open, as the daemon holds such a parent (record.HeldForChildren). A rule that keeps
	// a slot in accepting, retro and merging only on a live binding reads both
	// (record.SlotRule.KeepsSlotAt).
	Bound           bool
	HeldForChildren bool
	// Slot says the issue holds one of the cap's slots, and Since when it took it.
	Slot  bool
	Since time.Time
	// TreeStopped says the tree the daemon's record names the issue in has stopped: its root
	// has left the workflow, or lingers after its close, and has not come back. Such an issue
	// needs none of the cap's slots, whatever its phase keeps, and starts nothing until its
	// tree's root comes back (record.NeedsSlot); a slot given back for it stops none of its
	// work.
	TreeStopped bool
}

// Start is one issue of the line that a rule starts, and whether its start takes one of the
// cap's slots. An issue that already holds a slot keeps it, whatever Slot says; the slot of an
// issue that holds one comes back only where the rule releases it (Decision.Release) or where
// the issue leaves the workflow. An issue whose work goes on while it holds no slot starts
// nothing: naming it hands it the slot it waits for and leaves its work running.
type Start struct {
	Key  string
	Slot bool
}

// Decision is what an admission rule answers at one pass: the issues whose slots come back, and
// the issues of the line that start, in the order they start. The loop releases before it
// starts, as the daemon's own pass does, so a slot released at a pass is free at that pass.
type Decision struct {
	Release []string
	Start   []Start
}

// Pass is one admission pass: the moment it runs at, why it runs, the cap and the P0 bound the
// window gives at that moment, the issues that hold a slot and the line of issues that wait for
// one, in the order the run's priority rule put them.
type Pass struct {
	At      time.Time
	Kind    PassKind
	Cap     int
	P0Bound int
	// Holding is every issue that holds one of the cap's slots. The slice is the loop's own,
	// which it hands the next pass again where none of its holders has changed: a rule reads it
	// and changes nothing of it, and one that keeps any of it past its answer keeps a copy.
	Holding []IssueState
	// Line is every issue that waits for one of the cap's slots: each whose next start is due,
	// and each whose work goes on while it holds none, which the daemon's own line holds too
	// (record.LineWaitingOnIssue). A rule that starts the second takes nothing of its work: it
	// hands it the slot it waits for and the work runs on. Like Holding, the slice is the
	// loop's own: a rule reads it and changes nothing of it, and one that keeps any of it past
	// its answer keeps a copy.
	Line []IssueState
	// Draw is the run's source of admission draws, seeded by the run's seed on a stream of its
	// own: a draw here moves no draw of another kind.
	Draw *rand.Rand
	// Signals is what the run read of the signals at the pass, which a rule that admits by
	// them reads and every other rule leaves alone: the run works out a reading only where a
	// rule asks for one.
	Signals Signals
}

// AdmissionRule decides, at each pass, which slots come back and which issues of the line
// start. It is the rule a run names first, and the one each rule value of the record's releases
// is written as.
type AdmissionRule interface {
	// Pass answers the slots that come back and the issues that start at p. A key that stands
	// in neither p.Holding nor p.Line is passed over: a rule starts an issue of the line alone.
	// It borrows p's slices until NextDeadline returns. A rule that keeps them must copy them.
	Pass(p Pass) Decision
	// WaitStopsPhase answers whether a wait of the kind wait — one of the words of
	// IssueState.WaitKind — stops the work under way. Where it does not, the work goes on
	// through the wait and only the next start waits; where it does, what is left of the work
	// starts again from where it stopped when the issue comes back. An open child holds a
	// parent whose phases have started only where a wait on children stops the phase, as the
	// daemon's own move into awaiting_children does; under a rule where it stops none, an open
	// child holds only the first worker phase of a parent standing at admitted.
	WaitStopsPhase(wait string) bool
	// NextDeadline answers the next moment at which the rule wants a pass of kind deadline, the
	// zero time for none: the next moment a signal it reads would cross its limit. The loop
	// asks it after each pass and runs a pass of kind deadline at the moment it names, where
	// that moment is after the pass and inside the window.
	NextDeadline(p Pass) time.Time
}

// AdmissionWrapper preserves the wrapped rule's work lifecycle while changing its pass
// decisions. The loop still calls the wrapper's Pass and NextDeadline.
type AdmissionWrapper interface {
	WrappedAdmission() AdmissionRule
}

// PriorityRule orders the line of issues waiting to start.
type PriorityRule interface {
	// Order answers line in the order its issues are offered a slot. The answer depends only
	// on line, so the loop may keep it while line is unchanged. It may sort line in place.
	Order(line []IssueState) []IssueState
}

// QueueEntry is one pull request standing in, or waiting to enter, a repository's merge queue.
type QueueEntry struct {
	// PullRequest is its number, and Issue the key of the issue whose work it is, "" for a pull
	// request of another project, which OtherProject marks.
	PullRequest  int
	Issue        string
	OtherProject bool
	// Entered is when it entered the queue in the run: the recorded moment moved with the work
	// of its issue. It is the zero time for an entry that waits to enter.
	Entered time.Time
	// RecordedEntered and RecordedExited are the moments the record shows for this stay,
	// RecordedExited the zero time for a stay the record never ends; RecordedMerged says the
	// stay ended in a merge, and RecordedCause names what ended it.
	RecordedEntered time.Time
	RecordedExited  time.Time
	RecordedMerged  bool
	RecordedCause   string
}

// QueuePull is what a merge rule reads of one pull request of the queue's repository at the
// run's moment: the facts the run works out as it runs, beside the repository's recorded facts
// in Queue.Record.
type QueuePull struct {
	// Number is the pull request's number, and Issue the key of the issue whose work it is, ""
	// for a pull request of another project, which OtherProject marks.
	Number       int
	Issue        string
	OtherProject bool
	// Head is the commit the pull request's own work has reached at the run's moment: the head
	// the record shows at the moment that work has reached (Reached), "" where it shows none by
	// then.
	Head string
	// WorkAt is the moment of the record the pull request's own work stood at at the run's
	// moment WorkSince, which a rule reads the recorded facts of that work by — its heads, its
	// reviews, its checks, its merge and its close — since a rule that moves the issue's work
	// moves them with it. From WorkSince on the work runs on with the run's clock (Reached); a
	// zero WorkSince is work that stands at WorkAt. WorkAt is the zero time for a pull request
	// of another project and for one whose issue the run runs no work of, whose facts stand at
	// the run's own moment.
	WorkAt    time.Time
	WorkSince time.Time
	// WorkStill says the pull request's own work stands still at WorkAt at the run's moment,
	// and WorkStops is the moment of the record that work runs on to with the run's clock and
	// no further, the zero time for work that runs on without a bound: a fact of the record
	// beyond where the work can run comes only once the work moves again, which no moment of
	// the clock says (MergeStep.Watch).
	WorkStill bool
	WorkStops time.Time
	// Rank is its place in the run's delivery order, the lowest number ranking highest: the
	// place the run's priority rule gives the issue whose work it is. Two pull requests of one
	// issue share a place, and one with no issue of the window ranks last.
	Rank int
	// Merged says the run has merged it.
	Merged bool
	// Predecessors are the pull requests of the issues whose merge this one's issue records an
	// explicit merge order behind, by the links standing at the run's moment.
	Predecessors []int
}

// Reached is the moment of the record the pull request's own work has reached at the run's
// moment at: WorkAt, run on from WorkSince with the clock as far as WorkStops, and at itself for
// a pull request whose facts stand at the run's own moment.
func (p QueuePull) Reached(at time.Time) time.Time {
	if p.WorkAt.IsZero() {
		return at
	}
	return ranOn(p.WorkAt, p.WorkSince, at, p.WorkStops)
}

// Conflicts answers whether one pull request's merge would add a conflict to another's. The run
// gives a merge rule its own, which reads the verdict between the two heads.
type Conflicts interface {
	// Adds answers whether merging the pull request pull would add a conflict to the pull
	// request to, by the heads each stands on at at.
	Adds(pull, to int, at time.Time) bool
}

// Queue is one repository's merge queue as a merge rule reads it at one moment of a run.
type Queue struct {
	// Repo is the repository as "owner/repo".
	Repo string
	// Entries are the entries standing in the queue, in the order they entered it. A rule that
	// orders the queue of its own keeps that order itself: the run holds no order but this one.
	Entries []QueueEntry
	// Waiting are the pull requests asking to enter the queue, in the order they asked. A rule
	// answers which of them enter (MergeStep.Enters), and one it does not name goes on waiting.
	Waiting []QueueEntry
	// Settings is the queue's settings in force at the moment the rule is asked, as GitHub
	// gives them; its fields are zero for a window that holds none.
	Settings window.QueueParams
	// Record is the repository's recorded facts: its pull requests with their heads, reviews
	// and checks, and the groups its queue built. It is nil for a repository the window holds
	// no facts of.
	Record *window.Repository
	// Pulls answers every pull request of the repository as the run reads it now. It is a
	// function because reading it walks the issues of the window, and a rule that does not
	// order the entry to the queue asks for none of it.
	Pulls func() []QueuePull
	// PullsChanged answers, after a call of Pulls, the place in its answer of each pull request
	// whose head, rank, merge, predecessors or work (WorkAt, WorkSince, WorkStill, WorkStops) the
	// run has changed since the last call of PullsChanged, in order; the place of each pull
	// request stands from one call of Pulls to the next. The answer is borrowed until Step returns.
	// It is nil for a caller that keeps no such account, whose every pull request a rule reads
	// afresh at each step.
	PullsChanged func() []int
	// Conflicts answers whether one pull request's merge would add a conflict to another's.
	Conflicts Conflicts
	// Run is the run of one group of the repository as the models of R5 give it: how long it
	// runs and whether its checks fail. It is nil for a run that keeps the record's own
	// lengths and outcomes, under which a rule that builds groups reads Record.
	Run func() (time.Duration, bool)
	// Draw is the run's source of merge draws, on a stream of its own.
	Draw *rand.Rand
}

// MergeOutcome is one entry leaving a queue: which, whether it merged, and what ended its stay.
type MergeOutcome struct {
	PullRequest int
	Merged      bool
	Cause       string
}

// MergeStep is what a merge rule answers of one queue at one moment: which of the pull requests
// waiting to enter it enter now, which of its entries leave now, and the next moment the rule
// asks to be read at.
type MergeStep struct {
	// Enters names the pull requests of Queue.Waiting that enter the queue now, in the order
	// they enter it; the run passes over a number no waiting entry has.
	Enters []int
	// Leaves is each entry that leaves the queue now, in the order it leaves; the run passes
	// over a pull request no entry of the queue has.
	Leaves []MergeOutcome
	// Next is the next moment the rule asks to be read at, for the work it has under way: a
	// group's run ending, a merge falling due, or a fact of the record that moves a verdict. It
	// is the zero time for a rule that waits for the queue itself to change.
	Next time.Time
	// Watch is the pull requests whose own work the rule waits on to move: a fact of the
	// record it reads comes to work that stands still only once that work moves, so the run
	// reads the rule again at the moment the work of any of them moves. The last step's Watch
	// stands until the next step.
	Watch []int
}

// MergeRule decides what enters a merge queue, the groups it builds and the order it merges in.
type MergeRule interface {
	// Step answers what q does at at. The run reads it at each change of the queue and at each
	// moment a step of it named (MergeStep.Next), and does what the step says in that instant,
	// so a rule keeps the state of its own groups and answers only what the queue does at at. A
	// step that moves an entry is read again at once, so one step says what one change does and
	// the next reads the queue as that change left it.
	// It borrows q's slices, including the result of Pulls, until it returns. A rule that
	// keeps them must copy them.
	Step(q Queue, at time.Time) MergeStep
}

// GroupsBuilt is a merge rule that keeps the groups it built again, which R4's measure of the
// groups a queue rebuilt reads of a run. A rule that keeps none — the rule that leaves each
// entry at the moment the record shows it leaving — leaves that measure to the groups the record
// itself shows.
type GroupsBuilt interface {
	// RebuiltGroups is the start of each group of the repository repo the rule built again:
	// each group of an entry that a change of the queue ahead of it took back. The measures
	// count each in the span its build started in, as they count the record's.
	RebuiltGroups(repo string) []time.Time
}

// WindowObserver optionally reads the run's immutable window before any step.
// Validation and fixture expectations are excluded.
type WindowObserver interface {
	ObserveWindow(*window.Window) error
}

// GitDirsObserver optionally opens captured local clones before any step.
// The map is read-only; a rule that owns scratch also implements io.Closer.
type GitDirsObserver interface {
	ConfigureGitDirs(map[string]string) error
}

// AnswersObserver optionally reads Git answers files before any step, each by owner/repo, in
// place of a captured clone of that repository (Options.Answers). The map is read-only.
type AnswersObserver interface {
	ConfigureAnswers(map[string]string) error
}

// QuestionObserver optionally counts the Git questions it plans at the moments it judges, for each
// repository it observes, with its merge list, a second family of questions counted apart
// (QuestionReports, QuestionReport.Listing). It records the distinct questions of both families
// of each repository RecordQuestions names, by owner/repo, before any step, and WriteQuestions
// writes each to the path named there once the run's loop has ended with no observation error.
// The run copies the reports before closing the rule.
type QuestionObserver interface {
	QuestionReports() []QuestionReport
	RecordQuestions(map[string]string) error
	WriteQuestions() error
}

// EntryObserver reports the own verdict of each pull request entering a queue, observed at the
// entry moment, the count by kind of every other verdict observed there, and any fatal
// observation error. It keeps at most MaxEntryVerdicts verdicts and fails through
// ObservationErr beyond them. The run copies the verdicts and counts before closing the rule.
type EntryObserver interface {
	EntryVerdicts() []EntryVerdict
	OtherVerdictCounts() map[string]int
	ObservationErr() error
}

// RuleJudge optionally judges the verdicts it observes against the merge window's rules and
// reports its judgement (RuleJudgement): nil before it observed a window. It keeps at most
// MaxRuleBreaks breaks and fails through EntryObserver's ObservationErr beyond them. The run
// copies the judgement before closing the rule, and a caller ends a run whose judgement holds a
// break with its Failure once the whole report is out.
type RuleJudge interface {
	RuleJudgement() *RuleJudgement
}

// EndObserver optionally reads the end of a run. Once the run's loop has ended, the run calls
// ObserveEnd once, before it reads EntryObserver's ObservationErr and before QuestionObserver
// writes its questions, with the queue of each repository of the window, in the order of their
// names, read as a step reads it, as the run left it, and with the end of the window's reach
// (window.Window.End). No step follows it: a rule that judges the moments of a queue judges there
// those after a repository's last step, and every moment of a repository whose queue never
// stepped. It borrows the queues' slices, including the result of Pulls, until it returns.
type EndObserver interface {
	ObserveEnd(queues []Queue, end time.Time)
}

// DrawKind is one kind of draw a run makes. Each kind draws from a source of its own, seeded by
// the run's seed on a stream of its own, so a draw of one kind never moves the draws of another,
// as the record's own replay seeds its streams.
type DrawKind string

const (
	// DrawAdmission is what an admission rule draws.
	DrawAdmission DrawKind = "admission"
	// DrawMerge is what a merge rule draws.
	DrawMerge DrawKind = "merge"
	// DrawConflict is the run's draw of a conflict a model decides (R2).
	DrawConflict DrawKind = "conflict"
	// DrawScenario is the run's draw of the work of an issue the record never started (R2).
	DrawScenario DrawKind = "scenario"
	// DrawLoop is the run's draw of the conflict loop a decision adds to an issue's work.
	DrawLoop DrawKind = "loop"
	// DrawSegment is the run's draw of a work segment, its length and its turns, from the
	// models of R5.
	DrawSegment DrawKind = "segment"
	// DrawSendBack is the run's draw of the send-back that follows a work segment.
	DrawSendBack DrawKind = "send-back"
	// DrawStay is the run's draw of a stay in a merge queue and of the time a removed pull
	// request takes to enter it again.
	DrawStay DrawKind = "stay"
	// DrawAnswer is the run's draw of the time a person takes to answer an ask.
	DrawAnswer DrawKind = "answer"
	// DrawKill is the fitted Poisson kill process, independent of every
	// existing stream and of how often an admission signal is read.
	DrawKill DrawKind = "kill"
)

// streams is the stream each kind of draw reads, the letters of the word that names it, so no
// two kinds share a stream and a stream says what draws it.
var streams = map[DrawKind]uint64{
	DrawAdmission: 0x61646d6974, // "admit"
	DrawMerge:     0x6d65726765, // "merge"
	DrawConflict:  0x636f6e666c, // "confl"
	DrawScenario:  0x7363656e61, // "scena"
	DrawLoop:      0x6c6f6f7073, // "loops"
	DrawSegment:   0x7365676d74, // "segmt"
	DrawSendBack:  0x73656e6462, // "sendb"
	DrawStay:      0x73746179,   // "stay"
	DrawAnswer:    0x616e737772, // "answr"
	DrawKill:      0x6b696c6c73, // "kills"
}

// draws is a run's sources, one for each kind of draw.
type draws map[DrawKind]*rand.Rand

// newDraws is the sources of a run of seed.
func newDraws(seed uint64) draws {
	sources := make(draws, len(streams))
	for kind, stream := range streams {
		sources[kind] = rand.New(rand.NewPCG(seed, stream))
	}
	return sources
}

// of is the source of kind's draws.
func (d draws) of(kind DrawKind) *rand.Rand { return d[kind] }

// mustRegister adds a rule of the simulator's own to Rules. A refusal is a mistake of the rule
// as this package writes it — a name no caller could pick, a doc of more than one line — which
// no input can cause and every run would meet, so it stops the program where it is made, as
// regexp.MustCompile does for a pattern of a package's own.
func mustRegister[T any](kind Kind, rule Rule[T]) {
	if err := Register(Rules, kind, rule); err != nil {
		panic(err)
	}
}
