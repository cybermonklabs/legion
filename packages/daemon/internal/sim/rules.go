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
// made.
type PassKind string

const (
	// PassBoot is the daemon coming up, at the end of a down span or at a boot of the record.
	PassBoot PassKind = "boot"
	// PassArrival is an issue reaching the line: its arrival, or its reopen.
	PassArrival PassKind = "arrival"
	// PassLink is a blocked_by link of an issue taken up or taken off.
	PassLink PassKind = "link"
	// PassGate is a fact of a design gate: its registration, its opening or its closing.
	PassGate PassKind = "gate"
	// PassHold is a hold on an issue taken up or released.
	PassHold PassKind = "hold"
	// PassPriority is a change of an issue's priority or of its board rank.
	PassPriority PassKind = "priority"
	// PassWaitEnd is the end of a wait on a person: the answer of an ask.
	PassWaitEnd PassKind = "wait-end"
	// PassWaitStart is the start of a wait on a person: the opening of an ask.
	PassWaitStart PassKind = "wait-start"
	// PassDue is the moment an issue's next recorded work falls due, at its offset from the
	// start of the work the issue came back to.
	PassDue PassKind = "due"
	// PassSegment is the end of a work segment.
	PassSegment PassKind = "segment"
	// PassMerge is an entry of a merge queue leaving it, merged or removed.
	PassMerge PassKind = "merge"
	// PassDeadline is the moment an admission rule asked for (AdmissionRule.NextDeadline): the
	// next moment a signal it reads would cross its limit.
	PassDeadline PassKind = "deadline"
	// PassTick is the deployment's controller wake, at the window's tick interval.
	PassTick PassKind = "tick"
)

// PassKinds is every kind of pass, in the fixed order the loop takes two facts of one instant
// in: what the daemon was told first, then the work's own ends, then the deadline a rule asked
// for, then the tick. The order decides nothing but which pass of an instant runs first, and it
// never changes, so one window and one seed give one run.
var PassKinds = []PassKind{
	PassBoot, PassArrival, PassLink, PassGate, PassHold, PassPriority,
	PassWaitEnd, PassWaitStart, PassDue, PassSegment, PassMerge, PassDeadline, PassTick,
}

// IssueState is what a rule reads of one issue at a pass.
type IssueState struct {
	// Key is the issue's Dispatch key.
	Key string
	// Phase is where the issue stands: the phase of the work it is running, the phase of the
	// start it waits to make, or, once its work is over, the phase of the work it last ran.
	Phase phase.Phase
	// Priority is the priority admission reads: the priority Dispatch resolves for the issue
	// where the window holds one, and the issue's own otherwise ("P0" to "P3", "" for none).
	Priority string
	// Rank is the issue's board rank key.
	Rank string
	// Arrived is when the issue reached the line: its arrival, or the reopen that brought it
	// back.
	Arrived time.Time
	// Due is when the start it waits to make fell due; the zero time for an issue that is
	// running work rather than waiting to start some.
	Due time.Time
	// Returned says the issue has run work since it arrived: its work came back to the line.
	Returned bool
	// Waiting says the issue waits on something outside it: another issue, its children or a
	// person.
	Waiting bool
	// WaitKind is what it waits on ("link", "children" or "person"), "" where it waits on
	// nothing.
	WaitKind string
	// Slot says the issue holds one of the cap's slots, and Since when it took it.
	Slot  bool
	Since time.Time
}

// Start is one issue of the line that a rule starts, and whether its start takes one of the
// cap's slots. An issue that already holds a slot keeps it, whatever Slot says; the slot of an
// issue that holds one comes back only where the rule releases it (Decision.Release) or where
// the issue leaves the workflow.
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
// window gives at that moment, the issues that hold a slot and the line of issues whose next
// start is due, in the order the run's priority rule put them.
type Pass struct {
	At      time.Time
	Kind    PassKind
	Cap     int
	P0Bound int
	Holding []IssueState
	Line    []IssueState
	// Draw is the run's source of admission draws, seeded by the run's seed on a stream of its
	// own: a draw here moves no draw of another kind.
	Draw *rand.Rand
}

// AdmissionRule decides, at each pass, which slots come back and which issues of the line
// start. It is the rule a run names first, and the one each rule value of the record's releases
// is written as.
type AdmissionRule interface {
	// Pass answers the slots that come back and the issues that start at p. A key that stands
	// in neither p.Holding nor p.Line is passed over: a rule starts an issue of the line alone.
	Pass(p Pass) Decision
	// WaitStopsPhase answers whether a wait on another issue, on children or on a person stops
	// the work under way. Where it does not, the work goes on through the wait and only the
	// next start waits; where it does, what is left of the work starts again from where it
	// stopped when the issue comes back.
	WaitStopsPhase() bool
	// NextDeadline answers the next moment at which the rule wants a pass of kind deadline, the
	// zero time for none: the next moment a signal it reads would cross its limit. The loop
	// asks it after each pass and runs a pass of kind deadline at the moment it names, where
	// that moment is after the pass and inside the window.
	NextDeadline(p Pass) time.Time
}

// PriorityRule orders the line of issues waiting to start.
type PriorityRule interface {
	// Order answers line in the order its issues are offered a slot. It may sort line in place
	// and answer it: the loop builds the slice afresh at each pass.
	Order(line []IssueState) []IssueState
}

// QueueEntry is one pull request standing in a repository's merge queue.
type QueueEntry struct {
	// PullRequest is its number, and Issue the key of the issue whose work it is, "" for a pull
	// request of another project, which OtherProject marks.
	PullRequest  int
	Issue        string
	OtherProject bool
	// Entered is when it entered the queue in the run: the recorded moment moved with the work
	// of its issue.
	Entered time.Time
	// RecordedEntered and RecordedExited are the moments the record shows for this stay,
	// RecordedExited the zero time for a stay the record never ends; RecordedMerged says the
	// stay ended in a merge, and RecordedCause names what ended it.
	RecordedEntered time.Time
	RecordedExited  time.Time
	RecordedMerged  bool
	RecordedCause   string
}

// Queue is one repository's merge queue as a merge rule reads it.
type Queue struct {
	// Repo is the repository as "owner/repo", and Entries its entries, oldest first.
	Repo    string
	Entries []QueueEntry
	// Settings is the queue's settings in force at the moment the rule is asked, as GitHub
	// gives them; its fields are zero for a window that holds none.
	Settings window.QueueParams
	// Draw is the run's source of merge draws, on a stream of its own.
	Draw *rand.Rand
}

// MergeOutcome is one entry leaving a queue: which, when, whether it merged, and what ended its
// stay.
type MergeOutcome struct {
	PullRequest int
	At          time.Time
	Merged      bool
	Cause       string
}

// MergeRule decides the order of a merge queue and the groups it builds.
type MergeRule interface {
	// Next answers what q does next: the entry that leaves it, when it leaves and whether it
	// merged. ok is false where no entry of q leaves until the queue changes. The loop asks it
	// at each change of the queue, so a rule answers from the entries it is given and keeps no
	// state of its own; a moment before at is taken as at.
	Next(q Queue, at time.Time) (MergeOutcome, bool)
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
)

// streams is the stream each kind of draw reads, the letters of the word that names it, so no
// two kinds share a stream and a stream says what draws it.
var streams = map[DrawKind]uint64{
	DrawAdmission: 0x61646d6974, // "admit"
	DrawMerge:     0x6d65726765, // "merge"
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
