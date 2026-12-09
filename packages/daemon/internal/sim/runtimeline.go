package sim

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// This file is the run's own side of the measures of the spec's R4: what it records of its work
// as it runs (run.record), the pod each issue has while it runs (assumption 11), the scenario it
// gives the work of an issue the record never started (R2), and the slowdown factor a work
// segment's length takes (R3).

// idleRelease is the idle period of an issue's pod: how long the pod stands with no worker of the
// issue in a turn before the daemon releases it, and how long a run keeps it (assumption 11). It
// is the default of the configuration's `runtime.kubernetes.idle_release.idle_minutes`, ten, at
// every recorded release (config's defaultIdleRelease at legion-v19.57.3, legion-v20.42.5 and
// legion-v22.14.1), since no window records the period its deployment set.
const idleRelease = 10 * time.Minute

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
		Number(opts.Slowdown))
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
	if r.slowdown != 1 && !r.requireFlightHistory(at, at.Add(time.Nanosecond), true) {
		return 0
	}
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
		if slices.ContainsFunc(iss.in.Timeline.Workflow, func(span window.WorkflowSpan) bool {
			return span.State == window.WorkflowUnknown
		}) {
			if r.incomplete == nil {
				r.incomplete = &window.UnreadableInput{Kind: "workflow-start", Subject: key,
					Reason: "unestablished-history", Detail: "the scenario needs the missing workflow-run start history"}
			}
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
		drawn.pieces[at].back, drawn.pieces[at].backFrom, drawn.pieces[at].backTo = "", "", ""
		drawn.pieces[at].backMove, drawn.pieces[at].backConflict = nil, false
		drawn.pieces[at].backAt = time.Time{}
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
// a turn from the turns it holds and not from the segment around them. It has its pod while a
// worker of it is in a turn and for the idle period after its last turn ended (idleFrom), as the
// daemon releases a pod that idle period has passed over; the run models none of the daemon's
// other holds of an idle pod (assumption 11): a delivery waiting, a pause's hold, a bundle that
// failed to save or to restore and a session's background work among them.
func (r *run) recordStand(iss *issueRun) {
	r.waitsDirty.add(iss.place)
	if !iss.flight.flying && len(iss.course.States) == 0 {
		return
	}
	inTurn := iss.flight.flying && iss.running && iss.turn
	r.idleFrom(iss, inTurn)
	kind := ""
	if iss.flight.flying || r.due(iss) {
		kind, _ = r.heldOf(iss)
	}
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
	stand := Stand{
		InFlight:   true,
		InTurn:     inTurn,
		Waiting:    !inTurn,
		Holds:      iss.slot,
		Blocked:    kind != "" || r.startDeferred(iss),
		PastReview: pastReview(iss.standsAt()),
		Pod:        inTurn || r.now.Before(iss.podUntil),
	}
	stand.Demand = r.slotDemand(iss)
	if stand.Holds || waitsForSlot(stand) {
		stand.Place = r.placeOf(iss, stand)
	}
	iss.course.add(r.now, stand)
}

// startDeferred reads the applicable pending start, not the absence of a turn.
// Running work can return for a slot without starting anything (worksWithoutSlot).
// Exhausted work has no next start whose recorded offset could defer it.
func (r *run) startDeferred(iss *issueRun) bool {
	stage := iss.current()
	return !iss.running && stage != nil && iss.piece < len(stage.pieces) && !r.due(iss)
}

// idleFrom starts the idle period of the issue's pod at the run's moment where the last stand of
// its course had a worker of it in a turn and inTurn, the one it stands in now, has none: the
// turn has just ended, and the pod goes at the end of the period (podIdle) unless another turn
// starts first, which moves that end on.
func (r *run) idleFrom(iss *issueRun, inTurn bool) {
	if last := len(iss.course.States) - 1; last >= 0 && iss.course.States[last].InTurn && !inTurn {
		iss.podUntil = r.now.Add(idleRelease)
		r.schedule(event{at: iss.podUntil, kind: passPod, issue: iss.key})
	}
}

// podIdle takes the issue's pod away at the end of its idle period: the last stand of its course
// stands on from the run's moment with no pod. An end a later turn has moved on takes nothing, and
// neither does one a turn standing now has not reached. Nothing else of the stand changes, so the
// pod-hours of the issues that wait for a slot are the one measure the moment moves.
func (r *run) podIdle(iss *issueRun) {
	last := len(iss.course.States) - 1
	if last < 0 || r.now.Before(iss.podUntil) {
		return
	}
	if stand := iss.course.States[last].Stand; stand.Pod && !stand.InTurn {
		stand.Pod = false
		iss.course.add(r.now, stand)
	}
}

// enterIdle gives an issue the run enters in flight at the window's start what is left there of
// the idle period after the last turn the record shows of it ending by then, so that an issue that
// stood idle at the start keeps its pod no longer than the record's own turns allow. A turn begun
// before then whose end the record cannot show may have ended by then or run on: the run refuses.
// That holds for an issue with no pod at the start too, since the run reads no recorded pod: its
// pod is a turn or this idle period (recordStand's Pod), so whether it has one depends on that end.
func (r *run) enterIdle(iss *issueRun) {
	var ended time.Time
	for at, turn := range iss.in.Timeline.Turns {
		if turn.EndUnknown && turn.Start.Before(r.now) {
			if r.incomplete == nil {
				input := unknownTurnInput(iss.key, &iss.in.Timeline.Turns[at], "the idle period of its pod at the window's start")
				r.incomplete = &input
			}
			return
		}
		if !turn.End.IsZero() && !turn.End.After(r.now) && turn.End.After(ended) {
			ended = turn.End
		}
	}
	if until := ended.Add(idleRelease); !ended.IsZero() && until.After(r.now) {
		iss.podUntil = until
		r.schedule(event{at: until, kind: passPod, issue: iss.key})
	}
}

// pace is how the run's work takes a stretch of the record: recorded is the stretch's own length
// and runs how long the run's work takes over it, the zero value a stretch the run takes at the
// record's own pace. A piece the slowdown factor of R3 stretches or shrinks keeps each turn
// (assumption 29) and each fact the record shows inside it at the same share of its length, so
// they stay inside it.
type pace struct{ recorded, runs time.Duration }

// of is the time the run's work takes over offset, a stretch of the record inside the paced one.
func (p pace) of(offset time.Duration) time.Duration {
	if p.recorded == p.runs || p.recorded <= 0 {
		return offset
	}
	return time.Duration(math.Round(float64(offset) * float64(p.runs) / float64(p.recorded)))
}

// covered is the stretch of the record the run's work has covered in ran of its own time.
func (p pace) covered(ran time.Duration) time.Duration {
	if p.recorded == p.runs || p.runs <= 0 {
		return ran
	}
	return time.Duration(math.Round(float64(ran) * float64(p.recorded) / float64(p.runs)))
}

// readTurn reads whether a worker of the issue is in a turn where its running piece stands,
// from the piece's own turns, and puts the next start or end of one of them before the loop
// (passTurn), so that the course takes each at the moment the run's work reaches it. A piece
// the slowdown factor stretched or shrank keeps each turn at the same share of its length
// (pace, assumption 29); a turn that ends with the piece ends at the piece's own end.
// A piece a turn whose end the record cannot show may reach (piece.unknownTurn) has no turns the
// record shows: the run refuses, as it refuses a flight it cannot read (requireFlightHistory).
func (r *run) readTurn(iss *issueRun) {
	current := iss.current().pieces[iss.piece]
	if turn := current.unknownTurn; turn != nil {
		iss.turn = false
		if r.incomplete == nil {
			input := unknownTurnInput(iss.key, turn, fmt.Sprintf("its %s work from %s", current.phase,
				current.recStart.Format(time.RFC3339Nano)))
			r.incomplete = &input
		}
		return
	}
	at, whole := iss.ran+r.now.Sub(iss.since), iss.ran+iss.left
	scaled := pace{recorded: current.length, runs: whole}.of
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
// (run.stateIn), but for where its work came back to the line, which the run reads by the rule
// its record is read by (placed.cameBack, recordPlace): the end of the last work it ran, and,
// where it holds no slot, the moment its slot was taken back for a wait. None of the chain of
// blockers places an issue of its own.
func (r *run) placeOf(iss *issueRun, stand Stand) placed {
	place := placedOf(r.lineFields(iss))
	var givenForWait time.Time
	if iss.forWait {
		givenForWait = iss.givenAt
	}
	place.cameBack(stand, iss.ended, givenForWait)
	return place
}

// waitVisit identifies the phase visit a children wait began in. Pausing and resuming the
// same piece is no advancement; an unrun held start keeps its piece's phase as its identity.
type waitVisit struct {
	stage, piece int
	phase        phase.Phase
	entry        *window.Entry
}

// waitCourse is one kind's place in the issue's measured waits and the visit and tree it
// began in. The open flag keeps index zero usable without a sentinel or an allocation.
type waitCourse struct {
	open        bool
	index       int
	visit       waitVisit
	tree        string
	inFlight    bool
	endedAtGate bool
}

func (w *waitCourse) begin(iss *issueRun, at time.Time, visit waitVisit, tree string) {
	w.open, w.index, w.visit, w.tree, w.inFlight = true, len(iss.course.Waits), visit, tree, iss.flight.flying
	iss.course.Waits = append(iss.course.Waits, Waited{Start: at})
}

func (w *waitCourse) end(iss *issueRun, at time.Time, cause string) {
	wait := &iss.course.Waits[w.index]
	wait.End, wait.EndedBy = at, cause
	w.open, w.endedAtGate = false, cause == EndedByGateClosed
}

// recordWaits reads only courses changed at this instant, once all its events have settled.
// In particular a gate event cannot beat a child completion merely by preceding its event.
func (r *run) recordWaits() {
	for iss := range r.each(r.waitsDirty) {
		r.recordWait(iss)
		r.waitsDirty.drop(iss.place)
	}
}

// recordWait measures links and children independently of waitingOn's admission judgement.
// Holds, gates and asks are not waits on another issue (recordWaits). A newly eligible course
// starts now, including at the window's start for a wait already standing there. The links are
// read as waitingOn reads them (issueRun.factsAt), so a link a child the run filed early was
// created with stands from that filing, while its removal and its blocker's close keep their
// own moments.
func (r *run) recordWait(iss *issueRun) {
	openLinks, removed := false, false
	facts := iss.factsAt(r.now)
	for _, key := range iss.linkBlockers {
		if !slices.ContainsFunc(iss.in.BlockedBy, func(link window.BlockLink) bool {
			return link.Blocker == key && standing(link.From, link.To, facts)
		}) {
			removed = true
		}
	}
	iss.linkBlockers = iss.linkBlockers[:0]
	for _, link := range iss.in.BlockedBy {
		if standing(link.From, link.To, facts) && !r.blockerDone(link.Blocker) {
			openLinks = true
			iss.linkBlockers = append(iss.linkBlockers, link.Blocker)
		}
	}
	visit := r.waitVisit(iss)
	if iss.linkWait.open {
		// raw.linkWaits: leaving flight wins a tie; otherwise a removed link among
		// the previously unfinished blockers wins over blocker completion.
		switch {
		case !iss.flight.flying:
			iss.linkWait.end(iss, r.now, EndedByLeftWorkflow)
		case !openLinks:
			cause := EndedByBlockerDone
			if removed {
				cause = EndedByLinkRemoved
			}
			iss.linkWait.end(iss, r.now, cause)
		}
	}
	if !iss.linkWait.open && openLinks && iss.flight.flying && raw.MeasuredPhase(raw.Phase(visit.phase)) {
		iss.linkWait.begin(iss, r.now, visit, "")
	}
	if len(r.children[iss.key]) == 0 && !iss.childrenWait.open {
		return
	}

	tree := r.treeOf(iss)
	_, openChildren := r.openChildSince(iss, time.Time{})
	if iss.childrenWait.open {
		wait := &iss.childrenWait
		// raw.childrenWaitEnds' stable tie order is child closure or reparenting, then the
		// visit's exit, then a gate close within the same visit (except in awaiting_children),
		// then the stop of the tree the wait began in.
		switch {
		case !openChildren:
			wait.end(iss, r.now, EndedByChildrenClosed)
		case wait.visit.stage != visit.stage || wait.inFlight && !iss.flight.flying ||
			wait.visit.stage < 0 && leftByRecord(iss.in, r.now):
			wait.end(iss, r.now, EndedByLeftWorkflow)
		case wait.visit != visit:
			wait.end(iss, r.now, EndedByMovedOn)
		case wait.visit.phase != phase.AwaitingChildren && r.waitGateClosed(wait) && !r.stoppedForChildren(iss):
			wait.end(iss, r.now, EndedByGateClosed)
		case r.treeStopped(wait.tree):
			wait.end(iss, r.now, EndedByLeftWorkflow)
		}
	}
	if !iss.childrenWait.open && openChildren && !r.treeStopped(tree) && r.childrenWaiting(iss, tree) {
		// A gate-ended course in the same visit reopens under an open gate or when the
		// parent stops for children. That stop is independent of the gate under main's
		// StartedParents judgement. A stopped tree opens no course, as the record opens
		// none while its tree is not live.
		wait := &iss.childrenWait
		if wait.visit != visit || !wait.endedAtGate {
			wait.begin(iss, r.now, visit, tree)
		} else if gateOpen, _ := r.gateOf(tree); gateOpen || r.stoppedForChildren(iss) {
			wait.begin(iss, r.now, visit, tree)
		}
	}
}

// blockerDone follows raw.linkWaits, which reads the blocker's Dispatch status at each moment: a
// missing or parked blocker is not done. Work the run drives completes at its own close and no
// earlier, whatever Dispatch shows while a stage of it stands. Once the run has taken it out of
// the workflow with no stage left, a Dispatch status recorded after its last stage's recorded
// exit stands at its own moment, as childOpen reads a child's: a later close ends a park, and a
// reopening holds the link again until the next close. Before any such status, the run's own
// close decides. Drawn work and work whose outcomes come from the models read no such status. A
// blocker the run runs no work of keeps Dispatch's status.
func (r *run) blockerDone(key string) bool {
	blocker := r.issues[key]
	if blocker == nil {
		return false
	}
	if last := len(blocker.stages) - 1; last >= 0 {
		if !blocker.out || blocker.inStage(r.now) {
			return false
		}
		if blocker.current() == nil && r.lengths == nil && len(blocker.in.Timeline.Segments) > 0 {
			status := inForce(blocker.in.Status, r.now, func(s window.StatusAt) (time.Time, window.StatusAt) { return s.At, s })
			if status.At.After(blocker.stages[last].exit) {
				return status.Status == "done"
			}
		}
		return !blocker.done.IsZero() && !blocker.done.After(r.now)
	}
	return inForce(blocker.in.Status, r.now, func(s window.StatusAt) (time.Time, string) {
		return s.At, s.Status
	}) == "done"
}

// waitVisit identifies a wait course's phase visit, not the daemon's physical phase.
// A held start whose piece has run no work keeps that piece's phase through a hold release
// (Engine.retryPhase), so entering awaiting_children with the same held start does not split
// the course.
func (r *run) waitVisit(iss *issueRun) waitVisit {
	return r.visitOf(iss, iss.ran > 0)
}

// visitOf reads a phase visit, with stopped allowing a non-running started parent to read
// as awaiting_children. stoppedForChildren passes true even before the next piece has run
// any work; waitVisit preserves that piece's phase to keep a held start's identity.
func (r *run) visitOf(iss *issueRun, stopped bool) waitVisit {
	visit := waitVisit{stage: iss.stage, piece: iss.piece, phase: iss.standsAt()}
	if stage := iss.current(); stage != nil {
		visit.piece = min(visit.piece, len(stage.pieces)-1)
		if iss.standsAtAdmitted() {
			visit.piece, visit.phase = -1, phase.Admitted
		} else if r.holdsStarted && !iss.running && stopped {
			visit.phase = phase.AwaitingChildren
		}
	}
	if !iss.inStage(r.now) && !r.unworkedAdmission(iss).IsZero() {
		visit.stage, visit.piece, visit.phase, visit.entry = -1, -1, phase.Admitted, iss.entryAt(r.now)
	}
	return visit
}

// stoppedForChildren reads the daemon's physical stop, not a wait course's visit identity.
// A children hold can stop a started parent before its next piece has run any work.
func (r *run) stoppedForChildren(iss *issueRun) bool {
	kind, _ := r.heldOf(iss)
	return kind == WaitChildren && r.visitOf(iss, true).phase == phase.AwaitingChildren
}

// childrenWaiting reuses the chosen rule's eligibility, not the first hold admission meets.
// An admitted issue needs no worker start or even a work segment to wait for its children.
func (r *run) childrenWaiting(iss *issueRun, tree string) bool {
	if _, held := r.startedHold(iss, tree); held {
		return true
	}
	if _, held := r.retroHold(iss); held {
		return true
	}
	arrived := iss.arrived()
	admitted := iss.inStage(r.now) && iss.standsAtAdmitted()
	if !iss.inStage(r.now) {
		arrived = r.unworkedAdmission(iss)
		admitted = !arrived.IsZero()
	}
	if !admitted {
		return false
	}
	if open, since := r.gateOf(tree); open {
		_, held := r.firstPhaseHold(iss, tree, since, arrived)
		return held
	}
	return false
}

// unworkedAdmission is the admission currently standing in a generation the run runs no work
// of. Dispatch data alone is no arrival: the issue must have reached this project's line and
// still stand at admitted, before any phase advancement or exit.
func (r *run) unworkedAdmission(iss *issueRun) time.Time {
	if !stoodInLine(r.w, iss.in) || leftByRecord(iss.in, r.now) {
		return time.Time{}
	}
	arrived := arrivalOf(iss.in)
	if entry := iss.entryAt(r.now); entry != nil {
		if !iss.unworked(entry) {
			return time.Time{}
		}
		arrived = entry.At
	} else if len(iss.stages) > 0 {
		return time.Time{}
	}
	if arrived.IsZero() || arrived.After(r.now) {
		return time.Time{}
	}
	for _, move := range iss.in.Timeline.Moves {
		if !move.At.Before(arrived) && !move.At.After(r.now) && move.To != string(phase.Admitted) {
			return time.Time{}
		}
	}
	return arrived
}

// waitGateClosed says whether the design gate of the tree the children wait began in stands
// closed at the run's moment, as admission reads that gate (gateOf): closed by a daemon line, by
// a person's verdict, or by its root's architect registering its row closed again.
func (r *run) waitGateClosed(wait *waitCourse) bool {
	open, _ := r.gateOf(wait.tree)
	return !open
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

// doneOf is the close the run's course counts. An issue with no work keeps its recorded close,
// and so does an issue whose last worked stage has exited where the record shows a later,
// independent close (recordedCloseAfter): a Dispatch-only close after a park or a close after a
// reopening. The daemon's move to done, its matching leave and a late Dispatch write of done
// are one completion and move with the simulated work. An independent close falls no earlier
// than the run's own exit. Link waits read Dispatch's status after that exit at each moment
// instead (blockerDone). Drawn work and work whose outcomes come from the models read no such
// close: it is an outcome of the window.
func (r *run) doneOf(iss *issueRun) time.Time {
	if len(iss.stages) == 0 {
		return recordedDone(iss.in)
	}
	if r.lengths == nil && len(iss.in.Timeline.Segments) > 0 && iss.out && iss.current() == nil {
		last := iss.stages[len(iss.stages)-1]
		if last.terminal != unfinished {
			if close := recordedCloseAfter(iss.in, last); !close.IsZero() {
				return maxTime(close, iss.exited)
			}
		}
	}
	return iss.done
}

// recordedCloseAfter is the final recorded close if it is independent of last's completion.
// A completed stage's move to done and matching leave can differ in time without a reopening.
// They still belong to the same completion. A different workflow entry or a Dispatch reopening
// between that exit and the final daemon close proves a separate close. A Dispatch re-close
// after the daemon's final close, or any close after a park, also keeps its recorded time.
func recordedCloseAfter(in *window.Issue, last *stage) time.Time {
	close, daemon := recordedCloses(in)
	if !close.After(last.exit) {
		return time.Time{}
	}
	if last.terminal != completed || close.After(daemon) || entryAt(in, daemon) != last.entry {
		return close
	}
	for _, status := range in.Status {
		if status.At.After(daemon) {
			break
		}
		if status.At.After(last.exit) && status.Status != "done" {
			return close
		}
	}
	return time.Time{}
}

// timeline is the run's own work as the measures read it (Timeline): each issue's course, each
// repository's merge queue, and the line's order under the run's own priority rule. An issue
// reached the line where the run first brought it there (issueRun.firstArrival), and the wait of
// urgent work reads its priority from then to its first slot, a child the run brought into being
// before the record created it at the priority it was created with until that creation
// (issueRun.factsAt). The run models each issue's pod from its start (recordStand), so it knows
// every pod over its whole span.
func (r *run) timeline() Timeline {
	tl := Timeline{
		Source: "run",
		From:   r.w.From, To: r.w.To, End: r.end, PodsFrom: r.w.From,
		Issues: make(map[string]*Course, len(r.keys)),
		Queues: make(map[string]*QueueCourse, len(r.queues)),
		Order:  r.priority,
	}
	tl.Incomplete = workflowProjections(r.w, r.w.From, r.w.To)
	if r.lengths == nil {
		var unknownTurns []ProjectionGap
		tl.ObservedActivity, unknownTurns = observedActivity(r.w, r.w.From, r.w.To)
		tl.Incomplete = append(tl.Incomplete, unknownTurns...)
	}
	for _, key := range r.keys {
		iss := r.issues[key]
		course := &iss.course
		course.Todo = iss.firstArrival()
		course.Done, course.InLine = r.doneOf(iss), stoodInLine(r.w, iss.in)
		for _, slot := range iss.slots {
			course.Slots = append(course.Slots, slot.Taken)
		}
		course.Priority = urgentPriority(iss.in, iss.factsAt(course.Todo), firstOf(course.Slots, r.end))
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
