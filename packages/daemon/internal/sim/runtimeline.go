package sim

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// This file is the run's own side of the measures of the spec's R4: what it records of its work
// as it runs (run.record), the scenario it gives the work of an issue the record never started
// (R2), and the slowdown factor a work segment's length takes (R3).

// slowdownStep is the step in issues in flight the slowdown factor is the slowdown for: the
// step from 186 to 228 the record's own test measured (R3).
const slowdownStep = 42

// slowed is how long a work segment of recorded length takes where it starts with n issues in
// flight in the run and m in the record: its recorded time times the slowdown factor f, a finite
// number above 0 (slowdownOf), to the power (n − m) / 42, so f is the slowdown for 42 more
// issues in flight and a segment at the recorded number keeps its time (R3).
func slowed(recorded time.Duration, f float64, n, m int) time.Duration {
	if f == 1 || n == m || recorded <= 0 {
		return recorded
	}
	return time.Duration(math.Round(float64(recorded) * math.Pow(f, float64(n-m)/slowdownStep)))
}

// slowdownOf is the slowdown factor a run takes: the one the caller named, and 1 for a caller
// that names none, the zero value. A factor that is not a finite number above 0 is refused, by
// its value: it is no slowdown for 42 more issues in flight.
func slowdownOf(opts Options) (float64, error) {
	switch f := opts.Slowdown; {
	case f == 0:
		return 1, nil
	case f > 0 && !math.IsInf(f, 1):
		return f, nil
	}
	return 0, fmt.Errorf("sim: the slowdown factor %s is no factor: it is a finite number above 0, or none for 1",
		strconv.FormatFloat(opts.Slowdown, 'g', -1, 64))
}

// flightAt is how many issues the record shows in flight from a moment on.
type flightAt struct {
	at    time.Time
	count int
}

// countFlights is how many issues the record shows in flight from each moment one of them began
// a stretch in flight or ended one, in time order, from each issue's stretches in flight
// (recordedFlight): what the slowdown factor reads the record's number in flight at a segment's
// recorded start from, counted by the one definition the run counts its own by (flight).
func countFlights(flights map[string][]window.Span) []flightAt {
	type step struct {
		at    time.Time
		delta int
	}
	var steps []step
	for _, spans := range flights {
		for _, flight := range spans {
			steps = append(steps, step{at: flight.From, delta: 1}, step{at: flight.To, delta: -1})
		}
	}
	slices.SortFunc(steps, func(a, b step) int { return a.at.Compare(b.at) })
	var counts []flightAt
	count := 0
	for _, each := range steps {
		count += each.delta
		if last := len(counts) - 1; last >= 0 && counts[last].at.Equal(each.at) {
			counts[last].count = count
			continue
		}
		counts = append(counts, flightAt{at: each.at, count: count})
	}
	return counts
}

// recordedInFlight is how many issues the record shows in flight at at.
func (r *run) recordedInFlight(at time.Time) int {
	place := sort.Search(len(r.inFlight), func(i int) bool { return r.inFlight[i].at.After(at) })
	if place == 0 {
		return 0
	}
	return r.inFlight[place-1].count
}

// drawWork gives each issue the record never started the work the run's scenario says (R2,
// assumption 8): under the scenario none it keeps no work and never starts; under drawn it
// takes the recorded work of a started issue of the window, drawn by the run's seed; and under
// drawn-done the work of one the record shows finishing. An issue the record never brought to
// the line takes no work under any scenario: the run has nothing to start it at.
func (r *run) drawWork() {
	if r.scenario == ScenarioNone {
		return
	}
	var donors []string
	for _, key := range r.keys {
		iss := r.issues[key]
		if len(iss.stages) == 0 {
			continue
		}
		if r.scenario == ScenarioDrawnDone && recordedDone(iss.in).IsZero() {
			continue
		}
		donors = append(donors, key)
	}
	r.donors = len(donors)
	if r.donors == 0 {
		return
	}
	draw := r.draws.of(DrawScenario)
	for _, key := range r.keys {
		iss := r.issues[key]
		if len(iss.stages) > 0 || iss.recArrival.IsZero() {
			continue
		}
		donor := r.issues[donors[draw.IntN(len(donors))]]
		iss.stages = drawnWork(donor, iss.recArrival)
		iss.dueAt = iss.stages[0].arrive
		iss.left = iss.stages[0].pieces[0].length
		r.drawn++
	}
}

// drawnWork is the work the donor's first stage ran, as the work of an issue that reaches the
// line at arrive: the donor's pieces at their own lengths and offsets, and none of the facts of
// the donor's own work, which belong to the donor and not to the issue that draws its lengths.
func drawnWork(donor *issueRun, arrive time.Time) []*stage {
	from := donor.stages[0]
	drawn := &stage{
		arrive: arrive, recBase: from.recBase, pieces: slices.Clone(from.pieces),
		terminal: from.terminal, exit: from.exit, worked: from.worked,
	}
	for at := range drawn.pieces {
		drawn.pieces[at].back, drawn.pieces[at].backFrom = "", ""
	}
	return []*stage{drawn}
}

// distributions is each distribution the run drew a length or an outcome from
// (Report.Distributions): the work of the window's own issues, which the scenario draws the
// work of an issue the record never started from, and each kind of value the run took from
// the models of R5 or from the window's own conflict loops (run.drawnFrom).
func (r *run) distributions() []Distribution {
	out := r.drawnFrom()
	if r.drawn == 0 {
		return out
	}
	of := "started"
	if r.scenario == ScenarioDrawnDone {
		of = "finished"
	}
	return append(out, Distribution{
		Name:  "the work of an issue the record never started",
		From:  fmt.Sprintf("the recorded work of the %d issues of the window the record shows %s", r.donors, of),
		Draws: r.drawn,
	})
}

// record puts where each issue of the run stands at the run's moment into its course, which the
// measures of R4 read (Timeline): the stretch it stood in since the moment before, the wait
// standing over it, and, for a holder and for an issue that waits for a slot, its place in the
// line. An issue the run has not started, and one it has taken out of the workflow, stands in
// no stand at all, but for the slot a down span or a pause holds past the exit of its issue
// (recordStand).
func (r *run) record() {
	// An issue stands anywhere new only while it is active, and one whose course holds where
	// it stands has nothing to add to it (runreads.go): with no reading taken back since the
	// last record, every active issue's course holds, and none can settle that did not.
	if r.recordsRead {
		return
	}
	for iss := range r.activeIssues() {
		if !iss.recorded {
			iss.recorded = true
			r.recordStand(iss)
		}
		r.settle(iss)
	}
	r.recordsRead = true
}

// recordStand puts where iss stands at the run's moment into its course. A worker of it is in
// a turn while the piece it runs stands inside one of its turns (readTurn), as the record reads
// a turn from the turns it holds and not from the segment around them.
func (r *run) recordStand(iss *issueRun) {
	if !iss.flight.flying && len(iss.course.States) == 0 {
		return
	}
	kind := ""
	var since time.Time
	if iss.flight.flying || r.due(iss) {
		kind, since = r.heldOf(iss)
	}
	r.recordWait(iss, kind, since)
	if !iss.flight.flying {
		// An issue out of flight holds a slot only where a down span of the daemon or a pause
		// of its project holds the pass that gives back the slot of an issue that has left
		// (run.leaveIfOver): the slot-hours count it until that pass, as a record's slot counts
		// from its take to its release.
		stand := Stand{Holds: iss.slot}
		if stand.Holds {
			stand.Place = r.placeOf(iss, stand)
		}
		iss.course.add(r.now, stand)
		return
	}
	inTurn := iss.running && iss.turn
	stand := Stand{
		InFlight:   true,
		InTurn:     inTurn,
		Waiting:    !inTurn,
		Holds:      iss.slot,
		Blocked:    kind != "",
		PastReview: pastReview(iss.standsAt()),
		// The run models no idle release, so an issue in flight has a pod from its first
		// start to its done (assumption 11), and the measures give the pod-hours of the
		// issues that wait for a slot apart.
		Pod: true,
	}
	if stand.Holds || waitsForSlot(stand) {
		stand.Place = r.placeOf(iss, stand)
	}
	iss.course.add(r.now, stand)
}

// readTurn reads whether a worker of the issue is in a turn where its running piece stands,
// from the piece's own turns, and puts the next start or end of one of them before the loop
// (passTurn), so that the course takes each at the moment the run's work reaches it. A piece
// the slowdown factor stretched or shrank keeps each turn at the same share of its length
// (assumption 29); a turn that ends with the piece ends at the piece's own end.
func (r *run) readTurn(iss *issueRun) {
	current := iss.current().pieces[iss.piece]
	at, whole := iss.ran+r.now.Sub(iss.since), iss.ran+iss.left
	scaled := func(offset time.Duration) time.Duration {
		if whole == current.length || current.length <= 0 {
			return offset
		}
		return time.Duration(math.Round(float64(offset) * float64(whole) / float64(current.length)))
	}
	turns := current.turns
	place := sort.Search(len(turns), func(i int) bool { return scaled(turns[i].end()) > at })
	iss.turn = false
	if place == len(turns) {
		return
	}
	next := scaled(time.Duration(turns[place].At))
	if next <= at {
		iss.turn, next = true, scaled(turns[place].end())
	}
	if next < whole {
		r.schedule(event{at: r.now.Add(next - at), kind: passTurn, issue: iss.key, gen: iss.gen})
	}
}

// turnMoved puts the start or the end of a turn of the piece the issue runs into its course at
// the run's moment, and reads the next one (readTurn). No other issue's course moves with it.
func (r *run) turnMoved(iss *issueRun) {
	was := iss.turn
	r.readTurn(iss)
	if iss.turn != was {
		r.recordStand(iss)
	}
}

// placeOf is what the line's order reads of the issue at the run's moment, as a pass reads it
// (run.stateIn): the fields a priority rule orders the line by, and none of the chain of
// blockers, which places no issue of its own.
func (r *run) placeOf(iss *issueRun, stand Stand) placed {
	place := placedOf(r.lineFields(iss))
	place.returned = place.returned && stand.Waiting
	return place
}

// recordWait opens and closes the issue's waits on another issue as the run meets them: a wait
// of another kind than the one standing before it ends that one, with the word that ended it
// (WaitEnders). A wait on a hold or on a person is no wait on another issue and is counted in
// none.
func (r *run) recordWait(iss *issueRun, kind string, since time.Time) {
	if iss.waitKind == kind {
		return
	}
	if at := len(iss.course.Waits) - 1; at >= 0 && iss.course.Waits[at].End.IsZero() {
		iss.course.Waits[at].End = r.now
		iss.course.Waits[at].EndedBy = r.endedBy(iss, iss.waitKind)
	}
	iss.waitKind = kind
	if !waitOnAnIssue(kind) {
		return
	}
	start := since
	if start.IsZero() || start.After(r.now) {
		start = r.now
	}
	iss.course.Waits = append(iss.course.Waits, Waited{Start: start})
}

// waitOnAnIssue says whether a wait of kind is a wait on another issue, which R4 counts: a
// blocked_by link, an open child, and the design gate of the issue's tree, which its root's
// design holds.
func waitOnAnIssue(kind string) bool {
	return kind == WaitLink || kind == WaitChildren || kind == WaitGate
}

// endedBy is the word that ended the wait of kind standing over the issue at the run's moment:
// the blocker finishing or the link coming off for a link wait, the last child closing or the
// parent link coming off for a children wait, and the gate closing for a gate wait.
func (r *run) endedBy(iss *issueRun, kind string) string {
	switch kind {
	case WaitGate:
		return EndedByGateClosed
	case WaitLink:
		if slices.ContainsFunc(iss.in.BlockedBy, func(l window.BlockLink) bool { return standing(l.From, l.To, r.now) }) {
			return EndedByBlockerDone
		}
		return EndedByLinkRemoved
	case WaitChildren:
		if slices.ContainsFunc(r.children[iss.key], func(l childLink) bool { return standing(l.from, l.to, r.now) }) {
			return EndedByChildrenClosed
		}
		return EndedByLinkRemoved
	}
	return ""
}

// recordStart puts the issue's wait in the admission line before the start the run is making
// into its course: the time from the moment its work came back to the line, which is the later
// of the end of the work it last ran and the arrival of the work it stands at, to the start. A
// start of an issue the record had started before the window's start is no first start
// (issueRun.entered).
func (r *run) recordStart(iss *issueRun) {
	from := maxTime(iss.ended, iss.arrived())
	if from.IsZero() || from.After(r.now) {
		from = r.now
	}
	iss.course.LineWaits = append(iss.course.LineWaits, LineWaited{
		At: r.now, Waited: r.now.Sub(from), First: len(iss.course.LineWaits) == 0 && !iss.entered,
	})
}

// recordReturn puts the wait of an issue whose work went on while it held no slot into its
// course: the time from the moment the slot it gave back for a wait was taken away to the
// moment it took one again. It is a wait before a return and never before a first start: the
// issue was at work through the whole of it.
func (r *run) recordReturn(iss *issueRun) {
	from := iss.givenAt
	if from.IsZero() {
		from = r.now
	}
	iss.course.LineWaits = append(iss.course.LineWaits, LineWaited{
		At: r.now, Waited: r.now.Sub(from), First: len(iss.course.LineWaits) == 0 && !iss.entered,
	})
}

// openRound opens the round of a send-back loop the piece the issue has just ended was sent
// back by, where the record shows one: the round runs until the issue comes back into the phase
// the move left (closeRounds).
func (r *run) openRound(iss *issueRun, ended piece) {
	if ended.back == "" {
		return
	}
	if iss.open == nil {
		iss.open = map[phase.Phase]int{}
	}
	if at, standing := iss.open[ended.backFrom]; standing {
		iss.course.Loops[at].End = r.now
	}
	iss.open[ended.backFrom] = len(iss.course.Loops)
	iss.course.Loops = append(iss.course.Loops, Round{Cause: ended.back, Start: r.now})
}

// dropRound takes back the round of the phase in the run opened in this instant, which a
// decision that answered the read at the end of that work clean has dropped
// (dropConflictLoop): the piece's end opens the round of the send-back the record shows before
// the read of its last moment is decided, and the run runs no round of a loop it dropped. A
// round opened earlier stands, since the work of it has run.
func (r *run) dropRound(iss *issueRun, in phase.Phase) {
	at, standing := iss.open[in]
	if !standing || at != len(iss.course.Loops)-1 || !iss.course.Loops[at].Start.Equal(r.now) {
		return
	}
	iss.course.Loops = iss.course.Loops[:at]
	delete(iss.open, in)
}

// closeRounds ends each round of a send-back loop the issue's work has come back from: the
// round of the phase the piece it starts is of.
func (r *run) closeRounds(iss *issueRun, starting phase.Phase) {
	at, standing := iss.open[starting]
	if !standing {
		return
	}
	iss.course.Loops[at].End = r.now
	delete(iss.open, starting)
}

// timeline is the run's own work as the measures read it (Timeline): each issue's course, each
// repository's merge queue, and the line's order under the run's own priority rule.
func (r *run) timeline() Timeline {
	tl := Timeline{
		Source: "run",
		From:   r.w.From, To: r.w.To, End: r.end,
		Issues: make(map[string]*Course, len(r.keys)),
		Queues: make(map[string]*QueueCourse, len(r.queues)),
		Order:  r.priority,
	}
	for _, key := range r.keys {
		iss := r.issues[key]
		course := &iss.course
		course.Todo = arrivalOf(iss.in)
		course.Done, course.InLine = iss.done, stoodInLine(r.w, iss.in)
		if len(iss.stages) == 0 {
			// An issue the run runs no work of is done where the record shows it done: no
			// rule moves it, and the scorecard gives such issues apart (DoneWithoutWork).
			course.Done = recordedDone(iss.in)
		} else if r.lengths == nil && iss.out && iss.current() == nil {
			// A Dispatch-only close after the last worked stage parked is external: the
			// run moves that stage's leave, not a later close with no work behind it.
			last := iss.stages[len(iss.stages)-1]
			if last.terminal == parked {
				if close := recordedDone(iss.in); close.After(last.exit) {
					course.Done = maxTime(close, iss.exited)
				}
			}
		}
		for _, slot := range iss.slots {
			course.Slots = append(course.Slots, slot.Taken)
		}
		course.Priority = urgentPriority(iss.in, course.Todo, firstOf(course.Slots, r.end))
		if len(iss.in.Timeline.Segments) == 0 {
			tl.NeverStarted++
		}
		tl.Issues[key] = course
	}
	for _, name := range r.repos {
		tl.Queues[name] = &QueueCourse{Stays: r.queues[name].stays, Rebuilt: r.rebuiltGroups(name)}
	}
	return tl
}

// rebuiltGroups is the start of each group the run's merge rule built again for the
// repository: the rule's own groups where it keeps them, and the groups the record shows
// otherwise, which is what the rule that keeps the record's merges ran. The measures count each
// in the span its build started in, as they count the record's.
func (r *run) rebuiltGroups(repo string) []time.Time {
	if built, keeps := r.merge.(GroupsBuilt); keeps {
		return built.RebuiltGroups(repo)
	}
	return rebuiltGroups(r.w.Repositories[repo])
}
