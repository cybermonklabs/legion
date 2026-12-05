package queue

import (
	"cmp"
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
	// it (recordIndex).
	records map[*window.Repository]*recordIndex
	// scratch holds one step's reading. Steps finish using it before the next step starts.
	scratch reading
}

// recordIndex is what the window reads of one repository's record: its pull requests by
// number, the first of a number as a walk of the record in its own order answers with, and
// every moment a fact the window reads of a pull request changes, by its number, in order.
type recordIndex struct {
	byNumber map[int]*window.PullRequest
	moments  map[int][]time.Time
	// watched deduplicates the watch list of one nextFact call without scanning its prefix.
	watched map[int]bool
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
		moment, watch := w.index(q.Record).nextFact(held.pulls, at)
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
// it, which of them are ready, and each one's effective delivery rank.
type reading struct {
	pulls  []sim.QueuePull
	byPull map[int]sim.QueuePull
	ready  map[int]bool
	rank   map[int]int
	queued map[int]bool
	seen   map[int]bool
	// heads groups unmerged pulls by head; a singleton borrows its slot in pulls.
	// readyPulls keeps the record's order, so conflict questions keep their order too.
	heads      map[string][]sim.QueuePull
	readyPulls []sim.QueuePull
	// previous is the input of the last readiness and rank reading. WorkAt may advance
	// without changing that reading; it is always taken fresh for nextFact.
	previous []sim.QueuePull
	record   *window.Repository
	// A pair of unchanged heads gives the same conflict answer. Each hold therefore stands
	// until a head, readiness, rank, merge or predecessor changes (samePulls).
	held map[int]bool
}

// read reads the window over the queue's repository at at.
func (w *WindowRule) read(q sim.Queue, at time.Time) *reading {
	r := &w.scratch
	if r.byPull == nil {
		r.byPull = make(map[int]sim.QueuePull)
		r.ready = make(map[int]bool)
		r.rank = make(map[int]int)
		r.queued = make(map[int]bool)
		r.seen = make(map[int]bool)
		r.heads = make(map[string][]sim.QueuePull)
		r.held = make(map[int]bool)
	}
	clear(r.queued)
	r.pulls = nil
	if q.Pulls != nil {
		r.pulls = q.Pulls()
	}
	for _, each := range q.Entries {
		r.queued[each.PullRequest] = true
	}
	record := w.index(q.Record)
	if r.samePulls(q.Record, record, at) {
		return r
	}
	r.previous = append(r.previous[:0], r.pulls...)
	r.record = q.Record
	clear(r.byPull)
	clear(r.ready)
	clear(r.rank)
	clear(r.heads)
	clear(r.held)
	r.readyPulls = r.readyPulls[:0]
	for i, each := range r.pulls {
		r.byPull[each.Number] = each
		r.rank[each.Number] = each.Rank
		r.ready[each.Number] = !each.Merged && (r.queued[each.Number] || approved(record, each, at))
		if each.Head != "" && !each.Merged {
			if share := r.heads[each.Head]; len(share) > 0 {
				r.heads[each.Head] = append(share, each)
			} else {
				r.heads[each.Head] = r.pulls[i : i+1 : i+1]
			}
		}
	}
	for _, each := range r.pulls {
		if r.ready[each.Number] {
			r.readyPulls = append(r.readyPulls, each)
			if len(r.byPull[each.Number].Predecessors) > 0 {
				clear(r.seen)
				r.seen[each.Number] = true
				r.lend(each.Number, each.Rank, r.seen)
			}
		}
	}
	return r
}

// samePulls says whether the fields that readiness, lending and holds read still have their
// last values. The work's clock and its stopping point are not such fields: nextFact reads
// them afresh from pulls, even when this reading stands.
func (r *reading) samePulls(source *window.Repository, record *recordIndex, at time.Time) bool {
	if r.record != source || r.previous == nil || len(r.previous) != len(r.pulls) {
		return false
	}
	for i, pull := range r.pulls {
		last := &r.previous[i]
		if pull.Number != last.Number || pull.Head != last.Head || pull.Rank != last.Rank ||
			pull.Merged != last.Merged || pull.OtherProject != last.OtherProject ||
			!slices.Equal(pull.Predecessors, last.Predecessors) ||
			r.ready[pull.Number] != (!pull.Merged && (r.queued[pull.Number] || approved(record, pull, at))) {
			return false
		}
	}
	return true
}

// lend gives the rank of ready work to each explicit predecessor it still waits for, and on
// through the predecessors of those (R17). It never lowers a predecessor's own rank.
func (r *reading) lend(from, place int, seen map[int]bool) {
	for _, number := range r.byPull[from].Predecessors {
		pred, known := r.byPull[number]
		if !known || pred.Merged || seen[number] {
			continue
		}
		seen[number] = true
		if place < r.rank[number] {
			r.rank[number] = place
		}
		r.lend(number, place, seen)
	}
}

// holds says whether the window holds the pull request out of the queue: an explicit
// predecessor of a pull request at its head has still to merge, or the window cannot read one
// (R16, R18), or its merge would add a conflict to ready work ranking above the best ready rank
// at its head (R3, R6).
func (r *reading) holds(q sim.Queue, number int, at time.Time) bool {
	pull, known := r.byPull[number]
	if !known || pull.OtherProject {
		// The window orders no pull request of another project, and none it cannot read: a
		// stay of either is the record's own.
		return false
	}
	share := r.atHead(pull)
	for _, member := range share {
		for _, predecessor := range member.Predecessors {
			if pred, read := r.byPull[predecessor]; !read || !pred.Merged {
				// R16: an unread predecessor gives no new success either.
				return true
			}
		}
	}
	place := r.rank[number]
	for _, member := range share {
		if r.ready[member.Number] && r.rank[member.Number] < place {
			place = r.rank[member.Number]
		}
	}
	for _, other := range r.readyPulls {
		shared := slices.ContainsFunc(share, func(each sim.QueuePull) bool { return each.Number == other.Number })
		if shared || r.rank[other.Number] >= place {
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
	return r.heads[pull.Head]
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

// nextFact is the first moment after at at which a fact the window reads comes to it: a new
// head, a review, a check ending, a merge or a close of one of the pull requests given, at the
// run's moment at which that pull request's own work reaches it. A window holding a pull
// request back asks to be read again then, since no change of the queue would bring that fact
// to it. Work that stands still, or stops short of its next fact, reaches that fact at no
// moment of the clock: it is watched instead, each pull request of it named once.
func (x *recordIndex) nextFact(pulls []sim.QueuePull, at time.Time) (time.Time, []int) {
	if x == nil {
		return time.Time{}, nil
	}
	next := time.Time{}
	var watch []int
	clear(x.watched)
	for _, pull := range pulls {
		if pull.Merged {
			continue
		}
		reached := cmp.Or(pull.WorkAt, at)
		moments := x.moments[pull.Number]
		place := sort.Search(len(moments), func(i int) bool { return moments[i].After(reached) })
		if place == len(moments) {
			continue
		}
		if pull.WorkStill || (!pull.WorkStops.IsZero() && moments[place].After(pull.WorkStops)) {
			if !x.watched[pull.Number] {
				if x.watched == nil {
					x.watched = make(map[int]bool)
				}
				x.watched[pull.Number] = true
				watch = append(watch, pull.Number)
			}
			continue
		}
		comes := at.Add(moments[place].Sub(reached))
		if next.IsZero() || comes.Before(next) {
			next = comes
		}
	}
	return next, watch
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
