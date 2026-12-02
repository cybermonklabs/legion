package queue

import (
	"maps"
	"slices"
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
}

// Step holds back each waiting pull request the window's order holds, and answers what the
// queue behind it does with the rest. While the window holds one back, it asks to be read again
// at the next moment a fact of the record it reads changes, since nothing of the queue itself
// would bring that fact to it.
func (w *WindowRule) Step(q sim.Queue, at time.Time) sim.MergeStep {
	held := false
	if len(q.Waiting) > 0 {
		q.Waiting, held = w.allows(q, at)
	}
	step := w.queue.Step(q, at)
	if held {
		if moment := nextFact(q.Record, at); !moment.IsZero() && (step.Next.IsZero() || moment.Before(step.Next)) {
			step.Next = moment
		}
	}
	return step
}

// allows is the pull requests of those waiting that the window lets into the queue now, and
// whether it holds any of them back.
func (w *WindowRule) allows(q sim.Queue, at time.Time) ([]sim.QueueEntry, bool) {
	verdicts := read(q, at)
	var allowed []sim.QueueEntry
	held := false
	for _, waiting := range q.Waiting {
		if verdicts.holds(q, waiting.PullRequest, at) {
			held = true
			continue
		}
		allowed = append(allowed, waiting)
	}
	return allowed, held
}

// reading is the window over one repository at one moment: every pull request the run knows of
// it, which of them are ready, and each one's effective delivery rank.
type reading struct {
	pulls  []sim.QueuePull
	byPull map[int]sim.QueuePull
	ready  map[int]bool
	rank   map[int]int
}

// read reads the window over the queue's repository at at.
func read(q sim.Queue, at time.Time) *reading {
	r := &reading{byPull: map[int]sim.QueuePull{}, ready: map[int]bool{}, rank: map[int]int{}}
	if q.Pulls != nil {
		r.pulls = q.Pulls()
	}
	queued := make(map[int]bool, len(q.Entries))
	for _, each := range q.Entries {
		queued[each.PullRequest] = true
	}
	for _, each := range r.pulls {
		r.byPull[each.Number] = each
		r.rank[each.Number] = each.Rank
		r.ready[each.Number] = !each.Merged && (queued[each.Number] || approved(q.Record, each, at))
	}
	for _, each := range r.pulls {
		if r.ready[each.Number] {
			r.lend(each.Number, each.Rank, map[int]bool{each.Number: true})
		}
	}
	return r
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
	for _, other := range r.pulls {
		shared := slices.ContainsFunc(share, func(each sim.QueuePull) bool { return each.Number == other.Number })
		if shared || !r.ready[other.Number] || r.rank[other.Number] >= place {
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
	var share []sim.QueuePull
	for _, each := range r.pulls {
		if each.Head == pull.Head && !each.Merged {
			share = append(share, each)
		}
	}
	return share
}

// approved says whether an approving review stands on the pull request's head and no check the
// repository requires has failed there (R2). The window holds no list of the checks a
// repository requires, so every run the record holds of that head is read as one. A review the
// record shows after at has not been given yet, and a dismissal or a request for changes by the
// same reviewer takes that reviewer's approval back.
func approved(record *window.Repository, pull sim.QueuePull, at time.Time) bool {
	if record == nil || pull.Head == "" {
		return false
	}
	var recorded *window.PullRequest
	for i := range record.PullRequests {
		if record.PullRequests[i].Number == pull.Number {
			recorded = &record.PullRequests[i]
			break
		}
	}
	if recorded == nil || came(recorded.Merged, at) || came(recorded.Closed, at) {
		return false
	}
	stands := map[string]string{}
	for _, review := range recorded.Reviews {
		if review.Head != pull.Head || review.At.After(at) {
			continue
		}
		switch state := strings.ToLower(review.State); state {
		case "approved", "changes_requested", "dismissed":
			stands[review.Actor] = state
		}
	}
	if !slices.Contains(slices.Sorted(maps.Values(stands)), "approved") {
		return false
	}
	for _, check := range recorded.Checks {
		if check.HeadSHA == pull.Head && came(check.Ended, at) && strings.EqualFold(check.Conclusion, "failure") {
			return false
		}
	}
	return true
}

// came says whether a moment the record holds has come by at.
func came(moment, at time.Time) bool {
	return !moment.IsZero() && !moment.After(at)
}

// nextFact is the first moment after at at which a fact the window reads changes: a new head, a
// review, a check ending, a merge or a close. A window holding a pull request back asks to be
// read again then, since no change of the queue would bring that fact to it.
func nextFact(record *window.Repository, at time.Time) time.Time {
	if record == nil {
		return time.Time{}
	}
	var next time.Time
	take := func(moment time.Time) {
		if moment.After(at) && (next.IsZero() || moment.Before(next)) {
			next = moment
		}
	}
	for _, pull := range record.PullRequests {
		for _, head := range pull.Heads {
			take(head.At)
		}
		for _, review := range pull.Reviews {
			take(review.At)
		}
		for _, check := range pull.Checks {
			take(check.Ended)
		}
		take(pull.Merged)
		take(pull.Closed)
	}
	return next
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
