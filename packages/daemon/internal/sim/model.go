package sim

import (
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// candidateStatus is the Dispatch status of an issue the daemon may start, and candidateLabel
// the label it reads its project's work by ("Admission and the `legion` label"): an issue
// reaches the line when it stands at the one carrying the other. A window that records no label
// of an issue at its arrival is one whose labels were not collected that far back, and the
// status alone puts the issue in the line.
const (
	candidateStatus = "todo"
	candidateLabel  = "legion"
)

// The words a run names a wait by (IssueState.WaitKind): what holds an issue where it cannot
// start. A rule reads them to say which of them stops the work under way
// (AdmissionRule.WaitStopsPhase).
const (
	// WaitHeld is a hold on the issue itself, at the moments the record holds it, and, under a
	// caller's own rule, a hold on an ancestor of it, which the run reads up the parent links for
	// such a rule alone (run.waitingOn). A holder it holds reads stopped (holderFacts).
	WaitHeld = window.WaitHeld
	// WaitGate is the design gate of the tree the daemon's record names the issue in standing
	// closed.
	WaitGate = window.WaitGate
	// WaitLink is a blocked_by link of the issue whose blocker has not closed (run.blockerDone).
	WaitLink = window.WaitLink
	// WaitChildren is a child of the issue that is still open and holds it: the first worker
	// phase of an issue standing at admitted under its tree's open gate, under every rule
	// (run.firstPhaseHold), and the phase of planning through accepting a parent whose phases
	// have started stands in or starts, under a rule whose children wait stops the phase
	// (run.startedHold), and the merge and the retro of a parent past its last step, under a
	// rule whose open children hold its acceptance (run.retroHold).
	WaitChildren = window.WaitChildren
	// WaitAcceptedAncestor is an ancestor inside the issue's recorded tree standing accepted, in
	// retro or merging, which under a built-in rule holds the first worker start of an issue
	// standing at admitted (run.acceptedAncestorHold). It holds that start alone and is no hold
	// of the issue: the daemon holds such an issue in its line (record.HeldUnderAccepted) and
	// reads no hold of it as a holder (record.HolderStateOf), so a holder that waits on it is
	// idle, or working while a turn of it runs (holderFacts). The simulator holds the word itself.
	WaitAcceptedAncestor = "accepted_ancestor"
)

// piece is one recorded work segment as a run runs it: the phase it is of, the moment and the
// length the record gave it, the moment it falls due at as an offset from the start of its
// stage's work, the stretches of it a worker was in a turn, the facts of the issue's work that
// fall inside it (marks), and the send-back the record shows at its end.
type piece struct {
	phase    phase.Phase
	recStart time.Time
	recEnd   time.Time
	length   time.Duration
	// answer is the one absolute modeled answer moment of an original person wait.
	// It is unset for recorded lengths, unbound waits and generated rework.
	answer time.Time
	// due is the offset from the start of the stage's work at which the piece falls due: the
	// record's own offset, and the offset the work before it gives where a rule or a model
	// has moved that work (run.shapeWork, run.placeConflictLoop).
	due time.Duration
	// turns is each stretch of the piece a worker of the issue was in a turn, by its offset
	// from the piece's own start, in time order and apart from one another: the record's own
	// turns inside the segment, or the turns of the segment the models gave (Work). A piece
	// keeps its turns wherever a rule moves it (run.readTurn).
	turns []TurnSpan
	// unknownTurn is a turn of the record whose end the record cannot show and that may stand
	// inside the piece's segment (UnknownTurnIn), nil for none: a run that reads the piece's
	// record turns needs that end, and refuses (run.readTurn).
	unknownTurn *window.Turn
	// back is the cause of the backward phase move the record shows at the end of the piece,
	// backFrom the phase that move left and backTo the phase it took the work back to, "" for a
	// piece no send-back follows: one round of a send-back loop, which runs until the issue comes
	// back into the phase it left (run.openRound).
	back     string
	backFrom phase.Phase
	backTo   phase.Phase
	// backMove is the record's own move for the send-back. Its evidence says whether a
	// conflicting head made the send-back (run.conflictBack). backMove is nil for a send-back
	// that the run made, and backConflict classifies such a send-back. A decision's conflict loop
	// (run.placeConflictLoop) is a conflicting head's send-back, whatever cause the rule's path
	// reports. A send-back that the models drew (drawStage) is not, whatever cause they drew.
	// Both fields move with back wherever back moves.
	backMove     *window.PhaseMove
	backConflict bool
	// backAt is a send-back after recEnd, from a phase visit with no worker segment.
	// It keeps that move's offset from the preceding work, and is cleared once decided.
	backAt time.Time
	// approved says the piece is a review the record shows ending in the reviewer's approval
	// of the head, the move the daemon binds the issue's slot at (workflow's oweSlot), and
	// merged that it is a stretch in merging the record shows ending in the merge, the move out
	// of merging that ends the binding (workflow's closeMerged and enterVerifying). Work a rule
	// or a model moves carries both with the piece that ends in that move (run.bindAt).
	approved bool
	merged   bool
	// quiet says the piece places no fact of the record at its end: a piece of a conflict loop
	// added after work that had already ended, whose end placed the facts of the stretch after
	// it then (run.placeConflictLoop). readAtEnd says the record shows a read of a merge state at
	// the piece's end (mark.ends), which the piece decides as it ends (run.decideEndReads).
	quiet     bool
	readAtEnd bool
}

// sentToWork says the send-back at the end of the piece took the work back to implementing or
// before it: to where the work a conflicting head needs, the implementer's merge of its base, is
// already the work the issue runs.
func (p piece) sentToWork() bool {
	return p.back != "" && p.backTo != "" && !raw.StretchPhase(raw.Phase(p.backTo))
}

// spans says whether the piece holds a stretch of the record of its own: a recorded segment does,
// and a piece of a conflict loop or of a round the models drew, of no recorded moment, does not.
func (p piece) spans() bool { return p.recStart.Before(p.recEnd) }

// mark is one fact of an issue's work that the run places where the work puts it: a child filed
// by the issue, a pull request of it entering a merge queue, a read of a pull request's merge
// state, the merger's ready mark on its work in merging, or the opening of a pull request of it.
// Its moment moves with the work, so a rule that moves the issue's start moves its children's
// filing and its conflicts with it (R2).
type mark struct {
	rec        time.Time
	child      string
	entry      *queueEntry
	read       *window.MergeStateRead
	phaseEntry *window.PhaseMove
	ready      bool
	// pull is the pull request whose opening the fact is (run.readOpenings): under a rule that
	// binds a slot past the review it ends a binding written before it, and under every rule it
	// tells the pull requests a stretch of the work opened on the moments the work runs at
	// (run.dropLoopFacts).
	pull *window.PullRequest
	// ends says the fact is a read at a piece's recorded end or at its delayed send-back
	// (piece.backAt). The corresponding end decides it before opening the round, and no
	// other piece places it.
	ends bool
}

// sendBackRead binds reads of a no-worker phase visit to its move and the piece
// before it. The phase and moment survive a decision that removes that loop.
type sendBackRead struct {
	piece int
	phase phase.Phase
	at    time.Time
}

// disposition says what ends a stage, independently of the amount of work observed in it.
// Exhausting an unfinished stage is neither a successful close nor a workflow leave.
type disposition uint8

const (
	unfinished disposition = iota
	completed
	parked
)

// stage is one stretch of an issue's recorded work that runs from one arrival: the work from
// its first arrival, and the work the record shows after each reopen, so an issue that reopens
// keeps its later work. Its pieces run at their recorded offsets from the stage's own start.
type stage struct {
	// arrive is the moment the stage may first start: the issue's arrival, or the reopen's
	// moment. It is the zero time for a stage whose arrival another issue's work has still to
	// place: a child filed by a parent of the window (run.place).
	arrive time.Time
	// entry is the daemon's entry that brought the stage, nil where the record holds none: the
	// tree it named and each tree the daemon's lines moved it into after (window.Entry.TreeAt).
	// It belongs to the stage and not to a moment of the run, so a filing that moves the stage's
	// arrival earlier leaves the stage in the tree its entry names.
	entry *window.Entry
	// recBase is the recorded start of the stage's first piece.
	recBase time.Time
	pieces  []piece
	marks   []mark
	// stays is each recorded queue stay of the issue's pull requests that the stage holds
	// (run.queueStage): a stay its work places (a mark), a stay standing in the queue at the
	// window's start, and a stay that ended before that start. Its work and these stays are
	// the obligations of a stage that closes successfully, and its work alone those of one
	// that parks (lastObligation). marks says only where the run places facts, and holds none
	// of the stays standing at the start or ended before it.
	stays []*queueEntry
	// terminal is the first workflow exit of this stage's generation, exit its recorded
	// moment, and worked the recorded end of its last observed work segment. With no exit the
	// stage stays unfinished even after every observed piece has run.
	terminal disposition
	exit     time.Time
	worked   time.Time
}

// gapRead is a read of a merge state the record shows in the stretch after a piece of an issue's
// work, which that piece's end placed (run.placeMarks): the stage the stretch stands in, and the
// read.
type gapRead struct {
	stage *stage
	read  *window.MergeStateRead
}

// issueRun is one issue of a window as a run runs it.
type issueRun struct {
	key string
	in  *window.Issue
	// ancestorPhases is the immutable recorded phase course used where no simulated
	// generation supplies an ancestor's state. The flag also caches an empty course.
	ancestorPhases     phases
	ancestorPhasesRead bool
	// recArrival is the arrival the record shows, which a filing moves with its parent's work.
	recArrival time.Time
	// filed says the issue's arrival waits on a filing of its parent's own work
	// (run.readFilings), and filedAt is the moment the run placed that filing, the zero time
	// until it does: such a child comes into being at its filing and holds its parent from then
	// on (run.childOpen), while it reaches the line at the arrival the filing gave it, which can
	// come later (run.fileChild).
	filed   bool
	filedAt time.Time
	// born is the moment the record shows the filing that created the issue, where that filing
	// is one of its parent's work the run places (run.readFilings) and it brought the issue into
	// being rather than moved an issue that already stood (window.ChildFiling.Moved): the moment
	// of the facts it was created with (factsAt). It is the zero time for every other issue.
	born time.Time
	// stages is the issue's recorded work and stage the one it stands in; stage past the last
	// is an issue with no work left.
	stages []*stage
	stage  int
	// gapReads is each read of the stretch after a piece of the issue's work that the piece's end
	// placed and that neither its own moment nor the start of the next piece has reached yet
	// (run.decideGapReads).
	gapReads []gapRead
	// piece is the piece of the stage that runs or runs next, running whether it is under way,
	// since the moment it started running, ended the moment the last work it ran ended, ran
	// how much of the piece has run and left how much is left of it. turn says a worker of
	// the issue is in a turn of the piece under way (run.readTurn).
	piece   int
	running bool
	turn    bool
	since   time.Time
	ended   time.Time
	ran     time.Duration
	left    time.Duration
	// heldEnd says the piece under way has run its length out but a rule holds its end: an
	// open child holding the end of an acceptance (run.holdsAcceptance). deferred says a
	// conflict the run decided waits for the round to end before its loop is added
	// (slotRule.conflictDefersForRound).
	heldEnd  bool
	deferred bool
	// frozenConflicts holds each PR's retained head, confirmation, ask and read stamp,
	// scoped to its task, run stage and membership generation.
	frozenConflicts map[raw.PullKey]frozenConflictState
	// frozenChildrenReturn is D's owed-start provenance after a started parent's
	// children stop its phase. It leaves shared wait-release and due-time state alone.
	frozenChildrenReturn frozenChildrenReturn
	// gen is the generation of the running piece: a fact the piece placed is stale once a wait
	// stops the piece and the generation moves.
	gen uint64
	// started says the run has started this stage, base when it did, and out whether the issue
	// stands outside the workflow.
	started bool
	base    time.Time
	out     bool
	// exited is the last workflow exit's moment, including parking, which bounds any
	// later external close so it cannot precede simulated work the rule moved later.
	exited time.Time
	// dueAt is when the next start fell due.
	dueAt time.Time
	// inQueue is how many stays of the issue's pull requests that its stages hold the run has
	// offered and that have not left their queue (queueEntry.owner): those waiting to enter it,
	// standing in it, or waiting for an earlier stay of their pull request to leave.
	inQueue int
	// queueStays is each stay of the issue's pull requests the run reads (run.readQueues),
	// whether a stage of its work holds it or not, but those a dropped conflict loop took out
	// (run.dropLoopFacts): what a merge of one of its pull requests settles the stays of that
	// have still to enter the queue (run.settleMerged).
	queueStays []*queueEntry
	// stretch is the moment the run began the run of pieces past implementing the issue is
	// running, in which its head can conflict with its base; the zero time where it runs none.
	stretch time.Time
	// ready says the merger has marked the work the issue runs in merging ready: the mark the
	// record holds inside that work, placed where the run's own work puts it.
	ready bool
	// bound says the issue holds a live binding of the approving review of its head under a
	// rule that binds a slot past the review (run.bindAt), owed that the binding owes it a slot
	// at the next pass, and retroHeld that the last pass read it held before its retro, which
	// owes the slot again at its release (run.accountBindings). mergedEarly says a pull request
	// of the issue merged before it reached merging, even before an approval bound its slot,
	// so the move into merging ends any binding (run.endBindingAtMerge).
	bound       bool
	owed        bool
	retroHeld   bool
	mergedEarly bool
	// slot says the issue holds one of the cap's slots and slotSince when it took it; forWait
	// says the run took its slot back while a wait on another issue stood over it, as the
	// daemon marks such a release (record.Issue.ReleasedForWaitAt), so that an issue whose
	// work goes on stands in the line for a slot again (run.pass), and givenAt is when its slot
	// was last taken back, where it stands in that line.
	slot      bool
	slotSince time.Time
	forWait   bool
	givenAt   time.Time
	// firstStart, slots and done are what the run answers of the issue; entered says the
	// record had started it before the window's start (run.enter), so the run makes no first
	// start of it.
	firstStart time.Time
	slots      []SlotSpan
	done       time.Time
	entered    bool
	// course is what the measures of R4 read of the issue's own run (Timeline): the stretches
	// it stood in, the rounds of its send-back loops, its waits on another issue, its waits in
	// the admission line and the moments it took a slot.
	course Course
	// flight says the run counts the issue in flight: it has started and is not done.
	flight flight
	// Each measured kind keeps its own open course, independently of the prioritized hold
	// admission reads. linkBlockers is the last set of unfinished blockers, reused between
	// readings so a removal can be distinguished from a completion (raw.linkWaits).
	linkWait, childrenWait waitCourse
	linkBlockers           []string
	// measuresWaits includes an admitted parent the run runs no work of: its children wait
	// still needs readings, but it takes no place in the admission line.
	measuresWaits bool
	// open is the round of a send-back loop the issue stands in, by the phase the move that
	// opened it left, as the place of that round in course.Loops.
	open map[phase.Phase]int
	// place is the issue's place in the run's order (run.keys), and runReaders and
	// recordReaders the issues whose readings a change of it takes back (run.changed): those
	// that read its work and its record, and those that read its record alone. height is how many
	// blocked_by links down the longest chain of waiters below it runs (run.readHeights), and
	// ranked is the queues whose delivery order places it (queueRun.ranked).
	place         int
	runReaders    []*issueRun
	recordReaders []*issueRun
	height        int
	ranked        []*queueRun
	// held and heldFrom are the run's last reading of what holds the issue (run.waitingOn),
	// standing while heldRead says so; state is its last reading of the issue as a rule reads
	// it (run.stateOf), standing while stateRead says so, and version counts the readings that
	// differed from the one before (run.keptState); recorded says the issue's course holds
	// where it stands, so the record has nothing to add to it (run.record); and holding is the
	// place of the issue's reading among the holders the last pass read, while it holds a slot
	// (run.readHolders).
	heldRead  bool
	held      string
	heldFrom  time.Time
	stateRead bool
	state     IssueState
	version   uint64
	recorded  bool
	holding   int
	// gate is this root's design-gate reading at gateReadAt. Gate facts keep absolute times,
	// so every reader at that instant can share the open and ever-opened judgement.
	gate       gateState
	gateReadAt time.Time
	// rootPromotedFor is the handover whose tree this run has promoted. Promotion clears
	// HandedOverFrom independently of phase work, so it neither restarts a piece nor moves due.
	rootPromotedFor time.Time
	// rootActiveAt is the native in_progress write and movement at a promotion or person
	// resume. A queued-root promotion also opens its own lifecycle. An own-tree root has
	// no ancestry hold in this model; its Dispatch parent is not ancestry.
	rootActiveAt time.Time
	// The queued-root predicate shares the same dependency invalidation as held and state.
	rootQueueRead bool
	rootQueued    bool
	rootQueuedAt  time.Time
	// podUntil is the end of the idle period of the issue's pod after its workers' last turn,
	// where the run takes the pod away unless another turn starts first (run.podIdle,
	// assumption 11); the zero time for an issue none of whose turns has ended.
	podUntil time.Time
}

// newIssueRun reads in into the work a run runs: its arrival, its stages and the marks of each
// stage, with end bounding the work of a segment the record never ended, and turns the
// stretches the record shows a worker of in in a turn (recordedTurns), nil for a run that
// takes the turns of its work from the models.
func newIssueRun(in *window.Issue, end time.Time, turns []window.Span) *issueRun {
	iss := &issueRun{key: in.Key, in: in, recArrival: arrivalOf(in)}
	iss.stages = stagesOf(in, iss.recArrival, end, turns)
	if len(iss.stages) > 0 {
		iss.dueAt = iss.stages[0].arrive
		iss.left = iss.stages[0].pieces[0].length
	}
	return iss
}

// arrivalOf is the moment the record shows in first able to start: the first moment it stands at
// todo with the project's label (labelledTodo), the first entry into the workflow where its
// status course shows none, and the start of its first recorded work where it shows neither.
func arrivalOf(in *window.Issue) time.Time {
	if at, shown := labelledTodo(in); shown {
		return at
	}
	if len(in.Timeline.Entries) > 0 {
		return in.Timeline.Entries[0].At
	}
	if len(in.Timeline.Segments) > 0 {
		return in.Timeline.Segments[0].Start
	}
	return time.Time{}
}

// labelledTodo is the first moment in's status course shows it at todo with the project's label,
// and whether it shows one.
func labelledTodo(in *window.Issue) (time.Time, bool) {
	for _, status := range in.Status {
		if status.Status == candidateStatus && labelled(in, status.At) {
			return status.At, true
		}
	}
	return time.Time{}, false
}

// labelled says whether in carried the project's label at at. An issue whose label course says
// nothing of that moment is one the window did not collect the labels of, which keeps no issue
// out of the line.
func labelled(in *window.Issue, at time.Time) bool {
	labels, known := []string(nil), false
	for _, course := range in.Labels {
		if course.At.After(at) {
			break
		}
		labels, known = course.Labels, true
	}
	return !known || slices.Contains(labels, candidateLabel)
}

// stagesOf is the stretches of in's recorded work: the work from arrival, then the work after
// each reopen the record shows. A stage with no work of its own is none: nothing would run in
// it. Work first recorded after the generation's exit brings no stage: only an entry readmits.
// Each piece takes the stretches of turns that fall inside its segment, at their offsets
// from its start. turns is non-nil where the run reads the record's own turns (recordedTurns);
// then a piece a turn whose end the record cannot show may reach keeps that turn (unknownTurn).
func stagesOf(in *window.Issue, arrival time.Time, end time.Time, turns []window.Span) []*stage {
	segments := slices.Clone(in.Timeline.Segments)
	slices.SortStableFunc(segments, func(a, b window.WorkSegment) int { return a.Start.Compare(b.Start) })
	// opening is one moment the issue's work may start from, with the daemon's entry that
	// brought it: the first entry for the arrival, and each reopen's own.
	type opening struct {
		at    time.Time
		entry *window.Entry
	}
	opens := []opening{{at: arrival, entry: firstEntry(in)}}
	for at := range in.Timeline.Entries {
		if entry := &in.Timeline.Entries[at]; entry.Reopen {
			opens = append(opens, opening{at: entry.At, entry: entry})
		}
	}
	slices.SortStableFunc(opens, func(a, b opening) int { return a.at.Compare(b.at) })

	stages := make([]*stage, len(opens))
	for i, open := range opens {
		stages[i] = &stage{arrive: open.at, entry: open.entry}
	}
	for _, segment := range segments {
		at := len(opens) - 1
		for at > 0 && segment.Start.Before(opens[at].at) {
			at--
		}
		ends := segment.End
		if ends.IsZero() {
			ends = end
		}
		length := ends.Sub(segment.Start)
		if length < 0 {
			length = 0
		}
		var unknown *window.Turn
		if turns != nil {
			unknown = UnknownTurnIn(in.Timeline.Turns, segment.Start, segment.Start.Add(length))
		}
		stages[at].pieces = append(stages[at].pieces, piece{
			phase:       phase.Phase(segment.Phase),
			recStart:    segment.Start,
			recEnd:      segment.Start.Add(length),
			length:      length,
			turns:       stretchesIn(turns, segment.Start, segment.Start.Add(length)),
			unknownTurn: unknown,
			approved:    approves(segment),
			merged:      segment.Phase == string(phase.Merging) && segment.Outcome == string(raw.TriggerPullRequestMerged),
		})
		stage := stages[at]
		stage.terminal, stage.exit = unfinished, time.Time{}
		// held_merge records a merged pull request whose issue still waits to close.
		// Only an actual terminal phase move makes this outcome a successful exit.
		if !segment.End.IsZero() && segment.EndedBy == "move" && segment.Outcome == string(raw.TriggerPullRequestMerged) {
			stage.terminal, stage.exit = completed, segment.End
		}
	}
	worked := stages[:0]
	for at, each := range stages {
		if len(each.pieces) == 0 {
			continue
		}
		each.recBase = each.pieces[0].recStart
		for at := range each.pieces {
			each.pieces[at].due = each.pieces[at].recStart.Sub(each.recBase)
		}
		var until time.Time
		if at+1 < len(stages) {
			until = stages[at+1].arrive
		}
		if terminal, exit := stageExit(in, each, until); terminal != unfinished {
			if exit.Before(each.recBase) {
				continue
			}
			each.terminal, each.exit = terminal, exit
		}
		for _, ran := range each.pieces {
			each.worked = maxTime(each.worked, ran.recEnd)
		}
		worked = append(worked, each)
	}
	readSendBacks(in, worked)
	return worked
}

// firstEntry is the daemon's first entry of in into the workflow, nil where the record holds
// none: every later entry is a reopen, which brings a stage of its own (stagesOf).
func firstEntry(in *window.Issue) *window.Entry {
	if len(in.Timeline.Entries) == 0 || in.Timeline.Entries[0].Reopen {
		return nil
	}
	return &in.Timeline.Entries[0]
}

// lastObligation is the moment the stage's last obligation ended: worked for its work, and,
// for each of its queue stays where the stage ends in a successful close, the moment end reads
// of that stay. A park waits for no queue stay: the daemon parks an issue whatever its pull
// request does in the queue, and gives back its slot (record.NeedsSlot). The record's side
// (residual) and the run's side (run.leaveIfOver) read the same obligations through this one
// walk, so no obligation counts on one side alone.
func (s *stage) lastObligation(worked time.Time, end func(*queueEntry) time.Time) time.Time {
	last := worked
	if s.terminal == parked {
		return last
	}
	for _, stay := range s.stays {
		last = maxTime(last, end(stay))
	}
	return last
}

// residual is the time the record shows from the stage's last obligation to its exit: from the
// end of its last work segment, or, for a successful close, the recorded exit of its last queue
// stay where that is later (lastObligation).
// A run keeps only this gap after its own last obligation (run.leaveIfOver), so a rule that
// moves the work or the queue moves the close with them, and no part of the gap counts twice.
func (s *stage) residual() time.Duration {
	if s.exit.IsZero() {
		return 0
	}
	recorded := s.lastObligation(s.worked, func(stay *queueEntry) time.Time { return stay.recExited })
	return max(s.exit.Sub(recorded), 0)
}

// entering says whether a queue stay of the stage has still to be offered to its queue: its
// work has placed the entry, or will place it, and no step of the run has offered it yet.
func (s *stage) entering() bool {
	return slices.ContainsFunc(s.stays, func(stay *queueEntry) bool { return !stay.offered })
}

// stageExit reads the first workflow exit of a stage's generation, before the next arrival.
// A daemon leave, done move or linger is authoritative; Dispatch supplies the exit where the
// daemon shows none. A status returned to active work in this generation is no permanent exit.
// Returning to todo alone does not continue work: it waits for the next daemon entry.
// The entry fences the generation as leftByRecord reads it, not the first work segment.
// With no recorded entry, the stage's arrival supplies the start, including an exit there.
func stageExit(in *window.Issue, each *stage, until time.Time) (disposition, time.Time) {
	from, atFrom := each.arrive, true
	if each.entry != nil {
		from, atFrom = each.entry.At, false
	}
	return exitBetween(in, from, until, atFrom)
}

// exitBetween reads exits over [from, until), or over (from, until) where atFrom is false:
// a generation is not left at the instant of its own entry (stageExit, leftByRecord), so a
// Dispatch status written at that instant opens no exit and reverses none.
func exitBetween(in *window.Issue, from, until time.Time, atFrom bool) (disposition, time.Time) {
	kind, exit := unfinished, time.Time{}
	inside := func(at time.Time) bool {
		if at.Before(from) || !atFrom && at.Equal(from) {
			return false
		}
		return until.IsZero() || at.Before(until)
	}
	consider := func(at time.Time, terminal disposition) {
		if !inside(at) {
			return
		}
		if exit.IsZero() || at.Before(exit) {
			kind, exit = terminal, at
		}
	}
	for _, leave := range in.Timeline.Leaves {
		terminal := parked
		if leftDone(leave.Status) {
			terminal = completed
		}
		consider(leave.At, terminal)
	}
	for _, linger := range in.Timeline.Lingers {
		consider(linger.At, completed)
	}
	for _, move := range in.Timeline.Moves {
		if move.To == string(phase.Done) {
			consider(move.At, completed)
		}
	}
	if exit.IsZero() {
		for _, status := range in.Status {
			if !inside(status.At) {
				continue
			}
			if raw.OutOfWorkflow(status.Status) {
				terminal := parked
				if status.Status == "done" {
					terminal = completed
				}
				consider(status.At, terminal)
			} else if status.Status != candidateStatus {
				kind, exit = unfinished, time.Time{}
			}
		}
	}
	return kind, exit
}

// readSendBacks puts each send-back the record shows on the piece it follows: a backward phase
// move with a cause belongs to the last piece that had ended by the moment of the move, which
// is the work the move sent back. A move no piece stands before is of work the window does not
// hold, and is left out. The piece keeps the move itself (piece.backMove). The cause alone does
// not show whether a conflicting head made the move. A release that told red checks and a
// conflicting head no better apart wrote one cause for both.
func readSendBacks(in *window.Issue, stages []*stage) {
	for place := range in.Timeline.Moves {
		move := &in.Timeline.Moves[place]
		from, to := phase.Phase(move.From), phase.Phase(move.To)
		if move.Cause == "" || !phase.MovesBack(from, to) {
			continue
		}
		var sent *piece
		for _, each := range stages {
			for at := range each.pieces {
				if ended := each.pieces[at].recEnd; !ended.After(move.At) {
					sent = &each.pieces[at]
				}
			}
		}
		if sent != nil {
			sent.back, sent.backFrom, sent.backTo = move.Cause, from, to
			sent.backMove, sent.backConflict = move, false
			sent.backAt = time.Time{}
			if move.At.After(sent.recEnd) {
				sent.backAt = move.At
			}
		}
	}
}

// current is the stage the issue stands in, nil where it has no work left.
func (iss *issueRun) current() *stage {
	if iss.stage >= len(iss.stages) {
		return nil
	}
	return iss.stages[iss.stage]
}

// workOver says the stage the issue stands in has run every piece of its work.
func (iss *issueRun) workOver() bool {
	stage := iss.current()
	return stage == nil || (!iss.running && iss.piece >= len(stage.pieces))
}

// worksWithoutSlot says the issue's work goes on while it holds none of the cap's slots, which
// it gave back for a wait (forWait): the line hands it a slot again and starts nothing of its
// work, as the daemon's line stands such an issue (record.LineWaitingOnIssue, run.readLine).
func (iss *issueRun) worksWithoutSlot() bool { return iss.running && !iss.slot && iss.forWait }

// standsAt is the phase a rule reads of the issue: the phase of the work it runs or of the start
// it waits to make, and, once its work is over, the phase of the work it last ran.
func (iss *issueRun) standsAt() phase.Phase {
	stage := iss.current()
	if stage == nil {
		if last := iss.lastRun(); last != nil {
			return last.phase
		}
		return ""
	}
	if iss.piece < len(stage.pieces) {
		return stage.pieces[iss.piece].phase
	}
	return stage.pieces[len(stage.pieces)-1].phase
}

// piecesStarted counts this stage's completed pieces and its current piece once begun.
func (iss *issueRun) piecesStarted() int {
	if iss.running || iss.ran > 0 {
		return iss.piece + 1
	}
	return iss.piece
}

// standsAtAdmitted says whether the daemon's record of the issue stands at admitted at the run's
// moment: in the stage it stands at, the run has started no piece but its admitted work (the
// architect's) and a wait on a person that has ended, which hands the issue back at admitted.
// It reads the work the run has started and not the piece the issue waits to start: between
// its admitted work and its first worker phase an issue stands at admitted still, while
// standsAt already names the phase it waits to start. An issue with no work left stands nowhere.
func (iss *issueRun) standsAtAdmitted() bool {
	stage := iss.current()
	if stage == nil {
		return false
	}
	started := iss.piecesStarted()
	for at, each := range stage.pieces[:min(started, len(stage.pieces))] {
		switch each.phase {
		case phase.Admitted:
		case phase.AwaitingPerson:
			if iss.running && at == iss.piece {
				return false
			}
		default:
			return false
		}
	}
	return true
}

// awaitingPersonResume says the last piece this stage started is its explicit person wait:
// unanswered while it runs, or answered while the next piece still waits to resume. A future
// person piece is not a wait yet, and a standing ask alone establishes no person wait.
func (iss *issueRun) awaitingPersonResume() bool {
	stage := iss.current()
	if stage == nil {
		return false
	}
	started := iss.piecesStarted()
	return started > 0 && stage.pieces[min(started, len(stage.pieces))-1].phase == phase.AwaitingPerson
}

// standsInMerging says whether the daemon's record of the issue stands in merging at the run's
// moment (workflow's awaitsMerge): in the stage it stands at, the last piece the run has started
// that is not a retro is of merging. The start of that piece is the move into merging, and the
// issue stands there until its merge, through a retro that runs beside the merge after it
// (#6689), while a retro before the merging stands on the path to it and work of another phase
// after it has left it. It reads the work the run has started, as standsAtAdmitted does.
func (iss *issueRun) standsInMerging() bool {
	stage := iss.current()
	if stage == nil {
		return false
	}
	started := iss.piecesStarted()
	for at := min(started, len(stage.pieces)) - 1; at >= 0; at-- {
		if in := stage.pieces[at].phase; in != phase.Retro {
			return in == phase.Merging
		}
	}
	return false
}

// tree is the tree root the daemon's record names the issue in at at, "" where the record holds
// no such entry (run.treeOf). While the run holds the issue in a stage of its work (inStage), it
// is the tree the entry that brought that stage names, wherever the run placed the stage's
// arrival. Outside its stages it is the tree of the entry in force at at (entryAt), which is the
// record's own account of a generation the run runs no work of, such as a re-admission whose work
// the window does not hold; with no entry in force, it is the tree of the stage it stands at.
// Either way it is the tree that entry stands in then (window.Entry.TreeAt), which a handover
// inside the entry moves only from its own moment on.
func (iss *issueRun) tree(at time.Time) string {
	entry := iss.entryAt(at)
	if last := len(iss.stages) - 1; last >= 0 && (entry == nil || iss.inStage(at)) {
		entry = iss.stages[min(iss.stage, last)].entry
	}
	if entry == nil {
		return ""
	}
	return entry.TreeAt(at)
}

// inStage says whether the run holds the issue in a stage of its work at at: it has started the
// stage it stands at, or that stage's arrival has come.
func (iss *issueRun) inStage(at time.Time) bool {
	stage := iss.current()
	return stage != nil && (iss.started || (!stage.arrive.IsZero() && !at.Before(stage.arrive)))
}

// entryAt is the daemon's entry of the issue in force at at: its latest entry at or before at,
// nil where none stands.
func (iss *issueRun) entryAt(at time.Time) *window.Entry {
	return entryAt(iss.in, at)
}

// entryAt is the daemon's entry of in in force at at: its latest entry at or before at, nil
// where none stands, and for an issue the window holds no record of.
func entryAt(in *window.Issue, at time.Time) *window.Entry {
	if in == nil {
		return nil
	}
	var entry *window.Entry
	for place := range in.Timeline.Entries {
		if each := &in.Timeline.Entries[place]; !each.At.After(at) && (entry == nil || !each.At.Before(entry.At)) {
			entry = each
		}
	}
	return entry
}

// unworked says whether entry, one of the issue's own, brought no stage of its work: it begins a
// generation the run runs no work of, whose moments the record alone gives (leftByRecord).
func (iss *issueRun) unworked(entry *window.Entry) bool {
	return !slices.ContainsFunc(iss.stages, func(each *stage) bool { return each.entry == entry })
}

// recordsGeneration says whether an entry brought no work and does not precede a stage the run
// has already left. An earlier generation must not replace a later worked stage's simulated exit.
func (iss *issueRun) recordsGeneration(entry *window.Entry) bool {
	return entry != nil && iss.unworked(entry) &&
		(iss.stage == 0 || entry.At.After(iss.stages[iss.stage-1].recBase))
}

// recordedExits is each moment at which the record alone says whether the tree the issue roots
// has stopped (leftByRecord, run.treeStopped), beside its entries (entryFacts): every leave and
// linger the record shows of an issue the run runs no work of, and, of one it runs work of, each
// that falls in a generation whose entry brought no stage of that work (unworked). No work of
// the run moves them.
func (iss *issueRun) recordedExits() []time.Time {
	exits := leaveFacts(iss.in)
	if len(iss.stages) == 0 {
		return exits
	}
	return slices.DeleteFunc(exits, func(at time.Time) bool {
		entry := iss.entryAt(at)
		return entry == nil || !iss.unworked(entry)
	})
}

// stretchFrom is the moment the run began the stretch the issue stands in, which the conflict
// model reads the merges and the boots of: the first piece of the run of pieces past
// implementing it is running, the start of the piece under way for an issue running work of
// another phase, and the run's own moment for one running none.
func (iss *issueRun) stretchFrom(now time.Time) time.Time {
	switch {
	case !iss.stretch.IsZero():
		return iss.stretch
	case iss.running && !iss.since.IsZero():
		return iss.since
	}
	return now
}

// workAt is the moment of the record the issue's simulated work stands at at: the run runs each
// piece of an issue's recorded work from the piece's own recorded start and places every fact
// inside it where the work puts it (run.placeMarks), so the moment of the record the work has
// reached is the start of the piece it runs plus how far it has run, the moment it stopped at
// for work a wait cut, and the end of the piece it last ran, and the time since, for an issue
// running none. It is the zero time for an issue the run runs no work of, which has no moment
// of the record of its own.
//
// A rule that moves an issue's work earlier stands that moment ahead of the run's own clock
// and one that moves it later behind it, so the head its pull request stands on, and every
// other recorded fact of its work, is the one its work has reached and not the one the record
// shows at the run's moment (R2).
func workAt(iss *issueRun, at time.Time) time.Time {
	from, was, until := workClock(iss)
	return ranOn(from, was, at, until)
}

// workClock is how the run's clock moves the issue's simulated work (workAt): the moment of the
// record the work stood at at the run's moment was, which it runs on from with the clock as far
// as until (a zero until being no bound); a zero was is work that stands at from.
func workClock(iss *issueRun) (from, was, until time.Time) {
	if iss == nil || len(iss.stages) == 0 {
		return time.Time{}, time.Time{}, time.Time{}
	}
	stage := iss.current()
	if stage == nil {
		// Every stage has run: the work stands at the end of its last piece and runs on from
		// there, as the facts the run places after that end do (run.finishPiece).
		return iss.lastRun().recEnd, iss.ended, time.Time{}
	}
	switch {
	case iss.running:
		// The piece under way runs from where the work stood when it started, and no further
		// than the end the record gave it.
		running := stage.pieces[iss.piece]
		return running.recStart.Add(iss.ran), iss.since, running.recEnd
	case iss.ran > 0:
		// Work a wait stopped stands where it stopped until it runs again (run.cutPiece).
		return stage.pieces[iss.piece].recStart.Add(iss.ran), time.Time{}, time.Time{}
	case iss.piece == 0:
		// The stage has run nothing yet, so its work stands at the start of its first piece.
		return stage.recBase, time.Time{}, time.Time{}
	}
	// Between two pieces the work stands at the end of the one before and runs on from there,
	// as far as the start of the next, which its own start brings it to.
	if iss.piece < len(stage.pieces) {
		until = stage.pieces[iss.piece].recStart
	}
	return stage.pieces[iss.piece-1].recEnd, iss.ended, until
}

// ranOn is the moment of the record work that stood at from at the run's moment was has run to
// by the run's moment at: the time between the two moments of the run, taken from from and no
// later than until, a zero until being no bound. Work of a run that stands at no later moment,
// and work the run has no moment of, stands at from.
func ranOn(from, was, at, until time.Time) time.Time {
	if was.IsZero() || !at.After(was) {
		return from
	}
	moment := from.Add(at.Sub(was))
	if !until.IsZero() && moment.After(until) {
		return until
	}
	return moment
}

// lastRun is the last piece of the issue's last stage, nil for an issue with no recorded work.
func (iss *issueRun) lastRun() *piece {
	for at := len(iss.stages) - 1; at >= 0; at-- {
		if pieces := iss.stages[at].pieces; len(pieces) > 0 {
			return &pieces[len(pieces)-1]
		}
	}
	return nil
}

// arrived is the arrival of the stage the issue stands in, the zero time for an issue with no
// work left or one whose arrival another issue's work has still to place.
func (iss *issueRun) arrived() time.Time {
	if stage := iss.current(); stage != nil {
		return stage.arrive
	}
	return time.Time{}
}

// firstArrival is the moment the run first brought the issue to the line: the arrival it placed
// for the stage of the issue's first arrival, which a child's filing moves with its parent's work
// and which is the zero time for a child whose filing the run never reached, and the arrival the
// record shows where the run runs no work of that first arrival. A reopen is no first arrival.
func (iss *issueRun) firstArrival() time.Time {
	if len(iss.stages) > 0 && iss.stages[0].entry == firstEntry(iss.in) {
		return iss.stages[0].arrive
	}
	return iss.recArrival
}

// exists says whether the run has brought the issue into being by at: a child its parent's work
// files exists from that filing, whether or not the record shows work of the child. Other worked
// issues exist from the arrival the run placed, and unworked issues as the record's links give.
func (iss *issueRun) exists(at time.Time) bool {
	if iss.filed {
		return !iss.filedAt.IsZero() && !at.Before(iss.filedAt)
	}
	if len(iss.stages) == 0 {
		return true
	}
	first := iss.stages[0].arrive
	return !first.IsZero() && !at.Before(first)
}

// factsAt gives the recorded moment to read for the issue's Dispatch facts at the run's moment at.
// A child created early by its parent's filing has its creation-time facts until its recorded
// creation (born). These include its status, priority, board rank, parent and blocked_by links (R2).
// Later changes keep their own moments, including changes before the child's recorded arrival.
// Every other issue, including a nil issue missing from the window, reads at at.
func (iss *issueRun) factsAt(at time.Time) time.Time {
	if iss == nil || iss.born.IsZero() || iss.filedAt.IsZero() || at.Before(iss.filedAt) || !at.Before(iss.born) {
		return at
	}
	return iss.born
}

// factSince maps the start of a fact standing at factsAt's moment to the run's clock.
// A child created early has its creation-time facts from its simulated filing, not a future
// recorded start. Later facts keep their recorded starts.
func (iss *issueRun) factSince(from time.Time) time.Time {
	if iss == nil || iss.born.IsZero() || iss.filedAt.IsZero() || !iss.filedAt.Before(iss.born) || from.After(iss.born) {
		return from
	}
	return iss.filedAt
}

// takeGapRead takes read out of the reads of the stretches after the issue's pieces that the run
// has still to reach (gapReads), and answers whether it stood there: a read the start of the next
// piece decided already stands there no more.
func (iss *issueRun) takeGapRead(read *window.MergeStateRead) bool {
	at := slices.IndexFunc(iss.gapReads, func(each gapRead) bool { return each.read == read })
	if at < 0 {
		return false
	}
	iss.gapReads = slices.Delete(iss.gapReads, at, at+1)
	return true
}

// standing says whether a span of the record [from, to) holds at, where a zero to is a span the
// record never ends.
func standing(from, to, at time.Time) bool {
	return !from.After(at) && (to.IsZero() || at.Before(to))
}

// heldSince is when the hold of the record standing on in at at began, and whether one stands.
func heldSince(in *window.Issue, at time.Time) (time.Time, bool) {
	for _, hold := range in.Holds {
		if standing(hold.Start, hold.End, at) {
			return hold.Start, true
		}
	}
	return time.Time{}, false
}

// gateStepSpec is the design step of a registration that names none, and the one step a tree's
// gate requires a row of where the deployment gates no step (record.TreeGate.Required:
// "the empty list requires the spec step's record"). gateStepCriteria is the step a root's
// registration joins to the steps a deployment gates where the daemon's rule says it does
// (record.JoinsByRegistration, record.DesignStepCriteria). The simulator holds the recorded word
// criteria itself, so a later daemon word changes no reading of the same saved input.
const (
	gateStepSpec     = raw.DesignStepSpec
	gateStepCriteria = "criteria"
)

// gateRow is one required step's row of a tree's design gate as gateAt reads it: whether its
// root's architect registered it in the generation read, the document and version it stands
// at, the moment a fact mapped to it last set whether it stands open, whether it stands open,
// and whether it has ever stood open in this generation.
type gateRow struct {
	registered bool
	artifact   string
	version    int
	setAt      time.Time
	open       bool
	everOpened bool
}

// gateRowsEverOpened reads each required row's opening history independently.
func gateRowsEverOpened(rows []gateRow) bool {
	return !slices.ContainsFunc(rows, func(row gateRow) bool { return !row.registered || !row.everOpened })
}

// opensGeneration says whether the entry at index of entries opens a generation of its own: a
// reopening, or an entry of another generation than the one before it.
func opensGeneration(entries []window.Entry, index int) bool {
	entry := &entries[index]
	return entry.Reopen || index > 0 && entry.Generation != entries[index-1].Generation
}

// gateState is the joint reading of a tree's current gate and its per-step opening history.
// Every required step must have opened, not necessarily at the same time (TreeGate.EverOpened).
type gateState struct {
	open       bool
	since      time.Time
	everOpened bool
	unmapped   bool
}

// gateAt reads the design gate of the tree whose root is in at at: whether it stands open,
// since when, and whether every required step has ever opened in this generation. Every step the
// deployment gates, steps, or the step spec alone where it gates none (TreeGate.Required), needs
// a row the root's architect registered, and each such row must stand open. A step the record
// shows no registration of holds the gate closed: the daemon reads a step with no row as closed
// (TreeGate.openBy), and no fact of the record opens it. Where criteriaJoins says so and the
// deployment gates spec and not criteria (record.JoinsByRegistration), a criteria row the root's
// architect registered joins those steps from its registration on, as main and the four
// frozen v26 policies read them (record.TreeSteps). The v19..v22 policies use the configured
// steps alone. The steps are read in the generation at at and from registrations by then,
// so a registration after at gates nothing at at.
//
// The rows are those of the root's current generation, the one its last entry at or before at
// began: a re-admission clears the rows of the generation before it (record.ran). A row stands
// as its registration left it, then as each daemon line that opens or closes its document
// leaves it. Where the root's record holds no native gate line,
// a person's verdict on the row's document, at or past the version the row stands at, opens or
// closes it, as the reader reads the gate of such a record (raw's gateReader). A closed gate's
// since is the fact that closed it, or the start of its generation where it never stood open in
// it.
func gateAt(in *window.Issue, steps []string, criteriaJoins bool, at time.Time) gateState {
	joins := criteriaJoins && slices.Contains(steps, gateStepSpec) && !slices.Contains(steps, gateStepCriteria)
	var stepsHeld [4]string
	required := append(stepsHeld[:0], steps...)
	if len(required) == 0 {
		required = append(required, gateStepSpec)
	}
	var generation time.Time
	for _, entry := range in.Timeline.Entries {
		if !entry.At.After(at) {
			generation = maxTime(generation, entry.At)
		}
	}
	lines := slices.ContainsFunc(in.Gates, func(event window.GateEvent) bool {
		return event.Kind == "opened" || event.Kind == "closed"
	})
	var held [4]gateRow
	rows := held[:0]
	for range required {
		rows = append(rows, gateRow{})
	}
	var unmappedAt time.Time
	open, since := false, generation
	for _, event := range in.Gates {
		if event.At.After(at) {
			break
		}
		if event.At.Before(generation) {
			continue
		}
		switch event.Kind {
		case "registered":
			step := event.Step
			if step == "" {
				step = gateStepSpec
			}
			place := slices.Index(required, step)
			if place < 0 && joins && step == gateStepCriteria {
				place = len(required)
				// A newly joined row did not hold an earlier release of this tree.
				ever := gateRowsEverOpened(rows)
				required, rows = append(required, step), append(rows, gateRow{everOpened: ever})
			}
			if place >= 0 {
				ever := rows[place].everOpened
				rows[place] = gateRow{registered: true, artifact: event.Artifact, version: event.Version,
					open: event.Open, everOpened: ever || event.Open, setAt: event.At}
			}
		case "opened", "closed":
			matched := false
			for place := range rows {
				if rows[place].registered && rows[place].artifact == event.Artifact {
					rows[place].open, rows[place].version = event.Kind == "opened", max(rows[place].version, event.Version)
					rows[place].setAt = event.At
					rows[place].everOpened = rows[place].everOpened || rows[place].open
					matched = true
				}
			}
			if event.Kind == "opened" && !matched {
				unmappedAt = event.At
			}
		case "approved", "changes_requested":
			for place := range rows {
				if !lines && rows[place].registered && rows[place].artifact == event.Artifact && event.Version >= rows[place].version {
					rows[place].open, rows[place].version = event.Kind == "approved", event.Version
					rows[place].setAt = event.At
					rows[place].everOpened = rows[place].everOpened || rows[place].open
				}
			}
		}
		now := !slices.ContainsFunc(rows, func(row gateRow) bool { return !row.registered || !row.open })
		if now != open {
			open, since = now, event.At
		}
	}
	ever := gateRowsEverOpened(rows)
	// An opening no row maps to leaves the gate unknown, unless a required row that a mapped fact
	// closed at or after that opening proves the conjunctive gate closed.
	unmapped := !open && !unmappedAt.IsZero() && !slices.ContainsFunc(rows, func(row gateRow) bool {
		return row.registered && !row.open && !row.setAt.Before(unmappedAt)
	})
	return gateState{open: open, since: since, everOpened: ever, unmapped: unmapped}
}

// leftByRecord says whether the record shows in out of the workflow at at, or its tree lingering
// after its close, in the generation that stands then: the stretch after its last entry at or
// before at, or after its arrival where it shows no entry (arrivalOf), and before its next entry.
// The generation's exit is read as stageExit reads a stage's (exitBetween): daemon leaves,
// done moves and lingers are authoritative, and an unreversed Dispatch exit supplies one only
// where the daemon shows none, never at the entry's own instant. An issue the record never
// shows arriving has left nothing. A tree root
// whose generation the run runs no work of stops its tree and brings it back at these moments
// (run.treeStopped), which no work of the run moves (leaveFacts, entryFacts).
func leftByRecord(in *window.Issue, at time.Time) bool {
	var from, until time.Time
	for _, entry := range in.Timeline.Entries {
		switch {
		case entry.At.After(at):
			if until.IsZero() || entry.At.Before(until) {
				until = entry.At
			}
		case entry.At.After(from):
			from = entry.At
		}
	}
	if from.IsZero() {
		if from = arrivalOf(in); from.IsZero() || from.After(at) {
			return false
		}
	}
	_, exit := exitBetween(in, from, until, false)
	return !exit.IsZero() && !exit.After(at)
}

// leaveFacts is each moment the record shows in leaving the workflow or its tree lingering, by
// a daemon line or by Dispatch's status, at which leftByRecord's answer of it turns beside its
// entries (entryFacts).
func leaveFacts(in *window.Issue) []time.Time {
	var out []time.Time
	for _, leave := range in.Timeline.Leaves {
		out = append(out, leave.At)
	}
	for _, linger := range in.Timeline.Lingers {
		out = append(out, linger.At)
	}
	for _, move := range in.Timeline.Moves {
		if move.To == string(phase.Done) {
			out = append(out, move.At)
		}
	}
	for _, status := range in.Status {
		if raw.OutOfWorkflow(status.Status) {
			out = append(out, status.At)
		}
	}
	return out
}

// entryFacts is each moment of in's entries at which the tree it stands in, or the generation of
// the gate of the tree it roots, turns: each entry, and each move of an entry into another tree
// (window.Entry.Trees).
func entryFacts(in *window.Issue) []time.Time {
	var out []time.Time
	for _, entry := range in.Timeline.Entries {
		out = append(out, entry.At)
		for _, moved := range entry.Trees {
			out = append(out, moved.At)
		}
	}
	return out
}

// inForce is the value of a course of the window in force at at: the value of its last entry at
// or before at, and the zero value where every entry of it falls after at.
func inForce[T, V any](course []T, at time.Time, read func(T) (time.Time, V)) V {
	var value V
	for _, entry := range course {
		moment, next := read(entry)
		if moment.After(at) {
			break
		}
		value = next
	}
	return value
}

// priorityOf is the priority admission reads of in at at: the priority Dispatch resolved for it
// where the window holds one in force, and the issue's own otherwise.
func priorityOf(in *window.Issue, at time.Time) string {
	if resolved := inForce(in.ResolvedPriority, at, func(r window.ResolvedAt) (time.Time, string) {
		return r.At, r.Priority
	}); resolved != "" {
		return resolved
	}
	return inForce(in.Priority, at, func(p window.PriorityAt) (time.Time, string) { return p.At, p.Priority })
}

// rankOf is in's board rank key at at.
func rankOf(in *window.Issue, at time.Time) string {
	return inForce(in.Rank, at, func(r window.RankAt) (time.Time, string) { return r.At, r.Rank })
}
