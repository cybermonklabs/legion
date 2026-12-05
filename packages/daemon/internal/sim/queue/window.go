package queue

import (
	"cmp"
	"container/heap"
	"math/bits"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// WindowRule is the merge window's order of entry in front of GitHub's queue, as the merge
// window's spec, version 25, states it: a pull request's delivery rank is the place the run's
// priority rule gives its issue (R1); it is ready while an approving review stands on its head
// with no required check failed there, or while it stands in the queue (R2); a pull request
// whose merge would add a conflict to ready work of higher effective rank waits, and work of
// equal or lower rank holds nothing (R3); the window holds the entry to the queue alone, so a
// queued pull request lands (R4); an explicit predecessor holds entry until it merges (R16) and
// takes the rank of the ready work that waits on it, through every unfinished link (R17); and
// the pull requests that share a head enter under one check, which applies the orders of each
// of them and reads the head at the best rank of the ready ones (R18, R6).
//
// Behind the window stands GitHub's own queue, which takes the same parameters.
type WindowRule struct {
	queue *GitHubRule
	// records is what the window reads of each record it meets, read once for that record:
	// the rule is asked at every step of every queue, and the record does not change under
	// it (recordIndex). readings is the window's reading over each record's repository, kept
	// from one step to the next (reading).
	records  map[*window.Repository]*recordIndex
	readings map[*window.Repository]*reading
}

// recordIndex is what the window reads of one repository's record: its pull requests by
// number, the first of a number as a walk of the record in its own order answers with, and
// every moment a fact the window reads of a pull request changes, by its number, in order.
type recordIndex struct {
	byNumber map[int]*window.PullRequest
	moments  map[int][]time.Time
}

// index is the reading of the record, read at the first step that asks for it and kept for
// the steps that follow. It is nil for a queue with no record.
func (w *WindowRule) index(record *window.Repository) *recordIndex {
	if record == nil {
		return nil
	}
	if held := w.records[record]; held != nil {
		return held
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
			switch strings.ToLower(review.State) {
			case "approved", "changes_requested", "dismissed":
				moments = append(moments, review.At)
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
	if w.records == nil {
		w.records = map[*window.Repository]*recordIndex{}
	}
	w.records[record] = built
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

// allows is the pull requests of those waiting that the window lets into the queue now, and
// the reading it held them back by, nil where it held none of them back.
func (w *WindowRule) allows(q sim.Queue, at time.Time) ([]sim.QueueEntry, *reading) {
	verdicts := w.read(q, at)
	var allowed []sim.QueueEntry
	held := false
	for _, waiting := range q.Waiting {
		blocked, read := verdicts.held[waiting.PullRequest]
		if !read {
			blocked = verdicts.holds(q, waiting.PullRequest, at)
			verdicts.held[waiting.PullRequest] = blocked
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
	// last is the last place of each number, which the window reads a number by, and places
	// every place of each number.
	last   map[int]int
	places map[int][]int
	// readyOf is each number's readiness, its last place's, and ready marks each place whose
	// number is ready, which the conflict questions walk in the order of pulls. watched marks
	// each place whose work stands short of its next fact.
	readyOf map[int]bool
	ready   placeSet
	watched placeSet
	// heads is the places of the unmerged pull requests by the head they stand on, in order.
	heads map[string][]int
	// queued is the numbers standing in the queue at the last step, and lent each rank a
	// predecessor took from ready work that waits on it (R17).
	queued map[int]bool
	lent   map[int]int
	// held is each waiting pull request's hold, which stands until a head, readiness, rank,
	// merge or predecessor changes, since a pair of unchanged heads gives the same conflict
	// answer. due is the moment of each place's next fact, the earliest first.
	held map[int]bool
	due  dueMoments
	// These are the scratch of one step.
	again []int
	seen  map[int]bool
	watch []int
	named map[int]bool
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
	preds   []int
	ready   bool
	stamp   uint64
}

// placeSet is a set of places of pulls.
type placeSet []uint64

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

func (d dueMoments) Len() int           { return len(d) }
func (d dueMoments) Less(i, j int) bool { return d[i].at.Before(d[j].at) }
func (d dueMoments) Swap(i, j int)      { d[i], d[j] = d[j], d[i] }
func (d *dueMoments) Push(x any)        { *d = append(*d, x.(dueMoment)) }
func (d *dueMoments) Pop() any {
	old := *d
	last := old[len(old)-1]
	*d = old[:len(old)-1]
	return last
}

// readingOf is the reading kept over record's repository.
func (w *WindowRule) readingOf(record *window.Repository) *reading {
	if held := w.readings[record]; held != nil {
		return held
	}
	if w.readings == nil {
		w.readings = map[*window.Repository]*reading{}
	}
	r := &reading{index: w.index(record), queued: map[int]bool{}, held: map[int]bool{}}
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
	if q.PullsChanged == nil || len(r.states) != len(pulls) {
		r.reset()
	} else {
		r.again = append(r.again, changed...)
	}
	queued := make(map[int]bool, len(q.Entries))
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
	r.queued = queued
	for len(r.due) > 0 && !r.due[0].at.After(at) {
		next := heap.Pop(&r.due).(dueMoment)
		if r.states[next.place].stamp == next.stamp {
			r.again = append(r.again, next.place)
		}
	}
	slices.Sort(r.again)
	moved := false
	for _, place := range slices.Compact(r.again) {
		moved = r.readPull(place, at) || moved
	}
	if moved {
		r.relend()
		clear(r.held)
	}
	return r
}

// reset forgets every reading of the pull requests, each of which the step reads afresh.
func (r *reading) reset() {
	words := (len(r.pulls) + 63) / 64
	r.states = make([]pullState, len(r.pulls))
	r.last = make(map[int]int, len(r.pulls))
	r.places = make(map[int][]int, len(r.pulls))
	r.readyOf = map[int]bool{}
	r.ready, r.watched = make(placeSet, words), make(placeSet, words)
	r.heads = map[string][]int{}
	r.queued = map[int]bool{}
	r.lent = map[int]int{}
	r.due = r.due[:0]
	clear(r.held)
	for place, pull := range r.pulls {
		r.last[pull.Number] = place
		r.places[pull.Number] = append(r.places[pull.Number], place)
		r.again = append(r.again, place)
	}
}

// readPull reads the pull request at place at at: where it stands among the heads, its
// readiness, and the moment its next fact comes, which it is read again at. It answers whether
// a field that readiness, lending or holds read moved.
func (r *reading) readPull(place int, at time.Time) bool {
	pull, state := r.pulls[place], &r.states[place]
	moved := !state.read || state.head != pull.Head || state.merged != pull.Merged || state.rank != pull.Rank ||
		!slices.Equal(state.preds, pull.Predecessors)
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
	if moved {
		state.preds = slices.Clone(pull.Predecessors)
	}
	ready := !pull.Merged && (r.queued[pull.Number] || approved(r.index, pull, at))
	moved = moved || ready != state.ready
	state.ready = ready
	if r.last[pull.Number] == place && r.readyOf[pull.Number] != ready {
		r.readyOf[pull.Number] = ready
		for _, each := range r.places[pull.Number] {
			r.ready.set(each, ready)
		}
	}
	// The next fact: the first moment after where the pull request's own work stands, which
	// comes with the clock unless that work stands still or stops short of it.
	state.stamp++
	r.watched.set(place, false)
	if r.index == nil || pull.Merged {
		return moved
	}
	reached := cmp.Or(pull.WorkAt, at)
	moments := r.index.moments[pull.Number]
	next := sort.Search(len(moments), func(i int) bool { return moments[i].After(reached) })
	switch {
	case next == len(moments):
	case pull.WorkStill || (!pull.WorkStops.IsZero() && moments[next].After(pull.WorkStops)):
		r.watched.set(place, true)
	default:
		heap.Push(&r.due, dueMoment{at: at.Add(moments[next].Sub(reached)), place: place, stamp: state.stamp})
	}
	return moved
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
// at its head (R3, R6).
func (r *reading) holds(q sim.Queue, number int, at time.Time) bool {
	own, known := r.last[number]
	if !known || r.pulls[own].OtherProject {
		// The window orders no pull request of another project, and none it cannot read: a
		// stay of either is the record's own.
		return false
	}
	pull := r.pulls[own]
	share := r.atHead(pull)
	for _, member := range share {
		for _, predecessor := range member.Predecessors {
			if place, read := r.last[predecessor]; !read || !r.pulls[place].Merged {
				// R16: an unread predecessor gives no new success either.
				return true
			}
		}
	}
	place := r.rankOf(number)
	for _, member := range share {
		if r.readyOf[member.Number] && r.rankOf(member.Number) < place {
			place = r.rankOf(member.Number)
		}
	}
	for ready := range r.ready.each {
		other := r.pulls[ready]
		shared := slices.ContainsFunc(share, func(each sim.QueuePull) bool { return each.Number == other.Number })
		if shared || r.rankOf(other.Number) >= place {
			continue
		}
		if q.Conflicts != nil && q.Conflicts.Adds(number, other.Number, at) {
			return true
		}
	}
	return false
}

// atHead is every pull request that stands on the same head as this one, itself included:
// GitHub keeps one verdict for a commit, so one check judges them together.
func (r *reading) atHead(pull sim.QueuePull) []sim.QueuePull {
	if pull.Head == "" {
		return []sim.QueuePull{pull}
	}
	share := make([]sim.QueuePull, 0, len(r.heads[pull.Head]))
	for _, place := range r.heads[pull.Head] {
		share = append(share, r.pulls[place])
	}
	return share
}

// approved says whether an approving review stands on the pull request's head and no check the
// repository requires has failed there (R2). The window holds no list of the checks a
// repository requires, so every run the record holds of that head is read as one. A dismissal
// or a request for changes by the same reviewer takes that reviewer's approval back.
//
// Each of these is a fact of the pull request's own work, so it has come where that work has
// reached the moment the record gave it (sim.QueuePull.WorkAt): a review, check or merge
// the work has not reached has not been given yet.
func approved(record *recordIndex, pull sim.QueuePull, at time.Time) bool {
	if record == nil || pull.Head == "" {
		return false
	}
	reached := cmp.Or(pull.WorkAt, at)
	recorded := record.byNumber[pull.Number]
	if recorded == nil || came(recorded.Merged, reached) || came(recorded.Closed, reached) {
		return false
	}
	stands := map[string]string{}
	for _, review := range recorded.Reviews {
		if review.Head != pull.Head || review.At.After(reached) {
			continue
		}
		switch state := strings.ToLower(review.State); state {
		case "approved", "changes_requested", "dismissed":
			stands[review.Actor] = state
		}
	}
	standing := false
	for _, state := range stands {
		standing = standing || state == "approved"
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
		heap.Pop(&r.due)
	}
	next := time.Time{}
	if len(r.due) > 0 {
		next = r.due[0].at
	}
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
	if len(r.watch) == 0 {
		return next, nil
	}
	return next, r.watch
}

func init() {
	mustRegister(sim.Rule[sim.MergeRule]{
		Name:   "merge-window",
		Doc:    "the merge window's order of entry in front of GitHub's queue: a conflict with ready work of higher rank, or an explicit predecessor, holds entry",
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
