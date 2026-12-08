package queue

import (
	"maps"
	"math"
	"math/bits"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// WindowRule is the merge window's order of entry in front of GitHub's queue, as the window's code
// at this release runs it: R1 to R4, R6 and R16 to R18 as the merge window's spec, version 25,
// states them, and R25 as its version 37 states it. A pull request's delivery rank is the place
// the run's priority rule gives its issue (R1); it is ready while an approving review stands on
// its head with no required check failed there, or while it stands in the queue (R2); a pull
// request whose merge would add a conflict to ready work of higher effective rank waits, and
// ready work of equal or lower rank outside the queue holds nothing (R3); a pull request whose
// merge would add a conflict to an entry already in the queue waits, whatever that entry's rank,
// until the entry leaves the queue (R25); the window holds the entry to the queue alone, so a
// queued pull request lands (R4); an explicit predecessor holds entry until it merges (R16) and
// takes the rank of the ready work that waits on it, through every unfinished link (R17); and
// the pull requests that share a head enter under one check, which applies the orders of each
// of them and reads the head at the best rank of the ready ones (R18, R6). Version 37's cap on
// the queue's entries (R26) and its one order of rank across projects (R1) are parts the
// window's code does not run yet, and the rule models neither.
//
// Behind the window stands GitHub's own queue, which takes the same parameters.
type WindowRule struct {
	queue *GitHubRule
	// readings is the window's reading over each record's repository, kept from one step to
	// the next (reading), with what it reads of that record (recordIndex).
	readings map[*window.Repository]*reading
}

// The window builds no group of its own, and it holds GitHub's queue in a field rather than
// embedding it, so it answers R4's groups built again from that queue itself (RebuiltGroups).
var _ sim.GroupsBuilt = (*WindowRule)(nil)

// recordIndex is what the window reads of one repository's record: its pull requests by
// number, the first of a number as a walk of the record in its own order answers with, and
// every moment a fact the window reads of a pull request changes, by its number, in order.
type recordIndex struct {
	byNumber map[int]*window.PullRequest
	moments  map[int][]time.Time
}

// indexOf is the reading of the record, read once with the reading kept over its repository
// (readingOf): the rule is asked at every step of every queue, and the record does not change
// under it. It is nil for a queue with no record.
func indexOf(record *window.Repository) *recordIndex {
	if record == nil {
		return nil
	}
	built := &recordIndex{
		byNumber: make(map[int]*window.PullRequest, len(record.PullRequests)),
		moments:  make(map[int][]time.Time, len(record.PullRequests)),
	}
	for i := range record.PullRequests {
		pull := &record.PullRequests[i]
		if _, held := built.byNumber[pull.Number]; !held {
			built.byNumber[pull.Number] = pull
		}
		moments := built.moments[pull.Number]
		for _, head := range pull.Heads {
			moments = append(moments, head.At)
		}
		// Successful checks and review comments cannot change approved's verdict.
		for _, review := range pull.Reviews {
			if _, counts := reviewWord(review.State); counts {
				moments = append(moments, review.At, review.Dismissed)
			}
		}
		for _, check := range pull.Checks {
			if strings.EqualFold(check.Conclusion, "failure") {
				moments = append(moments, check.Ended)
			}
		}
		moments = append(moments, pull.Merged, pull.Closed)
		// A moment the record never holds is no fact to wait for.
		moments = slices.DeleteFunc(moments, func(moment time.Time) bool { return moment.IsZero() })
		slices.SortFunc(moments, time.Time.Compare)
		built.moments[pull.Number] = moments
	}
	return built
}

// Step holds back each waiting pull request the window's order holds, and answers what the
// queue behind it does with the rest. While the window holds one back, it asks to be read again
// at the next moment a fact of the record it reads comes to it, since nothing of the queue
// itself would bring that fact to it, and names the pull requests whose work stands where no
// moment brings their next fact, which comes once that work moves.
func (w *WindowRule) Step(q sim.Queue, at time.Time) sim.MergeStep {
	var held *reading
	if len(q.Waiting) > 0 {
		q.Waiting, held = w.allows(q, at)
	} else if kept := w.readings[q.Record]; kept != nil {
		// A hold stands only while its pull request waits at every step (WindowRule.read).
		clear(kept.held)
	}
	step := w.queue.Step(q, at)
	if held != nil {
		moment, watch := held.nextFact()
		if !moment.IsZero() && (step.Next.IsZero() || moment.Before(step.Next)) {
			step.Next = moment
		}
		step.Watch = watch
	}
	return step
}

// RebuiltGroups is the start of each group of the repository repo that GitHub's queue behind the
// window built again (GitHubRule.RebuiltGroups): every group of a run of the window is that
// queue's, so R4's measure of the groups a queue rebuilt reads them there (sim.GroupsBuilt).
func (w *WindowRule) RebuiltGroups(repo string) []time.Time {
	return w.queue.RebuiltGroups(repo)
}

// allows is the pull requests of those waiting that the window lets into the queue now, and
// the reading it held them back by, nil where it held none of them back.
func (w *WindowRule) allows(q sim.Queue, at time.Time) ([]sim.QueueEntry, *reading) {
	verdicts := w.read(q, at)
	var allowed []sim.QueueEntry
	held := false
	for _, waiting := range q.Waiting {
		kept, read := verdicts.held[waiting.PullRequest]
		blocked := kept.holds
		if !read {
			blocked = verdicts.holds(q, waiting.PullRequest, at)
		}
		if blocked {
			held = true
			continue
		}
		allowed = append(allowed, waiting)
	}
	if !held {
		return allowed, nil
	}
	return allowed, verdicts
}

// reading is the window over one repository at one moment: every pull request the run knows of
// it, which of them are ready, each one's effective delivery rank, and the moment each one's
// next fact comes to it. It is kept from one step to the next, and a step reads again only the
// pull requests that moved since the last: those the run changed (Queue.PullsChanged), those a
// fact of the record has come to since (due), and those that entered or left the queue. A
// pull request nothing moved reads as it read at the last step, so every reading is the one a
// reading of every pull request at the step's moment would give.
type reading struct {
	index *recordIndex
	pulls []sim.QueuePull
	// states is what the reading last read of the pull request at each place of pulls.
	states []pullState
	// last is the last place of each number, which the window reads a number by, places every
	// place of each number, and unique says no number has two.
	last   map[int]int
	places map[int][]int
	unique bool
	// ready marks each place whose number is ready, as its last place reads it, which the
	// conflict questions walk in the order of pulls. watched marks each place whose work
	// stands short of its next fact.
	ready   placeSet
	watched placeSet
	// heads is the places of the unmerged pull requests by the head they stand on, in order.
	heads map[string][]int
	// queued is the numbers standing in the queue at the last step, lent each rank a
	// predecessor took from ready work that waits on it (R17), and ordering how many pull
	// requests name predecessors.
	queued   map[int]bool
	lent     map[int]int
	ordering int
	// wasQueued, waits and waitHeads are the scratch of the steps: the queue's numbers the step
	// before read, and the waiting pull requests with their heads (read). entered and waited
	// are the numbers of the queue's entries and of its waiting pull requests the last step
	// read them for, in their order, while which they stand as that step read them.
	wasQueued map[int]bool
	waits     map[int]bool
	waitHeads map[string]bool
	entered   []int
	waited    []int
	// held is each waiting pull request's hold with what it read (keptHold), which stands while
	// it waits and nothing it read moves (read), since a pair of unchanged heads gives the same
	// conflict answer, and asked each conflict answer by the waiting pull request whose hold
	// asked it (adds). due is the moment of each place's next fact, the earliest first.
	held  map[int]keptHold
	asked map[int]*keptAnswers
	due   dueMoments
	// These are the scratch of one step: moved is the pull requests it read again with a move a
	// hold may read (readPull).
	again []int
	seen  map[int]bool
	alone []int
	moved []movedPull
	// watch is the numbers of the watched places, which stand while watchRead says no place
	// was watched or let go since they were read.
	watch     []int
	watchRead bool
	named     map[int]bool
}

// pullState is what the reading last read of one pull request: the fields readiness, lending
// and holds read, and its readiness. stamp tells its entry among the due moments from an entry
// an earlier reading left.
type pullState struct {
	read    bool
	head    string
	inHeads bool
	rank    int
	merged  bool
	queued  bool
	preds   []int
	ready   bool
	stamp   uint64
}

// placeSet is a set of places of pulls.
type placeSet []uint64

func (s placeSet) has(place int) bool { return s[place>>6]&(1<<(place&63)) != 0 }

func (s placeSet) set(place int, on bool) {
	if on {
		s[place>>6] |= 1 << (place & 63)
	} else {
		s[place>>6] &^= 1 << (place & 63)
	}
}

// each is each place of the set, in order.
func (s placeSet) each(yield func(int) bool) {
	for word, held := range s {
		for held != 0 {
			low := bits.TrailingZeros64(held)
			if !yield(word<<6 | low) {
				return
			}
			held &^= 1 << low
		}
	}
}

// dueMoment is the moment the next fact of the pull request at place comes, read at stamp.
type dueMoment struct {
	at    time.Time
	place int
	stamp uint64
}

// dueMoments is a heap of the moments the pull requests' next facts come, the earliest first.
type dueMoments []dueMoment

// push puts moment on the heap.
func (d *dueMoments) push(moment dueMoment) {
	*d = append(*d, moment)
	h := *d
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
func (d *dueMoments) pop() dueMoment {
	h := *d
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
	*d = h
	return first
}

// readingOf is the reading kept over record's repository.
func (w *WindowRule) readingOf(record *window.Repository) *reading {
	if held := w.readings[record]; held != nil {
		return held
	}
	if w.readings == nil {
		w.readings = map[*window.Repository]*reading{}
	}
	r := &reading{
		index: indexOf(record), queued: map[int]bool{}, wasQueued: map[int]bool{}, held: map[int]keptHold{},
		waits: map[int]bool{}, waitHeads: map[string]bool{},
	}
	w.readings[record] = r
	return r
}

// read reads the window over the queue's repository at at.
func (w *WindowRule) read(q sim.Queue, at time.Time) *reading {
	r := w.readingOf(q.Record)
	var pulls []sim.QueuePull
	if q.Pulls != nil {
		pulls = q.Pulls()
	}
	var changed []int
	if q.PullsChanged != nil {
		changed = q.PullsChanged()
	}
	r.pulls = pulls
	r.again = r.again[:0]
	reset := q.PullsChanged == nil || len(r.states) != len(pulls)
	if reset {
		r.reset()
	} else {
		r.again = append(r.again, changed...)
	}
	// The queue's numbers, and the waiting pull requests with their heads, stand as the last
	// step read them where the step reads the same entries and the same waiting pull requests,
	// none of whose heads the run has moved since (changed).
	if reset || !sameNumbers(r.entered, q.Entries) {
		queued := r.wasQueued
		clear(queued)
		for _, each := range q.Entries {
			queued[each.PullRequest] = true
		}
		for number := range queued {
			if !r.queued[number] {
				r.again = append(r.again, r.places[number]...)
			}
		}
		for number := range r.queued {
			if !queued[number] {
				r.again = append(r.again, r.places[number]...)
			}
		}
		r.queued, r.wasQueued = queued, r.queued
		r.entered = numbersOf(r.entered[:0], q.Entries)
	}
	for len(r.due) > 0 && !r.due[0].at.After(at) {
		next := r.due.pop()
		if r.states[next.place].stamp == next.stamp {
			r.again = append(r.again, next.place)
		}
	}
	// A hold stands while the pull request waits and nothing it reads moves: its own head, rank,
	// merge and predecessors, the pull requests that stand on its head, the predecessors'
	// merges, the ready work, and that work's ranks and heads.
	waits, waitHeads := r.waits, r.waitHeads
	if reset || !sameNumbers(r.waited, q.Waiting) || r.waitMoved(changed) {
		clear(waits)
		clear(waitHeads)
		for _, each := range q.Waiting {
			waits[each.PullRequest] = true
			if place, known := r.last[each.PullRequest]; known && r.pulls[place].Head != "" {
				waitHeads[r.pulls[place].Head] = true
			}
		}
		for number := range r.held {
			if !waits[number] {
				delete(r.held, number)
			}
		}
		r.waited = numbersOf(r.waited[:0], q.Waiting)
	}
	slices.Sort(r.again)
	r.moved = r.moved[:0]
	lendMoved, holdsMoved := false, false
	for _, place := range slices.Compact(r.again) {
		lend, holds := r.readPull(place, at, waits, waitHeads)
		lendMoved, holdsMoved = lendMoved || lend, holdsMoved || holds
	}
	lentMoved := false
	if lendMoved || (len(r.lent) > 0 && holdsMoved) {
		was := maps.Clone(r.lent)
		r.relend()
		lentMoved = !maps.Equal(was, r.lent)
		holdsMoved = holdsMoved || lentMoved
	}
	// A step whose readings move what a hold reads reads again each hold that read a pull
	// request that moved; every other hold reads as it read, since what it read stands. Where
	// a number has two places, the step took its readings afresh, or a rank was lent anew,
	// every hold is read again.
	if !holdsMoved {
		return r
	}
	if reset || !r.unique || lentMoved {
		clear(r.held)
		return r
	}
	for number, kept := range r.held {
		if kept.movedBy(r.moved) {
			delete(r.held, number)
		}
	}
	return r
}

// reset forgets every reading of the pull requests, each of which the step reads afresh.
func (r *reading) reset() {
	words := (len(r.pulls) + 63) / 64
	r.states = make([]pullState, len(r.pulls))
	r.last = make(map[int]int, len(r.pulls))
	r.places = make(map[int][]int, len(r.pulls))
	r.ready, r.watched = make(placeSet, words), make(placeSet, words)
	r.heads = map[string][]int{}
	clear(r.queued)
	r.lent = map[int]int{}
	r.ordering = 0
	r.watchRead = false
	r.due = r.due[:0]
	clear(r.held)
	for place, pull := range r.pulls {
		r.last[pull.Number] = place
		r.places[pull.Number] = append(r.places[pull.Number], place)
		r.again = append(r.again, place)
	}
	r.unique = len(r.places) == len(r.pulls)
}

// readPull reads the pull request at place at at: where it stands among the heads, its
// readiness, and the moment its next fact comes, which it is read again at. It answers whether
// lending must be read again (lendMoved), and whether a field a waiting pull request's hold
// reads moved (holdsMoved): waits names the waiting pull requests and waitHeads their heads.
func (r *reading) readPull(place int, at time.Time, waits map[int]bool, waitHeads map[string]bool) (lendMoved, holdsMoved bool) {
	pull, state := r.pulls[place], &r.states[place]
	fresh := !state.read
	headMoved, mergedMoved, rankMoved := state.head != pull.Head, state.merged != pull.Merged, state.rank != pull.Rank
	queuedMoved := state.queued != r.queued[pull.Number]
	predsMoved := !slices.Equal(state.preds, pull.Predecessors)
	oldHead := state.head
	inHeads := pull.Head != "" && !pull.Merged
	if state.inHeads && (!inHeads || state.head != pull.Head) {
		r.heads[state.head] = slices.DeleteFunc(r.heads[state.head], func(each int) bool { return each == place })
	}
	if inHeads && (!state.inHeads || state.head != pull.Head) {
		share := r.heads[pull.Head]
		at, _ := slices.BinarySearch(share, place)
		r.heads[pull.Head] = slices.Insert(share, at, place)
	}
	state.read, state.head, state.inHeads, state.merged, state.rank = true, pull.Head, inHeads, pull.Merged, pull.Rank
	state.queued = r.queued[pull.Number]
	if predsMoved {
		if len(state.preds) > 0 {
			r.ordering--
		}
		state.preds = slices.Clone(pull.Predecessors)
		if len(state.preds) > 0 {
			r.ordering++
		}
	}
	wasReady := r.ready.has(place)
	ready := !pull.Merged && (r.queued[pull.Number] || approved(r.index, pull, at))
	readyMoved := ready != state.ready
	state.ready = ready
	if readyMoved && r.last[pull.Number] == place {
		for _, each := range r.places[pull.Number] {
			r.ready.set(each, ready)
		}
	}
	isReady := r.ready.has(place)
	lendMoved = r.ordering > 0 && (fresh || predsMoved || mergedMoved || rankMoved || readyMoved)
	holdsMoved = fresh || predsMoved || queuedMoved || wasReady != isReady ||
		((wasReady || isReady) && (rankMoved || headMoved)) ||
		(waits[pull.Number] && (rankMoved || headMoved || mergedMoved)) ||
		((headMoved || mergedMoved) && (waitHeads[oldHead] || waitHeads[pull.Head])) ||
		(mergedMoved && r.ordering > 0)
	if holdsMoved {
		r.moved = append(r.moved, movedPull{place: place, ready: wasReady || isReady, oldHead: oldHead, newHead: pull.Head})
	}
	// The next fact: the first moment after where the pull request's own work stands, which
	// comes with the clock unless that work stands still or stops short of it.
	state.stamp++
	watched := false
	if r.index != nil && !pull.Merged {
		reached := pull.Reached(at)
		moments := r.index.moments[pull.Number]
		next := sort.Search(len(moments), func(i int) bool { return moments[i].After(reached) })
		switch {
		case next == len(moments):
		case pull.WorkStill || (!pull.WorkStops.IsZero() && moments[next].After(pull.WorkStops)):
			watched = true
		default:
			r.due.push(dueMoment{at: at.Add(moments[next].Sub(reached)), place: place, stamp: state.stamp})
		}
	}
	if watched != r.watched.has(place) {
		r.watched.set(place, watched)
		r.watchRead = false
	}
	return lendMoved, holdsMoved
}

// rankOf is the effective delivery rank of the pull request of number: its own, or the rank a
// predecessor took from ready work that waits on it.
func (r *reading) rankOf(number int) int {
	if rank, lent := r.lent[number]; lent {
		return rank
	}
	return r.pulls[r.last[number]].Rank
}

// relend reads again the ranks each predecessor takes from the ready work that waits on it.
func (r *reading) relend() {
	clear(r.lent)
	for place := range r.ready.each {
		each := r.pulls[place]
		if len(r.pulls[r.last[each.Number]].Predecessors) > 0 {
			if r.seen == nil {
				r.seen = map[int]bool{}
			}
			clear(r.seen)
			r.seen[each.Number] = true
			r.lend(each.Number, each.Rank)
		}
	}
}

// lend gives the rank of ready work to each explicit predecessor it still waits for, and on
// through the predecessors of those (R17). It never lowers a predecessor's own rank.
func (r *reading) lend(from, rank int) {
	for _, number := range r.pulls[r.last[from]].Predecessors {
		place, known := r.last[number]
		if !known || r.pulls[place].Merged || r.seen[number] {
			continue
		}
		r.seen[number] = true
		if rank < r.rankOf(number) {
			r.lent[number] = rank
		}
		r.lend(number, rank)
	}
}

// holds says whether the window holds the pull request out of the queue: an explicit
// predecessor of a pull request at its head has still to merge, or the window cannot read one
// (R16, R18), or its merge would add a conflict to ready work ranking above the best ready rank
// at its head (R3, R6) or to an entry already in the queue at any rank (R25). The hold is kept
// with what it read (keptHold).
func (r *reading) holds(q sim.Queue, number int, at time.Time) bool {
	kept := r.readHold(q, number, at)
	r.held[number] = kept
	return kept.holds
}

// readHold is holds' answer and what it read.
func (r *reading) readHold(q sim.Queue, number int, at time.Time) keptHold {
	own, known := r.last[number]
	if !known || r.pulls[own].OtherProject {
		// The window orders no pull request of another project, and none it cannot read: a
		// stay of either is the record's own.
		return keptHold{own: -1, cutoff: -1}
	}
	hold := keptHold{own: own, head: r.pulls[own].Head, cutoff: -1}
	share := r.atHead(own)
	if len(share) != 1 || share[0] != own {
		hold.read = append(hold.read, share...)
	}
	for _, member := range share {
		for _, predecessor := range r.pulls[member].Predecessors {
			place, read := r.last[predecessor]
			if read {
				hold.read = append(hold.read, place)
			}
			if !read || !r.pulls[place].Merged {
				// R16: an unread predecessor gives no new success either.
				hold.holds = true
				return hold
			}
		}
	}
	place := r.rankOf(number)
	for _, member := range share {
		if each := r.pulls[member].Number; r.ready.has(member) && r.rankOf(each) < place {
			place = r.rankOf(each)
		}
	}
	kept := r.keptOf(number)
	hold.cutoff = math.MaxInt
	for ready := range r.ready.each {
		other := r.pulls[ready]
		shared := slices.ContainsFunc(share, func(each int) bool { return r.pulls[each].Number == other.Number })
		if shared {
			continue
		}
		// A number of one place, with no rank lent, ranks at its own place's rank.
		rank := other.Rank
		if !r.unique || len(r.lent) > 0 {
			rank = r.rankOf(other.Number)
		}
		// A ready pull request of equal or lower rank holds nothing outside the queue (R3), and
		// an entry in the queue holds whatever its rank (R25).
		if rank >= place && !r.queued[other.Number] {
			continue
		}
		// Where no number has two places, the ready place is its number's last.
		last := ready
		if !r.unique {
			last = r.last[other.Number]
		}
		if r.adds(q, kept, number, own, other.Number, last, at) {
			hold.holds, hold.cutoff = true, ready
			return hold
		}
	}
	return hold
}

// keptHold is a waiting pull request's hold and what it read beside the rule's own readings:
// the last place of its number (-1 for one the window orders none of) and the head it stood
// on, the last ready place it read (-1 for none, every one where it read them all), and the
// other places it read, of the pull requests at its head and their predecessors. The ready
// places it read and its head's pull requests are read with their heads, ranks and
// readiness, and its predecessors with their merges.
type keptHold struct {
	holds  bool
	own    int
	head   string
	cutoff int
	read   []int
}

// movedPull is a pull request a step read again with a move a hold may read (readPull): its
// place, whether it was ready before the step or is now, and its head before and now.
type movedPull struct {
	place            int
	ready            bool
	oldHead, newHead string
}

// movedBy says whether a pull request that moved is one the hold read: its own, one at its
// head before or after, one it read beside, or a ready one up to the last ready place it read.
func (k keptHold) movedBy(moved []movedPull) bool {
	for _, each := range moved {
		if each.place == k.own || (each.ready && each.place <= k.cutoff) ||
			(k.head != "" && (each.oldHead == k.head || each.newHead == k.head)) || slices.Contains(k.read, each.place) {
			return true
		}
	}
	return false
}

// adds is q.Conflicts.Adds(number, other, at), kept by the heads both stand on: the run answers
// whether one merge adds a conflict to the other by those heads (sim.Conflicts), so a pair
// standing on the heads it stood on gives the answer it gave. kept is the answers asked of
// number, and own and last the last places of number and of other. A number with two places
// reads its heads the way the run does not, so its answer is not kept.
func (r *reading) adds(q sim.Queue, kept *keptAnswers, number, own, other, last int, at time.Time) bool {
	if q.Conflicts == nil {
		return false
	}
	head, otherHead := r.pulls[own].Head, r.pulls[last].Head
	keep := r.unique || (len(r.places[number]) == 1 && len(r.places[other]) == 1)
	slot, held := 0, false
	if keep {
		slot, held = kept.find(other)
		kept.next = slot + 1
		if held && kept.answers[slot].head == head && kept.answers[slot].otherHead == otherHead {
			return kept.answers[slot].adds
		}
	}
	adds := q.Conflicts.Adds(number, other, at)
	if keep {
		answer := keptAnswer{head: head, otherHead: otherHead, adds: adds}
		if held {
			kept.answers[slot] = answer
		} else {
			kept.others = slices.Insert(kept.others, slot, other)
			kept.answers = slices.Insert(kept.answers, slot, answer)
		}
	}
	return adds
}

// keptAnswers is the answers asked of one pull request's merge: the numbers of the pull
// requests they were asked against, in increasing order, and the answer against each. next is
// the place after the number the last question read, where a walk of the ready pull requests
// in the record's order, which mostly stand in the order of their numbers, finds the next.
type keptAnswers struct {
	others  []int
	answers []keptAnswer
	next    int
}

// find is the place of other among the numbers, and whether it stands there; where it does not,
// the place it would take.
func (k *keptAnswers) find(other int) (int, bool) {
	if k.next < len(k.others) && k.others[k.next] == other {
		return k.next, true
	}
	return slices.BinarySearch(k.others, other)
}

// keptAnswer is the answer to whether one pull request's merge adds a conflict to another's,
// with the heads both stood on.
type keptAnswer struct {
	head, otherHead string
	adds            bool
}

// keptOf is the answers asked of the merge of the pull request of number.
func (r *reading) keptOf(number int) *keptAnswers {
	kept := r.asked[number]
	if kept == nil {
		if r.asked == nil {
			r.asked = map[int]*keptAnswers{}
		}
		kept = &keptAnswers{}
		r.asked[number] = kept
	}
	return kept
}

// sameNumbers says whether entries are of the pull requests numbers names, in that order.
func sameNumbers(numbers []int, entries []sim.QueueEntry) bool {
	return slices.EqualFunc(numbers, entries, func(number int, entry sim.QueueEntry) bool { return number == entry.PullRequest })
}

// numbersOf appends to numbers the number of the pull request of each entry, in order.
func numbersOf(numbers []int, entries []sim.QueueEntry) []int {
	for _, entry := range entries {
		numbers = append(numbers, entry.PullRequest)
	}
	return numbers
}

// waitMoved says whether a pull request at one of the places the run changed is of a number
// that waits, whose head the waiting heads may read.
func (r *reading) waitMoved(changed []int) bool {
	for _, place := range changed {
		if r.waits[r.pulls[place].Number] {
			return true
		}
	}
	return false
}

// atHead is the place of every pull request that stands on the same head as the one at place,
// itself included: GitHub keeps one verdict for a commit, so one check judges them together.
// The places of a head are the reading's own, which no hold changes.
func (r *reading) atHead(place int) []int {
	if r.pulls[place].Head == "" {
		r.alone = append(r.alone[:0], place)
		return r.alone
	}
	return r.heads[r.pulls[place].Head]
}

// approved says whether an approving review stands on the pull request's head and no check the
// repository requires has failed there (R2). The window holds no list of the checks a
// repository requires, so every run the record holds of that head is read as one. A dismissal
// or a request for changes by the same reviewer takes that reviewer's approval back; an approval
// stands from its submission until its own dismissal (window.Review.Dismissed).
//
// Each of these is a fact of the pull request's own work, so it has come where that work has
// reached the moment the record gave it (sim.QueuePull.Reached): a review, check or merge
// the work has not reached has not been given yet.
func approved(record *recordIndex, pull sim.QueuePull, at time.Time) bool {
	if record == nil || pull.Head == "" {
		return false
	}
	reached := pull.Reached(at)
	recorded := record.byNumber[pull.Number]
	if recorded == nil || came(recorded.Merged, reached) || came(recorded.Closed, reached) {
		return false
	}
	// An approval stands where its reviewer gave no later review on the head by then that
	// takes it back or gives it again.
	standing := false
	for i, review := range recorded.Reviews {
		if state, counts := reviewState(review, pull.Head, reached); !counts || state != "approved" {
			continue
		}
		last := true
		for _, later := range recorded.Reviews[i+1:] {
			if _, counts := reviewState(later, pull.Head, reached); counts && later.Actor == review.Actor {
				last = false
				break
			}
		}
		if last {
			standing = true
			break
		}
	}
	if !standing {
		return false
	}
	for _, check := range recorded.Checks {
		if check.HeadSHA == pull.Head && came(check.Ended, reached) && strings.EqualFold(check.Conclusion, "failure") {
			return false
		}
	}
	return true
}

// reviewState is the state of a review on head given by reached, read in lower case, and
// whether it is one that gives or takes back an approval. A review dismissed by reached reads as
// dismissed from its dismissal on, and as the state it was given in before then.
func reviewState(review window.Review, head string, reached time.Time) (string, bool) {
	if review.Head != head || review.At.After(reached) {
		return "", false
	}
	if came(review.Dismissed, reached) {
		return "dismissed", true
	}
	return reviewWord(review.State)
}

// reviewWord is the state a review was given in, read in lower case, and whether it is one
// that gives or takes back an approval.
func reviewWord(state string) (string, bool) {
	for _, word := range []string{"approved", "changes_requested", "dismissed"} {
		if lowerIs(state, word) {
			return word, true
		}
	}
	return "", false
}

// lowerIs says whether s in lower case is word, which is lower case and plain ASCII.
func lowerIs(s, word string) bool {
	if len(s) != len(word) {
		return strings.ToLower(s) == word
	}
	for i := range len(s) {
		c := s[i]
		if c >= 0x80 {
			return strings.ToLower(s) == word
		}
		if 'A' <= c && c <= 'Z' {
			c += 'a' - 'A'
		}
		if c != word[i] {
			return false
		}
	}
	return true
}

// came says whether a moment the record holds has come by at.
func came(moment, at time.Time) bool {
	return !moment.IsZero() && !moment.After(at)
}

// nextFact is the first moment after the step's at which a fact the window reads comes to it: a
// new head, a review, a check ending, a merge or a close of one of the unmerged pull requests,
// at the run's moment at which that pull request's own work reaches it. A window holding a pull
// request back asks to be read again then, since no change of the queue would bring that fact
// to it. Work that stands still, or stops short of its next fact, reaches that fact at no
// moment of the clock: it is watched instead, each pull request of it named once, in the order
// of pulls. The list stands until the next step.
func (r *reading) nextFact() (time.Time, []int) {
	for len(r.due) > 0 && r.states[r.due[0].place].stamp != r.due[0].stamp {
		r.due.pop()
	}
	next := time.Time{}
	if len(r.due) > 0 {
		next = r.due[0].at
	}
	if !r.watchRead {
		r.watchRead = true
		r.watch = r.watch[:0]
		if r.named == nil {
			r.named = map[int]bool{}
		}
		clear(r.named)
		for place := range r.watched.each {
			if number := r.pulls[place].Number; !r.named[number] {
				r.named[number] = true
				r.watch = append(r.watch, number)
			}
		}
	}
	if len(r.watch) == 0 {
		return next, nil
	}
	return next, r.watch
}

func init() {
	mustRegister(sim.Rule[sim.MergeRule]{
		Name:   "merge-window",
		Doc:    "the merge window's order of entry in front of GitHub's queue: a conflict with ready work of higher rank, a conflict with an entry already in the queue at any rank, or an explicit predecessor, holds entry",
		Params: queueParams(),
		New: func(given sim.Params) (sim.MergeRule, error) {
			queue, err := newGitHub(given)
			if err != nil {
				return nil, err
			}
			return &WindowRule{queue: queue}, nil
		},
	})
}
