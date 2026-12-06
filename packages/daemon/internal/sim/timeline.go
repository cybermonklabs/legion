package sim

import (
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// This file holds the one shape every measure of the spec's R4 is read from. A run reads its
// own work into it (run.timeline) and a window's record is read into it with no run
// (recordTimeline), so that one code measures both (Measure) and a gap between a run and the
// record it ran is a gap of the work, not of two readings.

// Timeline is one window as the measures read it: the span, each issue's course and each
// repository's merge queue.
type Timeline struct {
	// Source is "run" or "record", which the scorecard names.
	Source string
	// From and To are the window's span and End the end of its reach, which a wait of urgent
	// work that the span cuts runs out to.
	From, To, End time.Time
	// Issues is each issue the timeline holds a course of, by key, and Queues each
	// repository's merge queue, by "owner/repo".
	Issues map[string]*Course
	Queues map[string]*QueueCourse
	// NeverStarted is how many issues of the window the record never started, which the
	// scenario of R2 gives its work (assumption 8).
	NeverStarted int
	// Order is the line's order the share of priority taken by holders is read in, the run's
	// own priority rule; nil is the recorded releases' line, which a record runs under.
	Order PriorityRule
	// PodsFrom is the moment from which the timeline knows whether each issue has a pod
	// (Stand.Pod): a run's start, since a run models every pod (assumption 11), and the start of
	// the first pod a record observed, the zero time for a record that observed none. A span in
	// which an issue waits for a slot and before whose end it does not fall cannot give the
	// pod-hours of the issues that wait (Scorecard.WaitingPodHours).
	PodsFrom time.Time
}

// Course is one issue over a timeline.
type Course struct {
	// States are the stretches the issue stood in, in time order, each standing until the next.
	States []Stint
	// Loops are the rounds of the send-back loops the issue ran, Waits its waits on another
	// issue, and LineWaits its waits in the admission line before a start.
	Loops     []Round
	Waits     []Waited
	LineWaits []LineWaited
	// Slots is each moment the issue took one of the cap's slots, in time order.
	Slots []time.Time
	// Todo is when the issue reached the line and Done when it reached done, each the zero
	// time for a moment the timeline never shows. InLine says the issue stood in Legion's line
	// at some moment of the window's reach (stoodInLine): only such an issue counts in the
	// issues done, whatever Done says.
	Todo   time.Time
	Done   time.Time
	InLine bool
	// Priority is the priority the line read of the issue while it waited for its first slot:
	// the most urgent of the priorities the window shows it at from its todo to that slot,
	// which the wait of urgent work counts it in.
	Priority string
}

// Stint is one stretch of an issue, from At until the next stint of its course.
type Stint struct {
	At time.Time
	Stand
}

// Stand is where an issue stands over one stretch of its course.
type Stand struct {
	// InFlight says the issue has started, the first phase of a stretch of its work has begun,
	// and is not done, by the one definition a run and a record both count by (flight); InTurn
	// says a worker of it is in a turn, and Waiting that it is in flight and running no turn:
	// work that waits to make its next start.
	InFlight bool
	InTurn   bool
	Waiting  bool
	// Holds says the issue holds one of the cap's slots and Blocked that a wait stands over it:
	// a hold, a design gate, an unfinished blocked_by link, an open child or an unanswered ask.
	Holds   bool
	Blocked bool
	// PastReview says the issue stands past its review, in accepting, retro or merging.
	PastReview bool
	// Pod says the issue has a pod of its own: in a record, while a pod lifetime of it stands;
	// in a run, while a worker of it is in a turn and for the idle period after its last turn
	// (run.recordStand, assumption 11).
	Pod bool
	// Place is what the line's order reads of the issue, filled for a holder and for an issue
	// that waits for a slot, which the share of priority taken by holders places (places).
	Place placed
}

// placed is what the line's order reads of one issue: the fields a priority rule orders by. It
// is comparable, so that each distinct reading of an issue takes its place in each order once,
// and every field of it is a field of IssueState, so that the order a rule answers reads back
// as the places it gave (placedOf).
type placed struct {
	key, root, rank, rootRank, priority string
	returned                            bool
	arrived, due                        time.Time
}

// state is the issue as a priority rule reads it.
func (p placed) state() IssueState {
	return IssueState{
		Key: p.key, Priority: p.priority, Rank: p.rank, Root: p.root, RootRank: p.rootRank,
		Returned: p.returned, Arrived: p.arrived, Due: p.due,
	}
}

// placedOf is the reading a rule was given back, as placed holds it.
func placedOf(state IssueState) placed {
	return placed{
		key: state.Key, root: state.Root, rank: state.Rank, rootRank: state.RootRank,
		priority: state.Priority, returned: state.Returned,
		arrived: state.Arrived.UTC(), due: state.Due.UTC(),
	}
}

// Round is one round of a send-back loop: what sent the work back, and the span from the move
// to the issue's next entry into the phase the move left; a zero End is a round the span's end
// cuts.
type Round struct {
	Cause      string
	Start, End time.Time
}

// Waited is one wait of an issue on another issue: the span it stood over and the word that
// ended it (WaitEnders); a zero End is a wait the span's end cuts.
type Waited struct {
	Start, End time.Time
	EndedBy    string
}

// LineWaited is one wait of an issue in the admission line: the start it ended at, how long the
// issue waited for that start, and whether the start was its first in the window.
type LineWaited struct {
	At     time.Time
	Waited time.Duration
	First  bool
}

// QueueCourse is one repository's merge queue over a timeline: each stay of a pull request in
// it, and the moment the build of each group it built again started, which counts that group
// in the span it falls in.
type QueueCourse struct {
	Stays   []Stay
	Rebuilt []time.Time
}

// Stay is one stay of a pull request in a merge queue: when it entered, when it left, whether
// it merged and what ended the stay.
type Stay struct {
	Entered, Exited time.Time
	Merged          bool
	Cause           string
}

// Score is the scorecard of w read from its record alone, with no run (R4: "The simulator also
// reads each measure from the record of a window, with no simulation"): it takes no rule, no
// seed and no scenario, and gives the measures the record's own slots, turns, waits, moves,
// pods and merge queues show.
func Score(w window.Window) Scorecard {
	return Measure(recordTimeline(w))
}

// recordTimeline is w's own record as the measures read it: every fact of it is the record's,
// at the moments the record gives them. The record knows its issues' pods from the start of the
// first pod lifetime it holds of any of them (Timeline.PodsFrom).
func recordTimeline(w window.Window) Timeline {
	tl := Timeline{
		Source: "record",
		From:   w.From, To: w.To, End: w.End(),
		Issues: make(map[string]*Course, len(w.Issues)),
		Queues: make(map[string]*QueueCourse, len(w.Repositories)),
	}
	for _, key := range slices.Sorted(maps.Keys(w.Issues)) {
		in := w.Issues[key]
		course := recordCourse(w, in, tl.End)
		if len(in.Timeline.Segments) == 0 {
			tl.NeverStarted++
		}
		tl.Issues[key] = course
		for _, pod := range in.Timeline.Pods {
			if tl.PodsFrom.IsZero() || pod.Start.Before(tl.PodsFrom) {
				tl.PodsFrom = pod.Start
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(w.Repositories)) {
		tl.Queues[name] = recordQueue(w.Repositories[name])
	}
	return tl
}

// recordCourse is one issue's course as its record shows it: flights and slots each
// keep their own boundaries, including a slot held after the issue leaves the workflow.
func recordCourse(w window.Window, in *window.Issue, end time.Time) *Course {
	course := &Course{Todo: arrivalOf(in)}
	flights := recordedFlight(in, end)
	course.Loops = recordLoops(in, end)
	course.Waits = recordWaits(in)
	course.LineWaits = recordLineWaits(in, course.Todo)
	for _, slot := range in.Timeline.Slots {
		course.Slots = append(course.Slots, slot.Start)
	}
	slices.SortFunc(course.Slots, time.Time.Compare)
	course.Done, course.InLine = recordedDone(in), stoodInLine(w, in)
	course.Priority = urgentPriority(in, course.Todo, firstOf(course.Slots, end))
	if len(flights) == 0 && len(in.Timeline.Slots) == 0 {
		return course
	}

	stood := phaseCourse(in)
	var moments []time.Time
	for _, flight := range flights {
		moments = append(moments, flight.From, flight.To)
	}
	for _, slot := range in.Timeline.Slots {
		moments = append(moments, slot.Start, orEnd(slot.End, end))
	}
	for _, turn := range in.Timeline.Turns {
		moments = append(moments, turn.Start, orEnd(turn.End, end))
	}
	// A segment's end, an entry and a move of an entry into another tree move where the line
	// places the issue (recordPlace), with no stand of its own changing there.
	for _, segment := range in.Timeline.Segments {
		if !segment.End.IsZero() {
			moments = append(moments, segment.End)
		}
	}
	moments = append(moments, entryFacts(in)...)
	for _, wait := range in.Timeline.Waits {
		moments = append(moments, wait.Start, orEnd(wait.End, end))
	}
	for _, pod := range in.Timeline.Pods {
		moments = append(moments, pod.Start, orEnd(pod.End, end))
	}
	for _, at := range stood.from {
		moments = append(moments, at)
	}
	for _, priority := range in.Priority {
		moments = append(moments, priority.At)
	}
	for _, resolved := range in.ResolvedPriority {
		moments = append(moments, resolved.At)
	}
	for _, rank := range in.Rank {
		moments = append(moments, rank.At)
	}
	for _, parent := range in.Parents {
		moments = append(moments, parent.From, orEnd(parent.To, end))
	}
	slices.SortFunc(moments, time.Time.Compare)
	moments = slices.Compact(moments)
	for _, at := range moments {
		stand := Stand{
			InFlight:   inSpans(flights, at, func(f window.Span) (time.Time, time.Time) { return f.From, f.To }),
			InTurn:     inSpans(in.Timeline.Turns, at, func(t window.Turn) (time.Time, time.Time) { return t.Start, t.End }),
			Holds:      inSpans(in.Timeline.Slots, at, func(s window.SlotSpan) (time.Time, time.Time) { return s.Start, s.End }),
			Blocked:    inSpans(in.Timeline.Waits, at, func(w window.Wait) (time.Time, time.Time) { return w.Start, w.End }),
			Pod:        inSpans(in.Timeline.Pods, at, func(p window.PodSpan) (time.Time, time.Time) { return p.Start, p.End }),
			PastReview: pastReview(stood.in(at)),
		}
		stand.InTurn = stand.InTurn && stand.InFlight
		stand.Waiting = stand.InFlight && !stand.InTurn
		stand.PastReview = stand.PastReview && stand.InFlight
		if stand.Holds || waitsForSlot(stand) {
			stand.Place = recordPlace(w, in, at, stand)
		}
		course.add(at, stand)
	}
	return course
}

// add puts the stand the issue stood in from at on at the end of its course, leaving out a
// stand no different from the one before it; a stand at the moment of the last one replaces it.
func (c *Course) add(at time.Time, stand Stand) {
	if last := len(c.States) - 1; last >= 0 {
		if c.States[last].At.Equal(at) {
			c.States[last].Stand = stand
			return
		}
		if c.States[last].Stand == stand {
			return
		}
	}
	c.States = append(c.States, Stint{At: at, Stand: stand})
}

// recordPlace is what the line's order reads of in at at in the record: its priority, its board
// rank, the root of the tree the daemon's record names it in with that root's rank (treeAt), and
// where its work came back to the line (placed.cameBack): its last segment's end by then, or its
// last slot's release for a wait where it holds none.
func recordPlace(w window.Window, in *window.Issue, at time.Time, stand Stand) placed {
	root := treeAt(w, in.Key, at)
	place := placed{
		key: in.Key, root: root, rank: rankOf(in, at), priority: priorityOf(in, at),
		arrived: arrivalOf(in).UTC(),
	}
	if above := w.Issues[root]; above != nil {
		place.rootRank = rankOf(above, at)
	}
	var ended, givenForWait time.Time
	for _, segment := range in.Timeline.Segments {
		if end := segment.End; !end.IsZero() && !end.After(at) && end.After(ended) {
			ended = end
		}
	}
	var given *window.SlotSpan
	for i := range in.Timeline.Slots {
		slot := &in.Timeline.Slots[i]
		if !slot.End.IsZero() && !slot.End.After(at) && (given == nil || slot.End.After(given.End)) {
			given = slot
		}
	}
	if given != nil && given.ForWait {
		givenForWait = given.End
	}
	place.cameBack(stand, ended, givenForWait)
	return place
}

// cameBack places an issue standing as stand in the part of the line its next start stands in,
// by the one rule a run's timeline and a record's both read (recordPlace, run.placeOf), as the
// daemon's line stands an issue it has started (record.PartReturned): an issue that waits for its
// next start, an earlier piece of whose work has ended, has come back to the line at ended, the
// end of that piece; and one that holds no slot, whose last slot was taken back for a wait, came
// back at givenForWait, that release, while its work goes on (record.Issue.ReleasedForWaitAt,
// record.LineWaitingOnIssue). A zero ended is work none of which has ended, and a zero givenForWait
// a last release for no wait or none at all. Any other issue stands in the part of the work that
// never started, at no moment.
func (p *placed) cameBack(stand Stand, ended, givenForWait time.Time) {
	last := ended
	if !stand.Holds && !givenForWait.IsZero() {
		last = givenForWait
	}
	p.returned, p.due = stand.Waiting && !last.IsZero(), time.Time{}
	if p.returned {
		p.due = last.UTC()
	}
}

// recordLoops is each round of a send-back loop the record shows of in: a backward phase move
// with a cause, from the move to the issue's next entry into the phase it left.
func recordLoops(in *window.Issue, end time.Time) []Round {
	var rounds []Round
	for at, move := range in.Timeline.Moves {
		if move.Cause == "" || !phase.MovesBack(phase.Phase(move.From), phase.Phase(move.To)) {
			continue
		}
		round := Round{Cause: move.Cause, Start: move.At}
		for _, back := range in.Timeline.Moves[at+1:] {
			if back.To == move.From {
				round.End = back.At
				break
			}
		}
		if round.End.IsZero() {
			round.End = end
		}
		rounds = append(rounds, round)
	}
	return rounds
}

// recordWaits is each wait on another issue the record shows of in: a blocked_by link's wait
// and a wait on the issue's children, which a design gate's close ends where the gate held the
// children's step. A wait the record never ended is one the window's end cut.
func recordWaits(in *window.Issue) []Waited {
	var waits []Waited
	for _, wait := range in.Timeline.Waits {
		if wait.Kind != WaitLink && wait.Kind != WaitChildren {
			continue
		}
		waited := Waited{Start: wait.Start, End: wait.End, EndedBy: endedBy(wait)}
		waits = append(waits, waited)
	}
	return waits
}

// endedBy is the word a recorded wait ended by as a scorecard counts it (WaitEnders): a child
// done or moved out closed the children, and a wait the record left open ends with the window.
func endedBy(wait window.Wait) string {
	switch wait.EndedBy {
	case "child_done", "child_moved_out":
		return EndedByChildrenClosed
	case "", "open":
		return EndedByWindowEnd
	}
	return wait.EndedBy
}

// recordLineWaits is each wait of in in the admission line the record shows: the time from the
// issue reaching the line to its first work segment, and from the end of each segment to the
// start of the next. Work that comes back after a reopen waits from that reopen, the moment of
// the record's reopen entry, since the issue stood outside the workflow until then and in no
// line, which is what a run of the same work counts (run.recordStart).
func recordLineWaits(in *window.Issue, todo time.Time) []LineWaited {
	segments := slices.Clone(in.Timeline.Segments)
	slices.SortStableFunc(segments, func(a, b window.WorkSegment) int { return a.Start.Compare(b.Start) })
	var waits []LineWaited
	for at, segment := range segments {
		from := todo
		first := at == 0
		if !first {
			from = segments[at-1].End
		}
		for _, entry := range in.Timeline.Entries {
			if entry.Reopen && entry.At.After(from) && !entry.At.After(segment.Start) {
				from = entry.At
			}
		}
		if from.IsZero() || segment.Start.Before(from) {
			from = segment.Start
		}
		waits = append(waits, LineWaited{At: segment.Start, Waited: segment.Start.Sub(from), First: first})
	}
	return waits
}

// recordQueue is one repository's merge queue as its record shows it: each stay of a pull
// request in the queue, and each group of a pull request the queue built after the first, which
// is a group it built again.
func recordQueue(repo *window.Repository) *QueueCourse {
	queue := &QueueCourse{}
	for _, pull := range repo.PullRequests {
		for _, stay := range pull.QueueStays {
			queue.Stays = append(queue.Stays, Stay{
				Entered: stay.Entered, Exited: stay.Exited, Merged: stay.Merged, Cause: stay.ExitCause,
			})
		}
	}
	queue.Rebuilt = rebuiltGroups(repo)
	return queue
}

// rebuiltGroups is the start of each group the record shows a repository's queue building
// again, over the whole of the collected reach: each group of a pull request after the first
// one it built. The measures count each in the span its build started in (measuring.queues).
func rebuiltGroups(repo *window.Repository) []time.Time {
	built := map[int]bool{}
	var rebuilt []time.Time
	for _, group := range repo.MergeGroups {
		if built[group.PullRequest] {
			rebuilt = append(rebuilt, group.Start)
			continue
		}
		built[group.PullRequest] = true
	}
	return rebuilt
}

// flight is where an issue stands in flight, by the one definition a run's timeline and a
// record's both count by (Stand.InFlight): the issue has started, the first phase of a stretch
// of its work has begun, and it is not done. A run moves it as its own work starts and finishes
// (run.startIssue, run.leaveIfOver, run.enter), and the record moves it at the starts and the
// leaves it shows (recordedFlight), so that R3's slowdown and R4's comparison of a run with its
// record read two counts that differ only where the work does.
type flight struct {
	flying bool
	since  time.Time
}

// start marks the first phase of a stretch of the issue's work begun at at, and answers whether
// it began a stretch in flight: a start inside a stretch in flight begins none.
func (f *flight) start(at time.Time) bool {
	if f.flying {
		return false
	}
	f.flying, f.since = true, at
	return true
}

// finish marks the issue done, or out of the workflow, at at, and answers the stretch in flight
// it ends, and whether it ended one: an issue not in flight ends none.
func (f *flight) finish(at time.Time) (window.Span, bool) {
	if !f.flying {
		return window.Span{}, false
	}
	f.flying = false
	return window.Span{From: f.since, To: at}, true
}

// recordedFlight is each stretch the record shows in in flight over (flight): from the start of
// the first phase of each stretch of its work — its first work segment after its arrival and
// after each reopen, the stretches a run runs it in (stagesOf) — to the first moment from then
// on that the record shows it leaving the workflow (recordedLeaves). A stretch that starts
// inside the one before it, which the record never shows leaving in between, is part of that
// one; a stretch the record never ends runs to end; and an issue the record shows no work of
// was never in flight, whatever entries and leaves the record holds of it.
func recordedFlight(in *window.Issue, end time.Time) []window.Span {
	stages := stagesOf(in, arrivalOf(in), end, nil)
	if len(stages) == 0 {
		return nil
	}
	leaves := recordedLeaves(in)
	var (
		stood   flight
		flights []window.Span
		next    int
	)
	for _, stage := range stages {
		if last := len(flights) - 1; last >= 0 && stage.recBase.Before(flights[last].To) {
			continue
		}
		stood.start(stage.recBase)
		for next < len(leaves) && leaves[next].Before(stage.recBase) {
			next++
		}
		out := end
		if next < len(leaves) {
			out = minTime(leaves[next], end)
			next++
		}
		if stretch, _ := stood.finish(out); stretch.To.After(stretch.From) {
			flights = append(flights, stretch)
		}
	}
	return flights
}

// recordedLeaves is each moment the record shows in leaving the workflow, in time order: each
// leave the daemon logged, at whatever status, and each move of its phase to done; and, for an
// issue the daemon logged no leave of, each move of its Dispatch status out of the workflow
// (raw.OutOfWorkflow), which is how a run reads an issue it runs no work of (run.finished).
func recordedLeaves(in *window.Issue) []time.Time {
	leaves := make([]time.Time, 0, len(in.Timeline.Leaves))
	for _, leave := range in.Timeline.Leaves {
		leaves = append(leaves, leave.At)
	}
	logged := len(leaves) > 0
	for _, move := range in.Timeline.Moves {
		if move.To == string(phase.Done) {
			leaves = append(leaves, move.At)
		}
	}
	if !logged {
		for _, status := range in.Status {
			if raw.OutOfWorkflow(status.Status) {
				leaves = append(leaves, status.At)
			}
		}
	}
	slices.SortFunc(leaves, time.Time.Compare)
	return leaves
}

// recordedDone is when the record shows in reaching done for the last time, the zero time for an
// issue it never shows reaching done. Where a daemon line shows the issue leaving the workflow at
// done (leftDone) or moving to done, the last of those is the moment, and a Dispatch write of
// done after it is that same close arriving late; only where Dispatch shows the issue leaving
// done after that moment and reaching done again is it done at the last such close. Where no
// daemon line shows a done, it is done at the last move of its Dispatch status to done, which
// Dispatch records whether or not a daemon line shows the close. An issue that reopens and
// finishes again is done when it finishes, as a run of it is (run.leaveIfOver). A run reads an
// issue it runs no work of as done here too (run.timeline).
func recordedDone(in *window.Issue) time.Time {
	daemon := time.Time{}
	for _, leave := range in.Timeline.Leaves {
		if leftDone(leave.Status) && leave.At.After(daemon) {
			daemon = leave.At
		}
	}
	for _, move := range in.Timeline.Moves {
		if move.To == string(phase.Done) && move.At.After(daemon) {
			daemon = move.At
		}
	}
	// The issue stands at done from the daemon's moment on: a later status that is not done
	// takes it out of done, and the next done is a close of its own. A status at or before
	// that moment is of the work the daemon's close ended.
	done, atDone := daemon, !daemon.IsZero()
	for _, status := range in.Status {
		if !daemon.IsZero() && !status.At.After(daemon) {
			continue
		}
		switch {
		case status.Status != "done":
			atDone = false
		case !atDone:
			done, atDone = status.At, true
		}
	}
	return done
}

// stoodInLine says whether in is an issue of w's project that stood in Legion's line at some
// moment of the window's reach: one the reader recorded entering the workflow
// (window.IssueTimeline.Entries), at todo with the project's label or with a tree that stands in
// the workflow; one whose status course shows it at todo with that label (labelledTodo), which a
// window written by hand gives in place of the entries; and one the daemon held with no entry of
// the reader's, a child released with no label of its own, which the daemon's own lines show
// working (window.IssueTimeline.Segments) or leaving the workflow (window.IssueTimeline.Leaves),
// as a run's arrivals read it (arrivalOf). Only such an issue counts in the issues done
// (Course.InLine), on the record and on a run alike: R2's input is each issue's arrival in the
// line, so an issue that never arrived is no work the simulator runs and no rule moves it, and
// another project's issue is in the window only as a blocker or a parent.
func stoodInLine(w window.Window, in *window.Issue) bool {
	if in.Project != w.Project {
		return false
	}
	_, todo := labelledTodo(in)
	return todo || len(in.Timeline.Entries) > 0 || len(in.Timeline.Segments) > 0 || len(in.Timeline.Leaves) > 0
}

// leftDone says whether a leave of the workflow at status reaches done: a leave that puts the
// issue back at another status out of the workflow (raw.OutOfWorkflow) — backlog, triage or
// icebox — takes it out of the workflow and is no done (R4's "the issues that reach done").
func leftDone(status string) bool {
	return status == "done" || !raw.OutOfWorkflow(status)
}

// phases is the phase an issue stood in over time: the phase from each moment on.
type phases struct {
	from []time.Time
	what []phase.Phase
}

// in is the phase the issue stood in at moment, "" before the first the record shows.
func (p phases) in(moment time.Time) phase.Phase {
	stood := phase.Phase("")
	for i, from := range p.from {
		if from.After(moment) {
			break
		}
		stood = p.what[i]
	}
	return stood
}

// phaseCourse is the phase in's record shows it in over time: the phase of its first work
// segment, and then the phase each of its moves took it to.
func phaseCourse(in *window.Issue) phases {
	var course phases
	if segments := in.Timeline.Segments; len(segments) > 0 {
		course.from = append(course.from, segments[0].Start)
		course.what = append(course.what, phase.Phase(segments[0].Phase))
	}
	for _, move := range in.Timeline.Moves {
		course.from = append(course.from, move.At)
		course.what = append(course.what, phase.Phase(move.To))
	}
	return course
}

// pastReview says whether an issue standing at at stands past its review: in accepting, retro
// or merging, the phases of the workflow after reviewing.
func pastReview(at phase.Phase) bool {
	place := slices.Index(phase.Order, at)
	return place > slices.Index(phase.Order, phase.Reviewing)
}

// urgentPriority is the priority the wait of urgent work counts in at: the most urgent the
// window shows it at from the moment it reached the line to its first slot, that slot's own
// moment included, as the line reads a priority (priorityOf).
func urgentPriority(in *window.Issue, todo, slot time.Time) string {
	if todo.IsZero() {
		return ""
	}
	urgent := priorityOf(in, todo)
	moments := make([]time.Time, 0, len(in.Priority)+len(in.ResolvedPriority))
	for _, priority := range in.Priority {
		moments = append(moments, priority.At)
	}
	for _, resolved := range in.ResolvedPriority {
		moments = append(moments, resolved.At)
	}
	for _, at := range moments {
		if at.Before(todo) || at.After(slot) {
			continue
		}
		if moreUrgent(priorityOf(in, at), urgent) {
			urgent = priorityOf(in, at)
		}
	}
	return urgent
}

// moreUrgent says whether the priority a stands in a band above b's, an issue with no priority
// standing below every band.
func moreUrgent(a, b string) bool { return band(a) < band(b) }

// inSpans says whether at falls in one of the spans, read by of; a span with no end of its own
// stands on.
func inSpans[T any](spans []T, at time.Time, of func(T) (time.Time, time.Time)) bool {
	for _, span := range spans {
		from, to := of(span)
		if standing(from, to, at) {
			return true
		}
	}
	return false
}

// orEnd is to, or end for a span the record never ended.
func orEnd(to, end time.Time) time.Time {
	if to.IsZero() {
		return end
	}
	return to
}

// firstOf is the first moment of moments, or otherwise for an empty one.
func firstOf(moments []time.Time, otherwise time.Time) time.Time {
	if len(moments) == 0 {
		return otherwise
	}
	return moments[0]
}

// parentAt is the parent standing above key in w at at, "" where none stands. Dispatch holds one
// parent of an issue at a moment, and the reader closes each link before it opens the next:
// where a window's links overlap all the same, the one that came last stands, as the last value
// in force stands of every other course the record holds.
func parentAt(w window.Window, key string, at time.Time) string {
	in := w.Issues[key]
	if in == nil {
		return ""
	}
	parent := ""
	for _, link := range in.Parents {
		if standing(link.From, link.To, at) {
			parent = link.Parent
		}
	}
	return parent
}

// treeAt is the root of the tree the daemon's record names key in at at in w (record.Issue.Tree),
// whose board rank the line orders the work that never started by: the tree the daemon's entry of
// it in force then stands in (window.Entry.TreeAt), and, for an issue no such entry names a tree
// of, the tree of the parent standing above it, or the issue itself where none stands, up the
// chain Dispatch walks (raw.AncestorLevels), which ends at a parent the window holds no record of.
// It is the record's own reading of the tree a run reads by run.treeOf.
func treeAt(w window.Window, key string, at time.Time) string {
	for levels := 1; ; levels++ {
		if entry := entryAt(w.Issues[key], at); entry != nil {
			if tree := entry.TreeAt(at); tree != "" {
				return tree
			}
		}
		parent := parentAt(w, key, at)
		if parent == "" {
			return key
		}
		if w.Issues[parent] == nil || levels >= raw.AncestorLevels {
			return parent
		}
		key = parent
	}
}
