package sim

import (
	"iter"
	"math/bits"
	"slices"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// This file keeps a run's loop from reading every issue of the window afresh at each of its
// passes: a window of four days makes a hundred thousand passes over thousands of issues. At
// each of them a pass, the record of R4 and the ends a rule held walk only the issues that can
// act (run.active), and each issue the run runs work of keeps the run's last reading of what
// holds it (run.waitingOn) and of it as a rule reads it (run.stateOf), and whether its course
// holds where it stands, until a fact that reading rests on changes: the run's own work on an
// issue it read (run.touch), or a moment of the window or of the run's work at which a
// reading of that issue turns (run.cross). A reading a change took back is read again, so
// every reading is the one a reading taken afresh at the run's moment would give.

// issueSet is a set of issues of a run by their place in the run's order (run.keys).
type issueSet []uint64

// newIssueSet is an empty set of the issues of a run of size issues.
func newIssueSet(size int) issueSet { return make(issueSet, (size+63)/64) }

// add puts the issue at place in the set, drop takes it out, and has says whether it holds it.
func (s issueSet) add(place int)      { s[place>>6] |= 1 << (place & 63) }
func (s issueSet) drop(place int)     { s[place>>6] &^= 1 << (place & 63) }
func (s issueSet) has(place int) bool { return s[place>>6]&(1<<(place&63)) != 0 }

// readingTurn is one moment at which a reading of the issue turns.
type readingTurn struct {
	at  time.Time
	iss *issueRun
}

// wakeQueue is a heap of the moments of the run's own work at which a reading turns, the
// earliest first.
type wakeQueue []readingTurn

// push puts turn on the heap.
func (q *wakeQueue) push(turn readingTurn) {
	*q = append(*q, turn)
	h := *q
	for at := len(h) - 1; at > 0; {
		parent := (at - 1) / 2
		if !h[at].at.Before(h[parent].at) {
			break
		}
		h[at], h[parent] = h[parent], h[at]
		at = parent
	}
}

// pop takes the earliest moment off the heap, which holds one at least.
func (q *wakeQueue) pop() readingTurn {
	h := *q
	first, last := h[0], len(h)-1
	h[0] = h[last]
	h = h[:last]
	for at := 0; ; {
		child := 2*at + 1
		if child >= len(h) {
			break
		}
		if right := child + 1; right < len(h) && h[right].at.Before(h[child].at) {
			child = right
		}
		if !h[child].at.Before(h[at].at) {
			break
		}
		h[at], h[child] = h[child], h[at]
		at = child
	}
	*q = h
	return first
}

// readReaders sets up what the run's readings rest on, once the work of each issue is read:
// the order the run walks its issues in, the height of the chain of waiters below each issue
// (readHeights), the readers of each issue that keeps its readings (readsOf), every moment of
// the window at which a reading of an issue that has readers turns, in time order, the moments
// of each issue's own work at which one does, and the ends of each span in which no pass of the
// daemon runs (run.daemonDown) and of each pause (readControls). An issue keeps its readings
// where the run runs work of it, which a pass and the record read, where it waits on another
// issue, which the state of that issue reads in its chain of waiters (stateIn), and where a pull
// request of it stands in a delivery order a merge rule reads (run.ranks). Every issue the run
// runs work of starts active, with no reading taken.
func (r *run) readReaders() {
	r.order = make([]*issueRun, len(r.keys))
	for place, key := range r.keys {
		iss := r.issues[key]
		iss.place = place
		r.order[place] = iss
	}
	r.readHeights()
	r.active = newIssueSet(len(r.order))
	r.holders = newIssueSet(len(r.order))
	r.heldEnds = newIssueSet(len(r.order))
	r.holderMarked = newIssueSet(len(r.order))
	r.lineIn = newIssueSet(len(r.order))
	r.lineMarked = newIssueSet(len(r.order))
	r.waitsDirty = newIssueSet(len(r.order))
	walk := newReadsWalk(len(r.order))
	for _, reader := range r.order {
		reader.measuresWaits = len(reader.stages) > 0 ||
			len(r.children[reader.key]) > 0 && stoodInLine(r.w, reader.in)
		if !reader.measuresWaits && len(reader.in.BlockedBy) == 0 && len(reader.ranked) == 0 {
			continue
		}
		runs, records := walk.readsOf(r, reader)
		for _, iss := range runs {
			iss.runReaders = append(iss.runReaders, reader)
		}
		for _, iss := range records {
			iss.recordReaders = append(iss.recordReaders, reader)
		}
		if len(reader.stages) > 0 {
			r.active.add(reader.place)
			r.lineChanged(reader)
			r.wake(reader)
		}
		if reader.measuresWaits && len(reader.stages) == 0 {
			r.active.add(reader.place)
			r.schedule(event{at: r.now, kind: passMeasure})
		}
	}
	for _, iss := range r.order {
		if len(iss.runReaders) == 0 && len(iss.recordReaders) == 0 {
			continue
		}
		for _, at := range r.turnsOf(iss) {
			if !at.IsZero() {
				r.facts = append(r.facts, readingTurn{at: at, iss: iss})
			}
		}
		r.nativeAncestorFacts(iss, func(at time.Time) {
			r.schedule(event{at: at, kind: PassTree, issue: iss.key})
		})
		// Status changes of unworked issues and of worked children change measured waits,
		// including a completed child reopened without new work. These observations make
		// no admission pass; the next ordinary pass keeps its original timing.
		if len(iss.stages) == 0 || len(iss.in.Parents) > 0 {
			for _, status := range iss.in.Status {
				r.schedule(event{at: status.At, kind: passMeasure})
			}
		}
		// A turn of the issue's reading as a blocker (linkTurns) ends or reopens the link waits
		// on it, and is a Dispatch event of it, which the daemon's pass follows where a link of
		// the run's work stands on it (run.linkTurned).
		if len(r.blocking[iss.key]) > 0 {
			r.linkTurns(iss, func(at time.Time) {
				r.schedule(event{at: at, kind: passMeasure, issue: iss.key})
			})
		}
		if r.lengths != nil || len(iss.stages) == 0 || len(iss.in.Timeline.Segments) == 0 {
			continue
		}
		last := iss.stages[len(iss.stages)-1]
		if last.terminal == unfinished {
			continue
		}
		if close := recordedCloseAfter(iss.in, last); !close.IsZero() {
			r.schedule(event{at: close, kind: passMeasure})
		}
	}
	slices.SortFunc(r.facts, func(a, b readingTurn) int { return a.at.Compare(b.at) })
	for _, span := range r.daemonDown {
		r.controlEdges = append(r.controlEdges, span.From, span.To)
	}
	for _, pause := range r.w.Pauses {
		r.controlEdges = append(r.controlEdges, pause.From, pause.To)
	}
	slices.SortFunc(r.controlEdges, time.Time.Compare)
}

// endless is the height of a chain of waiters that comes back on itself: taller than any chain
// stateIn walks whole (raw.AncestorLevels).
const endless = raw.AncestorLevels + 1

// readHeights reads the height of each issue's chain of waiters under every blocked_by link of
// the window, whenever it stands: how many links down its longest path runs, and endless for
// a chain that comes back on itself. A waiter whose chain stateIn walks whole from where it
// stands reads the same there as at the top of a chain of its own (run.stateIn).
func (r *run) readHeights() {
	const (
		unread = iota
		reading
		read
	)
	marks := make([]int, len(r.order))
	var height func(iss *issueRun) int
	height = func(iss *issueRun) int {
		switch marks[iss.place] {
		case reading:
			return endless
		case read:
			return iss.height
		}
		marks[iss.place] = reading
		tallest := 0
		for _, link := range r.blocking[iss.key] {
			if waiter := r.issues[link.waiter]; waiter != nil {
				tallest = max(tallest, min(height(waiter)+1, endless))
			}
		}
		marks[iss.place] = read
		iss.height = tallest
		return tallest
	}
	for _, iss := range r.order {
		height(iss)
	}
}

// turnsOf is every moment of the window's record of iss that a reading of it compares the
// run's moment with: the moments its priorities, board ranks and statuses change,
// each end of its parent and blocked_by links and holds, each gate and handover fact,
// each entry and move into another tree, and each leave and linger of a generation
// the run runs no work of. Labels contribute only under the native root rule:
// only that rule reads them to decide whether a carried root still queues.
func (r *run) turnsOf(iss *issueRun) []time.Time {
	in := iss.in
	var out []time.Time
	for _, each := range in.Priority {
		out = append(out, each.At)
	}
	for _, each := range in.ResolvedPriority {
		out = append(out, each.At)
	}
	for _, each := range in.Rank {
		out = append(out, each.At)
	}
	for _, each := range in.Status {
		out = append(out, each.At)
	}
	if r.nativeRootWaits() {
		for _, each := range in.Labels {
			out = append(out, each.At)
		}
	}
	for _, link := range in.Parents {
		out = append(out, link.From, link.To)
	}
	for _, link := range in.BlockedBy {
		out = append(out, link.From, link.To)
	}
	for _, hold := range in.Holds {
		out = append(out, hold.Start, hold.End)
	}
	for _, gate := range in.Gates {
		out = append(out, gate.At)
	}
	for _, handover := range in.Timeline.Handovers {
		out = append(out, handover.At)
	}
	out = append(out, entryFacts(in)...)
	for _, span := range in.Timeline.Workflow {
		out = append(out, span.From, span.To)
	}
	out = append(out, iss.recordedExits()...)
	r.verifyingFacts(iss, func(at time.Time) { out = append(out, at) })
	r.nativeAncestorFacts(iss, func(at time.Time) { out = append(out, at) })
	return out
}

// verifyingFacts visits the moves of an unworked child that release its parent's start under
// a rule that counts a verifying child closed. Both admission and kept readings observe them.
func (r *run) verifyingFacts(iss *issueRun, take func(time.Time)) {
	if r.shaped && r.rule.verifyingChildClosed && len(iss.stages) == 0 {
		for _, move := range iss.in.Timeline.Moves {
			if move.To == string(phase.Verifying) {
				take(move.At)
			}
		}
	}
}

// linkTurns visits each moment of the record at which the issue's reading as a blocker
// (run.blockerDone) turns with no work of the run: each move of its Dispatch status into or out
// of done, of an issue the run runs no work of, and, of one it runs work of under the record's
// own outcomes, each such move after the recorded exit of its last stage, from that stage's own
// close or park. A turn the run's exit falls after comes at that exit instead, whose leave makes
// a pass of its own (run.leaveIfOver).
func (r *run) linkTurns(iss *issueRun, take func(time.Time)) {
	var exit time.Time
	done := false
	if last := len(iss.stages) - 1; last >= 0 {
		stage := iss.stages[last]
		if r.lengths != nil || len(iss.in.Timeline.Segments) == 0 || stage.terminal == unfinished {
			return
		}
		exit, done = stage.exit, stage.terminal == completed
	}
	for _, status := range iss.in.Status {
		if moved := status.Status == "done"; moved != done && status.At.After(exit) {
			done = moved
			take(status.At)
		}
	}
}

// readsWalk is the scratch readsOf walks with: a mark of each issue it has named in either list,
// of each it has walked the waiters of, and of each whose tree it has walked, by the reader it
// named them for.
type readsWalk struct {
	reader              int
	runs, records       []int
	walked, owned       []int
	runList, recordList []*issueRun
}

func newReadsWalk(size int) *readsWalk {
	return &readsWalk{runs: make([]int, size), records: make([]int, size),
		walked: make([]int, size), owned: make([]int, size)}
}

// readsOf is every issue the readings of x read, each named once: in runs, the issues whose
// work and record they read — x, the issues waiting on it down the chain stateIn walks, the
// blockers, children and tree roots of each, and, under a built-in rule, the ancestors whose
// acceptance they read with the children that can hold them before retro. Opaque callers
// read ancestors' records alone. Every link of the window is followed whenever it stands,
// so the lists hold every issue a reading at any moment reads.
func (w *readsWalk) readsOf(r *run, x *issueRun) (runs, records []*issueRun) {
	w.reader++
	w.runList, w.recordList = w.runList[:0], w.recordList[:0]
	level := []*issueRun{x}
	w.walked[x.place] = w.reader
	for depth := 0; len(level) > 0; depth++ {
		var next []*issueRun
		for _, each := range level {
			w.run(each)
			for _, link := range each.in.BlockedBy {
				w.run(r.issues[link.Blocker])
			}
			for _, link := range r.children[each.key] {
				w.run(r.issues[link.child])
			}
			w.ancestors(r, each)
			w.owners(r, each)
			if depth >= raw.AncestorLevels {
				continue
			}
			for _, link := range r.blocking[each.key] {
				waiter := r.issues[link.waiter]
				if waiter != nil && w.walked[waiter.place] != w.reader {
					w.walked[waiter.place] = w.reader
					next = append(next, waiter)
				}
			}
		}
		level = next
	}
	for _, iss := range w.recordList {
		if w.runs[iss.place] != w.reader {
			records = append(records, iss)
		}
	}
	return slices.Clone(w.runList), records
}

// run names iss among the issues whose work a reading reads.
func (w *readsWalk) run(iss *issueRun) {
	if iss != nil && w.runs[iss.place] != w.reader {
		w.runs[iss.place] = w.reader
		w.runList = append(w.runList, iss)
	}
}

// ancestors names every issue the parent links of the window ever stand above iss, as far up
// as the chain Dispatch walks (raw.AncestorLevels). Opaque callers read the record alone;
// built-in rules also read simulated acceptance and the children that can hold it.
func (w *readsWalk) ancestors(r *run, iss *issueRun) {
	level := []*issueRun{iss}
	for range raw.AncestorLevels {
		var next []*issueRun
		for _, each := range level {
			for _, link := range each.in.Parents {
				parent := r.issues[link.Parent]
				if parent == nil || w.records[parent.place] == w.reader {
					continue
				}
				w.records[parent.place] = w.reader
				w.recordList = append(w.recordList, parent)
				if r.shaped {
					w.ancestor(r, parent)
				}
				next = append(next, parent)
			}
		}
		level = next
	}
}

// ancestor names an ancestor's simulated state and, under main, the children retroHold reads
// to decide whether that ancestor is accepted. Opaque callers keep their old root dependencies.
func (w *readsWalk) ancestor(r *run, iss *issueRun) {
	w.run(iss)
	if iss == nil || !r.shaped || !r.rule.openChildHoldsAcceptance || len(iss.stages) == 0 {
		return
	}
	for _, link := range r.children[iss.key] {
		w.run(r.issues[link.child])
	}
}

// owners names among the issues whose work a reading reads each tree root the reading of iss can
// take as the tree iss stands in (run.treeOf), whose work says whether that tree has stopped
// (run.treeStopped): the root each entry of iss names and, where a stage of iss stands under no
// entry or the run runs none of its work, every issue the parent links of the window ever stand
// above it, with the roots their own entries name, as far up as the chain Dispatch walks.
func (w *readsWalk) owners(r *run, iss *issueRun) {
	if w.entryRoots(r, iss) {
		return
	}
	level := []*issueRun{iss}
	for range raw.AncestorLevels {
		var next []*issueRun
		for _, each := range level {
			for _, link := range each.in.Parents {
				parent := r.issues[link.Parent]
				if parent == nil || w.owned[parent.place] == w.reader {
					continue
				}
				w.owned[parent.place] = w.reader
				w.run(parent)
				if !w.entryRoots(r, parent) {
					next = append(next, parent)
				}
			}
		}
		level = next
	}
}

// entryRoots names among the issues whose work a reading reads the root each entry of iss names,
// and each root an entry moves into, and says whether an entry names the tree of each stage of
// its work at every moment, so that the run's tree of it never reads the parent links
// (issueRun.tree).
func (w *readsWalk) entryRoots(r *run, iss *issueRun) bool {
	for _, entry := range iss.in.Timeline.Entries {
		if entry.Tree == iss.key {
			w.run(r.issues[entry.Tree])
		} else {
			w.ancestor(r, r.issues[entry.Tree])
		}
		for _, moved := range entry.Trees {
			if moved.Tree == iss.key {
				w.run(r.issues[moved.Tree])
			} else {
				w.ancestor(r, r.issues[moved.Tree])
			}
		}
	}
	named := len(iss.stages) > 0
	for _, each := range iss.stages {
		named = named && each.entry != nil && each.entry.Tree != "" &&
			!slices.ContainsFunc(each.entry.Trees, func(moved window.TreeAt) bool { return moved.Tree == "" })
	}
	return named
}

// touch takes back every reading that read the work of iss, which the run has just changed,
// and puts the moments of that work at which a reading of it turns on the wakes. The pull
// requests of iss are read again at the next step of each queue they are of (pullsReading).
func (r *run) touch(iss *issueRun) {
	if r.watchers > 0 {
		r.wakeWatching(iss)
	}
	r.changed(iss.runReaders)
	r.wake(iss)
	for _, queue := range iss.ranked {
		queue.reading.touch(iss)
	}
}

// wake puts on the wakes each moment of the work of iss still to come that a reading of it
// compares the run's moment with: the arrival of its first stage, which says it exists, and
// the arrival of the stage it stands in and the moment its next start falls due, which say
// whether that start is due.
func (r *run) wake(iss *issueRun) {
	if len(iss.stages) > 0 {
		r.wakeAt(iss.stages[0].arrive, iss)
	}
	if stage := iss.current(); stage != nil {
		r.wakeAt(stage.arrive, iss)
	}
	r.wakeAt(iss.dueAt, iss)
}

// wakeAt puts at on the wakes where it is still to come.
func (r *run) wakeAt(at time.Time, iss *issueRun) {
	if at.After(r.now) {
		r.wakes.push(readingTurn{at: at, iss: iss})
	}
}

// cross takes back each reading that a moment up to the run's own turned: a moment of the
// record of an issue it read, and a moment of the run's own work on one.
func (r *run) cross() {
	for r.crossed < len(r.facts) && !r.facts[r.crossed].at.After(r.now) {
		iss := r.facts[r.crossed].iss
		r.changed(iss.runReaders)
		r.changed(iss.recordReaders)
		r.crossed++
	}
	for len(r.wakes) > 0 && !r.wakes[0].at.After(r.now) {
		r.changed(r.wakes.pop().iss.runReaders)
	}
}

// changed takes back the readings of each reader, which a change of an issue they read has
// left behind, and makes each reader the run runs work of active, so that the next pass and
// the next record read it again. Any reading taken back takes back the line the last pass read
// (run.linesRead) with that reader's place in it (run.lineChanged), a holder's the holders
// (run.holdersRead), and the reading of an issue a delivery order places that order's places
// (queueRun.ranksRead).
func (r *run) changed(readers []*issueRun) {
	for _, each := range readers {
		each.heldRead, each.stateRead, each.recorded = false, false, false
		each.rootQueueRead = false
		r.linesRead, r.recordsRead, r.stopsRead = false, false, false
		if each.measuresWaits {
			r.active.add(each.place)
			if len(each.stages) > 0 {
				r.lineChanged(each)
			}
		}
		if each.slot {
			r.holdersRead = false
			if !r.holderMarked.has(each.place) {
				r.holderMarked.add(each.place)
				r.holderDirty = append(r.holderDirty, each)
			}
		}
		for _, queue := range each.ranked {
			queue.ranksRead = false
			// Only a queue whose order a merge rule has read keeps the readings it takes back.
			if queue.rankOf != nil && !queue.rankMarked.has(each.place) {
				queue.rankMarked.add(each.place)
				queue.rankDirty = append(queue.rankDirty, each)
			}
		}
	}
}

// lineChanged notes that the reading of iss was taken back, so the next reading of the line
// reads again whether iss stands in it (run.readLine).
func (r *run) lineChanged(iss *issueRun) {
	if !r.lineMarked.has(iss.place) {
		r.lineMarked.add(iss.place)
		r.lineDirty = append(r.lineDirty, iss)
	}
}

// readHolders reads the holders a pass hands its rule (run.holding): each issue that holds a
// slot, in the run's order, as keptState reads it. Where no issue took or gave back a slot since
// the last reading (run.holdersMoved), every other holder's reading stands as it was read, so
// only the holders a change took the reading of back are read again, in the run's order, each
// at its own place.
func (r *run) readHolders() {
	if r.holdersMoved {
		r.holding = r.holding[:0]
		for iss := range r.each(r.holders) {
			r.requireTreeState(r.treeOf(iss))
			waiting, _ := r.heldOf(iss)
			iss.holding = len(r.holding)
			r.holding = append(r.holding, r.keptState(iss, waiting))
		}
		r.holdersMoved = false
	} else {
		slices.SortFunc(r.holderDirty, func(a, b *issueRun) int { return a.place - b.place })
		for _, iss := range r.holderDirty {
			r.requireTreeState(r.treeOf(iss))
			waiting, _ := r.heldOf(iss)
			r.holding[iss.holding] = r.keptState(iss, waiting)
		}
	}
	for _, iss := range r.holderDirty {
		r.holderMarked.drop(iss.place)
	}
	r.holderDirty = r.holderDirty[:0]
}

// readLine reads the line a pass hands its rule (run.line): each active issue whose next start
// has fallen due, or whose work goes on while it holds none of the cap's slots, that nothing
// holds and whose tree has not stopped, in the run's order. An issue comes into the line or
// leaves it only where a change has taken its reading back (run.changed), so only those issues
// are read again; and where each issue of the line stands in the place it stood with the
// reading it had (lineMarks), the line stands as the last reading left it.
func (r *run) readLine() {
	for _, iss := range r.lineDirty {
		r.lineMarked.drop(iss.place)
		in, waiting := false, ""
		if r.active.has(iss.place) && (r.due(iss) || iss.worksWithoutSlot() || r.carriedRootQueued(iss)) && r.requireStageAnchor(iss) {
			waiting, _ = r.heldOf(iss)
			// Dispatch rank covers started work released for a link wait too.
			// Promotion skips its wait only after validating the complete line.
			returnedWait := r.shaped && r.rule.dispatchRank && waiting == WaitLink && iss.started && !r.carriedRootQueued(iss)
			if (waiting == "" || returnedWait) && r.requireTreeState(r.treeOf(iss)) {
				state := r.keptState(iss, waiting)
				in = !r.treeStopped(r.treeOf(iss)) &&
					(!returnedWait || r.rule.keepsSlotAt(state) && (!state.Slot || r.rule.givesBack(state)))
			}
		}
		if in {
			r.lineIn.add(iss.place)
			r.keptState(iss, waiting)
		} else {
			r.lineIn.drop(iss.place)
		}
	}
	r.lineDirty = r.lineDirty[:0]
	stands, at := true, 0
	for iss := range r.each(r.lineIn) {
		if at == len(r.lineMarks) || r.lineMarks[at] != (lineMark{iss: iss, version: iss.version}) {
			stands = false
			break
		}
		at++
	}
	if stands && at == len(r.lineMarks) {
		return
	}
	r.line = r.line[:0]
	for iss := range r.each(r.lineIn) {
		waiting, _ := r.heldOf(iss)
		r.line = append(r.line, r.keptState(iss, waiting))
		r.markLine(len(r.line)-1, iss)
	}
	if len(r.lineMarks) > len(r.line) {
		r.lineMarks = r.lineMarks[:len(r.line)]
		r.orderRead = false
	}
}

// settle takes iss out of the active issues where nothing of it can act: it holds no slot,
// runs no work, is not in flight, has no end held, has no start due, and its course holds where
// it stands.
func (r *run) settle(iss *issueRun) {
	if iss.recorded && !iss.slot && !iss.running && !iss.flight.flying && !iss.heldEnd && !r.due(iss) {
		r.active.drop(iss.place)
	}
}

// activeIssues is each active issue in the run's order, the set read as it stands at each step,
// so that an issue the walk's own work makes active further on is walked too.
func (r *run) activeIssues() iter.Seq[*issueRun] { return r.each(r.active) }

// each is each issue of set in the run's order, the set read as it stands at each step.
func (r *run) each(set issueSet) iter.Seq[*issueRun] {
	return func(yield func(*issueRun) bool) {
		for place := 0; place < len(r.order); {
			word := set[place>>6] >> (place & 63)
			if word == 0 {
				place = (place | 63) + 1
				continue
			}
			place += bits.TrailingZeros64(word)
			if !yield(r.order[place]) {
				return
			}
			place++
		}
	}
}

// heldOf is waitingOn of an issue that keeps its readings (run.readReaders), read again only
// where a change took the last reading back.
func (r *run) heldOf(iss *issueRun) (string, time.Time) {
	if !iss.heldRead {
		iss.held, iss.heldFrom = r.waitingOn(iss)
		iss.heldRead = true
	}
	return iss.held, iss.heldFrom
}

// keptState is stateOf of an issue that keeps its readings, waiting being heldOf's reading of
// it, read again only where a change took the last reading back. A reading taken again that
// differs from the one before moves the issue's version, so that what was read from the one
// before stands while the version does (lineMark, run.ranks).
func (r *run) keptState(iss *issueRun, waiting string) IssueState {
	if !iss.stateRead {
		state := r.stateOf(iss, waiting)
		if !sameState(state, iss.state) {
			iss.version++
		}
		iss.state = state
		iss.stateRead = true
	}
	return iss.state
}

// sameState says whether two readings of an issue are one: each field alike, and each issue of
// the chain of waiters read alike in the same place.
func sameState(a, b IssueState) bool {
	return a.Key == b.Key && a.Project == b.Project && a.Phase == b.Phase &&
		a.Priority == b.Priority && a.Rank == b.Rank && a.Root == b.Root &&
		a.RootRank == b.RootRank && a.Arrived == b.Arrived && a.Due == b.Due &&
		a.Returned == b.Returned && a.Waiting == b.Waiting && a.WaitKind == b.WaitKind &&
		a.Ready == b.Ready && a.Slot == b.Slot && a.Since == b.Since && a.TreeStopped == b.TreeStopped &&
		a.Bound == b.Bound && a.HeldForChildren == b.HeldForChildren &&
		a.WaitKeepsSlot == b.WaitKeepsSlot &&
		slices.EqualFunc(a.Blocking, b.Blocking, sameState)
}

// lineMark is the issue a place of the line a pass reads holds, and the version of its reading
// there (issueRun.version).
type lineMark struct {
	iss     *issueRun
	version uint64
}

// markLine notes the reading of iss at place of the line the pass reads, the places before it
// noted already, and takes back the order the priority rule gave the line where another issue
// or another reading stood there (run.orderRead).
func (r *run) markLine(place int, iss *issueRun) {
	mark := lineMark{iss: iss, version: iss.version}
	switch {
	case place == len(r.lineMarks):
		r.lineMarks = append(r.lineMarks, mark)
	case r.lineMarks[place] == mark:
		return
	default:
		r.lineMarks[place] = mark
	}
	r.orderRead = false
}

// watch keeps the pull requests of the queue a step of the merge rule waits on the work of
// (MergeStep.Watch), by the issues whose work they are.
func (r *run) watch(queue *queueRun, numbers []int) {
	if slices.Equal(queue.watchNumbers, numbers) {
		return
	}
	queue.watchNumbers = append(queue.watchNumbers[:0], numbers...)
	if len(queue.watching) > 0 {
		r.watchers--
	}
	clear(queue.watching)
	for _, number := range numbers {
		if pull := r.pullOf(queue.repo, number); pull != nil && pull.Issue != "" {
			if queue.watching == nil {
				queue.watching = map[string]bool{}
			}
			queue.watching[pull.Issue] = true
		}
	}
	if len(queue.watching) > 0 {
		r.watchers++
	}
}

// wakeWatching asks the merge rule of each queue that waits on the work of iss to move to read
// its queue again at the run's moment, which the work has just moved at: a fact of the record
// that work stood short of comes from then on with the clock.
func (r *run) wakeWatching(iss *issueRun) {
	for _, name := range r.repos {
		queue := r.queues[name]
		if !queue.watching[iss.key] || queue.woken.Equal(r.now) {
			continue
		}
		queue.woken = r.now
		r.schedule(event{at: r.now, kind: PassMerge, repo: name})
	}
}
