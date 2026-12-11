package sim

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/signals"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// Options is what a run takes beside its window: the name of one rule of each kind, as a caller
// writes it (`main+cap=150+p0bound=20`), the registry to pick them from, the seed of its draws,
// and what it makes of the window where the record leaves a question open.
type Options struct {
	// Rules is the registry the rules are picked from, the simulator's own (Rules) where it is
	// nil.
	Rules *Registry
	// Admission, Merge and Priority each name one rule of their kind.
	Admission string
	Merge     string
	Priority  string
	// Seed seeds every draw of the run, and Seeds names a seed for each of the runs RunSeeds
	// makes; a run of Run reads Seed alone.
	Seed  uint64
	Seeds []uint64
	// Scenario is what the run gives the work of an issue the record never started in the
	// window (R2); the zero value is ScenarioNone.
	Scenario Scenario
	// Slowdown is the factor f of R3: a work segment that starts with n issues in flight in
	// the run and m in the record takes its recorded time times f to the power (n − m) / 42.
	// The zero value names none, which is 1, under which every segment keeps its recorded
	// time; a run refuses a factor that is not a finite number above 0 (slowdownOf).
	Slowdown float64
	// Conflicts is the model a conflict question git cannot answer is decided by: the model
	// R5's forecast fits on the other windows. A run that is given none fits the model on the
	// window's own recorded conflicts (R2).
	Conflicts *ConflictModel
	// Loops is the conflict loops a decision that finds a conflict where the record held none
	// draws the loop it adds from: the loops R5's forecast fits on the other windows. A run
	// that is given none, nil, draws from the loops of its own window (WindowLoops); a run
	// given an empty pool, the models of windows that hold no whole conflict loop, draws none
	// of its window's and takes each loop's lengths from Lengths (run.drawLoop).
	Loops []ConflictLoop
	// Lengths is where the run takes each length and each outcome of the work from in place
	// of the record: the models R5's forecast fits on the other windows. A run that is given
	// none keeps the record's own (R2).
	Lengths Lengths
	// Load replaces recorded provider tokens and kills with fitted rates on
	// simulated flight. Nil keeps recorded signal replay, unlike a zero-rate
	// model, which generates no tokens or kills after the window starts.
	Load *LoadModel
	// fitted is what a run of every seed read of the window alone once for all of them
	// (RunSeeds), nil for a run that reads its own (fitWindow). Its conflict model and loops
	// are what a run given no model of another window's runs under, so the source of each
	// decision and the loops' own source stay the window's (ModelOfWindow, run.ownLoops).
	fitted *windowFit
}

// registry is where a run picks its rules from: the one the caller named, and the simulator's
// own (Rules) where the caller named none.
func (o Options) registry() *Registry {
	if o.Rules == nil {
		return Rules
	}
	return o.Rules
}

// windowFit is what a run reads of its window alone, read once for every seed of a run: the
// window's own conflict model and loops, the model holding its zero value where the caller gave
// one of its own and the loops empty where the caller gave loops of its own; each stretch the
// record shows each issue in flight over, by its key (recordedFlight); how many issues the
// record shows in flight from each moment one of those stretches begins or ends (countFlights);
// and each stretch the record shows a worker of each issue in a turn, by its key
// (recordedTurns), which a run that takes its turns from the models reads none of.
type windowFit struct {
	conflicts      ConflictModel
	loops          []ConflictLoop
	flights        map[string][]window.Span
	inFlight       []flightAt
	turns          map[string][]window.Span
	unknownFlights []unresolvedFlight
}

type unresolvedFlight struct {
	in   *window.Issue
	span *window.WorkflowSpan
}

// fitWindow is what a run reads of the window alone (windowFit): the window's own conflict
// model and its conflict loops, which a run that is given neither of another window's runs
// under, each read only where the caller gave none, each stretch the record shows each issue
// in flight over, and each stretch it shows a worker of each issue in a turn, where the caller
// gave no models to take the turns from. A run of every seed reads them once for all of its
// seeds (RunSeeds).
func fitWindow(w window.Window, opts Options) windowFit {
	fitted := windowFit{flights: make(map[string][]window.Span, len(w.Issues))}
	if opts.Conflicts == nil || opts.Loops == nil {
		// Both own-window models read the window's send-backs through one reading, which
		// reads the index of each branch once (ConflictMoves).
		moves := ReadConflictMoves(w)
		if opts.Conflicts == nil {
			fitted.conflicts = FitConflicts(moves.Stretches())
		}
		if opts.Loops == nil {
			fitted.loops = moves.Loops()
		}
	}
	end := w.End()
	if opts.Lengths == nil {
		fitted.turns = make(map[string][]window.Span, len(w.Issues))
	}
	for key, in := range w.Issues {
		for place := range in.Timeline.Workflow {
			if span := &in.Timeline.Workflow[place]; span.State == window.WorkflowUnknown {
				fitted.unknownFlights = append(fitted.unknownFlights, unresolvedFlight{in: in, span: span})
			}
		}
		if flights := recordedFlight(in, end); len(flights) > 0 {
			fitted.flights[key] = flights
		}
		if fitted.turns != nil && len(in.Timeline.Turns) > 0 {
			fitted.turns[key] = recordedTurns(in, end)
		}
	}
	fitted.inFlight = countFlights(fitted.flights)
	slices.SortFunc(fitted.unknownFlights, func(a, b unresolvedFlight) int {
		return cmp.Or(strings.Compare(a.in.Key, b.in.Key), a.span.From.Compare(b.span.From))
	})
	return fitted
}

// Run runs the window w under the rules opts names and answers what became of each of its
// issues. It refuses a name no rule of its kind has, whatever a rule's own reading of its
// parameters refuses, and incomplete input history required by the selected rule.
//
// The run stands on a clock of its own, which moves from one fact of the window to the next:
// nothing it does reads the wall clock, so one window, one set of rules and one seed give one
// result.
func Run(w window.Window, opts Options) (Result, error) {
	r, err := prepare(w, opts)
	if err != nil {
		return Result{}, err
	}
	if err := r.loop(); err != nil {
		return Result{}, err
	}
	return r.result(opts), nil
}

// prepare is the run of the window w under the rules opts names, read and ready to run, or the
// refusal of a name no rule of its kind has, of whatever a rule's own reading of its parameters
// refuses, of a slowdown factor that is no factor, or of unreadable native handover history.
func prepare(w window.Window, opts Options) (*run, error) {
	registry := opts.registry()
	scenario, err := ScenarioNamed(string(opts.Scenario))
	if err != nil {
		return nil, fmt.Errorf("sim: %w", err)
	}
	opts.Scenario = scenario
	if opts.Slowdown, err = slowdownOf(opts); err != nil {
		return nil, err
	}
	admission, err := Pick[AdmissionRule](registry, Admission, opts.Admission)
	if err != nil {
		return nil, fmt.Errorf("sim: %w", err)
	}
	merge, err := Pick[MergeRule](registry, Merge, opts.Merge)
	if err != nil {
		return nil, fmt.Errorf("sim: %w", err)
	}
	priority, err := Pick[PriorityRule](registry, Priority, opts.Priority)
	if err != nil {
		return nil, fmt.Errorf("sim: %w", err)
	}
	if err := admissionInputError(w, admission); err != nil {
		return nil, err
	}
	// ForRun drops the window's validation section, which no run reads.
	return newRun(w.ForRun(), admission, merge, priority, opts), nil
}

// admissionInputError refuses source gaps the native release or promotion would need, even
// where the missing history also left no work piece to reach the ordinary holder judgement.
// Opaque rules and a historical rule without these exclusions keep their existing reading.
func admissionInputError(w window.Window, admission AdmissionRule) error {
	rule, own := admission.(slotRule)
	if !own || !rule.rootWaitKeepsSlot {
		return nil
	}
	for _, input := range w.Unreadable {
		if input.Kind == window.QueuedRootInput || input.Kind == window.UnplacedQueuedRootInput {
			return fmt.Errorf("sim: incomplete input %s %s: %s (%s)", input.Kind, input.Subject, input.Reason, input.Detail)
		}
	}
	return nil
}

// event is one timed fact of a run: when it falls, the kind of pass it makes, and what it is of.
type event struct {
	at   time.Time
	kind PassKind
	// issue is the issue the fact is of and repo the repository whose queue it is of, each ""
	// where the fact is of neither.
	issue string
	repo  string
	// source is the issue whose work placed the fact and gen the generation of the piece that
	// placed it, so that a fact of a piece a wait stopped does nothing; a fact no piece placed
	// carries neither.
	source string
	gen    uint64
	// enter is the entry that joins a queue, nil for a fact that joins none, and read the
	// recorded read of a pull request's merge state the fact is of, nil for a fact of none.
	enter *queueEntry
	read  *window.MergeStateRead
	// phaseEntry is the native phase move, and entryStage the run stage that placed it.
	phaseEntry *window.PhaseMove
	entryStage *stage
	// back and backAt identify a send-back after a piece's end, where a phase visit
	// with no worker segment made the move (run.endSendBack).
	back   *stage
	backAt time.Time
	// arrives is the time from a filing to the arrival in the line of the child it brings into
	// being, for the fact of a filing (passFiling).
	arrives time.Duration
	// seq is the order the run made the fact in: the last tie between two facts of one instant
	// and kind. place is the place of its kind in the loop's order (kindOrder).
	seq   uint64
	place int
}

// passTurn is the start or the end of a turn inside the piece of work an issue runs
// (run.readTurn). It is no fact a rule reads and makes no pass: the loop takes it after every
// fact of its instant, and only the course of the issue whose turn it is changes.
const passTurn PassKind = "turn"

// passPod is the end of the idle period of an issue's pod after its workers' last turn, where
// the run takes the pod away (run.podIdle, assumption 11). Like a turn's start or end it is no
// fact a rule reads and makes no pass, and only the course of the issue whose pod it is changes.
const passPod PassKind = "pod"

// passLeave reaches the terminal boundary after a stage's last worker segment.
const passLeave PassKind = "leave"

// passMeasure observes a Dispatch status that changes a measured wait without running
// an admission pass or starting work, but for a turn of a blocker's reading under a link of
// the run's work, which the daemon's pass follows (run.linkTurned) as it follows a link's own.
const passMeasure PassKind = "measure"

// passFiling is a parent's filing of a child, at the moment the parent's work reaches it: the
// child comes into being there (run.fileChild), and the loop takes it, and runs its pass, as an
// arrival.
const passFiling PassKind = "filing"

// passSendBack reaches a recorded send-back after the worker segment before it ended.
const passSendBack PassKind = "send-back"

// passPhaseEntry is an actual native move, not the worker segment's end.
const passPhaseEntry PassKind = "phase-entry"

// kindOrder is the place of each kind of pass in the order the loop takes two facts of one
// instant in (PassKinds): leaves and delayed send-backs take PassSegment's place,
// filings take PassArrival's, then turns, measurements and pod-idle ends follow.
var kindOrder = func() map[PassKind]int {
	order := make(map[PassKind]int, len(PassKinds)+6)
	for place, kind := range PassKinds {
		order[kind] = place
	}
	order[passLeave] = order[PassSegment]
	order[passSendBack] = order[PassSegment]
	order[passPhaseEntry] = order[PassDue]
	order[passFiling] = order[PassArrival]
	order[passTurn] = len(PassKinds)
	order[passMeasure] = len(PassKinds) + 1
	order[passPod] = len(PassKinds) + 2
	return order
}()

// before says whether a falls before b: by moment, then by the fixed order of the kinds, then
// by issue and by repository, and last by the order the run made them in.
func (a *event) before(b *event) bool {
	switch {
	case !a.at.Equal(b.at):
		return a.at.Before(b.at)
	case a.place != b.place:
		return a.place < b.place
	case a.issue != b.issue:
		return a.issue < b.issue
	case a.repo != b.repo:
		return a.repo < b.repo
	}
	return a.seq < b.seq
}

// eventQueue is a run's heap of events, the earliest first. No two events of a run tie
// (event.seq), so the heap gives them in one order.
type eventQueue []event

// push puts ev on the heap.
func (q *eventQueue) push(ev event) {
	*q = append(*q, ev)
	h := *q
	for at := len(h) - 1; at > 0; {
		parent := (at - 1) / 2
		if !h[at].before(&h[parent]) {
			break
		}
		h[at], h[parent] = h[parent], h[at]
		at = parent
	}
}

// pop takes the earliest event off the heap, which holds one at least.
func (q *eventQueue) pop() event {
	h := *q
	first, last := h[0], len(h)-1
	h[0] = h[last]
	h[last] = event{}
	h = h[:last]
	for at := 0; ; {
		child := 2*at + 1
		if child >= len(h) {
			break
		}
		if right := child + 1; right < len(h) && h[right].before(&h[child]) {
			child = right
		}
		if !h[child].before(&h[at]) {
			break
		}
		h[at], h[child] = h[child], h[at]
		at = child
	}
	*q = h
	return first
}

// queueEntry is one stay of a pull request in a repository's merge queue as a run runs it: the
// facts the record gave the stay, the moment it entered the queue in the run, and the place of
// its own wait among the waits the queue signal reads (signalsRun.queued).
type queueEntry struct {
	repo         string
	pullRequest  int
	issue        string
	otherProject bool
	recEntered   time.Time
	recExited    time.Time
	merged       bool
	cause        string
	entered      time.Time
	wait         int
	// stay is the place of the stay in its queue's own record of them (queueRun.stays), from
	// the moment the entry enters the queue in the run.
	stay int
	// owner is the issue whose stage holds the stay among its obligations (stage.stays), which
	// counts it from its offer until it leaves (issueRun.inQueue); it is nil for a stay no work
	// the run plays holds: another project's, one of an issue the run runs no work of, and one
	// outside every stage of its issue the run plays, which enters at the moment the record shows
	// (run.queueStage); and it is nil from the moment a park ends its stage before it left its
	// queue, which it plays on in apart from the issue (run.keepStaysApart).
	owner *issueRun
	// counted says the owner has counted the entry already, which a stay that enters the queue
	// again after a removal is before it is offered (run.reEnter), and standing says the stay
	// stood in the queue at the window's start, where it enters the run's queue at the moment
	// the record shows it entering (run.readQueues).
	counted  bool
	standing bool
	// offered says the stay was offered to its queue (run.offerEntry), whether it waits to enter
	// the queue or waits apart for an earlier stay of its pull request to leave, that it ended
	// before the window's start, or that its pull request merged in the run before it entered,
	// which settles it (run.settleStay). A stay of a stage that is not offered yet holds that
	// stage open (stage.entering). exited is the moment the stay left its queue in the run, or
	// the moment the record shows for a stay that ended before the window's start, and is unset
	// for a settled stay, which holds its stage to no exit (stage.lastObligation).
	offered bool
	exited  time.Time
	// stays is how long the models say the stay lasts and drawn says they were asked: the
	// outcome is drawn when the stay is offered, so that every merge rule reads the models
	// and no exit of the window a forecast is about (run.drawStay).
	stays time.Duration
	drawn bool
}

// read is the entry as a merge rule reads it.
func (e *queueEntry) read() QueueEntry {
	return QueueEntry{
		PullRequest:     e.pullRequest,
		Issue:           e.issue,
		OtherProject:    e.otherProject,
		Entered:         e.entered,
		RecordedEntered: e.recEntered,
		RecordedExited:  e.recExited,
		RecordedMerged:  e.merged,
		RecordedCause:   e.cause,
	}
}

// queueRun is one repository's merge queue as the run holds it: the entries standing in it, in
// the order they entered, the pull requests waiting for the merge rule to let them in, the stays
// that wait for an earlier stay of their pull request to leave, and the pull requests of it the
// run has merged.
type queueRun struct {
	repo    string
	entries []*queueEntry
	waiting []*queueEntry
	// deferred is each stay offered while another stay of its pull request stood in the queue or
	// waited to enter it, in the order offered: a pull request stands in its queue once at a time,
	// so each such stay waits apart, read by no merge rule, until the stay before it leaves
	// (queueRun.offerNext), or merges, which settles it (run.settleMerged). merged is each pull
	// request a stay of which merged in the run, which no stay of enters the queue again.
	deferred []*queueEntry
	merged   map[int]bool
	// wake is the moment a step of the merge rule asked to be read at and the run holds an
	// event for, the zero time where it holds none.
	wake time.Time
	// stays is each stay of a pull request in the queue as the run ran it, in the order they
	// entered: what the measures of R4 read the queue's waits and its removals from.
	stays []Stay
	// watchNumbers is the last step's Watch, watching the issues whose work those pulls are
	// of, and woken the moment the run last asked the rule again for such a move, so that it
	// asks once in an instant.
	watchNumbers []int
	watching     map[string]bool
	woken        time.Time
	// ranked is each issue of the repository's pull requests that the run's delivery order
	// places, once each, in the order the record first names it, rankedAt the place of each in
	// ranked, and ofIssue the pull requests of each issue, by its key, in the record's order.
	// rankOf is the place of each issue of ranked at the last reading of the order (run.ranks),
	// unranked the place of an issue it does not place, order the issues of ranked in that
	// order for a rule that compares two issues at a time (lineComparer), and ranksGen how many
	// readings of it there were. versions is the version of the reading of each issue that
	// reading read (issueRun.version), and ranksRead says no reading of those issues has been
	// taken back since, rankDirty naming each issue whose reading was (marked in rankMarked)
	// and moved those whose version moved; line is the scratch the order is read into.
	ranked     []*issueRun
	rankedAt   map[*issueRun]int
	ofIssue    map[string][]int
	rankOf     []int
	unranked   int
	order      []int
	ranksGen   uint64
	versions   []uint64
	ranksRead  bool
	rankDirty  []*issueRun
	rankMarked issueSet
	moved      []int
	// fields is the line fields of each issue of ranked as the last reading of the order read
	// them, for a rule that compares two issues at a time (run.lineFields).
	fields []IssueState
	line   []IssueState
	// These buffers hold the readings borrowed by a step of the merge rule (run.ask), and
	// reading the pull requests of the repository as the rule last read them (pullsread.go).
	readEntries []QueueEntry
	readWaiting []QueueEntry
	reading     pullsReading
}

// holds says whether the queue already has that pull request, standing in it or waiting to
// enter it.
func (q *queueRun) holds(number int) bool {
	has := func(entry *queueEntry) bool { return entry.pullRequest == number }
	return slices.ContainsFunc(q.entries, has) || slices.ContainsFunc(q.waiting, has)
}

// offerNext puts before the merge rule the stay of the pull request number that waited for the
// stay of it the queue has just removed (run.offerEntry): of the stays of it that wait apart, the
// one the record shows entering first, and of two it shows entering in one instant the one
// offered first. It enters as a stay of its own, which leaves with the outcome it has.
func (q *queueRun) offerNext(number int) {
	next := -1
	for place, each := range q.deferred {
		if each.pullRequest == number && (next < 0 || each.recEntered.Before(q.deferred[next].recEntered)) {
			next = place
		}
	}
	if next < 0 {
		return
	}
	q.waiting = append(q.waiting, q.deferred[next])
	q.deferred = slices.Delete(q.deferred, next, next+1)
}

// childLink is one parent link of the window read from the parent's side: the child, and the
// span the link stood over.
type childLink struct {
	child string
	from  time.Time
	to    time.Time
}

// blockLink is one blocked_by link of the window read from the blocker's side: the issue whose
// start waits on it, and the span the link stood over.
type blockLink struct {
	waiter string
	from   time.Time
	to     time.Time
}

// run is one run of one window: its clock, its events, and the state of its issues and queues.
type run struct {
	w   window.Window
	end time.Time
	// incomplete is an unavailable native fact that could change a release or promotion.
	// No numeric result is returned from a run that reaches such a judgement.
	incomplete     *window.UnreadableInput
	unknownFlights []unresolvedFlight

	admission AdmissionRule
	merge     MergeRule
	priority  PriorityRule
	// stops says the admission rule stops the work under way for a wait of some kind, which
	// no run asks twice: a rule that stops it for none is asked of no issue at any pass.
	stops bool
	// holdsStarted says an open child holds a parent whose phases have started, which it does
	// only by stopping the phase under way (AdmissionRule.WaitStopsPhase): the daemon's own move
	// into awaiting_children (record.StartedParents). Under a rule that stops no phase for it,
	// an open child holds only the first worker phase of a parent standing at admitted,
	// as the v19..v22 policies did (record.ChildrenFirstCandidates at their tags).
	holdsStarted bool
	// criteriaJoins says a criteria row a tree root's architect registered joins the steps the
	// tree's design gate waits on (slotRule.criteriaJoinsGate, gateAt), as the daemon's own rule
	// and the four frozen v26 policies read them (record.TreeSteps). A caller's opaque
	// rule joins none.
	criteriaJoins bool
	draws         draws
	// conflicts is the run's conflict oracle: the answer to each conflict question it meets,
	// and the count of each kind of decision its result gives (R2).
	conflicts *conflicts

	now    time.Time
	events eventQueue
	seq    uint64

	// keys is every issue of the window in one order, so that nothing the run does reads a map
	// in the order Go walks it.
	keys   []string
	issues map[string]*issueRun
	repos  []string
	queues map[string]*queueRun
	// pullsByNumber is each repository's pull requests by number, read once: the first the
	// record holds of a number, as a walk of the record in its own order answers with
	// (run.pullOf).
	pullsByNumber map[string]map[int]*window.PullRequest
	// children is each issue's children by the parent links of the window, and blocking each
	// issue's waiters by its blocked_by links.
	children map[string][]childLink
	blocking map[string][]blockLink
	// signals is the window's record of the signals of R11 as this run reads them, with the
	// state the run's own work adds to them, and idle the scratch the idle signal's holders
	// are read into, so that no pass allocates one.
	signals *signalsRun
	idle    []time.Time
	// deadline is the moment a pass of kind deadline is scheduled at, so that a rule naming the
	// same moment at each pass gets one pass.
	deadline time.Time
	// scenario is what the run gives the work of an issue the record never started, donors how
	// many issues of the window its draws read the work of, and drawn how many issues took
	// work it drew (R2).
	scenario Scenario
	donors   int
	drawn    int
	// slowdown is the factor f of R3, flying how many issues the run has in flight at its
	// moment, flights each stretch the record shows each issue in flight over, by its key, and
	// inFlight how many the record shows in flight from each of its own moments: what a
	// segment's length is scaled by at its start (slowed).
	slowdown float64
	flying   int
	flights  map[string][]window.Span
	inFlight []flightAt
	// rule is the run's admission rule as the simulator's own value, and shaped says it is
	// one: the loop reads the fields of that value that shape work rather than slots, and a
	// rule of a caller's own, which holds none of them, shapes nothing.
	rule   slotRule
	shaped bool
	// bound is each issue the run last bound a slot of to an approval (run.bindAt), which
	// accountBindings walks at each pass; an issue whose binding has ended since leaves it there.
	bound []*issueRun
	// recorded is the rule each part of the window names, by the part's own name: the rule
	// the record was written under, which the fields that shape recorded work act only where
	// the run's own rule differs from.
	recorded map[string]slotRule
	// loops is the conflict loops a decision draws the loop it adds from, and ownLoops says
	// they are the window's own rather than the models' (Options.Loops).
	loops    []ConflictLoop
	ownLoops bool
	// lengths is where the run takes each length and outcome of the work from in place of the
	// record, nil for a run that keeps the record's own, and drew how many draws it made of
	// each kind (Report.Distributions).
	lengths Lengths
	drew    map[Drawn]int
	load    *LoadModel
	// answers is each ask's one absolute sampled answer moment, keyed by its Dispatch ID,
	// shared by the person piece and approvals signal, including signal-only asks.
	answers map[string]time.Time
	// order is each issue in the order of keys, and active the issues a pass, the record and
	// the end of held work can act on at the run's moment: those that hold a slot, run work,
	// have a start due, are in flight or have an end held, and those a change has left a
	// reading to take again (runreads.go). holders is the issues that hold one of the cap's
	// slots, which the idle signal reads, and heldEnds the issues whose end a rule holds
	// (endHeldPieces), each of which is active. facts is each moment of the window's record at
	// which a reading of an issue turns, in time order, crossed how many of them the run's
	// moment has reached, and wakes the moments of the run's own work at which one does.
	order    []*issueRun
	active   issueSet
	holders  issueSet
	heldEnds issueSet
	facts    []readingTurn
	crossed  int
	wakes    wakeQueue
	// waitsDirty holds the courses to read after every event of the current instant has
	// settled, so a tie is decided by the record's causes, not the loop's event order.
	waitsDirty issueSet
	// bases is the index of each repository's chain of base commits, which the conflict
	// questions of R2 read. holding is the holders the last pass handed its rule
	// (Pass.Holding), which stand while holdersRead says no holder and no holder's reading has
	// changed since; where holdersMoved says no issue took or gave back a slot since, only the
	// holders a change took the reading of back (holderDirty, marked in holderMarked) are read
	// again, each at its own place (issueRun.holding). line is the line the last pass read
	// before the priority rule ordered it, which stands while linesRead says no reading of any
	// issue has changed since. ordered is that line in the priority rule's order, which stands
	// while orderRead says the line read since holds the same readings of the same issues in
	// the same places (lineMarks), since the rule's order is a function of the line alone
	// (PriorityRule).
	bases        baseIndexes
	holding      []IssueState
	holdersRead  bool
	holdersMoved bool
	holderDirty  []*issueRun
	holderMarked issueSet
	line         []IssueState
	linesRead    bool
	lineMarks    []lineMark
	ordered      []IssueState
	orderRead    bool
	// frozenRankRound is D's promotion round within the admission pass.
	// Only its first line read can return a member from awaiting_children.
	frozenRankRound int
	// orderBuf is the copy of line the priority rule orders. lineIn is the issues of line,
	// and lineDirty the issues a change took back since the line was last read (marked in
	// lineMarked), whose places in it are read again (run.readLine).
	orderBuf   []IssueState
	lineIn     issueSet
	lineDirty  []*issueRun
	lineMarked issueSet
	// recordsRead says no reading of an issue has been taken back since the last record
	// (run.record), and stopsRead none since the last walk of the work a rule stops
	// (run.stopWork).
	recordsRead bool
	stopsRead   bool
	// daemonDown is each span of the window in which no pass of the daemon runs, in time order
	// (daemonDownSpans): each down span, and each process from its start to its first decision.
	// controlEdges is each end of each of those spans and of each pause of the project the
	// window holds, in time order, controlCrossed how many of them the run's moment has
	// reached, and down and paused whether such a span and a pause hold the run's moment, read
	// while controlRead says no edge has been crossed since (run.readControls).
	daemonDown     []window.Span
	controlEdges   []time.Time
	controlCrossed int
	down           bool
	paused         bool
	controlRead    bool
	// heldOver is each issue the run took out of the workflow while a down span of the daemon or
	// a pause of its project held the pass that gives its slot back, which keeps the slot until
	// the first pass that runs after it (run.releaseHeldOver).
	heldOver []*issueRun
	// quiet says the last pass of the simulator's own rule released and started nothing, at the
	// cap and the P0 bound quietCap and quietBound (run.pass).
	quiet      bool
	quietCap   int
	quietBound int
	// watchers is how many queues wait on some issue's work to move (queueRun.watching).
	watchers int
}

// newRun reads w into the state a run runs over, under the rules and the options given, whose
// slowdown factor prepare has read (slowdownOf).
func newRun(w window.Window, admission AdmissionRule, merge MergeRule, priority PriorityRule, opts Options) *run {
	r := &run{
		w:   w,
		end: w.End(),
		// The run's clock starts at the window's start: what the record shows before it is
		// the state the run enters there (run.enter), and no fact of the run falls before it.
		now:       w.From,
		admission: admission,
		merge:     merge,
		priority:  priority,
		stops:     admission.WaitStopsPhase(WaitLink) || admission.WaitStopsPhase(WaitChildren),
		draws:     newDraws(opts.Seed),
		issues:    make(map[string]*issueRun, len(w.Issues)),
		queues:    make(map[string]*queueRun, len(w.Repositories)),
		children:  map[string][]childLink{},
		blocking:  map[string][]blockLink{},
		scenario:  opts.Scenario,
		slowdown:  opts.Slowdown,
		bases:     baseIndexes{repos: w.Repositories},
		// The window's reader keeps its down spans and its boots as it read them; the run
		// reads the spans no pass runs in from both.
		daemonDown: daemonDownSpans(w),
		// No pass has read the holders yet.
		holdersMoved: true,
	}
	// A run of every seed reads what it reads of the window alone once for all of them; a run
	// of one seed reads its own.
	fitted := opts.fitted
	if fitted == nil {
		own := fitWindow(w, opts)
		fitted = &own
	}
	r.flights, r.inFlight = fitted.flights, fitted.inFlight
	r.unknownFlights = fitted.unknownFlights
	r.conflicts = newConflicts(opts.Conflicts, fitted.conflicts, r.draws.of(DrawConflict))
	r.rule, r.shaped = admission.(slotRule)
	r.holdsStarted = admission.WaitStopsPhase(WaitChildren)
	r.criteriaJoins = r.shaped && r.rule.criteriaJoinsGate
	r.recorded = recordedRules(w, opts.registry())
	r.loops, r.ownLoops = opts.Loops, opts.Loops == nil
	if r.ownLoops {
		r.loops = fitted.loops
	}
	r.lengths, r.drew = opts.Lengths, map[Drawn]int{}
	r.load = opts.Load
	r.keys = slices.Sorted(maps.Keys(w.Issues))
	for _, key := range r.keys {
		r.issues[key] = newIssueRun(w.Issues[key], r.end, fitted.turns[key])
	}
	r.dropRounds()
	r.drawWork()
	r.drawAnswers()
	r.drawLengths()
	r.signals = newSignalsRun(r)
	if r.signals.load != nil && r.load != nil && len(r.load.Incomplete) > 0 && r.incomplete == nil {
		input := r.load.Incomplete[0].Input
		r.incomplete = &input
	}
	for _, key := range r.keys {
		for _, link := range w.Issues[key].Parents {
			r.children[link.Parent] = append(r.children[link.Parent], childLink{child: key, from: link.From, to: link.To})
		}
		for _, link := range w.Issues[key].BlockedBy {
			r.blocking[link.Blocker] = append(r.blocking[link.Blocker], blockLink{waiter: key, from: link.From, to: link.To})
		}
	}
	r.repos = slices.Sorted(maps.Keys(w.Repositories))
	r.pullsByNumber = make(map[string]map[int]*window.PullRequest, len(r.repos))
	for _, name := range r.repos {
		pulls := w.Repositories[name].PullRequests
		byNumber := make(map[int]*window.PullRequest, len(pulls))
		for i := range pulls {
			if _, held := byNumber[pulls[i].Number]; !held {
				byNumber[pulls[i].Number] = &pulls[i]
			}
		}
		r.pullsByNumber[name] = byNumber
	}
	r.readQueues()
	r.readReady()
	r.readReads()
	r.readFrozenEntries()
	r.readOpenings()
	r.readFilings()
	// The facts of each issue's work are read into its stages first, so that work a rule
	// orders again carries them with it (moveRetro).
	r.shapeWork()
	r.scheduleFacts()
	r.scheduleRankReads()
	r.readReaders()
	r.enter()
	r.cross()
	return r
}

// readQueues reads each repository's merge queue stays: a stay that a stage of its issue's work
// the run plays holds (queueStage) is a fact of that work, which moves with it, and every other
// stay enters at the moment the record shows. A stay that ended before the window's start is the
// record's past, and one that stood in the queue at the start enters the run's queue there, at its
// place in the order the stays entered (queueEntry.standing), counted from the start by the issue
// whose stage holds it.
//
// A run that takes its outcomes from the models reads the first stay of each pull request of
// its own project alone: the models give each stay its outcome, and a pull request they
// remove enters the queue again at the moment they say (run.reEnter). Every stay of another
// project's pull request is read, since R5 takes those entries from the held-out window.
func (r *run) readQueues() {
	var standing []*queueEntry
	for _, name := range r.repos {
		queue := &queueRun{repo: name, merged: map[int]bool{}}
		r.queues[name] = queue
		r.readRanked(queue)
		for _, pull := range r.w.Repositories[name].PullRequests {
			iss := r.issues[pull.Issue]
			played := 0
			if iss != nil {
				played = r.playedFrom(iss)
			}
			for try, stay := range pull.QueueStays {
				if r.lengths != nil && try > 0 && !pull.OtherProject {
					break
				}
				entry := &queueEntry{
					repo: name, pullRequest: pull.Number, issue: pull.Issue, otherProject: pull.OtherProject,
					recEntered: stay.Entered, recExited: stay.Exited, merged: stay.Merged, cause: stay.ExitCause,
				}
				var held *stage
				if iss != nil {
					held = queueStage(iss, played, stay.Entered)
					iss.queueStays = append(iss.queueStays, entry)
				}
				past := !stay.Exited.IsZero() && !stay.Exited.After(r.w.From)
				if past && held == nil {
					continue
				}
				// Every stay of a stage is one of its obligations, whichever way the run reads
				// it below: the record's past, standing at the start, or placed by its work.
				if held != nil {
					entry.owner = iss
					held.stays = append(held.stays, entry)
				}
				if past {
					entry.offered, entry.exited = true, stay.Exited
					continue
				}
				if stay.Entered.Before(r.w.From) {
					entry.standing = true
					if held != nil {
						iss.inQueue++
						entry.counted = true
					}
					standing = append(standing, entry)
					continue
				}
				if held == nil || stay.Entered.Before(held.recBase) {
					// A stay begun before this stage's first work is no fact that work
					// can move. It keeps its recorded entry, even while owned.
					r.schedule(event{at: stay.Entered, kind: PassMerge, repo: name, enter: entry})
					continue
				}
				held.marks = append(held.marks, mark{rec: stay.Entered, entry: entry})
			}
		}
	}
	slices.SortStableFunc(standing, func(a, b *queueEntry) int { return a.recEntered.Compare(b.recEntered) })
	for _, entry := range standing {
		r.schedule(event{at: r.w.From, kind: PassMerge, repo: entry.repo, enter: entry})
	}
}

// readRanked reads what the delivery order of a queue's repository places (run.ranks): each
// issue of the window a pull request of the repository is of, once, in the order the record
// first names it, and the pull requests of each issue, which the explicit merge order a merge
// rule reads names (run.predecessors).
func (r *run) readRanked(queue *queueRun) {
	pulls := r.w.Repositories[queue.repo].PullRequests
	queue.ofIssue = make(map[string][]int, len(pulls))
	queue.rankedAt = map[*issueRun]int{}
	for _, pull := range pulls {
		if pull.Issue == "" {
			continue
		}
		queue.ofIssue[pull.Issue] = append(queue.ofIssue[pull.Issue], pull.Number)
		iss := r.issues[pull.Issue]
		if iss == nil || len(queue.ofIssue[pull.Issue]) > 1 {
			continue
		}
		queue.rankedAt[iss] = len(queue.ranked)
		queue.ranked = append(queue.ranked, iss)
		iss.ranked = append(iss.ranked, queue)
	}
	queue.versions = make([]uint64, len(queue.ranked))
}

// readReady reads the merger's ready marks of each issue as facts of the work that holds them:
// the mark falls inside the issue's work in merging, so a rule that moves that work moves the
// mark with it, and a rule that gives the slot back at the mark gives it back where the run's
// own work puts it. A mark of an issue the run runs no work of falls at the moment the record
// shows.
func (r *run) readReady() {
	for _, key := range r.keys {
		iss := r.issues[key]
		for _, ready := range iss.in.Timeline.Ready {
			if len(iss.stages) == 0 {
				r.schedule(event{at: ready, kind: PassReady, issue: key})
				continue
			}
			stage := markStage(iss, ready)
			stage.marks = append(stage.marks, mark{rec: ready, ready: true})
		}
	}
}

// readReads reads each recorded read of a pull request's merge state as a fact of the work of
// the issue whose read it is: a rule that moves that work moves the read with it, and the run
// answers the read where the work puts it (decideRead). A read at the recorded end of a piece of
// that work is the read the move that ended the piece answered (mark.ends), which the run
// answers as that piece ends, a piece that ends at the window's start itself included, which
// ends in the run's first instant (run.enterStage). A read of an issue the run runs no work of
// falls at the moment the record shows. A read before the window's start is the record's past,
// which the state the run enters there holds (run.enter), and no run answers it.
func (r *run) readReads() {
	for _, key := range r.keys {
		iss := r.issues[key]
		for at := range iss.in.Timeline.MergeStateReads {
			read := &iss.in.Timeline.MergeStateReads[at]
			if read.At.Before(r.w.From) {
				continue
			}
			if len(iss.stages) == 0 {
				r.schedule(event{at: read.At, kind: PassMergeState, issue: key, read: read})
				continue
			}
			stage := markStage(iss, read.At)
			ended := slices.IndexFunc(stage.pieces, func(each piece) bool {
				return each.spans() && each.recEnd.Equal(read.At)
			})
			if ended >= 0 {
				stage.pieces[ended].readAtEnd = true
			}
			// A no-worker visit can send the work back after the preceding segment
			// ended. Its own read belongs to that move, not to an unrelated gap.
			back := ended < 0 && r.lengths == nil && slices.ContainsFunc(stage.pieces, func(each piece) bool {
				return each.backAt.Equal(read.At)
			})
			stage.marks = append(stage.marks, mark{rec: read.At, read: read, ends: ended >= 0 || back})
		}
	}
}

// readFilings reads each child a parent of the window filed as a fact of that parent's work: the
// child comes into being when that work reaches the filing, and reaches the line at the arrival
// the filing gives it, so a rule that moves the parent's start moves both (R2). A child the
// record shows no work of comes into being at that filing too, and holds its parent from then on
// (run.childOpen). A child the filing created, rather than moved from another parent, stands as
// it was created from the run's filing to the moment the record shows it created
// (issueRun.factsAt), wherever the run places that filing. A child filed before its parent's
// work began arrives on its own, and so does one filed before the window's start, whose filing
// is the record's past (run.enter).
func (r *run) readFilings() {
	for _, key := range r.keys {
		parent := r.issues[key]
		for _, filing := range parent.in.Children {
			child, runs := r.issues[filing.Child]
			stage := filingStage(parent, filing.At)
			if !runs || stage == nil || filing.At.Before(stage.recBase) || filing.At.Before(r.w.From) {
				continue
			}
			// Reparenting an issue that already reached the line changes its parent
			// link, not its birth or any generation's arrival.
			if filing.Moved && !child.recArrival.IsZero() && child.recArrival.Before(filing.At) {
				continue
			}
			if !stage.recBase.Before(r.w.From) {
				missing := slices.IndexFunc(parent.in.Timeline.Workflow, func(span window.WorkflowSpan) bool {
					return span.State == window.WorkflowAnchorUnknown && standing(span.From, span.To, filing.At) &&
						(stage.entry == nil || span.Generation == stage.entry.Generation)
				})
				if missing >= 0 {
					if r.incomplete == nil {
						span := parent.in.Timeline.Workflow[missing]
						r.incomplete = &window.UnreadableInput{Kind: "filing-anchor", Subject: key,
							Reason: "unestablished-start", Detail: span.Field + " before " + span.From.Format(time.RFC3339Nano)}
					}
					continue
				}
			}
			stage.marks = append(stage.marks, mark{rec: filing.At, child: filing.Child})
			child.filed = true
			if !filing.Moved && child.born.IsZero() {
				child.born = filing.At
			}
			if len(child.stages) > 0 {
				child.stages[0].arrive, child.dueAt = time.Time{}, time.Time{}
			}
		}
	}
	for _, key := range r.keys {
		for _, stage := range r.issues[key].stages {
			slices.SortStableFunc(stage.marks, func(a, b mark) int { return a.rec.Compare(b.rec) })
		}
	}
}

// filingStage resolves the recorded generation before looking for its work.
// Unlike ready/read/queue marks, a filing cannot borrow an older closed run or
// the next retained piece when its own generation has no work.
func filingStage(iss *issueRun, at time.Time) *stage {
	entry := entryAt(iss.in, at)
	for place := len(iss.stages) - 1; place >= 0; place-- {
		each := iss.stages[place]
		if each.entry != entry || at.Before(each.recBase) ||
			!each.exit.IsZero() && !at.Before(each.exit) {
			continue
		}
		if leftByRecord(iss.in, at) {
			return nil
		}
		return each
	}
	return nil
}

// markStage is the stage of iss whose work holds the recorded moment rec: the last stage that
// began at or before it, and the first where every stage began after it.
func markStage(iss *issueRun, rec time.Time) *stage {
	if len(iss.stages) == 0 {
		return nil
	}
	at := len(iss.stages) - 1
	for at > 0 && rec.Before(iss.stages[at].recBase) {
		at--
	}
	return iss.stages[at]
}

// queueStage is the stage of iss whose life holds a queue stay that entered at rec, nil where
// no stage the run plays holds it; played is the first stage the run plays (run.playedFrom).
// Its life runs from its arrival, or its first work where that comes first, to its recorded
// workflow exit. Each stay in that life is an obligation, but only one begun at or after its
// first recorded work is a fact that work places; an earlier stay enters at its recorded moment
// (run.readQueues). A stay after a stage's exit and before the next stage's arrival belongs to
// no stage. Drawn work holds every stay because it has no recorded work to bound them by.
func queueStage(iss *issueRun, played int, rec time.Time) *stage {
	if len(iss.stages) == 0 || len(iss.in.Timeline.Segments) == 0 {
		return markStage(iss, rec)
	}
	at := 0
	for place, each := range iss.stages {
		opens := each.recBase
		if !each.arrive.IsZero() && each.arrive.Before(opens) {
			opens = each.arrive
		}
		if !rec.Before(opens) {
			at = place
		}
	}
	held := iss.stages[at]
	if at < played || (!held.exit.IsZero() && rec.After(held.exit)) {
		return nil
	}
	return held
}

// scheduleFacts puts every fact of the window that can change what admission decides on the
// heap: each arrival and reopen, each link taken up or off, each fact of a design gate, each
// hold, each entry and each move of an entry into another tree, each leave and linger of a tree
// root in a generation the run runs no work of, each change of a priority or a rank, each ask
// opened and answered, the first decision of each boot, the end of each span in which no pass of
// the daemon runs and of each pause of the project, and the tick the deployment woke on. A fact
// before the window's start stands in the state the run enters there (run.enter) and makes no
// pass of its own, but for an arrival, whose issue stands in the line at the start and arrives
// there.
func (r *run) scheduleFacts() {
	for _, key := range r.keys {
		iss := r.issues[key]
		for _, stage := range iss.stages {
			arrive := stage.arrive
			if !arrive.IsZero() && arrive.Before(r.w.From) {
				arrive = r.w.From
			}
			r.schedule(event{at: arrive, kind: PassArrival, issue: key})
		}
		for _, link := range iss.in.BlockedBy {
			r.schedule(event{at: link.From, kind: PassLink, issue: key})
			r.schedule(event{at: link.To, kind: PassLink, issue: key})
		}
		for _, link := range iss.in.Parents {
			r.schedule(event{at: link.From, kind: PassLink, issue: key})
			r.schedule(event{at: link.To, kind: PassLink, issue: key})
		}
		for _, gate := range iss.in.Gates {
			r.schedule(event{at: gate.At, kind: PassGate, issue: key})
		}
		for _, hold := range iss.in.Holds {
			r.schedule(event{at: hold.Start, kind: PassHold, issue: key})
			r.schedule(event{at: hold.End, kind: PassHold, issue: key})
		}
		// An entry and a move into another tree turn the tree an issue stands in, and the
		// generation of the gate of the tree it roots. The run takes an issue out of the
		// workflow and back by the work it runs of it (run.treeStopped), and at the moments its
		// record gives in a generation it runs no work of.
		treeFacts := entryFacts(iss.in)
		for _, at := range treeFacts {
			r.schedule(event{at: at, kind: PassTree, issue: key})
		}
		for _, span := range iss.in.Timeline.Workflow {
			r.schedule(event{at: span.From, kind: PassTree, issue: key})
			r.schedule(event{at: span.To, kind: PassTree, issue: key})
		}
		if r.nativeRootWaits() {
			for _, handover := range iss.in.Timeline.Handovers {
				if !slices.ContainsFunc(treeFacts, handover.At.Equal) {
					r.schedule(event{at: handover.At, kind: PassTree, issue: key})
				}
			}
		}
		// Foreign Dispatch events never reach this daemon's mirror. Keep their exit
		// observations for measurement, but leave admission to the next ordinary pass.
		exitKind := PassTree
		if iss.in.Project != r.w.Project {
			exitKind = passMeasure
		}
		for _, at := range iss.recordedExits() {
			r.schedule(event{at: at, kind: exitKind, issue: key})
		}
		r.verifyingFacts(iss, func(at time.Time) {
			r.schedule(event{at: at, kind: PassTree, issue: key})
		})
		for _, priority := range iss.in.Priority {
			r.schedule(event{at: priority.At, kind: PassPriority, issue: key})
		}
		for _, priority := range iss.in.ResolvedPriority {
			r.schedule(event{at: priority.At, kind: PassPriority, issue: key})
		}
		for _, rank := range iss.in.Rank {
			r.schedule(event{at: rank.At, kind: PassPriority, issue: key})
		}
	}
	for _, fact := range r.signals.asks {
		kind := PassWaitStart
		if fact.event.Kind == signals.AskAnswered {
			kind = PassWaitEnd
		}
		r.schedule(event{at: fact.at, kind: kind, issue: fact.event.Issue})
	}
	// No pass runs while the daemon is down or a process of it initializes (run.daemonDown), so
	// the first pass after each such span runs at its end.
	for _, span := range r.daemonDown {
		r.schedule(event{at: span.To, kind: PassBoot})
	}
	// The resume of a pause applies one pass of its own at the pause's end, whether or not a
	// boot or a tick falls then; a pause the window's reach never ends has none (schedule).
	for _, pause := range r.w.Pauses {
		r.schedule(event{at: pause.To, kind: PassResume})
	}
	for _, boot := range r.w.Boots {
		r.schedule(event{at: firstDecision(boot), kind: PassBoot})
	}
	if tick := time.Duration(r.w.TickInterval); tick > 0 {
		for moment := r.w.From; moment.Before(r.end); moment = moment.Add(tick) {
			r.schedule(event{at: moment, kind: PassTick})
		}
	}
}

// schedule puts an event on the heap, leaving out one with no moment of its own, one that falls
// before the window's start, whose fact the state the run enters there holds (run.enter), and
// one that falls at or after the end of the window's reach, which no run reaches. An event the
// run has already passed falls at the moment the run stands at.
func (r *run) schedule(ev event) {
	if ev.at.IsZero() || ev.at.Before(r.w.From) || !ev.at.Before(r.end) {
		return
	}
	if ev.at.Before(r.now) {
		ev.at = r.now
	}
	r.seq++
	ev.seq, ev.place = r.seq, kindOrder[ev.kind]
	r.events.push(ev)
}

// loop runs the window: it takes each event in turn, moves the clock to it, applies it, runs
// an admission pass of its kind in the same instant, and records where each issue stands from
// that instant on, which the measures of R4 read (run.record).
func (r *run) loop() error {
	if load := r.signals.load; load != nil && (load.model.Tokens > 0 || load.model.Kills > 0) {
		r.requireFlightHistory(load.from, r.now.Add(time.Nanosecond), true)
	}
	for len(r.events) > 0 && r.incomplete == nil {
		ev := r.events.pop()
		if !ev.at.Before(r.end) {
			return nil
		}
		if ev.at.After(r.now) {
			r.recordWaits()
			if r.signals.load != nil {
				if load := r.signals.load; (load.model.Tokens > 0 || load.model.Kills > 0) &&
					!r.requireFlightHistory(r.now, ev.at, false) {
					break
				}
				r.signals.load.advance(ev.at, r.flying)
				r.signals.kills = r.signals.load.kills
			}
			r.now = ev.at
			r.cross()
		}
		if !r.apply(ev) {
			continue
		}
		// The stop of the work a rule stops for a wait is a move of the daemon's pass (admit's
		// childrenWaits), and the run stops the work of a tree that has stopped at the pass that
		// gives back that tree's slots (suspendStoppedTrees), so a span in which no pass of the
		// daemon runs and a pause of its project hold both with the rest of the pass.
		if !r.passHeld() {
			r.suspendStoppedTrees()
			if r.stops {
				r.stopWork()
			}
		}
		switch ev.kind {
		case passLeave, passSendBack:
			ev.kind = PassSegment
		case passFiling:
			ev.kind = PassArrival
		case passMeasure:
			ev.kind = PassLink
		}
		r.pass(ev.kind)
		r.record()
	}
	r.recordWaits()
	if input := r.incomplete; input != nil {
		return fmt.Errorf("sim: incomplete input %s %s: %s (%s)", input.Kind, input.Subject, input.Reason, input.Detail)
	}
	return nil
}

// apply does what an event says and answers whether a pass follows it: a fact of a piece of work
// that a wait has stopped since is stale and does nothing. Every other fact of the window is
// read where it is needed, from the window itself, so the event has only to wake the pass, but
// for a tree root's re-admission while the project is paused, which gives back its tree's slots
// under a rule that says so (releaseReadmittedTree). The start or the end of a turn, and the end
// of the idle period of a pod, change nothing a rule reads, so no pass follows them, nor does a
// measurement but for a blocker's turn under a link of the run's work (linkTurned). A filing a
// parent's work made brings its child into being (fileChild); the child's arrival, which no later
// work of the parent takes back, only wakes the pass.
func (r *run) apply(ev event) bool {
	switch ev.kind {
	case passMeasure:
		if r.linkTurned(ev.issue) {
			return true
		}
		r.record()
		return false
	case passTurn:
		iss := r.issues[ev.issue]
		if iss != nil && iss.running && !iss.heldEnd && iss.gen == ev.gen {
			r.turnMoved(iss)
		}
		return false
	case passPod:
		if iss := r.issues[ev.issue]; iss != nil {
			r.podIdle(iss)
		}
		return false
	case passLeave:
		iss := r.issues[ev.issue]
		if iss == nil || iss.gen != ev.gen {
			return false
		}
		r.leaveIfOver(iss)
	case PassSegment:
		iss := r.issues[ev.issue]
		if iss == nil || !iss.running || iss.gen != ev.gen {
			return false
		}
		r.endPiece(iss)
	case passSendBack:
		iss := r.issues[ev.issue]
		if iss == nil || iss.current() != ev.back {
			return false
		}
		return r.endSendBack(iss, ev.backAt)
	case passFiling:
		if !r.placed(ev) {
			return false
		}
		r.fileChild(ev.issue, r.now.Add(ev.arrives))
	case PassPull:
		// A pull request opened after the approval of the issue's head ends that binding, and
		// replaces any earlier merge of another pull request.
		iss := r.issues[ev.issue]
		if iss == nil || !r.placed(ev) {
			return false
		}
		if len(iss.frozenConflicts) > 0 {
			r.forgetFrozenHeads(iss, cmp.Or(workAt(iss, r.now), r.now))
		}
		if !iss.bound {
			iss.mergedEarly = false
			return false
		}
		r.unbind(iss)
		r.touch(iss)
	case PassReady:
		iss := r.issues[ev.issue]
		if iss == nil || !r.placed(ev) {
			return false
		}
		iss.ready = true
		r.touch(iss)
	case passPhaseEntry:
		iss := r.issues[ev.issue]
		if iss == nil || iss.current() != ev.entryStage || !r.placed(ev) {
			return false
		}
		return r.frozenPhaseEntry(iss, ev.phaseEntry)
	case PassMergeState:
		iss := r.issues[ev.issue]
		if iss == nil || !r.placed(ev) {
			return false
		}
		// A read of the stretch after a piece that the start of the next piece decided already
		// is decided no second time (decideGapReads).
		if ev.source != "" && ev.gen == 0 && !iss.takeGapRead(ev.read) {
			return false
		}
		// The answer moves nothing an admission rule reads, so a pass follows it only where
		// the answer moved the issue's work (R2).
		return r.decideRead(iss, ev.read, false, nil)
	case PassTree:
		// The re-admission of a tree's root while the project is paused gives back the slots of
		// its tree under a rule whose daemon does so (run.releaseReadmittedTree).
		if iss := r.issues[ev.issue]; iss != nil {
			r.releaseReadmittedTree(iss)
		}
	case PassMerge:
		queue := r.queues[ev.repo]
		if queue == nil {
			return false
		}
		if ev.enter != nil {
			if !r.placed(ev) {
				return false
			}
			r.offerEntry(ev.enter)
			return true
		}
		if queue.wake.Equal(ev.at) {
			queue.wake = time.Time{}
		}
		r.stepQueue(queue)
	}
	return true
}

// placed says whether the work that placed a fact still stands behind it: a fact a piece of
// work placed (its generation, from 1 up) is stale once a wait or a loop the run added has
// stopped that piece, and a fact no work of the run placed, or one placed from a piece's end
// before the next piece (generation 0, finishPiece), stands whatever the work does: no later
// stop can unmake work already done.
func (r *run) placed(ev event) bool {
	if ev.source == "" || ev.gen == 0 {
		return true
	}
	source := r.issues[ev.source]
	return source != nil && source.gen == ev.gen
}

// pass runs one admission pass: the rule is given the cap and the P0 bound in force, the issues
// holding a slot and the line of issues that wait for one, in the priority rule's order, and
// the run does what it answers, releases first. A down span of the daemon and a pause of its
// project each hold the pass whole, so each holds every start and every release the pass would
// make (assumptions 19 and 32), and the first pass that runs after either gives back first the
// slots it held past the exit of their issues (releaseHeldOver), as the daemon's pass releases
// before it promotes. The piece of work whose end a rule held and holds no longer ends first, so
// that the pass reads where its issue stands now (endHeldPieces).
//
// The line holds two kinds of issue, as the daemon's own does: one whose next start has fallen
// due, and one whose work goes on while it holds none of the cap's slots, which gave its slot
// back for a wait that stopped nothing of its work (admit's releaseSlotsForWaits,
// record.LineWaitingOnIssue). A pass that names the second hands it a slot and leaves its work
// where it stands.
func (r *run) pass(kind PassKind) {
	r.endHeldPieces()
	if r.passHeld() {
		return
	}
	r.releaseHeldOver()
	if r.binds() {
		r.accountBindings()
	}
	if r.shaped && r.rule.dispatchRank {
		r.frozenRankRound = 0
	}
	p := Pass{
		At:      r.now,
		Kind:    kind,
		Cap:     r.capAt(r.now),
		P0Bound: r.boundAt(r.now),
		Draw:    r.draws.of(DrawAdmission),
		Signals: Signals{run: r, at: r.now},
	}
	moved := r.readPassLine(&p)
	if r.incomplete != nil {
		return
	}
	// The simulator's own rule, admitting by no signal, decides a pass by its holders, its
	// line, its cap and its P0 bound alone: a pass that reads what the last one read, which
	// released and started nothing, releases and starts nothing either, and asks for no
	// deadline.
	if r.quiet && !moved && p.Cap == r.quietCap && p.P0Bound == r.quietBound {
		return
	}
	decision := r.admission.Pass(p)
	r.quiet = r.shaped && !r.rule.dispatchRank && r.rule.signals == signals.Off && len(decision.Release) == 0 && len(decision.Start) == 0
	r.quietCap, r.quietBound = p.Cap, p.P0Bound
	for _, key := range decision.Release {
		iss := r.issues[key]
		if iss == nil {
			continue
		}
		// A slot given back because the issue's tree stopped is no release for a wait: the
		// issue needs none, and stands in the line for none, until its tree comes back.
		kind, _ := r.waitingOn(iss)
		r.releaseSlot(iss, kind != "" && !r.treeStopped(r.treeOf(iss)))
	}
	for {
		if r.shaped && r.rule.dispatchRank {
			// D gates promotion only. Recheck independent starts in each round:
			// opening a carried tree can release its members from their gate wait.
			for _, state := range r.line {
				iss := r.issues[state.Key]
				if !state.Waiting && r.frozenRankIndependent(iss, state) {
					r.startIssue(state.Key, false)
				}
			}
		}
		opened := false
		for _, start := range decision.Start {
			if r.startIssue(start.Key, start.Slot) {
				opened = true
			}
		}
		if !opened {
			break
		}
		// Opening the lifecycle releases its carried phase workers and, under an open
		// document gate, its first worker starts. Re-read in this pass without releasing
		// rows twice (native startMidPhaseMembers and promoteHolds' opened round).
		if r.shaped && r.rule.dispatchRank {
			r.frozenRankRound++
		}
		r.readPassLine(&p)
		if r.incomplete != nil {
			return
		}
		decision = r.rule.promote(p)
	}
	if next := r.admission.NextDeadline(p); next.After(r.now) && !next.Equal(r.deadline) {
		r.deadline = next
		r.schedule(event{at: next, kind: PassDeadline})
	}
}

// readPassLine shares the cached holders and ordered line between native promotion rounds.
func (r *run) readPassLine(p *Pass) bool {
	moved := false
	if !r.linesRead {
		if !r.holdersRead {
			r.readHolders()
			moved = true
		}
		r.readLine()
		r.holdersRead, r.linesRead = true, true
	}
	p.Holding = nil
	if len(r.holding) > 0 {
		p.Holding = r.holding
	}
	if r.shaped && r.rule.dispatchRank {
		r.applyFrozenRank(p)
		return true
	}
	if !r.orderRead {
		var line []IssueState
		if len(r.line) > 0 {
			line = append(r.orderBuf[:0], r.line...)
			r.orderBuf = line
		}
		r.ordered = r.priority.Order(line)
		r.orderRead, moved = true, true
	}
	p.Line = r.ordered
	return moved
}

// stateOf is what a rule reads of one issue at the run's moment, waiting being what holds the
// issue there (waitingOn): its own facts, the root of the tree the daemon's record names it in
// with that root's board rank, and the issues whose start waits on it, which a rule under which a
// start prerequisite takes the rank of the work it blocks reads.
func (r *run) stateOf(iss *issueRun, waiting string) IssueState {
	return r.stateIn(iss, waiting, 0, nil)
}

// stateIn is stateOf of an issue standing depth links down a chain of blocked_by links, seen
// holding the issues already read on that chain: a chain that comes back on itself reads each
// of its issues once, and one longer than the chain Dispatch walks (raw.AncestorLevels) lends no
// further, as no window the record holds carries one. The set is made at the first link the
// chain goes down, since most issues block none: the issue the chain stands at is on it
// whether the set holds it or not. Each link is the waiter's own fact, read as waitingOn reads
// it (issueRun.factsAt), so a blocker takes the rank of the work its links hold at the run's
// moment and of no other.
func (r *run) stateIn(iss *issueRun, waiting string, depth int, seen map[string]bool) IssueState {
	state := r.lineFields(iss)
	state.Waiting, state.WaitKind = waiting != "", waiting
	if depth >= raw.AncestorLevels {
		return state
	}
	for _, link := range r.blocking[iss.key] {
		waiter, runs := r.issues[link.waiter]
		if !runs || link.waiter == iss.key || seen[link.waiter] || !standing(link.from, link.to, waiter.factsAt(r.now)) {
			continue
		}
		if !waiter.exists(r.now) || r.finished(link.waiter) {
			continue
		}
		// Every waiter keeps its readings (run.readReaders), and one whose whole chain this
		// walk reaches reads here as it reads at the top of a chain of its own, which it keeps.
		waiterWait, _ := r.heldOf(waiter)
		if depth+1+waiter.height <= raw.AncestorLevels {
			state.Blocking = append(state.Blocking, r.keptState(waiter, waiterWait))
			continue
		}
		if seen == nil {
			seen = map[string]bool{iss.key: true}
		}
		seen[link.waiter] = true
		state.Blocking = append(state.Blocking, r.stateIn(waiter, waiterWait, depth+1, seen))
		delete(seen, link.waiter)
	}
	return state
}

// lineFields is what a rule reads of one issue at the run's moment but for what holds it and the
// issues whose start waits on it: its own facts, the root of the tree the daemon's record names
// it in with that root's board rank (treeOf), which the daemon's line orders the work that never
// started by (record's starting part, by byKey[Tree] at legion-v19.57.3, legion-v20.42.5,
// legion-v22.14.1 and today), and whether that tree has stopped.
func (r *run) lineFields(iss *issueRun) IssueState {
	root := r.treeOf(iss)
	// The moment on the state is the moment of the start the issue waits to make: an issue
	// with no work left to run waits to make none, and one whose work goes on while it holds
	// no slot waits at the moment its slot was taken away for the wait, which is where the
	// daemon's line stands it (record.Issue.ReleasedForWaitAt, record.LineEntry.Since).
	due := time.Time{}
	switch {
	case iss.worksWithoutSlot():
		due = iss.givenAt
	case !iss.running && !iss.workOver():
		due = iss.dueAt
	}
	_, held := r.retroHold(iss)
	// A child the run brought into being before the record created it reads the priority and
	// the rank it was created with until then (issueRun.factsAt).
	facts := iss.factsAt(r.now)
	queued := r.carriedRootQueued(iss)
	return IssueState{
		Key:      iss.key,
		Project:  iss.in.Project,
		Phase:    iss.standsAt(),
		Priority: priorityOf(iss.in, facts),
		Rank:     rankOf(iss.in, facts),
		Root:     root,
		RootRank: r.rankOf(root),
		Arrived:  iss.arrived(),
		// The issue has run work since it arrived, so its next start is work coming back: the
		// daemon's line stands it in the returned part of its band, ahead of the issues whose
		// first phase has never started (record.PartReturned, record.Waiting, which stands a
		// tree's own root there and a child, a queued root and a re-admitted issue in the
		// starting part, each of which the run reads as having started nothing).
		Returned:        iss.started && !queued,
		Due:             due,
		WaitKeepsSlot:   r.nativeRootWaits() && r.waitKeepsSlot(iss, root, queued),
		Ready:           iss.ready,
		Slot:            iss.slot,
		Since:           iss.slotSince,
		TreeStopped:     r.treeStopped(root),
		Bound:           iss.bound,
		HeldForChildren: held,
	}
}

// waitKeepsSlot reads the native exclusions before either issue wait can release a row.
// This judgement is separate from waitingOn: keeping a row changes neither the next start's
// blockers nor the waits the scorecard measures.
func (r *run) waitKeepsSlot(iss *issueRun, root string, queued bool) bool {
	if iss.awaitingPersonResume() {
		return true
	}
	if root == iss.key && iss.standsAtAdmitted() && !r.gateStateOf(root).everOpened {
		return true
	}
	return queued
}

// nativeRootWaits says whether the run reads native root-wait and promotion state.
func (r *run) nativeRootWaits() bool { return r.shaped && r.rule.rootWaitKeepsSlot }

// carriedRootQueued is the part of frozen QueuedRoot/ran that a carried slot needs:
// handed over, its own tree, todo, not awaiting a person, and a still-set HandedOverFrom.
// A root with no carried run before its gate's first opening is covered separately above.
func (r *run) carriedRootQueued(iss *issueRun) bool {
	if !r.nativeRootWaits() {
		return false
	}
	if !iss.rootQueueRead {
		iss.rootQueued = r.readCarriedRootQueued(iss)
		iss.rootQueueRead = true
	}
	return iss.rootQueued
}

func (r *run) readCarriedRootQueued(iss *issueRun) bool {
	if r.treeOf(iss) != iss.key || iss.awaitingPersonResume() || r.treeStopped(iss.key) {
		return false
	}
	handover, known := r.rootHandover(iss)
	iss.rootQueuedAt = handover.At
	if handover.At.IsZero() || iss.rootPromotedFor.Equal(handover.At) {
		return false
	}
	labels := inForce(iss.in.Labels, iss.factsAt(r.now), func(s window.LabelsAt) (time.Time, window.LabelsAt) { return s.At, s })
	if labels.At.After(handover.At) && !slices.ContainsFunc(labels.Labels, func(label string) bool {
		return strings.EqualFold(label, candidateLabel)
	}) {
		return false
	}
	status := r.statusOf(iss)
	// readmit writes todo synchronously. A later Dispatch observation may change it, but an
	// older in_progress echo cannot erase the handover the native transaction just recorded.
	if status.At.After(handover.At) && status.Status != candidateStatus {
		return false
	}
	if !known {
		if r.incomplete == nil {
			input := window.UnknownInitialHandover(iss.key, handover.At, r.now)
			r.incomplete = &input
		}
		return false
	}
	return handover.From != ""
}

// statusOf includes the synchronous native status writes that Dispatch echoes later:
// readmit writes todo and the simulator's own promotion writes in_progress. Both are fenced
// by the applicable entry. No later recorded echo is used to time a simulated promotion.
func (r *run) statusOf(iss *issueRun) window.StatusAt {
	status := inForce(iss.in.Status, iss.factsAt(r.now), func(s window.StatusAt) (time.Time, window.StatusAt) { return s.At, s })
	if !r.nativeRootWaits() || len(iss.in.Timeline.Handovers) == 0 && iss.rootActiveAt.IsZero() {
		return status
	}
	entry := iss.entryAt(r.now)
	if entry == nil {
		return status
	}
	for _, fact := range iss.in.Timeline.Handovers {
		if !fact.At.Before(entry.At) && !fact.At.After(r.now) && fact.At.After(status.At) {
			status = window.StatusAt{At: fact.At, Status: candidateStatus}
		}
	}
	if !iss.rootActiveAt.Before(entry.At) && !iss.rootActiveAt.Before(status.At) {
		status = window.StatusAt{At: iss.rootActiveAt, Status: "in_progress"}
	}
	return status
}

// rootHandover reads the source-fenced HandedOverFrom mark. A within-window set is known and
// this run owns its clear. A self-readmission does not clear an earlier mark. A pre-window set
// needs a native clear or proof that promotion still required an ungranted slot; legacy
// ownership identifies a possible mark without pretending to establish its state.
func (r *run) rootHandover(iss *issueRun) (window.RootHandover, bool) {
	entry := iss.entryAt(r.now)
	if entry == nil {
		return window.RootHandover{}, true
	}
	var handover window.RootHandover
	for _, fact := range iss.in.Timeline.Handovers {
		if fact.From != iss.key && !fact.At.After(r.now) && !fact.At.Before(handover.At) {
			handover = fact
		}
	}
	evidenced := !handover.At.IsZero()
	if !evidenced {
		handover = window.OwnershipHandover(iss.key, iss.in.Timeline.Entries, entry, r.now)
		if handover.At.IsZero() {
			return handover, true
		}
		for _, move := range iss.in.Timeline.Moves {
			if !move.At.Before(handover.At) && !move.At.After(r.w.From) &&
				entry.TreeAt(move.At) == iss.key && move.To != string(phase.Admitted) && move.To != string(phase.Done) {
				return window.RootHandover{}, true
			}
		}
	}
	if handover.From == "" {
		return handover, false
	}
	if evidenced && !handover.At.Before(r.w.From) {
		return handover, true
	}
	if window.HandoverCleared(iss.key, handover, iss.in.Timeline.Entries, iss.in.Timeline.Slots, r.w.From) {
		return window.RootHandover{}, true
	}
	if evidenced && !handover.At.Before(r.w.From.Add(-time.Duration(r.w.Before))) {
		// A slot that stands from the hand-over to the window's start leaves the mark's state
		// unknown, and so does one the reader cannot establish (window.SlotSpan.Unknown) there.
		for _, slot := range iss.in.Timeline.Slots {
			if !slot.Start.After(r.w.From) && (slot.End.IsZero() || !slot.End.Before(handover.At)) {
				return handover, false
			}
		}
		initial := iss.entryAt(r.w.From)
		if initial == nil {
			return handover, false
		}
		// Read recorded physical evidence, not the simulated phase or an admitted default.
		// A prior generation's last phase cannot establish this generation's initial phase.
		course := iss.ancestorPhaseCourse()
		p := phase.Phase("")
		for at, from := range course.from {
			if from.After(r.w.From) {
				break
			}
			if !from.Before(initial.At) {
				p = course.what[at]
			}
		}
		for _, span := range iss.in.Timeline.Workflow {
			if span.Generation == initial.Generation && standing(span.From, span.To, r.w.From) {
				if span.Phase != "" {
					p = phase.Phase(span.Phase)
				} else if span.State == window.WorkflowPreStart {
					p = phase.Admitted
				}
			}
		}
		if p == phase.Held {
			p = iss.recordedHoldOrigin(initial, r.w.From)
		}
		if r.rule.keepsSlot(p) && !pastReviewSlotPhase(p) {
			return handover, true
		}
	}
	return handover, false
}

// recordedHoldOrigin resolves an explicit physical held stand, never simulated work. A first
// observation can carry an older active hold; a reset generation or a later phase visit cannot.
// An applicable hold with an empty From is unknown, unlike held with no recorded hold.
func (iss *issueRun) recordedHoldOrigin(initial *window.Entry, at time.Time) phase.Phase {
	var since time.Time
	for index, entry := range iss.in.Timeline.Entries {
		if !entry.At.After(at) && opensGeneration(iss.in.Timeline.Entries, index) {
			since = maxTime(since, entry.At)
		}
	}
	course := iss.ancestorPhaseCourse()
	for index, from := range course.from {
		if from.After(at) {
			break
		}
		if course.what[index] != phase.Held && from.After(since) {
			since = from
		}
	}
	for _, span := range iss.in.Timeline.Workflow {
		if span.Generation == initial.Generation && !span.From.After(at) && span.From.After(since) &&
			(span.Phase != "" && span.Phase != string(phase.Held) ||
				span.Phase == "" && span.State == window.WorkflowPreStart) {
			since = span.From
		}
	}
	var origin *window.PhaseMove
	for index := range iss.in.Timeline.Moves {
		move := &iss.in.Timeline.Moves[index]
		if move.At.Before(since) || move.At.After(at) {
			continue
		}
		if move.To != string(phase.Held) {
			origin, since = nil, move.At
		} else if move.From != string(phase.Held) {
			origin, since = move, move.At
		}
	}
	for _, hold := range iss.in.Holds {
		if !hold.End.IsZero() && !hold.End.After(at) && hold.End.After(since) {
			since = hold.End
		}
	}
	for _, hold := range iss.in.Holds {
		if !hold.Start.Before(since) && standing(hold.Start, hold.End, at) {
			return phase.Phase(hold.From)
		}
	}
	if origin != nil && !origin.At.Before(since) {
		return phase.Phase(origin.From)
	}
	return phase.Held
}

// rankOf is the board rank key of the issue key at the run's moment (issueRun.factsAt), "" for
// an issue the window holds no record of.
func (r *run) rankOf(key string) string {
	iss := r.issues[key]
	if iss == nil {
		return ""
	}
	return rankOf(iss.in, iss.factsAt(r.now))
}

// startable says whether the issue's next start may be made at the run's moment: its next work
// has fallen due, nothing waits for it, and its tree has not stopped.
func (r *run) startable(iss *issueRun) bool {
	kind, _ := r.waitingOn(iss)
	return r.due(iss) && kind == "" && !r.treeStopped(r.treeOf(iss))
}

// due says whether the issue has work left that has fallen due and is running none.
func (r *run) due(iss *issueRun) bool {
	stage := iss.current()
	switch {
	case iss.running || stage == nil || iss.piece >= len(stage.pieces):
		return false
	case stage.arrive.IsZero() || r.now.Before(stage.arrive):
		return false
	case r.lengths == nil && iss.piece > 0 && !stage.pieces[iss.piece-1].backAt.IsZero():
		// The move must decide its rework before that rework can start, including
		// where another fact wakes admission at the move's own instant.
		return false
	}
	return !iss.dueAt.IsZero() && !r.now.Before(iss.dueAt)
}

// waitingOn is what holds the issue at the run's moment and when that wait began.
// Under the native root rule, a queued carried root waits only on links if it stands
// at admitted; promotion reads neither its gate nor its children. Members of that
// queued tree wait for its promotion before the ordinary checks.
//
// Those checks read its own recorded hold; open children holding a started parent
// (startedHold) or its merge and retro (retroHold); its tree's closed gate; an
// unfinished blocked_by link the rule reads; open
// children holding its first worker phase (firstPhaseHold); and, under a built-in rule, an
// accepted ancestor holding that admitted boundary (acceptedAncestorHold). That last wait has a
// word of its own (WaitAcceptedAncestor): it holds the start alone, and a holder waiting on it
// reads idle or working, not stopped (holderFacts). An ancestor's own worker hold holds no
// descendant start under a built-in rule. Opaque callers keep their recorded ancestor-hold walk,
// whose holds are WaitHeld, with gates read in that walk's order.
//
// A standing ask alone holds no start: the explicit awaiting_person piece runs the genuine
// wait. Own holds and gates keep their recorded moments. Links, children and accepted
// ancestors read the run's work where it supplies their state. A child the run brought into
// being early waits on its creation-time links from its simulated filing (issueRun.factsAt).
//
// The daemon's stop of a started parent leaves alone one its own hold holds, and reads neither
// its tree's gate nor its links (admit's childrenWaits, record.StartedParents), which is why it
// comes between the two kinds of hold. Opaque callers read holds up the parent links of
// Dispatch. Every rule reads the gate of the tree the daemon's record names the issue in
// (treeOf, gateOf), as the daemon reads the gate of its entry's tree (record.LineFacts.Gates).
// The gate holds the first worker phase of an issue standing at admitted and no later
// start (record's firstPhaseStartsNow): a tree's own root that the run has not started is held
// by no gate of its own, since the daemon admits a root that never ran wherever its gate stands
// (record.QueuedRoot, record.ran), and an issue past admitted by none at all. Nor does the gate
// hold an issue whose work goes on while it holds no slot, which it gave back for a wait
// (issueRun.worksWithoutSlot): the slot the line hands it back starts nothing, and the daemon's
// line reads no gate of such an issue, only its holds and what it waits on
// (record.LineWaitingOnIssue, blockers.LineWaitsOn). The rest of the walk reads it as any other.
//
// It answers the first start wait it meets, which also decides the rule's slot release
// (slotRule.givesBack). The holder state additionally reads unfinished links that keep the slot
// without holding a later start (holderFacts).
func (r *run) waitingOn(iss *issueRun) (string, time.Time) {
	if r.carriedRootQueued(iss) {
		// Native queued-root promotion reads neither a gate nor children. Its link rule
		// exempts a carried run (CarriesRun: neither admitted nor done), not a fresh design.
		if iss.standsAtAdmitted() {
			if since, unfinished := r.unfinishedLink(iss); unfinished {
				return WaitLink, since
			}
		}
		return "", time.Time{}
	}
	if since, held := heldSince(iss.in, r.now); held {
		return WaitHeld, since
	}
	tree := r.treeOf(iss)
	if tree != iss.key {
		if root := r.issues[tree]; root != nil && r.carriedRootQueued(root) {
			// A queued tree is live but has not opened a workflow lifecycle yet.
			return WaitGate, root.rootQueuedAt
		}
	}
	if since, held := r.startedHold(iss, tree); held {
		return WaitChildren, since
	}
	// A parent held before its merge and its retro for its open children starts neither until
	// the last of them closes (run.retroHold).
	if since, held := r.retroHold(iss); held {
		return WaitChildren, since
	}
	admitted := iss.standsAtAdmitted()
	gate := gateState{open: true}
	if admitted {
		gate = r.gateStateOf(tree)
	}
	gateOpen, gateSince := gate.open, gate.since
	// The gate of a tree holds a first worker start alone. A tree's own root whose next piece is
	// admitted or awaiting_person runs that housekeeping past its own closed gate, and a member
	// of the tree still waits for the gate before its first worker start.
	rootHousekeeping := false
	if stage := iss.current(); tree == iss.key && stage != nil && iss.piece < len(stage.pieces) {
		next := stage.pieces[iss.piece].phase
		rootHousekeeping = next == phase.Admitted || next == phase.AwaitingPerson
	}
	gateHolds := !gateOpen && (tree != iss.key || iss.started) && !rootHousekeeping && !iss.worksWithoutSlot()
	if r.shaped {
		if gateHolds {
			if gate.unmapped {
				r.requireTreeState(tree)
			}
			return WaitGate, gateSince
		}
	} else {
		// Opaque callers keep the gate's position among recorded ancestor holds.
		met := tree == iss.key
		if met && gateHolds {
			return WaitGate, gateSince
		}
		for at, levels := r.parentOf(iss.key), 1; at != "" && levels < raw.AncestorLevels; at, levels = r.parentOf(at), levels+1 {
			in := r.w.Issues[at]
			if in == nil {
				break
			}
			if since, held := heldSince(in, r.now); held {
				return WaitHeld, since
			}
			if at == tree {
				met = true
				if gateHolds {
					return WaitGate, gateSince
				}
			}
		}
		if gateHolds && !met {
			return WaitGate, gateSince
		}
	}
	// Every rule reads links at admitted, including after the architect has run but before
	// the first worker phase. Past admitted, only a rule whose link wait gives the slot back
	// reads them (blockers' waitsOf). Opaque callers and past-review exemptions stay unchanged.
	if !r.shaped || (admitted || r.rule.linkWaitGivesBack) && r.rule.linkWaitHolds(iss.standsAt()) {
		if since, unfinished := r.unfinishedLink(iss); unfinished {
			return WaitLink, since
		}
	}
	if admitted && gateOpen {
		if since, held := r.firstPhaseHold(iss, tree, gateSince, iss.current().arrive); held {
			return WaitChildren, since
		}
	}
	if r.shaped && admitted {
		if since, held := r.acceptedAncestorHold(iss, tree); held {
			return WaitAcceptedAncestor, since
		}
	}
	return "", time.Time{}
}

// unfinishedLink is the first standing blocked_by link whose blocker has not closed, and when it
// began on the run's clock. Start eligibility and holder classification share these link-lifetime
// readings without coupling their rule decisions, and read a blocker's close as the measured link
// wait does (blockerDone): a blocker that has left the workflow without closing, that Dispatch has
// reopened since its close, or that the window holds no record of, has not closed.
func (r *run) unfinishedLink(iss *issueRun) (time.Time, bool) {
	facts := iss.factsAt(r.now)
	for _, link := range iss.in.BlockedBy {
		if standing(link.From, link.To, facts) && !r.blockerDone(link.Blocker) {
			return iss.factSince(link.From), true
		}
	}
	return time.Time{}, false
}

// linkTurned says whether a pass follows the measurement at a turn of key's reading as a blocker
// (linkTurns): the turn is a Dispatch event of key, and the daemon's pass follows an event that
// writes the row a link is judged from (admit's pass rule, blockers.Mirror), where key is of the
// window's project and a link of the run's work stands on it then. The daemon reads a blocker of
// another project only at its controller tick's re-read of Dispatch, so that blocker's turn waits
// for the next pass. A worked blocker reads those statuses only once no stage remains; until
// then its simulated leaves make their own passes.
func (r *run) linkTurned(key string) bool {
	blocker := r.issues[key]
	if blocker == nil || blocker.in.Project != r.w.Project ||
		len(blocker.stages) > 0 && (!blocker.out || blocker.current() != nil) {
		return false
	}
	for _, link := range r.blocking[key] {
		waiter := r.issues[link.waiter]
		if waiter != nil && len(waiter.stages) > 0 && waiter.exists(r.now) && !r.finished(link.waiter) &&
			standing(link.from, link.to, waiter.factsAt(r.now)) {
			return true
		}
	}
	return false
}

// acceptedAncestorHold follows record.Ancestors inside this issue's recorded tree, nearest
// parent first and root last. A root has no ancestor here, even with an external Dispatch
// parent. A gap, cycle or depth bound still reads the root. The fixed walk storage keeps this
// per-start judgement allocation-free. The caller has checked the admitted boundary; saved
// input has no NextChange identity for main's OnNextChange exemption (assumption 7).
func (r *run) acceptedAncestorHold(iss *issueRun, tree string) (time.Time, bool) {
	if tree == iss.key {
		return time.Time{}, false
	}
	var seen [raw.AncestorLevels]string
	seen[0] = iss.key
	count := 1
	for at := r.parentOf(iss.key); at != "" && count < len(seen); at = r.parentOf(at) {
		if slices.Contains(seen[:count], at) {
			break
		}
		seen[count] = at
		count++
		above := r.issues[at]
		if above == nil {
			break
		}
		if since, accepted := r.ancestorAcceptedSince(above); accepted {
			return since, true
		}
		if at == tree {
			return time.Time{}, false
		}
	}
	if !slices.Contains(seen[:count], tree) {
		return r.ancestorAcceptedSince(r.issues[tree])
	}
	return time.Time{}, false
}

// ancestorAcceptedSince reads acceptedPhase of the ancestor's actual simulated stand, or of
// the existing recorded phase reader where no simulated generation supplies it. The reader
// already folds the old awaiting_merge into merging. A held record stands at HoldSpan.From.
// Main excludes a parent held before retro for its children (record.Accepted); the recorded
// releases have no such exclusion. An exited simulated generation cannot be revived by its
// old recorded phase.
func (r *run) ancestorAcceptedSince(iss *issueRun) (time.Time, bool) {
	if iss == nil {
		return time.Time{}, false
	}
	if iss.inStage(r.now) {
		if iss.standsAtAdmitted() || !acceptedPhase(iss.standsAt()) {
			return time.Time{}, false
		}
		if _, held := r.retroHold(iss); held {
			return time.Time{}, false
		}
		if r.rule.verifyingChildClosed && iss.inQueue == 0 && !iss.current().entering() {
			// Main has left merging once its merge finishes, even while the retro
			// beside that merge is still running.
			for at := min(iss.piece, len(iss.current().pieces)) - 1; at >= 0; at-- {
				ended := iss.current().pieces[at]
				if ended.phase == phase.Retro {
					continue
				}
				if ended.merged {
					return time.Time{}, false
				}
				break
			}
		}
		if iss.running {
			return iss.since, true
		}
		return iss.ended, true
	}
	if len(iss.stages) > 0 && !iss.recordsGeneration(iss.entryAt(r.now)) || leftByRecord(iss.in, r.now) {
		return time.Time{}, false
	}
	course := iss.ancestorPhaseCourse()
	at := course.in(r.now)
	var since time.Time
	for _, from := range course.from {
		if from.After(r.now) {
			break
		}
		since = from
	}
	if entry := iss.entryAt(r.now); entry != nil && entry.At.After(since) {
		at, since = phase.Admitted, entry.At
	}
	for _, hold := range iss.in.Holds {
		if !standing(hold.Start, hold.End, r.now) {
			continue
		}
		if r.rule.openChildHoldsAcceptance && hold.Reason == holdForChildren {
			return time.Time{}, false
		}
		at, since = phase.Phase(hold.From), hold.Start
		break
	}
	return since, acceptedPhase(at)
}

// acceptedPhase says whether an issue standing at at has been accepted: retro or merging, the
// phases past the daemon's acceptance of an issue's head (record.AcceptedPhase). The simulator
// holds this set itself, beside the fixed choices of admission.go, so every built-in rule, main
// included, counts retro and merging as accepted for an ancestor's simulated and recorded stand
// alike and for a parent held before its retro (retroHold), whatever the daemon's helper later
// names.
func acceptedPhase(at phase.Phase) bool {
	return at == phase.Retro || at == phase.Merging
}

// holdForChildren is the reason a recorded hold carries where the daemon holds a parent before
// its retro for the issues beneath it (record.HoldForChildren). The simulator holds the word
// itself, beside acceptedPhase, so the recorded stand of an ancestor held for its children reads
// as not accepted under main whatever the daemon's constant later names.
const holdForChildren = "children"

// ancestorPhaseCourse computes a recorded ancestor's immutable phase history once, including
// where it is empty. Simulated generations never take their standing phase from this course.
func (iss *issueRun) ancestorPhaseCourse() phases {
	if !iss.ancestorPhasesRead {
		iss.ancestorPhases = phaseCourse(iss.in)
		iss.ancestorPhasesRead = true
	}
	return iss.ancestorPhases
}

// nativeAncestorFacts visits recorded phase edges only in generations the run has no work
// of and whose state another issue reads. After readReaders builds those dependencies, the
// edges invalidate kept reads and wake admission together; unrelated histories add no pass.
func (r *run) nativeAncestorFacts(iss *issueRun, take func(time.Time)) {
	if !r.shaped || !slices.ContainsFunc(iss.runReaders, func(reader *issueRun) bool { return reader != iss }) {
		return
	}
	if len(iss.stages) > 0 {
		unworked := false
		for at := range iss.in.Timeline.Entries {
			if iss.unworked(&iss.in.Timeline.Entries[at]) {
				unworked = true
				break
			}
		}
		if !unworked {
			return
		}
	}
	for _, at := range iss.ancestorPhaseCourse().from {
		if len(iss.stages) == 0 || iss.unworked(iss.entryAt(at)) {
			take(at)
		}
	}
}

// startedHold is when the open children of a parent whose phases have started began to hold it,
// and whether they hold it at the run's moment, tree being the tree the daemon's record names it
// in. Only a rule whose children wait stops the phase under way holds such a parent at all
// (run.holdsStarted), as the daemon's own move into awaiting_children does; it holds one that
// stands past admitted in a phase whose start an open child holds (openChildHolds: planning
// through accepting, so neither retro nor merging) and whose tree has not stopped,
// whatever its tree's gate reads (record.StartedParents, admit's childrenWaits). Under the
// v19..v22 policies an open child holds no started parent: it keeps the slot its phase
// keeps and starts later work as it falls due. The four frozen v26 policies stop it.
func (r *run) startedHold(iss *issueRun, tree string) (time.Time, bool) {
	if !r.holdsStarted || iss.current() == nil || iss.standsAtAdmitted() ||
		!openChildHolds(iss.standsAt()) || r.treeStopped(tree) {
		return time.Time{}, false
	}
	return r.openChildSince(iss, time.Time{})
}

// openChildHolds says whether an open child holds the start of a phase p of a parent whose
// phases have started: planning, implementing, testing, reviewing and accepting, the phases
// record.OpenChildHolds names, and not step. The simulator holds this set itself, beside the
// fixed choices of admission.go, so the phases an open child holds stay these five whatever
// the daemon's helper later names.
func openChildHolds(p phase.Phase) bool {
	switch p {
	case phase.Planning, phase.Implementing, phase.Testing, phase.Reviewing, phase.Accepting:
		return true
	}
	return false
}

// firstPhaseHold is when the open children of an issue standing at admitted under its tree's open
// gate began to hold its first worker phase, and whether they hold it at the run's moment, tree
// being the tree the daemon's record names it in, opened the moment that tree's gate last
// opened and arrived the issue's admission. Under every rule an open child holds it, as the
// daemon's children-first judgement does (record.ChildrenFirstCandidates, the same at each
// recorded release and today), where the issue stands in the workflow and its tree has not
// stopped; the wait begins no earlier than the gate's opening and its admission.
// Its admitted work runs on (run.stopWork).
func (r *run) firstPhaseHold(iss *issueRun, tree string, opened, arrived time.Time) (time.Time, bool) {
	if arrived.IsZero() || r.now.Before(arrived) || r.treeStopped(tree) {
		return time.Time{}, false
	}
	since, open := r.openChildSince(iss, time.Time{})
	if !open {
		return time.Time{}, false
	}
	return maxTime(maxTime(since, opened), arrived), true
}

// gateOf is whether the design gate of the tree whose root is key stands open at the run's
// moment, and since when (gateAt), under the steps the window's deployment gates and, under a
// rule that joins it, the criteria row its root's architect registered. A root the window holds
// no record of has no row the record shows, so its gate stands closed: what the window lacks is
// that root's own record.
func (r *run) gateOf(key string) (bool, time.Time) {
	gate := r.gateStateOf(key)
	return gate.open, gate.since
}

// gateStateOf shares gateAt's row processing between current-open and ever-opened readers.
// Gate facts are absolute and unchanged during a run, so the run's instant is the cache key.
func (r *run) gateStateOf(key string) gateState {
	root := r.issues[key]
	if root == nil {
		return gateState{}
	}
	if !root.gateReadAt.Equal(r.now) {
		root.gate = gateAt(root.in, r.w.GateSteps, r.criteriaJoins, r.now)
		root.gateReadAt = r.now
	}
	return root.gate
}

// openChildSince is when the first child of the issue that is open at the run's moment
// (childOpen) came to hang under it, and whether one does: its parent link's moment, or the
// filing that brought it into being where its parent's own work placed it later, or earlier
// than the record created it with that link (issueRun.factsAt).
func (r *run) openChildSince(iss *issueRun, by time.Time) (time.Time, bool) {
	for _, link := range r.children[iss.key] {
		child, held := r.issues[link.child]
		if !held || !r.childStands(link, child) || !r.childOpen(child) {
			continue
		}
		since := link.from
		if child.filed && (child.filedAt.After(since) || since.Equal(child.born)) {
			since = child.filedAt
		}
		if !by.IsZero() && since.After(by) {
			continue
		}
		return since, true
	}
	return time.Time{}, false
}

// childStands says whether link, a parent link of child, stands at the run's moment, as the
// child's facts stand then (issueRun.factsAt): a child the run brought into being before the
// record created it hangs under the parent it was created under from the run's filing on.
func (r *run) childStands(link childLink, child *issueRun) bool {
	return standing(link.from, link.to, child.factsAt(r.now))
}

// treeOf is the tree root the daemon's record names the issue in at the run's moment: the root
// the entry of the stage it stands at names (issueRun.tree), and, for an issue no entry of whose
// names one there, the tree of the parent standing above it, or the issue itself where none
// stands, up the chain Dispatch walks (raw.AncestorLevels), which ends at a parent the window
// holds no record of as treeAt's does. An issue can be its own tree's root while Dispatch links
// it under another tree: its entry decides, and the parent links decide only for an issue the
// daemon has recorded no tree of, such as one the record never started.
func (r *run) treeOf(iss *issueRun) string {
	for levels := 1; ; levels++ {
		if tree := iss.tree(r.now); tree != "" {
			return tree
		}
		parent := r.parentOf(iss.key)
		if parent == "" {
			return iss.key
		}
		above := r.issues[parent]
		if above == nil || levels >= raw.AncestorLevels {
			return parent
		}
		iss = above
	}
}

// treeStopped says whether the tree whose root is key has stopped at the run's moment: its root
// has left the workflow, parked or closed with the tree lingering after its close, and has not
// come back into it. Nothing of a stopped tree holds one of the cap's slots or starts, whatever
// its phase keeps, until its root comes back (record.NeedsSlot, which asks that the tree is
// live and its root does not linger, at each recorded release and today, and record.Waiting,
// which puts no issue of such a tree in the line), and under the simulator's own rules its work
// under way stops there, as the daemon suspends the tree's roles, and what is left of it comes
// back through the line with the tree (run.suspendStoppedTrees). A root the run runs work of
// stops its tree where the run takes it out of the workflow (run.leaveIfOver), so a rule that
// moves its work moves the stop with it, and brings it back at the arrival of its next stage, the
// reopen the record shows. In a generation the run runs no work of, the record's own facts stop
// the tree and bring it back (leftByRecord), before the root's first worked stage as well as after
// one it has left. No stage of work stands for that generation, so the root does no work there. A
// root the window holds no record of stops nothing.
func (r *run) treeStopped(key string) bool {
	return r.treeStoppedAt(key, r.now)
}

// treeStoppedAt is treeStopped at the moment at, read against the run's work as it stands at the
// run's own moment: what a re-admission reads of the moment just before it (readmittedRoot).
func (r *run) treeStoppedAt(key string, at time.Time) bool {
	root := r.issues[key]
	switch {
	case root == nil:
		return false
	case len(root.stages) == 0:
		return leftByRecord(root.in, at)
	case root.inStage(at):
		return false
	}
	if root.recordsGeneration(root.entryAt(at)) {
		return leftByRecord(root.in, at)
	}
	return root.out
}

// requireTreeState is called at an actual admission/retention judgement, after
// independent blockers have been read. Measurement-only uncertainty does not
// prevent unrelated work from running.
func (r *run) requireTreeState(key string) bool {
	root := r.issues[key]
	if root == nil || root.inStage(r.now) && root.started {
		return true
	}
	span := workflowUnknownAt(root.in, r.now)
	if span == nil {
		return true
	}
	if r.incomplete == nil {
		r.incomplete = &window.UnreadableInput{Kind: "workflow-start", Subject: key,
			Reason: "unestablished-history",
			Detail: fmt.Sprintf("%s of tree %s from %s (generation %d)", span.Field, key,
				span.From.Format(time.RFC3339Nano), span.Generation)}
	}
	return false
}

// requireFlightHistory refuses only a computation that needs the missing flight
// population: the recorded slowdown baseline or a modeled load signal. A known
// simulated start settles the latter, but cannot repair the recorded baseline.
// The refusal names the span that stands at that moment (workflowUnknownAt),
// which a recorded leave can make another span than the one walked.
func (r *run) requireFlightHistory(from, to time.Time, recorded bool) bool {
	for _, missing := range r.unknownFlights {
		at := maxTime(from, missing.span.From)
		if !at.Before(minTime(to, orEnd(missing.span.To, to))) {
			continue
		}
		span := workflowUnknownAt(missing.in, at)
		if span == nil {
			continue
		}
		if iss := r.issues[missing.in.Key]; !recorded && iss != nil && iss.started && iss.inStage(r.now) {
			continue
		}
		if r.incomplete == nil {
			r.incomplete = &window.UnreadableInput{Kind: "workflow-start", Subject: missing.in.Key,
				Reason: "unestablished-history",
				Detail: fmt.Sprintf("%s from %s is needed for the flight population", span.Field,
					span.From.Format(time.RFC3339Nano))}
		}
		return false
	}
	return true
}

// childOpen follows record.ChildOpen at each recorded release and today. Done and icebox
// children hold nothing. A child that roots its own recorded tree reads that record; backlog
// and triage children read it too, but remain open where no record exists. Other statuses are
// open. A simulated completion supplies the status until a later recorded status change, so
// a child reopened without new work is not finished forever. A filing creates a child only
// when its parent's work reaches it, whether or not the child has recorded work. Until its
// recorded creation, an early-filed child has its creation-time status (issueRun.factsAt).
func (r *run) childOpen(child *issueRun) bool {
	if child.filed && !child.exists(r.now) {
		return false
	}
	status := r.statusOf(child)
	if child.out && !child.inStage(r.now) && child.stage > 0 {
		last := child.stages[child.stage-1]
		if !status.At.After(last.exit) {
			status.Status = "backlog"
			if last.terminal == completed {
				status.Status = "done"
			}
		}
	}
	switch status.Status {
	case "done", "icebox":
		return false
	}
	recorded, inWorkflow := r.childRecord(child)
	if recorded && r.shaped && r.rule.verifyingChildClosed && r.childVerifying(child) {
		return false
	}
	if recorded && child.tree(r.now) == child.key {
		return inWorkflow
	}
	switch status.Status {
	case "backlog", "triage":
		return !recorded || inWorkflow
	default:
		return true
	}
}

// childRecord reads the daemon record ChildOpen needs: whether one exists and whether it
// remains in the workflow. Worked generations follow the run; generations with no work keep
// their recorded entries and leaves, including an unworked re-admission after a worked exit.
func (r *run) childRecord(child *issueRun) (recorded, inWorkflow bool) {
	if child.inStage(r.now) {
		return true, true
	}
	entry := child.entryAt(r.now)
	if child.recordsGeneration(entry) {
		return true, !leftByRecord(child.in, r.now)
	}
	if child.stage > 0 {
		return true, false
	}
	if entry != nil {
		return true, !leftByRecord(child.in, r.now)
	}
	// A daemon leave or phase move also proves a record existed where its entry was
	// outside the collected reach. Read the last such fact, rather than inventing a record
	// for a Dispatch-only child.
	var last time.Time
	for _, move := range child.in.Timeline.Moves {
		if !move.At.After(r.now) && !move.At.Before(last) {
			last, recorded, inWorkflow = move.At, true, move.To != string(phase.Done)
		}
	}
	for _, leave := range child.in.Timeline.Leaves {
		if !leave.At.After(r.now) && !leave.At.Before(last) {
			last, recorded, inWorkflow = leave.At, true, false
		}
	}
	return recorded, inWorkflow
}

// childVerifying reads a child's wait after its merge: a merged piece the run ended, or the
// verifying phase of an unworked generation. Only today's rule excludes it (record.ChildOpen).
func (r *run) childVerifying(child *issueRun) bool {
	if child.inStage(r.now) {
		stage := child.current()
		return !child.running && child.inQueue == 0 && !stage.entering() &&
			child.piece > 0 && stage.pieces[child.piece-1].merged
	}
	var at phase.Phase
	for _, move := range child.in.Timeline.Moves {
		if !move.At.After(r.now) {
			at = phase.Phase(move.To)
		}
	}
	return at == phase.Verifying
}

// finished says whether the run has taken key out of the workflow: an issue of the window whose
// work the run has run to its end, or, for one the run runs no work of, one the record shows
// closed by the run's moment. An issue the window does not hold is finished too: the window
// holds no fact to wait for.
func (r *run) finished(key string) bool {
	iss, held := r.issues[key]
	switch {
	case !held:
		return true
	case iss.out:
		return true
	case len(iss.stages) > 0:
		return false
	}
	return inForce(iss.in.Status, r.now, func(s window.StatusAt) (time.Time, string) { return s.At, s.Status }) == "done"
}

// parentOf is the parent standing above key at the run's moment, "" where none does: the one
// parent link the window's own record reads there (parentAt), as key's facts stand then
// (issueRun.factsAt).
func (r *run) parentOf(key string) string {
	return parentAt(r.w, key, r.issues[key].factsAt(r.now))
}

// startIssue starts the next piece of an issue the rule named, passing over a key that cannot
// start at this pass. A start that takes one of the cap's slots takes it where the issue holds
// none; an issue that holds one keeps it until the rule releases it or the issue leaves the
// workflow. It reports whether it promoted a carried root and opened its tree.
//
// An issue whose work is under way starts nothing: the rule named it because it waits for a
// slot while its work goes on, so it takes the slot and the work runs on where it stands. The
// wait it stood in goes into its course as the wait before a return (recordReturn).
func (r *run) startIssue(key string, slot bool) bool {
	iss := r.issues[key]
	if iss == nil {
		return false
	}
	if r.carriedRootQueued(iss) {
		// Opening the carried root's tree is a promotion, not another phase-work start.
		// Keep its row, running piece, flight and due time exactly where they stand.
		if slot && !iss.slot {
			r.takeSlot(iss)
		}
		iss.rootPromotedFor = iss.rootQueuedAt
		iss.rootActiveAt = r.now
		r.touch(iss)
		// The native promotion also resumes the carried phase worker. Resume only work
		// already begun and stopped in this very piece; a later piece keeps its due time.
		if !iss.running && iss.ran > 0 && r.due(iss) {
			r.recordStart(iss)
			r.startPiece(iss)
		}
		return true
	}
	if iss.running {
		if slot && !iss.slot {
			r.recordReturn(iss)
			r.takeSlot(iss)
		}
		return false
	}
	if !r.startable(iss) {
		return false
	}
	// The reads of the stretch before this start are of that stretch: where the run shortened it
	// they come before the piece starts, and a loop one of them adds leaves the start to the pass
	// that loop asks for.
	if r.decideGapReads(iss) {
		return false
	}
	if slot && !iss.slot {
		r.takeSlot(iss)
	}
	if iss.firstStart.IsZero() && !iss.entered {
		iss.firstStart = r.now
	}
	if iss.flight.start(r.now) {
		r.changeFlight(1)
	}
	if !iss.started {
		iss.started, iss.base = true, r.now
	}
	if r.nativeRootWaits() && iss.awaitingPersonResume() && r.treeOf(iss) == iss.key {
		// LineAnswered's synchronous status write accompanies the actual resume, not
		// the answer or its later Dispatch echo. It does not clear HandedOverFrom.
		iss.rootActiveAt = r.now
	}
	r.recordStart(iss)
	r.startPiece(iss)
	return false
}

// startPiece runs what is left of the piece the issue stands at, places the facts of its work
// that fall in that stretch, each at its share of the piece's run (pace), reads its turns from
// where it stands (readTurn), and ends it when its length runs out. Worker pieces take the
// slowdown factor of R3 at their first start. An external person wait has no slowdown, and a
// bound modeled wait ends at its absolute sampled answer, or immediately if that moment passed.
func (r *run) startPiece(iss *issueRun) {
	current := iss.current().pieces[iss.piece]
	r.requireFrozenEntry(iss, current)
	if r.incomplete != nil {
		return
	}
	iss.running, iss.out = true, false
	if !current.answer.IsZero() {
		iss.left = max(current.answer.Sub(r.now), 0)
	} else if iss.ran == 0 {
		iss.left = current.length
		if current.phase != phase.AwaitingPerson {
			iss.left = slowed(current.length, r.slowdown, r.flying, r.recordedInFlight(current.recStart))
		}
	}
	r.closeRounds(iss, current.phase)
	r.endBindingAtMerging(iss, current.phase)
	// The merger's ready mark stands inside one visit to merging: work of any other phase
	// leaves it behind, and the mark of the next visit is placed by that visit's own work.
	if current.phase != phase.Merging {
		iss.ready = false
	}
	// The stretch the conflict model reads begins at the first of the pieces past implementing
	// the issue runs, and a piece of any other phase ends it.
	if !raw.StretchPhase(raw.Phase(current.phase)) {
		iss.stretch = time.Time{}
	} else if iss.stretch.IsZero() {
		iss.stretch = r.now
	}
	iss.since = r.now
	iss.gen++
	first := iss.piece == 0 && iss.ran == 0
	paced := pace{recorded: current.recEnd.Sub(current.recStart), runs: iss.ran + iss.left}
	r.placeMarks(iss, current.recStart.Add(paced.covered(iss.ran)), current.recEnd, r.now, iss.gen, first, paced)
	r.schedule(event{at: r.now.Add(iss.left), kind: PassSegment, issue: iss.key, gen: iss.gen})
	r.readTurn(iss)
	r.touch(iss)
}

// endPiece ends the piece the issue was running as its length runs out: each read the record
// shows at its end is decided first, while the piece still runs, so that the read acts on the
// work that made it (decideEndReads), and then the piece ends (finishPiece).
//
// Two choices of the rule hold it back: a conflict the run decided in testing or reviewing
// that waits for the round adds its loop here, before the piece ends, and an open child holds
// the end of an acceptance under a rule that says so (holdsAcceptance), which leaves the piece
// running until the last child closes, with no worker in a turn: the work of the piece has
// run out.
func (r *run) endPiece(iss *issueRun) {
	// Whichever way the piece ends or is held, the readings of the issue are taken again.
	defer r.touch(iss)
	stage := iss.current()
	if r.holdsAcceptance(iss, stage.pieces[iss.piece]) {
		iss.heldEnd, iss.turn = true, false
		r.heldEnds.add(iss.place)
		return
	}
	iss.heldEnd = false
	r.heldEnds.drop(iss.place)
	// A loop a read at the end adds ends the piece itself, as the loop of a round does below.
	if r.decideEndReads(iss) {
		return
	}
	if iss.deferred && !r.rule.conflictByBaseRules {
		iss.deferred = false
		// The loop a decision adds at the end of a round ends the piece under way itself,
		// since its own work follows that piece: ending it again here would take the loop's
		// first round of rework out of the work the issue runs.
		if r.placeConflictLoop(iss, r.now) {
			return
		}
	}
	r.finishPiece(iss)
}

// decideEndReads decides each read of a merge state the record shows at the end of the piece
// under way (mark.ends), as the piece ends: the read the move that ended the piece answered,
// whose send-back is that move. A piece of no recorded span of its own ends no read; a piece a
// loop cut short before its end never reaches the reads of that end, which belong to the work the
// loop replaced. It answers whether a loop one of the reads added ended the piece already.
func (r *run) decideEndReads(iss *issueRun) bool {
	stage := iss.current()
	ending := stage.pieces[iss.piece]
	if !ending.readAtEnd {
		return false
	}
	// The reads are taken before any is decided: a decision that takes a loop out takes the
	// reads of its work out of the stage's facts (dropConflictLoop).
	var held [2]*window.MergeStateRead
	reads := held[:0]
	for _, each := range stage.marks {
		if each.ends && each.rec.Equal(ending.recEnd) {
			reads = append(reads, each.read)
		}
	}
	for _, read := range reads {
		r.decideRead(iss, read, true, nil)
	}
	return !iss.running
}

// decideGapReads decides, before the issue starts the piece it stands at, each read of the stretch
// before that piece that the stage's work placed and the run has not reached (issueRun.gapReads):
// where the run shortened the stretch, its reads fall after the piece's start, but they are reads
// of the stretch, which follows the end of the piece before it, and not of the piece's own work.
// It answers whether a decision moved the work, a loop added after the piece before the stretch,
// which leaves the start to the pass that move asks for. A read of the stretch after an earlier
// stage's last piece stands for its own moment.
func (r *run) decideGapReads(iss *issueRun) bool {
	if len(iss.gapReads) == 0 {
		return false
	}
	stage, pending := iss.current(), iss.gapReads
	iss.gapReads = nil
	moved := false
	for _, each := range pending {
		if each.stage != stage {
			iss.gapReads = append(iss.gapReads, each)
			continue
		}
		if r.decideRead(iss, each.read, false, nil) {
			moved = true
		}
	}
	return moved
}

// finishPiece ends the piece under way at the run's moment: the round of the send-back loop the
// record shows at its end is opened, the facts of its work that fall after it and before the
// next piece are placed from its end, but by a piece that places none (piece.quiet), and the
// next piece falls due at its own offset from the start of the issue's work, or the issue's work
// is over.
func (r *run) finishPiece(iss *issueRun) {
	stage := iss.current()
	current := stage.pieces[iss.piece]
	iss.running, iss.ended = false, r.now
	iss.piece++
	iss.ran = 0
	r.placeSendBack(iss, current, r.now)
	r.bindAt(iss, current)
	if !current.quiet {
		var until time.Time
		if iss.piece < len(stage.pieces) {
			until = stage.pieces[iss.piece].recStart
		}
		r.placeMarks(iss, current.recEnd, until, r.now, 0, false, pace{})
	}
	if iss.piece >= len(stage.pieces) {
		r.leaveIfOver(iss)
		return
	}
	r.nextPiece(iss)
}

// placeSendBack keeps a no-worker visit's send-back at its recorded offset after
// the preceding work. Ordinary send-backs still open at the piece's own end.
func (r *run) placeSendBack(iss *issueRun, sent piece, ended time.Time) {
	if r.lengths == nil && !sent.backAt.IsZero() {
		r.schedule(event{at: ended.Add(sent.backAt.Sub(sent.recEnd)), kind: passSendBack,
			issue: iss.key, back: iss.current(), backAt: sent.backAt})
		return
	}
	r.openRound(iss, sent)
}

// endSendBack decides the reads of a delayed send-back before opening its round.
// The preceding piece has ended, but this move still owns the answer and rework.
func (r *run) endSendBack(iss *issueRun, at time.Time) bool {
	stage := iss.current()
	place := slices.IndexFunc(stage.pieces, func(each piece) bool { return each.backAt.Equal(at) })
	if place < 0 {
		return false
	}
	back := sendBackRead{piece: place, phase: stage.pieces[place].backFrom, at: at}
	stage.pieces[place].backAt = time.Time{}
	var held [2]*window.MergeStateRead
	reads := held[:0]
	// Retire these placement marks before deciding: a dropped loop can move the next
	// send-back's reads onto this same offset, but those are a different visit's reads.
	stage.marks = slices.DeleteFunc(stage.marks, func(fact mark) bool {
		if fact.ends && fact.rec.Equal(at) {
			reads = append(reads, fact.read)
			return true
		}
		return false
	})
	moved := false
	for _, read := range reads {
		if r.decideRead(iss, read, true, &back) {
			moved = true
			// Further answers to this visit still count, but cannot remove the
			// loop of a later send-back carried onto the preceding piece.
			back.piece = -1
		}
	}
	r.placeSendBack(iss, stage.pieces[place], r.now)
	if moved {
		r.bindAt(iss, stage.pieces[place])
	}
	if moved && !iss.running {
		iss.ended = r.now
		if iss.piece < len(stage.pieces) {
			r.nextPiece(iss)
		} else {
			iss.left = 0
		}
	}
	r.leaveIfOver(iss)
	r.touch(iss)
	return true
}

// nextPiece puts the piece the issue stands at next before the loop: it falls due at its own
// offset from the start of the issue's work, and at the run's own moment where that offset has
// already passed.
func (r *run) nextPiece(iss *issueRun) {
	following := iss.current().pieces[iss.piece]
	iss.left = following.length
	iss.dueAt = iss.base.Add(following.due)
	if iss.dueAt.Before(r.now) {
		iss.dueAt = r.now
	}
	r.schedule(event{at: iss.dueAt, kind: PassDue, issue: iss.key})
	r.touch(iss)
}

// stopWork stops the work of each issue that waits on something the rule stops the phase for:
// what is left of the work starts again from where it stopped when the issue comes back
// (assumption 20). Under the daemon's own rule that is a wait on open children alone, which
// moves a parent whose phases have started out of its phase; the work of an issue that waits on
// a link or on a person goes on, and so does the admitted work of an issue standing at
// admitted, whose open children hold its first worker phase alone (run.firstPhaseHold), as the
// daemon moves no parent into awaiting_children from admitted (record.OpenChildHolds). A hold
// and a design gate hold a start alone, whatever the rule says, so neither stops work under way.
// The daemon's move of a parent into awaiting_children is a move of its pass, so a down span of
// the daemon and a pause of its project hold it, and the work runs on through either until the
// first walk after it (run.loop).
func (r *run) stopWork() {
	// What holds a running issue is read again only where a change took its reading back
	// (run.changed), which every start, end and cut of work does: with none since the last
	// walk, every issue that walk left running still runs on.
	if r.stopsRead {
		return
	}
	r.stopsRead = true
	// An issue runs work only while it is active.
	for iss := range r.activeIssues() {
		if !iss.running {
			continue
		}
		switch kind, _ := r.heldOf(iss); kind {
		case WaitLink, WaitChildren:
			if r.admission.WaitStopsPhase(kind) && (kind != WaitChildren || !iss.standsAtAdmitted()) {
				r.cutPiece(iss)
			}
		}
	}
}

// suspendStoppedTrees stops the work under way of each issue whose tree has stopped
// (treeStopped), as the daemon suspends every role of a tree whose root has left the workflow or
// lingers after its close while it gives back the tree's slots (record.NeedsSlot). What is left
// of the work starts again from where it stopped (cutPiece, assumption 20) once the tree comes
// back and the line hands the issue its start: with a slot where its phase keeps one, and with
// none where it keeps none. A piece whose length has run out ends as it stood to.
//
// A tree stops only at a change that takes back the readings of its members (run.changed): its
// root's leave, a fact of the record of a root the run runs no work of, or a member's move into
// another tree. Each such member stands among the issues the next reading of the line reads
// again (lineDirty), so the walk reads those alone, and an issue a stop takes back joins them. A
// rule of a caller's own, which shapes no work, stops none.
func (r *run) suspendStoppedTrees() {
	if !r.shaped {
		return
	}
	// The bound is read at each step, since a cut appends the issues it takes back.
	for at := 0; at < len(r.lineDirty); at++ {
		if iss := r.lineDirty[at]; iss.running && r.requireTreeState(r.treeOf(iss)) && r.treeStopped(r.treeOf(iss)) {
			r.cutPiece(iss)
		}
	}
}

// cutPiece stops the work under way where some of it is left to run, so that it starts again
// from where it stopped; work whose length has run out ends as it stood to.
func (r *run) cutPiece(iss *issueRun) {
	ran := r.now.Sub(iss.since)
	if ran < 0 {
		ran = 0
	}
	if ran >= iss.left {
		return
	}
	iss.ran += ran
	iss.left -= ran
	iss.running, iss.ended = false, r.now
	iss.dueAt = r.now
	iss.gen++
	r.touch(iss)
}

// placeMarks puts the facts of an issue's work that the record shows between two of its moments
// where the run's work puts them: at is the run's moment of from, each fact falls at its share of
// the stretch from there as paced says the run's work takes it (pace), and a fact before from is
// of the stretch too where lowest says so, which the start of an issue's work reads the facts
// before it by. A zero until is the stretch that runs on past the work's last piece. A read at
// the end of a piece is that piece's, which decides it as it ends (run.decideEndReads), and no
// stretch places it. A read placed from the end of a piece (generation 0) is of the stretch
// after that piece, which the start of the next piece decides where the run reaches it no sooner
// (run.decideGapReads).
//
// A filing is placed at the moment the work reaches it, generation and all, so that a wait that
// stops the piece before it puts it off with the piece; the child's arrival, at its recorded
// offset from the filing, is the filing's own and waits on no later work (run.fileChild).
//
// A run that takes its lengths from the models puts each fact at the start of the work that
// holds it: how far into that work the record put it is a length of the window the forecast
// is about, which R5 takes nothing of.
func (r *run) placeMarks(iss *issueRun, from, until, at time.Time, gen uint64, lowest bool, paced pace) {
	stage := iss.current()
	if stage == nil {
		return
	}
	for _, each := range stage.marks {
		switch {
		case each.ends:
			continue
		case !until.IsZero() && !each.rec.Before(until):
			continue
		case !lowest && each.rec.Before(from):
			continue
		}
		when := at
		if r.lengths == nil {
			when = at.Add(paced.of(each.rec.Sub(from)))
		}
		if when.Before(at) {
			when = at
		}
		switch {
		case each.child != "":
			child := r.issues[each.child]
			if child == nil {
				continue
			}
			// The child arrives at its recorded offset from the filing, wherever the work
			// puts the filing.
			var arrives time.Duration
			if !child.recArrival.IsZero() {
				arrives = child.recArrival.Sub(each.rec)
			}
			r.schedule(event{at: when, kind: passFiling, issue: each.child, source: iss.key, gen: gen, arrives: arrives})
		case each.entry != nil:
			r.schedule(event{at: when, kind: PassMerge, repo: each.entry.repo, enter: each.entry, source: iss.key, gen: gen})
		case each.read != nil:
			if gen == 0 {
				iss.gapReads = append(iss.gapReads, gapRead{stage: stage, read: each.read})
			}
			r.schedule(event{at: when, kind: PassMergeState, issue: iss.key, read: each.read, source: iss.key, gen: gen})
		case each.phaseEntry != nil:
			r.schedule(event{at: when, kind: passPhaseEntry, issue: iss.key, source: iss.key,
				gen: gen, phaseEntry: each.phaseEntry, entryStage: stage})
		case each.ready:
			r.schedule(event{at: when, kind: PassReady, issue: iss.key, source: iss.key, gen: gen})
		case each.pull != nil && r.binds():
			// An opening acts on nothing but a binding of the issue's slot.
			r.schedule(event{at: when, kind: PassPull, issue: iss.key, source: iss.key, gen: gen})
		}
	}
}

// fileChild brings into being a child that its parent's work filed at the run's moment, where
// no filing of the run has brought it already: it holds its parent from now on (run.childOpen).
// Its worked stage reaches the line at arrive, or now where that has passed. No later work of
// the parent takes the filing or the arrival back.
func (r *run) fileChild(key string, arrive time.Time) {
	child := r.issues[key]
	if child == nil || !child.filedAt.IsZero() {
		return
	}
	child.filedAt = r.now
	if len(child.stages) > 0 {
		arrive = maxTime(arrive, r.now)
		child.stages[0].arrive = arrive
		if child.stage == 0 {
			child.dueAt = arrive
		}
		if arrive.After(r.now) {
			r.schedule(event{at: arrive, kind: PassArrival, issue: key})
		}
	}
	r.touch(child)
}

// offerEntry puts a pull request's stay before the merge rule: it waits until a step of the
// rule lets it into the queue (MergeStep.Enters). A pull request stands in its queue once at a
// time, so a stay offered while another stay of it stands in the queue or waits to enter it
// waits apart (queueRun.deferred) until that one leaves (run.release). From the moment it is
// offered the issue whose stage holds it counts it, since an issue whose pull request waits for
// a rule's leave to enter the queue has not finished its work (R12 of the merge window's spec,
// version 25: a merger whose pull request the window holds waits), and neither has one whose
// pull request waits for an earlier stay of it to leave. A stay is offered once: an offer of a
// stay offered already makes no second stay of it. A stay of a pull request the run has merged
// plays no more (run.settleMerged).
func (r *run) offerEntry(entry *queueEntry) {
	if entry.offered {
		return
	}
	entry.offered = true
	queue := r.queues[entry.repo]
	if queue == nil {
		return
	}
	if queue.merged[entry.pullRequest] {
		if owner := r.settleStay(entry); owner != nil {
			r.leaveIfOver(owner)
		}
		return
	}
	if owner := entry.owner; owner != nil && !entry.counted {
		owner.inQueue++
		entry.counted = true
	}
	r.drawStay(entry, r.now)
	if queue.holds(entry.pullRequest) {
		queue.deferred = append(queue.deferred, entry)
		return
	}
	queue.waiting = append(queue.waiting, entry)
	r.stepQueue(queue)
}

// settleMerged settles each other stay of the pull request of merged, a stay that has just
// merged in the run, that has not entered the queue by then: the stays that waited apart behind
// it, and those of the issue's pull requests the run reads whose offer has still to come, from
// the issue's work or at their recorded moment. A merged pull request is in the base branch, and
// GitHub's queue takes it in no more and never removes it, so no such stay plays, and none waits
// for an offer that never comes. It answers the issue whose stage holds one of them, nil for
// none, so that the issue leaves the workflow where that stay was all it waited for.
func (r *run) settleMerged(queue *queueRun, merged *queueEntry) *issueRun {
	var owner *issueRun
	end := func(stay *queueEntry) {
		if held := r.settleStay(stay); held != nil {
			owner = held
		}
	}
	queue.deferred = slices.DeleteFunc(queue.deferred, func(stay *queueEntry) bool {
		if stay.pullRequest != merged.pullRequest {
			return false
		}
		end(stay)
		return true
	})
	if iss := r.issues[merged.issue]; iss != nil {
		for _, stay := range iss.queueStays {
			if stay.repo == merged.repo && stay.pullRequest == merged.pullRequest &&
				stay.entered.IsZero() && stay.exited.IsZero() {
				end(stay)
			}
		}
	}
	return owner
}

// settleStay ends a stay of a merged pull request that has not entered its queue: it plays no
// more, so it enters no queue and no measure of one, and the issue whose stage holds it counts it
// out where it had counted it. It answers that issue, nil for a stay no stage holds, whether the
// issue had counted the stay or not: a stay still to be offered held its stage open all the same
// (stage.entering), so its issue may leave now. Its exit stays unset, so its stage holds no
// obligation for it in the run (stage.lastObligation), while the record's own gap to the stage's
// close still reads its recorded exit (stage.residual).
func (r *run) settleStay(stay *queueEntry) *issueRun {
	stay.offered = true
	if stay.owner != nil && stay.counted {
		stay.owner.inQueue--
		stay.counted = false
	}
	return stay.owner
}

// stepQueue asks the merge rule what a queue does at the run's moment and does it: the pull
// requests it lets in enter, the entries it names leave, and the moment it asks to be read at
// goes on the heap. A step that moved an entry is asked again at once, since the queue the rule
// read has changed. Each such step lets a waiting stay in or takes a standing one out, and the
// stay a leave puts before the rule in its place (queueRun.offerNext) is one the run had offered
// already: the run holds a fixed number of stays, each of which enters and leaves once, so the
// asking ends, a stay that enters and leaves in one instant included.
func (r *run) stepQueue(queue *queueRun) {
	for {
		step := r.merge.Step(r.ask(queue), r.now)
		moved := r.admit(queue, step.Enters)
		if r.release(queue, step.Leaves) {
			moved = true
		}
		if next := step.Next; next.After(r.now) && (queue.wake.IsZero() || next.Before(queue.wake)) {
			queue.wake = next
			r.schedule(event{at: next, kind: PassMerge, repo: queue.repo})
		}
		r.watch(queue, step.Watch)
		if !moved {
			return
		}
	}
}

// ask is the queue as the merge rule reads it at the run's moment.
func (r *run) ask(queue *queueRun) Queue {
	repo := r.w.Repositories[queue.repo]
	queue.readEntries = queue.readEntries[:0]
	for _, entry := range queue.entries {
		queue.readEntries = append(queue.readEntries, entry.read())
	}
	queue.readWaiting = queue.readWaiting[:0]
	for _, entry := range queue.waiting {
		queue.readWaiting = append(queue.readWaiting, entry.read())
	}
	ask := Queue{
		Repo:         queue.repo,
		Entries:      queue.readEntries,
		Waiting:      queue.readWaiting,
		Settings:     r.queueSettings(queue.repo),
		Record:       repo,
		Pulls:        func() []QueuePull { return r.pulls(queue, repo) },
		PullsChanged: queue.reading.takeChanged,
		Conflicts:    repoConflicts{run: r, repo: queue.repo},
		Draw:         r.draws.of(DrawMerge),
	}
	if r.lengths != nil {
		ask.Run = func() (time.Duration, bool) { return r.drawGroupRun(queue.repo) }
	}
	return ask
}

// admit lets into the queue each pull request a step named of those waiting: it enters at the
// run's moment, and the run keeps the stay it begins (queueRun.stays).
func (r *run) admit(queue *queueRun, enters []int) bool {
	moved := false
	for _, number := range enters {
		place := slices.IndexFunc(queue.waiting, func(each *queueEntry) bool { return each.pullRequest == number })
		if place < 0 {
			continue
		}
		entry := queue.waiting[place]
		queue.waiting = slices.Delete(queue.waiting, place, place+1)
		// A stay that stood in the queue at the window's start entered it when the record
		// shows, before the run began.
		entered := r.now
		if entry.standing {
			entered = entry.recEntered
		}
		entry.entered = entered
		entry.wait = r.signals.queued(entered)
		entry.stay = len(queue.stays)
		r.drawStay(entry, entered)
		queue.stays = append(queue.stays, Stay{Entered: entered})
		queue.entries = append(queue.entries, entry)
		moved = true
	}
	return moved
}

// release takes out of its queue each entry a step named: its stay ends as the step says, the
// issue whose stage holds it counts it out, and that issue leaves the workflow where nothing of
// it is left. After a removal the next stay of its pull request that waited for it comes before
// the rule (queueRun.offerNext); after a merge the pull request has merged, and no other stay of
// it that has not entered the queue plays (run.settleMerged), and the merge ends the binding of
// its issue's slot to the approval of its head where the issue stands in merging, and where it
// does not, at its move into merging, as the daemon takes the merge (run.endBindingAtMerge).
// Under the models of R5 the cause of a removal is the models' own, since the causes the record
// or the rule's own work name are outcomes of the held-out window, and a pull request of the
// project's issues that they remove comes back (run.reEnter).
func (r *run) release(queue *queueRun, leaves []MergeOutcome) bool {
	moved := false
	for _, outcome := range leaves {
		place := slices.IndexFunc(queue.entries, func(each *queueEntry) bool {
			return each.pullRequest == outcome.PullRequest
		})
		if place < 0 {
			continue
		}
		entry := queue.entries[place]
		queue.entries = slices.Delete(queue.entries, place, place+1)
		r.signals.left(entry.wait, r.now)
		if r.lengths != nil && !outcome.Merged {
			outcome.Cause = r.drawRemoval(entry.repo)
		}
		stay := &queue.stays[entry.stay]
		stay.Exited, stay.Merged, stay.Cause = r.now, outcome.Merged, outcome.Cause
		owner := entry.owner
		if outcome.Merged {
			queue.merged[entry.pullRequest] = true
			queue.reading.merge(entry.pullRequest)
			if settled := r.settleMerged(queue, entry); owner == nil {
				owner = settled
			}
			if merger := r.issues[entry.issue]; merger != nil {
				r.endBindingAtMerge(merger)
			}
		} else {
			queue.offerNext(entry.pullRequest)
		}
		entry.exited = r.now
		if entry.owner != nil {
			entry.owner.inQueue--
		}
		if !outcome.Merged && r.issues[entry.issue] != nil {
			r.reEnter(entry)
		}
		if owner != nil {
			if r.shaped && r.rule.verifyingChildClosed {
				// Queue completion can put an exhausted merger into verifying while its
				// close still waits, changing whether it holds its own parent.
				r.touch(owner)
			}
			r.leaveIfOver(owner)
		}
		moved = true
	}
	return moved
}

// ranks reads the place of each issue with a pull request of the queue's repository in the
// run's delivery order, the lowest place ranking highest: the order the run's priority rule puts
// them in (queueRun.rankOf, and queueRun.unranked for an issue the order does not place). The
// places stand as the last reading gave them where no reading of those issues has been taken
// back since, or where each reading taken again is the one before (issueRun.version): the
// rule's order is a function of the line alone (PriorityRule).
//
// A rule that orders the line by comparing two issues at a time (lineComparer) gives the one
// order that comparison and the issues' places in the line agree on, so the issues whose
// readings moved are taken out of the last order and each put back where the comparison puts
// it, which is the order a sort of the whole line gives.
func (r *run) ranks(queue *queueRun) {
	if queue.ranksRead {
		return
	}
	queue.ranksRead = true
	first := queue.rankOf == nil
	if first {
		queue.rankMarked = newIssueSet(len(r.order))
	}
	// Only a reading a change took back can have moved since the last reading of the order:
	// every other issue's reading stands with its version (run.keptState).
	read := queue.rankDirty
	if first {
		read = queue.ranked
	}
	comparer, compares := r.priority.(lineComparer)
	if compares && queue.fields == nil {
		queue.fields = make([]IssueState, len(queue.ranked))
	}
	queue.moved = queue.moved[:0]
	for _, iss := range read {
		at := queue.rankedAt[iss]
		if compares {
			// A rule that compares two issues at a time reads only the fields of the line,
			// and of those only the ones compareLine reads can move the order.
			fields := r.lineFields(iss)
			if first || !sameOrderFields(&fields, &queue.fields[at]) {
				queue.fields[at] = fields
				queue.moved = append(queue.moved, at)
			}
			continue
		}
		waiting, _ := r.heldOf(iss)
		r.keptState(iss, waiting)
		if queue.versions[at] != iss.version {
			queue.versions[at] = iss.version
			queue.moved = append(queue.moved, at)
		}
	}
	queue.rankDirty = queue.rankDirty[:0]
	clear(queue.rankMarked)
	if !first && len(queue.moved) == 0 {
		return
	}
	queue.ranksGen++
	if compares {
		if first {
			queue.order = make([]int, len(queue.ranked))
			for at := range queue.order {
				queue.order[at] = at
			}
			slices.SortFunc(queue.order, func(a, b int) int {
				return cmp.Or(comparer.compareStates(&queue.fields[a], &queue.fields[b]), cmp.Compare(a, b))
			})
			queue.rankOf = make([]int, len(queue.ranked))
			queue.unranked = len(queue.ranked)
		} else {
			r.reorder(queue, comparer)
		}
		for rank, at := range queue.order {
			queue.rankOf[at] = rank
		}
		return
	}
	queue.line = queue.line[:0]
	for _, iss := range queue.ranked {
		queue.line = append(queue.line, iss.state)
	}
	placed := places(r.priority, queue.line)
	queue.rankOf = make([]int, len(queue.ranked))
	queue.unranked = len(placed)
	for at, iss := range queue.ranked {
		rank, held := placed[iss.key]
		if !held {
			rank = queue.unranked
		}
		queue.rankOf[at] = rank
	}
}

// reorder takes the issues whose readings moved (queueRun.moved) out of the queue's delivery
// order and puts each back at the place comparer gives it, a tie falling to the issues' places
// in the line, as the rule's own sort of the line breaks one.
func (r *run) reorder(queue *queueRun, comparer lineComparer) {
	slices.Sort(queue.moved)
	queue.order = slices.DeleteFunc(queue.order, func(at int) bool {
		_, found := slices.BinarySearch(queue.moved, at)
		return found
	})
	for _, at := range queue.moved {
		fields := &queue.fields[at]
		place, _ := slices.BinarySearchFunc(queue.order, at, func(other, _ int) int {
			return cmp.Or(comparer.compareStates(&queue.fields[other], fields), cmp.Compare(other, at))
		})
		queue.order = slices.Insert(queue.order, place, at)
	}
}

// sameOrderFields says whether two readings of an issue's line fields read alike in each field
// the comparison of a line reads (compareLine).
func sameOrderFields(a, b *IssueState) bool {
	return a.Key == b.Key && a.Priority == b.Priority && a.Returned == b.Returned && a.Due.Equal(b.Due) &&
		a.Root == b.Root && a.RootRank == b.RootRank && a.Rank == b.Rank
}

// predecessors is the pull requests of the issues whose merge key's issue records an explicit
// merge order behind, by the links standing at the run's moment.
func (r *run) predecessors(key string, ofIssue map[string][]int) []int {
	in := r.w.Issues[key]
	if in == nil {
		return nil
	}
	var out []int
	for _, link := range in.Predecessors {
		if standing(link.From, link.To, r.now) {
			out = append(out, ofIssue[link.Predecessor]...)
		}
	}
	return out
}

// workHead is the commit the pull request's head stands on at the run's moment at as its own
// work has reached it (R2): the head the record shows at the moment that work stands at
// (workMoment), and the head it shows at at for a pull request of another project or one whose
// issue the run runs no work of.
func (r *run) workHead(pull window.PullRequest, at time.Time) string {
	return pull.HeadAt(cmp.Or(r.workMoment(pull, at), at))
}

// workMoment is the moment of the record the pull request's own work stands at at the run's
// moment at (workAt), the zero time for a pull request of another project, whose work the run
// orders none of, and for one whose issue the run runs no work of.
func (r *run) workMoment(pull window.PullRequest, at time.Time) time.Time {
	if pull.OtherProject {
		return time.Time{}
	}
	return workAt(r.issues[pull.Issue], at)
}

// queueSettings is the settings in force over a repository's merge queue at the run's moment:
// the last version of the settings of the base branch that queue is on (Repository.BaseBranch,
// the repository's default branch) that came into force by then. Settings that name no branch
// are the repository's own queue, which is what a window written by hand for one queue holds. A
// version with no parameters is the ruleset holding no merge queue rule from then on (raw's
// QueueSettings), which leaves the queue no settings of its own rather than the earlier ones. A
// repository whose base branch the window could not read takes no branch's settings, and its
// queue runs under the parameters the rule's name gives and GitHub's defaults for the rest.
func (r *run) queueSettings(name string) window.QueueParams {
	repo := r.w.Repositories[name]
	if repo == nil {
		return window.QueueParams{}
	}
	var settings window.QueueParams
	for _, each := range repo.QueueSettings {
		if (each.Branch != "" && each.Branch != repo.BaseBranch) || each.From.After(r.now) {
			continue
		}
		settings = window.QueueParams{}
		if each.Params != nil {
			settings = *each.Params
		}
	}
	return settings
}

// leaveIfOver takes an issue out of the workflow only when its stage has a known terminal
// disposition and its work has ended. A successful close waits for its queue stays too, until
// none of them is still in its queue or still to enter it; a park waits for none, since the
// daemon parks an issue whatever its pull request does in the queue (stage.lastObligation). The
// exit then follows the stage's last obligation in the run by the recorded gap that remains
// after the last obligation of the record (stage.residual). Parking releases the slot and ends
// flight without setting done, and each stay of the stage still in its queue or still to enter
// it plays on apart from the issue (run.keepStaysApart). Unfinished work stays in flight. Either
// kind of exit leaves the next stage reachable at its reopen.
//
// The daemon gives back the slot of an issue that is done or has left the workflow at its pass
// (record.NeedsSlot, admit's releaseSlots), which a down span of the daemon and a pause of its
// project hold (passHeld): an issue that leaves while one stands keeps its slot until the first
// pass that runs after it (releaseHeldOver), while its done and the end of its flight stay at its
// own exit.
func (r *run) leaveIfOver(iss *issueRun) {
	if !iss.workOver() || iss.current() == nil {
		return
	}
	stage := iss.current()
	if r.lengths == nil && slices.ContainsFunc(stage.pieces, func(each piece) bool { return !each.backAt.IsZero() }) {
		return
	}
	switch stage.terminal {
	case unfinished:
		return
	case completed:
		if iss.inQueue > 0 || stage.entering() {
			return
		}
	}
	settled := stage.lastObligation(iss.ended, func(stay *queueEntry) time.Time { return stay.exited })
	if leave := settled.Add(stage.residual()); r.now.Before(leave) {
		r.schedule(event{at: leave, kind: passLeave, issue: iss.key, gen: iss.gen})
		return
	}
	if !r.passHeld() {
		r.releaseSlot(iss, false)
	} else if iss.slot {
		r.heldOver = append(r.heldOver, iss)
	}
	if stage.terminal == completed {
		iss.done = r.now
	} else {
		r.keepStaysApart(iss, stage)
	}
	iss.out, iss.exited = true, r.now
	r.unbind(iss)
	iss.frozenConflicts = nil
	iss.stage++
	if _, flew := iss.flight.finish(r.now); flew {
		r.changeFlight(-1)
	}
	iss.started, iss.piece, iss.ran, iss.left, iss.stretch = false, 0, 0, 0, time.Time{}
	iss.ready = false
	iss.dueAt = time.Time{}
	if next := iss.current(); next != nil {
		iss.dueAt = next.arrive
		iss.left = next.pieces[0].length
	}
	r.touch(iss)
}

// keepStaysApart takes the stays of the stage a park has just ended that are still in their
// queue or still to enter it out of the issue's obligations: each plays on in its queue, enters
// it and leaves it as it would have, and its stay counts in the measures of that queue, but the
// issue counts it no more, and its leave asks nothing of the issue (run.release), whose next
// stage holds none of it.
func (r *run) keepStaysApart(iss *issueRun, stage *stage) {
	for _, stay := range stage.stays {
		if stay.owner != iss || !stay.exited.IsZero() {
			continue
		}
		if stay.counted {
			iss.inQueue--
			stay.counted = false
		}
		stay.owner = nil
	}
}

// takeSlot gives the issue one of the cap's slots: the wait it stood in for one is over.
func (r *run) takeSlot(iss *issueRun) {
	iss.slot, iss.slotSince, iss.forWait = true, r.now, false
	r.holders.add(iss.place)
	iss.slots = append(iss.slots, SlotSpan{Taken: r.now})
	r.holdersRead, r.holdersMoved = false, true
	r.touch(iss)
}

// releaseSlot gives back the slot an issue holds. forWait says a wait on another issue stood
// over it when the pass took the slot, which the daemon marks on the issue
// (record.Issue.ReleasedForWaitAt): an issue released so goes on working and stands in the line
// for a slot again, and one released for anything else — a phase that keeps none, the merger's
// ready mark — stands in it for nothing.
func (r *run) releaseSlot(iss *issueRun, forWait bool) {
	if iss == nil || !iss.slot {
		return
	}
	iss.slot, iss.forWait, iss.givenAt = false, forWait, r.now
	r.holders.drop(iss.place)
	if last := len(iss.slots) - 1; last >= 0 && iss.slots[last].Given.IsZero() {
		iss.slots[last].Given = r.now
	}
	r.holdersRead, r.holdersMoved = false, true
	r.touch(iss)
}

// releaseHeldOver gives back, at the first pass that runs after a span in which no pass of the
// daemon runs (run.daemonDown) or a pause of its project, the slot of each issue the run took out
// of the workflow while one held the pass (run.heldOver): the release that span held, made
// before the rule decides, as the daemon's pass releases before it promotes. An issue the record
// brought back into the workflow under a pause that held every pass between its exit and its
// return keeps the slot as a holder (backUnderPause), which the rule judges as it judges every
// other (slotRule.givesBack), as the daemon's own pass reads a slot that an issue re-admitted
// during a pause still holds (record.NeedsSlot).
func (r *run) releaseHeldOver() {
	for _, iss := range r.heldOver {
		if iss.slot && iss.out && !r.backUnderPause(iss) {
			r.releaseSlot(iss, false)
		}
	}
	r.heldOver = r.heldOver[:0]
}

// backUnderPause says whether the record has brought iss back into the workflow, at the arrival
// of its next stage, where the daemon took the return in while its project was paused, so that no
// pass gave back the slot iss held between its exit and its return. The daemon takes in a return
// that falls inside a span in which no pass of it runs (run.daemonDown) at the first decision that
// ends the span, in order after the exit, whose own pass gives the slot back there unless the
// project is paused then (admit's Apply).
func (r *run) backUnderPause(iss *issueRun) bool {
	if !iss.inStage(r.now) {
		return false
	}
	takenIn := iss.current().arrive
	for _, span := range r.daemonDown {
		if span.Holds(takenIn) {
			takenIn = span.To
			break
		}
	}
	return inSpans(r.w.Pauses, takenIn, pauseBounds)
}

// releaseReadmittedTree gives back every slot an issue of the tree of root holds, and clears the
// mark of each release for a wait of it, where the record admits root again as its own tree's
// root while the project is paused, under a rule whose daemon does so
// (slotRule.readmissionReleasesTree, admit's releaseTreeSlots): the slots the passes the pause
// held would have given back while the tree stood stopped. It acts only where the tree stood
// stopped in the run until that moment, as the daemon's tree always has before its root comes
// back: a root whose work the rule moved past the re-admission has not left, and no slot of its
// tree is one a pause held.
func (r *run) releaseReadmittedTree(root *issueRun) {
	if !r.shaped || !r.rule.readmissionReleasesTree || !r.pausedNow() || !r.readmittedRoot(root) {
		return
	}
	for _, iss := range r.order {
		if (!iss.slot && !iss.forWait) || r.treeOf(iss) != root.key {
			continue
		}
		if iss.slot {
			r.releaseSlot(iss, false)
			continue
		}
		iss.forWait = false
		r.touch(iss)
	}
}

// readmittedRoot says whether the record admits root into the workflow again at the run's
// moment as the root of the tree it stood in before (readmit's claim.IsTreeRoot of its old tree),
// and that tree stood stopped in the run until then. Both are read at the last moment before the
// run's own, since every span of the record is half open.
func (r *run) readmittedRoot(root *issueRun) bool {
	before := r.now.Add(-time.Nanosecond)
	for _, entry := range root.in.Timeline.Entries {
		if entry.Reopen && entry.At.Equal(r.now) {
			return root.tree(before) == root.key && r.treeStoppedAt(root.key, before)
		}
	}
	return false
}

// readControls reads whether a span in which no pass of the daemon runs (run.daemonDown) and a
// pause of its project hold the run's moment, again only where the run's moment has crossed an
// end of one since the last reading: a boot, a first decision and a resume are such ends, so no
// reading taken inside a span stands past it.
func (r *run) readControls() {
	for r.controlCrossed < len(r.controlEdges) && !r.controlEdges[r.controlCrossed].After(r.now) {
		r.controlCrossed++
		r.controlRead = false
	}
	if !r.controlRead {
		r.down = inSpans(r.daemonDown, r.now, func(span window.Span) (time.Time, time.Time) { return span.From, span.To })
		r.paused = inSpans(r.w.Pauses, r.now, pauseBounds)
		r.controlRead = true
	}
}

// pauseBounds is the span of the record a pause of the project stands over, a zero end being a
// pause the window's reach never ends.
func pauseBounds(pause window.PauseSpan) (time.Time, time.Time) { return pause.From, pause.To }

// passHeld says whether a span of the window holds the daemon's pass at the run's moment: a down
// span of the daemon, or a process of it before its first decision, in which no pass of it runs
// (run.daemonDown, assumption 19), or a pause of its project, in which its pass does nothing
// (assumption 32). Either holds every start, every slot release and every stop of work the pass
// would make (readControls).
func (r *run) passHeld() bool {
	r.readControls()
	return r.down || r.paused
}

// daemonDownSpans is each span of w in which no pass of the daemon runs, in time order and joined
// where one runs into the next (run.daemonDown, assumption 19): each down span of the daemon
// (window.Window.DownSpans), and each process of it from its start to its first decision
// (firstDecision). A process decides nothing before then, and the work already under way runs on
// through that span as through a down span. A boot whose record marks no decision after its start
// holds nothing. The window keeps its down spans and its boots as its reader read them.
func daemonDownSpans(w window.Window) []window.Span {
	spans := slices.Clone(w.DownSpans)
	for _, boot := range w.Boots {
		if initializes(boot) {
			spans = append(spans, window.Span{From: boot.At, To: firstDecision(boot)})
		}
	}
	slices.SortStableFunc(spans, func(a, b window.Span) int { return a.From.Compare(b.From) })
	joined := spans[:0]
	for _, span := range spans {
		if last := len(joined) - 1; last >= 0 && !span.From.After(joined[last].To) {
			joined[last].To = maxTime(joined[last].To, span.To)
			continue
		}
		joined = append(joined, span)
	}
	return joined
}

// firstDecision is the moment the record bounds the first decision of the daemon's process that
// started at boot.At by. The daemon decides nothing before its boot's reconcile, its first
// admission pass (the workflow runtime's reconcileListing, a boot step before its readiness
// line), which the record marks by the reconcile's line that it holds roots for the Dispatch
// consumer (window.Boot.Holding): on every boot of w1 and w3 the first slot moved after that
// line. Where the record lacks it, the readiness line stands in (Boot.Started), which the daemon
// writes once its boot steps are done, so it bounds the decision from above and is no measure of
// it; where the record lacks that too, the process start itself does, which holds nothing.
func firstDecision(boot window.Boot) time.Time {
	switch {
	case !boot.Holding.IsZero():
		return boot.Holding
	case !boot.Started.IsZero():
		return boot.Started
	}
	return boot.At
}

// initializes says whether the record marks the first decision of the process that started at
// boot.At after that start (firstDecision), so that no pass of the daemon runs between the two.
func initializes(boot window.Boot) bool {
	return !boot.At.IsZero() && firstDecision(boot).After(boot.At)
}

// pausedNow says whether the project is paused at the run's moment: whether a pause of the
// window holds it, one the window's reach never ends holding it from its start on
// (readControls).
func (r *run) pausedNow() bool {
	r.readControls()
	return r.paused
}

// capAt is the admission cap in force at at: the window's first cap where every change of it
// falls after at.
func (r *run) capAt(at time.Time) int {
	if len(r.w.Caps) == 0 {
		return 0
	}
	slots := r.w.Caps[0].Cap
	for _, each := range r.w.Caps {
		if each.At.After(at) {
			break
		}
		slots = each.Cap
	}
	return slots
}

// boundAt is the bound on the slots P0 work may hold past the cap at at, zero where the window
// holds none.
func (r *run) boundAt(at time.Time) int {
	return inForce(r.w.P0Bounds, at, func(b window.BoundAt) (time.Time, int) { return b.At, b.Bound })
}

// result is what the run answers of each issue of the window, with the measures of R4 over its
// own work, the conflicts it decided and the distributions it drew a length from.
func (r *run) result(opts Options) Result {
	out := Result{
		Rules:     map[Kind]string{Admission: opts.Admission, Merge: opts.Merge, Priority: opts.Priority},
		Seed:      opts.Seed,
		Issues:    make(map[string]IssueResult, len(r.keys)),
		Conflicts: r.conflicts.report(r.w),
		// The signals the window records nowhere, which gave no reading at any pass.
		UnrecordedSignals: r.signals.unrecorded,
		Distributions:     r.distributions(),
	}
	for _, key := range r.keys {
		iss := r.issues[key]
		done := iss.done
		if done.Before(r.w.From) {
			// Keep past completion for links and the timeline, but IssueResult reports
			// only moments this run reached.
			done = time.Time{}
		}
		out.Issues[key] = IssueResult{FirstStart: iss.firstStart, Slots: iss.slots, Done: done}
	}
	out.Scorecard = Measure(r.timeline())
	return out
}

// requireStageAnchor prevents unknown earlier admitted work from being treated
// as a fresh admission of the first later retained phase. Carried initial state
// is fixed across rules, and an already-started simulated stage needs no restart.
func (r *run) requireStageAnchor(iss *issueRun) bool {
	stage := iss.current()
	if stage == nil || iss.started || stage.recBase.Before(r.w.From) {
		return true
	}
	for _, span := range iss.in.Timeline.Workflow {
		if span.State != window.WorkflowAnchorUnknown || !standing(span.From, span.To, stage.recBase) ||
			stage.entry != nil && span.Generation != stage.entry.Generation {
			continue
		}
		if r.incomplete == nil {
			r.incomplete = &window.UnreadableInput{Kind: "workflow-start", Subject: iss.key,
				Reason: "unestablished-start", Detail: span.Field + " before " + span.From.Format(time.RFC3339Nano)}
		}
		return false
	}
	return true
}
