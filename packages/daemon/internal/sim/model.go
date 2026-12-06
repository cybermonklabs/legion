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
	// WaitHeld is a hold on the issue or on an ancestor of it, at the moments the record holds
	// it.
	WaitHeld = window.WaitHeld
	// WaitGate is a design gate of the issue's tree standing closed.
	WaitGate = window.WaitGate
	// WaitLink is a blocked_by link of the issue whose blocker the run has not finished.
	WaitLink = window.WaitLink
	// WaitChildren is a child of the issue that is still open.
	WaitChildren = window.WaitChildren
	// WaitPerson is an ask of the issue that stands unanswered.
	WaitPerson = window.WaitPerson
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
	// due is the offset from the start of the stage's work at which the piece falls due: the
	// record's own offset, and the offset the work before it gives where a rule or a model
	// has moved that work (run.shapeWork, run.placeConflictLoop).
	due time.Duration
	// turns is each stretch of the piece a worker of the issue was in a turn, by its offset
	// from the piece's own start, in time order and apart from one another: the record's own
	// turns inside the segment, or the turns of the segment the models gave (Work). A piece
	// keeps its turns wherever a rule moves it (run.readTurn).
	turns []TurnSpan
	// back is the cause of the backward phase move the record shows at the end of the piece,
	// and backFrom the phase that move left, "" for a piece no send-back follows: one round of
	// a send-back loop, which runs until the issue comes back into that phase (run.openRound).
	back     string
	backFrom phase.Phase
}

// mark is one fact of an issue's work that the run places where the work puts it: a child filed
// by the issue, a pull request of it entering a merge queue, a read of a pull request's merge
// state, or the merger's ready mark on its work in merging. Its moment moves with the work, so
// a rule that moves the issue's start moves its children's filing and its conflicts with it (R2).
type mark struct {
	rec   time.Time
	child string
	entry *queueEntry
	read  *window.MergeStateRead
	ready bool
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
	// recBase is the recorded start of the stage's first piece.
	recBase time.Time
	pieces  []piece
	marks   []mark
	// stays is each recorded queue stay of the issue's pull requests that the stage holds
	// (run.readQueues): a stay its work places (a mark), a stay standing in the queue at the
	// window's start, and a stay that ended before that start. Its work and these stays are
	// the stage's obligations (lastObligation). marks says only where the run places facts,
	// and holds none of the stays standing at the start or ended before it.
	stays []*queueEntry
	// terminal is the first workflow exit after this stage's start, exit its recorded
	// moment, and worked the recorded end of its last observed work segment. With no exit the
	// stage stays unfinished even after every observed piece has run.
	terminal disposition
	exit     time.Time
	worked   time.Time
}

// issueRun is one issue of a window as a run runs it.
type issueRun struct {
	key string
	in  *window.Issue
	// recArrival is the arrival the record shows, which a filing moves with its parent's work.
	recArrival time.Time
	// filed says the issue's arrival waits on a filing of its parent's own work
	// (run.readFilings): such a child comes into being when the run places that filing, and
	// holds its parent from then on (run.childOpen).
	filed bool
	// stages is the issue's recorded work and stage the one it stands in; stage past the last
	// is an issue with no work left.
	stages []*stage
	stage  int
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
	// inQueue is how many pull requests of the issue stand in a merge queue.
	inQueue int
	// stretch is the moment the run began the run of pieces past implementing the issue is
	// running, in which its head can conflict with its base; the zero time where it runs none.
	stretch time.Time
	// ready says the merger has marked the work the issue runs in merging ready: the mark the
	// record holds inside that work, placed where the run's own work puts it.
	ready bool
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
	// waitKind is the wait the run last read standing over the issue, "" for none, by which a
	// change of it closes the wait before it (run.recordWait).
	waitKind string
	// open is the round of a send-back loop the issue stands in, by the phase the move that
	// opened it left, as the place of that round in course.Loops.
	open map[phase.Phase]int
	// place is the issue's place in the run's order (run.keys), and runReaders and
	// recordReaders the issues whose readings a change of it takes back (run.changed): those
	// that read its work and its record, and those that read its record alone. kept says the
	// run keeps its readings (run.readReaders), height is how many blocked_by links down the
	// longest chain of waiters below it runs (run.readHeights), and ranked is the queues whose
	// delivery order places it (queueRun.ranked).
	place         int
	runReaders    []*issueRun
	recordReaders []*issueRun
	kept          bool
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
// it. Each piece takes the stretches of turns that fall inside its segment, at their offsets
// from its start.
func stagesOf(in *window.Issue, arrival time.Time, end time.Time, turns []window.Span) []*stage {
	segments := slices.Clone(in.Timeline.Segments)
	slices.SortStableFunc(segments, func(a, b window.WorkSegment) int { return a.Start.Compare(b.Start) })
	opens := []time.Time{arrival}
	for _, entry := range in.Timeline.Entries {
		if entry.Reopen {
			opens = append(opens, entry.At)
		}
	}
	slices.SortStableFunc(opens, func(a, b time.Time) int { return a.Compare(b) })

	stages := make([]*stage, len(opens))
	for i, open := range opens {
		stages[i] = &stage{arrive: open}
	}
	for _, segment := range segments {
		at := len(opens) - 1
		for at > 0 && segment.Start.Before(opens[at]) {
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
		stages[at].pieces = append(stages[at].pieces, piece{
			phase:    phase.Phase(segment.Phase),
			recStart: segment.Start,
			recEnd:   segment.Start.Add(length),
			length:   length,
			turns:    stretchesIn(turns, segment.Start, segment.Start.Add(length)),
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
		if terminal, exit := stageExit(in, each.recBase, until); terminal != unfinished {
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

// lastObligation is the moment the stage's last obligation ended: worked for its work, and,
// for each of its queue stays, the moment end reads of that stay. The record's side
// (residual) and the run's side (run.leaveIfOver) read the same obligations through this one
// walk, so no obligation counts on one side alone.
func (s *stage) lastObligation(worked time.Time, end func(*queueEntry) time.Time) time.Time {
	last := worked
	for _, stay := range s.stays {
		last = maxTime(last, end(stay))
	}
	return last
}

// residual is the time the record shows from the stage's last obligation to its exit: from the
// end of its last work segment or the recorded exit of its last queue stay, whichever is later.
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

// stageExit reads the first workflow exit of a stage, before the next arrival. A daemon
// leave or move is authoritative; Dispatch supplies the exit where the daemon shows none.
// A Dispatch close after a park is not that stage's exit (run.timeline keeps it separately).
func stageExit(in *window.Issue, from, until time.Time) (disposition, time.Time) {
	kind, exit := unfinished, time.Time{}
	consider := func(at time.Time, terminal disposition) {
		if at.Before(from) || (!until.IsZero() && !at.Before(until)) {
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
	for _, move := range in.Timeline.Moves {
		if move.To == string(phase.Done) {
			consider(move.At, completed)
		}
	}
	if exit.IsZero() {
		for _, status := range in.Status {
			if raw.OutOfWorkflow(status.Status) {
				terminal := parked
				if status.Status == "done" {
					terminal = completed
				}
				consider(status.At, terminal)
			}
		}
	}
	return kind, exit
}

// readSendBacks puts each send-back the record shows on the piece it follows: a backward phase
// move with a cause belongs to the last piece that had ended by the moment of the move, which
// is the work the move sent back. A move no piece stands before is of work the window does not
// hold, and is left out.
func readSendBacks(in *window.Issue, stages []*stage) {
	for _, move := range in.Timeline.Moves {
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
			sent.back, sent.backFrom = move.Cause, from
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
		// there, as the facts the run places after that end do (run.endPiece).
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

// exists says whether the run has brought the issue into being by at: an issue whose work the
// run runs is there from the arrival the run placed for it, so a child filed by work that moved
// comes into being with that work; an issue the run runs no work of is there as the record's
// own links give it.
func (iss *issueRun) exists(at time.Time) bool {
	if len(iss.stages) == 0 {
		return true
	}
	first := iss.stages[0].arrive
	return !first.IsZero() && !at.Before(first)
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

// gateClosedSince is when a design gate of in last stood closed from, and whether one stands
// closed at at: a gate the record registered or closed and has not opened again by then. An
// issue with no gate event has no gate, which holds nothing.
func gateClosedSince(in *window.Issue, at time.Time) (time.Time, bool) {
	closed := time.Time{}
	for _, event := range in.Gates {
		if event.At.After(at) {
			break
		}
		switch event.Kind {
		case "registered":
			if event.Open {
				closed = time.Time{}
				continue
			}
			closed = event.At
		case "opened":
			closed = time.Time{}
		case "closed":
			closed = event.At
		}
	}
	return closed, !closed.IsZero()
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
