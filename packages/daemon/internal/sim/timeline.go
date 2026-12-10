package sim

import (
	"fmt"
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
	PodsFrom         time.Time
	Incomplete       []ProjectionGap
	ObservedActivity []ObservedActivity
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
	// Demand distinguishes a proven slot requirement or exemption from unavailable state.
	// Unknown demand is counted conservatively, not read as an exemption (assumptions 33, 34).
	Demand SlotDemand
	// Holds says the issue holds one of the cap's slots. Blocked is a non-capacity
	// constraint: a hold, gate, unfinished link or child, or a pending start not yet due.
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
	tl.Incomplete = workflowProjections(w, w.From, w.To)
	var unknownTurns []ProjectionGap
	tl.ObservedActivity, unknownTurns = observedActivity(w, w.From, w.To)
	tl.Incomplete = append(tl.Incomplete, unknownTurns...)
	recorded := recordedRules(w, Rules)
	for _, key := range slices.Sorted(maps.Keys(w.Issues)) {
		in := w.Issues[key]
		course, gaps := recordCourse(w, in, tl.End, recorded)
		tl.Incomplete = append(tl.Incomplete, gaps...)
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
// A slot the reader cannot establish (window.SlotSpan.Unknown) is no held slot: every
// measure that reads slot holdings is withheld over the time it covers, flight or not,
// since a held slot counts its slot-hours and stands in the line's pairs outside flight too.
// One that stands between a slot taken back for a wait and a logged take at or after the window's
// start that pairs with it (returnPair) breaks the return to the line recordLineWaits reads there,
// a sample the window's cards count, so the line wait is withheld over it too. A slot inferred after
// such a release withholds nothing more: inferStartSlots infers one only from a worker's turn before
// the window's start, so the take that ended that return falls before every card.
func recordCourse(w window.Window, in *window.Issue, end time.Time, recorded map[string]slotRule) (*Course, []ProjectionGap) {
	course := &Course{Todo: arrivalOf(in)}
	stages := stagesOf(in, course.Todo, end, nil)
	flights := recordedStageFlights(stages, end)
	course.Loops = recordLoops(in, end)
	course.Waits = recordWaits(in)
	course.LineWaits = recordLineWaits(in, course.Todo, stages, flights)
	slots := in.Timeline.Slots
	var unknown []ProjectionGap
	if slices.ContainsFunc(slots, func(s window.SlotSpan) bool { return s.Unknown }) {
		slots = slices.DeleteFunc(slices.Clone(slots), func(s window.SlotSpan) bool { return s.Unknown })
		ordered := slotsByStart(in.Timeline.Slots)
		for at := range ordered {
			slot := &ordered[at]
			from, to := maxTime(slot.Start, w.From), minTime(orEnd(slot.End, end), end)
			if !slot.Unknown || !to.After(from) {
				continue
			}
			measures := []string{"waitOnlyForSlot", "startedWithoutSlot", "pastReview", "priorityTaken", "waitingPods", "slotHours"}
			if at > 0 && at+1 < len(ordered) && returnPair(ordered[at-1], ordered[at+1]) && !ordered[at+1].Start.Before(w.From) {
				measures = append(measures, "lineWait")
			}
			unknown = append(unknown, ProjectionGap{Input: unknownSlotInput(in.Key, slot, "every measure that reads slot holdings"),
				From: from, To: to, Measures: measures})
		}
	}
	for _, slot := range slots {
		course.Slots = append(course.Slots, slot.Start)
	}
	slices.SortFunc(course.Slots, time.Time.Compare)
	course.Done, course.InLine = recordedDone(in), stoodInLine(w, in)
	course.Priority = urgentPriority(in, course.Todo, firstOf(course.Slots, end))
	if len(flights) == 0 && len(slots) == 0 {
		return course, unknown
	}

	stood := phaseCourse(in)
	readiness := recordedSlotReadiness(in, stages, end)
	var gaps []ProjectionGap
	// A turn whose end the record cannot show leaves unknown, from its start, whether a worker of
	// the issue is in a turn wherever the issue is in flight (Stand.InTurn). The measures that read
	// it are withheld there, as workflowProjections withholds a flight the record cannot show.
	turns := in.Timeline.Turns
	if slices.ContainsFunc(turns, func(t window.Turn) bool { return t.EndUnknown }) {
		turns = slices.DeleteFunc(slices.Clone(turns), func(t window.Turn) bool { return t.EndUnknown })
	}
	for at := range in.Timeline.Turns {
		turn := &in.Timeline.Turns[at]
		if !turn.EndUnknown {
			continue
		}
		for _, flight := range flights {
			from, to := maxTime(maxTime(turn.Start, flight.From), w.From), minTime(orEnd(flight.To, end), end)
			if to.After(from) {
				gaps = append(gaps, ProjectionGap{Input: unknownTurnInput(in.Key, turn, "whether a worker of it is in a turn"),
					From: from, To: to, Measures: []string{"waitOnlyForSlot", "priorityTaken", "waitingPods", "slotHours"}})
			}
		}
	}
	moments := recordTreeFacts(w, in, end)
	moments = append(moments, w.From, end)
	for _, state := range readiness {
		moments = append(moments, state.at)
	}
	for _, part := range w.Parts {
		moments = append(moments, part.From)
		if !part.To.IsZero() {
			moments = append(moments, part.To)
		}
	}
	moments = append(moments, in.Timeline.Ready...)
	for _, flight := range flights {
		moments = append(moments, flight.From, flight.To)
	}
	for _, slot := range slots {
		moments = append(moments, slot.Start, orEnd(slot.End, end))
	}
	for _, turn := range in.Timeline.Turns {
		moments = append(moments, turn.Start)
		if !turn.EndUnknown {
			moments = append(moments, orEnd(turn.End, end))
		}
	}
	// A segment's end moves where the line places the issue (recordPlace), with no
	// stand of its own changing there.
	for _, segment := range in.Timeline.Segments {
		if !segment.End.IsZero() {
			moments = append(moments, segment.End)
		}
	}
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
	slices.SortFunc(moments, time.Time.Compare)
	moments = slices.Compact(moments)
	ready, nextReady := false, 0
	for moment, at := range moments {
		for nextReady < len(readiness) && !readiness[nextReady].at.After(at) {
			ready = readiness[nextReady].ready
			nextReady++
		}
		inPhase := stood.in(at)
		stand := Stand{
			InFlight:   inSpans(flights, at, func(f window.Span) (time.Time, time.Time) { return f.From, f.To }),
			InTurn:     inSpans(turns, at, func(t window.Turn) (time.Time, time.Time) { return t.Start, t.End }),
			Holds:      inSpans(slots, at, func(s window.SlotSpan) (time.Time, time.Time) { return s.Start, s.End }),
			Blocked:    inSpans(in.Timeline.Waits, at, func(w window.Wait) (time.Time, time.Time) { return w.Start, w.End }),
			Pod:        inSpans(in.Timeline.Pods, at, func(p window.PodSpan) (time.Time, time.Time) { return p.Start, p.End }),
			PastReview: pastReview(inPhase),
		}
		stand.InTurn = stand.InTurn && stand.InFlight
		stand.Waiting = stand.InFlight && !stand.InTurn
		stand.PastReview = stand.PastReview && stand.InFlight
		// The line place reuses the root the demand read, and walks the tree itself only where
		// an unknown rule left the demand to read none.
		var root string
		stand.Demand, root = recordedDemand(w, recorded, in, stood, inPhase, at)
		if stand.Holds || waitsForSlot(stand) {
			if root == "" {
				root = treeAt(w, in.Key, at)
			}
			stand.Place = recordPlace(w, in, root, at, stand)
		}
		course.add(at, stand)
		if !ready && waitsOnlyForSlot(stand) && moment+1 < len(moments) {
			from, to := maxTime(at, w.From), minTime(moments[moment+1], end)
			if to.After(from) {
				if last := len(gaps) - 1; last >= 0 && gaps[last].To.Equal(from) {
					gaps[last].To = to
				} else {
					gaps = append(gaps, ProjectionGap{
						Input: window.UnreadableInput{Kind: "slot-readiness", Subject: in.Key,
							Reason: "unestablished-readiness",
							Detail: "non-capacity eligibility of the current generation's phase visit is unestablished"},
						From: from, To: to, Measures: []string{"waitOnlyForSlot"},
					})
				}
			}
		}
	}
	return course, append(gaps, unknown...)
}

// unknownSlotInput is the input of slot, a slot of key's the reader cannot establish
// (window.SlotSpan.Unknown), which needs reads: the reader's reason, and from when.
func unknownSlotInput(key string, slot *window.SlotSpan, needs string) window.UnreadableInput {
	return window.UnreadableInput{Kind: window.UnplacedSlotInput, Subject: key, Reason: slot.Reason,
		Detail: fmt.Sprintf("no slot rule the reader reads establishes whether it holds a slot from %s, and %s needs it",
			slot.Start.Format(time.RFC3339Nano), needs)}
}

// slotReadiness is evidence for the current recorded visit, not the next
// segment's eventual start or the merger's slot-release Ready mark.
type slotReadiness struct {
	at    time.Time
	ready bool
}

// recordedSlotReadiness prepares the timing course once per issue. A native
// phase entry (including a retained carried physical observation) establishes
// eligibility before a later slot/worker start. Work already under way also
// establishes it between turns. A segment's end alone establishes neither the
// next visit nor its eligibility; each exit and new generation fences old proof.
func recordedSlotReadiness(in *window.Issue, stages []*stage, end time.Time) []slotReadiness {
	const (
		workEnd = iota
		exit
		entry
		move
		workStart
	)
	type boundary struct {
		at         time.Time
		kind, work int
		workerless bool
	}
	boundaries := make([]boundary, 0, 2*len(in.Timeline.Segments)+len(stages)+len(in.Timeline.Entries)+len(in.Timeline.Moves))
	segments := in.Timeline.Segments
	byStart := func(a, b window.WorkSegment) int { return a.Start.Compare(b.Start) }
	if !slices.IsSortedFunc(segments, byStart) {
		segments = slices.Clone(segments)
		slices.SortStableFunc(segments, byStart)
	}
	identity := 0
	for _, stage := range stages {
		if !stage.exit.IsZero() {
			boundaries = append(boundaries, boundary{at: stage.exit, kind: exit})
		}
		for _, piece := range stage.pieces {
			if !piece.recEnd.After(piece.recStart) || !stage.exit.IsZero() && piece.recStart.After(stage.exit) {
				continue
			}
			identity++
			workerless := false
			if index, found := slices.BinarySearchFunc(segments, piece.recStart, func(segment window.WorkSegment, at time.Time) int {
				return segment.Start.Compare(at)
			}); found {
				workerless = segments[index].Workerless
			}
			boundaries = append(boundaries,
				boundary{at: piece.recStart, kind: workStart, work: identity, workerless: workerless},
				boundary{at: minTime(piece.recEnd, end), kind: workEnd, work: identity})
		}
	}
	for index, entered := range in.Timeline.Entries {
		// The first entry can be the reach's synthetic boundary for carried
		// physical state. Later generations cannot inherit that observation.
		if opensGeneration(in.Timeline.Entries, index) {
			boundaries = append(boundaries, boundary{at: entered.At, kind: entry})
		}
	}
	for _, entered := range in.Timeline.Moves {
		if entered.To != "" && entered.From != entered.To {
			kind := move
			if entered.To == string(phase.Done) {
				kind = exit
			}
			boundaries = append(boundaries, boundary{at: entered.At, kind: kind})
		}
	}
	slices.SortStableFunc(boundaries, func(a, b boundary) int {
		if order := a.at.Compare(b.at); order != 0 {
			return order
		}
		return a.kind - b.kind
	})
	course := make([]slotReadiness, 0, len(boundaries))
	ready, working := false, 0
	for _, boundary := range boundaries {
		switch boundary.kind {
		case workEnd:
			if working != boundary.work {
				continue // A new visit or generation already retired this work.
			}
			ready, working = false, 0
		case exit, entry:
			ready, working = false, 0
		case move:
			ready, working = true, 0
		case workStart:
			working = boundary.work
			ready = ready || !boundary.workerless
		}
		state := slotReadiness{at: boundary.at, ready: ready}
		if last := len(course) - 1; last >= 0 && course[last].at.Equal(boundary.at) {
			course[last] = state
		} else {
			course = append(course, state)
		}
	}
	return course
}

// recordTreeFacts collects the ownership, root lifecycle and root-rank boundaries read by
// recordedDemand and recordPlace. Follow every possible fallback parent, only to treeAt's
// depth bound, and collect each named root once; no unrelated issue needs scanning.
func recordTreeFacts(w window.Window, in *window.Issue, end time.Time) []time.Time {
	var moments []time.Time
	roots := make(map[string]bool)
	addRoot := func(key string) {
		root := w.Issues[key]
		if root == nil || roots[key] {
			return
		}
		roots[key] = true
		moments = append(moments, leaveFacts(root)...)
		moments = append(moments, entryFacts(root)...)
		for _, gate := range root.Gates {
			moments = append(moments, gate.At)
		}
		for _, rank := range root.Rank {
			moments = append(moments, rank.At)
		}
	}
	type ancestor struct {
		issue  *window.Issue
		levels int
	}
	pending := []ancestor{{in, 1}}
	seen := map[string]bool{in.Key: true}
	for i := 0; i < len(pending); i++ {
		above := pending[i]
		addRoot(above.issue.Key)
		for _, entry := range above.issue.Timeline.Entries {
			addRoot(entry.Tree)
			for _, moved := range entry.Trees {
				addRoot(moved.Tree)
			}
		}
		for _, parent := range above.issue.Parents {
			moments = append(moments, parent.From, orEnd(parent.To, end))
			addRoot(parent.Parent)
			if next := w.Issues[parent.Parent]; next != nil && !seen[parent.Parent] && above.levels < raw.AncestorLevels {
				seen[parent.Parent] = true
				pending = append(pending, ancestor{next, above.levels + 1})
			}
		}
	}
	return moments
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
// rank, the root of the tree the daemon's record names it in with that root's rank (root, the
// caller's reading of treeAt), and where its work came back to the line (placed.cameBack): its
// last segment's end by then, or its last slot's release for a wait where it holds none.
func recordPlace(w window.Window, in *window.Issue, root string, at time.Time, stand Stand) placed {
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
	case window.EndedByChildDone, window.EndedByChildMovedOut:
		return EndedByChildrenClosed
	case "", "open":
		return EndedByWindowEnd
	}
	return wait.EndedBy
}

// recordLineWaits is each wait of in in the admission line the record shows: the time from the
// issue reaching the line to its first work segment, from each segment's end to the next start,
// and from a slot's release for a wait to its reacquisition while work continues. A slot taken
// at a segment's start adds no second sample (run.recordStart, run.recordReturn). Work after a
// reopen waits from that entry, not from its time outside the workflow. Starts use the validated
// stages, including instantaneous work at a stage's exit; returns need a known release in the
// same positive-duration flight.
func recordLineWaits(in *window.Issue, todo time.Time, stages []*stage, flights []window.Span) []LineWaited {
	segments := slices.Clone(in.Timeline.Segments)
	slices.SortStableFunc(segments, func(a, b window.WorkSegment) int { return a.Start.Compare(b.Start) })
	segments = slices.DeleteFunc(segments, func(segment window.WorkSegment) bool {
		return !slices.ContainsFunc(stages, func(stage *stage) bool {
			if !stage.exit.IsZero() && segment.Start.After(stage.exit) {
				return false
			}
			_, kept := slices.BinarySearchFunc(stage.pieces, segment.Start, func(work piece, at time.Time) int {
				return work.recStart.Compare(at)
			})
			return kept
		})
	})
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
	slots := slotsByStart(in.Timeline.Slots)
	for at := 1; at < len(slots); at++ {
		given, taken := slots[at-1], slots[at]
		if !returnPair(given, taken) {
			continue
		}
		next, started := slices.BinarySearchFunc(segments, taken.Start, func(segment window.WorkSegment, at time.Time) int {
			return segment.Start.Compare(at)
		})
		if started || next == 0 {
			continue
		}
		if end := segments[next-1].End; !end.IsZero() && !taken.Start.Before(end) {
			continue
		}
		if slices.ContainsFunc(flights, func(span window.Span) bool {
			return span.Holds(given.End) && span.Holds(taken.Start)
		}) {
			waits = append(waits, LineWaited{At: taken.Start, Waited: taken.Start.Sub(given.End)})
		}
	}
	if len(waits) > len(segments) {
		slices.SortStableFunc(waits, func(a, b LineWaited) int { return a.At.Compare(b.At) })
	}
	return waits
}

// slotsByStart is slots in the order they start, the same slice where they already are.
func slotsByStart(slots []window.SlotSpan) []window.SlotSpan {
	byStart := func(a, b window.SlotSpan) int { return a.Start.Compare(b.Start) }
	if !slices.IsSortedFunc(slots, byStart) {
		slots = slices.Clone(slots)
		slices.SortStableFunc(slots, byStart)
	}
	return slots
}

// returnPair says whether given and taken, a slot and the next one to start, are the release for a
// wait and the take a return to the line runs between (recordLineWaits): the record shows given,
// not inferred, taken back for a wait by taken's start, and taken taken, not inferred. A slot
// inferred between them is a take the record does not time, so the two make no one wait; where it
// is unknown and the take comes at or after the window's start, recordCourse withholds the line
// wait over it.
func returnPair(given, taken window.SlotSpan) bool {
	return given.ForWait && !given.Inferred && !given.End.IsZero() && !given.End.After(taken.Start) &&
		!taken.Before && !taken.Inferred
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

// recordedFlight is each stretch the record shows in in flight over (flight): from the first
// work segment after its arrival and each reopen to that stage's own workflow exit (stagesOf).
// A stretch that starts inside an earlier unfinished stretch is part of that stretch; one the
// record never ends runs to end. An issue the record shows no work of was never in flight.
func recordedFlight(in *window.Issue, end time.Time) []window.Span {
	return recordedStageFlights(stagesOf(in, arrivalOf(in), end, nil), end)
}

// recordedStageFlights reads positive-duration flight spans from already validated stages.
// Instantaneous starts remain stage facts even where they contribute no time in flight.
func recordedStageFlights(stages []*stage, end time.Time) []window.Span {
	var flights []window.Span
	for _, stage := range stages {
		if last := len(flights) - 1; last >= 0 && stage.recBase.Before(flights[last].To) {
			continue
		}
		out := end
		if stage.terminal != unfinished {
			out = minTime(stage.exit, end)
		}
		if out.After(stage.recBase) {
			flights = append(flights, window.Span{From: stage.recBase, To: out})
		}
	}
	return flights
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
	done, _ := recordedCloses(in)
	return done
}

// recordedCloses reads the final close and the latest daemon close together. A move to done
// and its workflow leave can have different timestamps for the same completion; callers that
// distinguish that completion from a later close need both moments, not a time tolerance.
func recordedCloses(in *window.Issue) (time.Time, time.Time) {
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
	return done, daemon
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

// phaseCourse is the phase in's record shows it in over time: the first work of each
// generation resets the phase, and moves then change it at their own moments.
func phaseCourse(in *window.Issue) phases {
	capacity := len(in.Timeline.Moves) + len(in.Timeline.Entries) + 1
	course := phases{from: make([]time.Time, 0, capacity), what: make([]phase.Phase, 0, capacity)}
	add := func(at time.Time, in phase.Phase) {
		if last := len(course.from) - 1; last >= 0 && course.from[last].Equal(at) {
			course.what[last] = in
			return
		}
		course.from = append(course.from, at)
		course.what = append(course.what, in)
	}
	segments, moves, entries := in.Timeline.Segments, in.Timeline.Moves, in.Timeline.Entries
	segment, move, entry := 0, 0, 0
	for segment < len(segments) || move < len(moves) {
		// A move at a segment's start wins the tie, as it did for the first segment.
		if segment < len(segments) && (move == len(moves) || !segments[segment].Start.After(moves[move].At)) {
			work := segments[segment]
			reset := segment == 0
			for entry < len(entries) && !entries[entry].At.After(work.Start) {
				reset = reset || entries[entry].Reopen
				entry++
			}
			if reset {
				add(work.Start, phase.Phase(work.Phase))
			}
			segment++
		} else {
			add(moves[move].At, phase.Phase(moves[move].To))
			move++
		}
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

// workflowUnknownAt reads only an applicable generation's unresolved evidence.
// A leave settles liveness even if a source span was retained with an open end,
// but not an undecided re-entry after it (window.WorkflowReentryField): whether
// the issue came back is what that span leaves unknown.
func workflowUnknownAt(in *window.Issue, at time.Time) *window.WorkflowSpan {
	if in == nil {
		return nil
	}
	left := leftByRecord(in, at)
	entry := entryAt(in, at)
	for place := range in.Timeline.Workflow {
		span := &in.Timeline.Workflow[place]
		if span.State == window.WorkflowUnknown && standing(span.From, span.To, at) &&
			(entry == nil || span.Generation == entry.Generation) && (!left || span.Field == window.WorkflowReentryField) {
			return span
		}
	}
	return nil
}

// workflowProjections names the unavailable readings, not an invented count of
// started or unstarted work. Gate and wait boundaries can independently settle
// the capacity-only judgement inside an otherwise unknown lifecycle interval.
func workflowProjections(w window.Window, from, to time.Time) []ProjectionGap {
	var gaps []ProjectionGap
	hasChild := map[string]bool{}
	for _, in := range w.Issues {
		for _, link := range in.Parents {
			if link.Parent != "" {
				hasChild[link.Parent] = true
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(w.Issues)) {
		in := w.Issues[key]
		for _, span := range in.Timeline.Workflow {
			if span.State != window.WorkflowUnknown {
				continue
			}
			start, end := maxTime(span.From, from), minTime(orEnd(span.To, to), to)
			if !end.After(start) {
				continue
			}
			moments := []time.Time{start, end}
			for _, at := range recordTreeFacts(w, in, end) {
				if at.After(start) && at.Before(end) {
					moments = append(moments, at)
				}
			}
			for _, at := range leaveFacts(in) {
				if at.After(start) && at.Before(end) {
					moments = append(moments, at)
				}
			}
			for _, gate := range in.Gates {
				if gate.At.After(start) && gate.At.Before(end) {
					moments = append(moments, gate.At)
				}
			}
			for _, hold := range in.Holds {
				for _, at := range []time.Time{hold.Start, hold.End} {
					if at.After(start) && at.Before(end) {
						moments = append(moments, at)
					}
				}
			}
			for _, wait := range in.Timeline.Waits {
				for _, at := range []time.Time{wait.Start, wait.End} {
					if at.After(start) && at.Before(end) {
						moments = append(moments, at)
					}
				}
			}
			slices.SortFunc(moments, time.Time.Compare)
			moments = slices.Compact(moments)
			for place, at := range moments[:len(moments)-1] {
				if workflowUnknownAt(in, at) == nil {
					continue
				}
				measures := []string{"inFlight", "startedWithoutSlot", "lineWait", "priorityTaken", "waitingPods"}
				if len(in.Timeline.Segments) == 0 {
					measures = append(measures, "neverStarted")
				}
				if len(in.BlockedBy) > 0 || len(in.Children) > 0 || hasChild[key] ||
					slices.ContainsFunc(in.Timeline.Waits, func(wait window.Wait) bool {
						return wait.Kind == WaitLink || wait.Kind == WaitChildren
					}) {
					measures = append(measures, "waits")
				}
				if span.Phase == "" || pastReview(phase.Phase(span.Phase)) {
					measures = append(measures, "pastReview")
				}
				if !workflowBlocked(w, in, at) {
					measures = append(measures, "waitOnlyForSlot")
				}
				gaps = append(gaps, ProjectionGap{
					Input: window.UnreadableInput{Kind: "workflow-start", Subject: key, Reason: "unestablished-history",
						Detail: fmt.Sprintf("%s of tree %s from %s (generation %d)", span.Field, key,
							span.From.Format(time.RFC3339Nano), span.Generation)},
					From: at, To: moments[place+1], Measures: measures,
				})
			}
		}
	}
	return gaps
}

func workflowBlocked(w window.Window, in *window.Issue, at time.Time) bool {
	root := w.Issues[treeAt(w, in.Key, at)]
	span := workflowUnknownAt(in, at)
	if root != nil && span != nil && span.Phase == string(phase.Admitted) {
		if gate := gateAt(root, w.GateSteps, false, at); !gate.open && !gate.unmapped {
			return true
		}
	}
	if _, held := heldSince(in, at); held {
		return true
	}
	return slices.ContainsFunc(in.Timeline.Waits, func(wait window.Wait) bool {
		return standing(wait.Start, wait.End, at) &&
			(wait.Kind != WaitChildren || wait.Told || span != nil && span.Phase == string(phase.Admitted))
	})
}

// observedActivity preserves actual source lengths outside executable workflow
// history. Turns are clipped only to history belonging to their start-containing
// run; pods retain their overlap-based clipping. No rule retimes these spans,
// and no forecast calls this reader. A turn whose end the record cannot show has
// no length to preserve: it is withheld, and its span is a gap of its own.
func observedActivity(w window.Window, from, to time.Time) ([]ObservedActivity, []ProjectionGap) {
	var observed []ObservedActivity
	var gaps []ProjectionGap
	for _, key := range slices.Sorted(maps.Keys(w.Issues)) {
		in := w.Issues[key]
		activity := ObservedActivity{Issue: key}
		for _, history := range in.Timeline.Workflow {
			if history.State != window.WorkflowPreStart && history.State != window.WorkflowUnknown {
				continue
			}
			start, end := maxTime(history.From, from), minTime(orEnd(history.To, to), to)
			if !end.After(start) {
				continue
			}
			var runStart, runEnd time.Time
			for index, entry := range in.Timeline.Entries {
				if index > 0 && !opensGeneration(in.Timeline.Entries, index) {
					continue
				}
				if !entry.At.After(history.From) {
					runStart = maxTime(runStart, entry.At)
				} else if runEnd.IsZero() || entry.At.Before(runEnd) {
					runEnd = entry.At
				}
			}
			for at, turn := range in.Timeline.Turns {
				if turn.Start.Before(runStart) || !runEnd.IsZero() && !turn.Start.Before(runEnd) {
					continue
				}
				if turn.EndUnknown {
					if left := maxTime(turn.Start, start); end.After(left) {
						gaps = append(gaps, ProjectionGap{Input: unknownTurnInput(key, &in.Timeline.Turns[at], "its observed activity"),
							From: left, To: end, Measures: []string{"observedActivity"}})
					}
					continue
				}
				left, right := maxTime(turn.Start, start), minTime(orEnd(turn.End, to), end)
				if right.After(left) {
					turn.Start, turn.End = left, right
					activity.Turns = append(activity.Turns, turn)
				}
			}
			for _, pod := range in.Timeline.Pods {
				left, right := maxTime(pod.Start, start), minTime(orEnd(pod.End, to), end)
				if right.After(left) {
					pod.Start, pod.End = left, right
					activity.Pods = append(activity.Pods, pod)
				}
			}
		}
		if len(activity.Turns) > 0 || len(activity.Pods) > 0 {
			observed = append(observed, activity)
		}
	}
	return observed, gaps
}
