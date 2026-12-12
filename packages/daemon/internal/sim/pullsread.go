package sim

import (
	"slices"
	"sort"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// This file keeps the reading of a repository's pull requests that a merge rule asks for at a
// step of its queue (Queue.Pulls) from walking every pull request of the repository afresh at
// each step: a window of four days asks it tens of thousands of times over thousands of pull
// requests. Each pull request is read again only where something it reads has moved since the
// last step: the run's work on its issue (run.touch), its merge, the delivery order (run.ranks),
// the links of its issue's explicit merge order, and the clock, which moves the work of an issue
// that runs and the head of a pull request whose facts stand at the run's own moment. The rule
// learns which pull requests moved (Queue.PullsChanged), so it reads again only those, and every
// reading is the one a reading taken afresh at the run's moment would give.

// pullsReading is the pull requests of one repository as a merge rule last read them, in the
// record's order, and what the run reads them again by.
type pullsReading struct {
	pulls  []QueuePull
	issues []*issueRun
	// clockless says the pull request's facts stand at the run's own moment: one of another
	// project, or one whose issue the run runs no work of, whose WorkAt is the zero time. heads
	// is the head of each pull request as last read, with the span of the record's moments it
	// stands over (headSpan).
	clockless []bool
	heads     []headSpan
	// byIssue is the places of each issue's pull requests, by the issue's key, and byNumber the
	// places of each number.
	byIssue  map[string][]int
	byNumber map[int][]int
	// ranksGen is the reading of the delivery order the pull requests' places were read from
	// (queueRun.ranksGen), and rankOf and unranked that reading's places.
	ranksGen uint64
	rankOf   []int
	unranked int
	// headsDue is the run's moment at which the head of each pull request whose issue's work
	// moves on with the clock next changes, the earliest first, each entry standing while its
	// stamp is its pull request's (stamps). dirty is each issue the run has changed the work of
	// since the last step (run.touch), marked in touched.
	headsDue PlaceMoments
	stamps   []uint64
	dirty    []*issueRun
	touched  map[*issueRun]bool
	// headTimes is the moment of each head of each clockless pull request, in time order, and
	// headsRead how many of them the run's moment has reached.
	headTimes []PlaceMoment
	headsRead int
	// ordered is each pull request whose issue records an explicit merge order, read again at
	// each step since its links stand over spans of the record.
	ordered []int
	// changed is each pull request read again with a change since the rule last asked
	// (Queue.PullsChanged), marked in changedMark.
	changed     []int
	changedMark []bool
}

// PlaceMoment is one moment of the pull request at Place, read at Stamp.
type PlaceMoment struct {
	At    time.Time
	Place int
	Stamp uint64
}

// PlaceMoments is a heap of moments of pull requests, the earliest first.
type PlaceMoments []PlaceMoment

// Push puts moment on the heap.
func (m *PlaceMoments) Push(moment PlaceMoment) {
	*m = append(*m, moment)
	h := *m
	for at := len(h) - 1; at > 0; {
		parent := (at - 1) / 2
		if !h[at].At.Before(h[parent].At) {
			break
		}
		h[at], h[parent] = h[parent], h[at]
		at = parent
	}
}

// Pop takes the earliest moment off the heap, which holds one at least.
func (m *PlaceMoments) Pop() PlaceMoment {
	h := *m
	first, last := h[0], len(h)-1
	h[0] = h[last]
	h = h[:last]
	for at := 0; ; {
		child := 2*at + 1
		if child >= len(h) {
			break
		}
		if right := child + 1; right < len(h) && h[right].At.Before(h[child].At) {
			child = right
		}
		if !h[child].At.Before(h[at].At) {
			break
		}
		h[at], h[child] = h[child], h[at]
		at = child
	}
	*m = h
	return first
}

// headSpan is the head the record shows of a pull request at the moments from from up to but
// not including until, each bound standing where its flag says so: the head at a moment of that
// span is that head, by the order the record pushed its heads in. unsorted says the record's
// heads do not stand in time order, so each moment is read afresh (window.PullRequest.HeadAt).
type headSpan struct {
	sha      string
	from     time.Time
	until    time.Time
	hasFrom  bool
	hasUntil bool
	read     bool
	unsorted bool
}

// at is the head pull shows at at, read again only outside the span of the last reading.
func (s *headSpan) at(pull *window.PullRequest, at time.Time) string {
	if s.unsorted {
		return pull.HeadAt(at)
	}
	if s.read && (!s.hasFrom || !at.Before(s.from)) && (!s.hasUntil || at.Before(s.until)) {
		return s.sha
	}
	end := sort.Search(len(pull.Heads), func(i int) bool { return pull.Heads[i].At.After(at) })
	*s = headSpan{read: true, hasFrom: end > 0, hasUntil: end < len(pull.Heads)}
	if end > 0 {
		s.sha, s.from = pull.Heads[end-1].SHA, pull.Heads[end-1].At
	}
	if end < len(pull.Heads) {
		s.until = pull.Heads[end].At
	}
	return s.sha
}

// pulls is every pull request of the repository as a merge rule reads it at the run's moment:
// its head, its place in the delivery order the run's priority rule gives, whether the run has
// merged it, and the pull requests its issue records an explicit merge order behind.
func (r *run) pulls(queue *queueRun, repo *window.Repository) []QueuePull {
	if repo == nil {
		return nil
	}
	r.ranks(queue)
	p := &queue.reading
	if p.pulls == nil {
		r.readPulls(queue, repo)
		return p.pulls
	}
	if p.ranksGen != queue.ranksGen {
		p.rerank(queue)
	}
	for _, iss := range p.dirty {
		for _, place := range p.byIssue[iss.key] {
			r.readPull(queue, repo, place)
		}
	}
	p.dirty = p.dirty[:0]
	clear(p.touched)
	for len(p.headsDue) > 0 && !p.headsDue[0].At.After(r.now) {
		due := p.headsDue.Pop()
		if due.Stamp == p.stamps[due.Place] {
			r.readHead(queue, repo, due.Place)
		}
	}
	for p.headsRead < len(p.headTimes) && !p.headTimes[p.headsRead].At.After(r.now) {
		place := p.headTimes[p.headsRead].Place
		p.setHead(place, p.heads[place].at(&repo.PullRequests[place], r.now))
		p.headsRead++
	}
	for _, place := range p.ordered {
		if preds := r.predecessors(p.pulls[place].Issue, queue.ofIssue); !slices.Equal(preds, p.pulls[place].Predecessors) {
			p.pulls[place].Predecessors = preds
			p.change(place)
		}
	}
	return p.pulls
}

// readPulls reads every pull request of the repository for the first time, each of them a change
// the rule has still to read.
func (r *run) readPulls(queue *queueRun, repo *window.Repository) {
	p := &queue.reading
	size := len(repo.PullRequests)
	p.pulls = make([]QueuePull, size)
	p.issues = make([]*issueRun, size)
	p.clockless = make([]bool, size)
	p.heads = make([]headSpan, size)
	p.byIssue = make(map[string][]int, size)
	p.byNumber = make(map[int][]int, size)
	p.stamps = make([]uint64, size)
	p.changedMark = make([]bool, size)
	for place := range repo.PullRequests {
		pull := &repo.PullRequests[place]
		iss := r.issues[pull.Issue]
		p.pulls[place] = QueuePull{Number: pull.Number, Issue: pull.Issue, OtherProject: pull.OtherProject}
		p.issues[place] = iss
		p.clockless[place] = pull.OtherProject || iss == nil || len(iss.stages) == 0
		p.heads[place].unsorted = !slices.IsSortedFunc(pull.Heads, func(a, b window.PRHead) int { return a.At.Compare(b.At) })
		p.byIssue[pull.Issue] = append(p.byIssue[pull.Issue], place)
		p.byNumber[pull.Number] = append(p.byNumber[pull.Number], place)
		if p.clockless[place] {
			for _, head := range pull.Heads {
				if head.At.After(r.now) {
					p.headTimes = append(p.headTimes, PlaceMoment{At: head.At, Place: place})
				}
			}
		}
		if iss != nil && len(iss.in.Predecessors) > 0 {
			p.ordered = append(p.ordered, place)
		}
		p.pulls[place].Merged = queue.merged[pull.Number]
		r.readPull(queue, repo, place)
	}
	slices.SortStableFunc(p.headTimes, func(a, b PlaceMoment) int { return a.At.Compare(b.At) })
	p.rerank(queue)
	for _, place := range p.ordered {
		p.pulls[place].Predecessors = r.predecessors(p.pulls[place].Issue, queue.ofIssue)
	}
}

// readPull reads the work of the pull request at place again: the moment of the record its work
// stands at and how that work moves on with the clock, and the head it has reached.
func (r *run) readPull(queue *queueRun, repo *window.Repository, place int) {
	p := &queue.reading
	out := &p.pulls[place]
	iss := p.issues[place]
	out.WorkAt, out.WorkSince, out.WorkStill, out.WorkStops = time.Time{}, time.Time{}, false, time.Time{}
	if !p.clockless[place] {
		out.WorkAt, out.WorkSince, out.WorkStops = workClock(iss)
		out.WorkStill = out.WorkSince.IsZero()
	}
	p.stamps[place]++
	r.readHead(queue, repo, place)
	p.change(place)
}

// readHead reads the head the pull request at place has reached at the run's moment, and where
// its work moves on with the clock, the moment of the run its head next changes at: the moment
// its work reaches the next moment the record pushed a head at, where the work runs that far.
func (r *run) readHead(queue *queueRun, repo *window.Repository, place int) {
	p := &queue.reading
	pull, out := &repo.PullRequests[place], &p.pulls[place]
	reached := out.Reached(r.now)
	p.setHead(place, p.heads[place].at(pull, reached))
	if out.WorkSince.IsZero() {
		return
	}
	if !r.now.After(out.WorkSince) && !out.WorkStops.IsZero() && out.WorkStops.Before(out.WorkAt) {
		// Work that stood past the moment it runs on to stands at that moment from the next
		// instant of the clock on (ranOn).
		p.headsDue.Push(PlaceMoment{At: out.WorkSince.Add(1), Place: place, Stamp: p.stamps[place]})
		return
	}
	next := time.Time{}
	for _, head := range pull.Heads {
		if head.At.After(reached) && (next.IsZero() || head.At.Before(next)) {
			next = head.At
		}
	}
	if next.IsZero() || (!out.WorkStops.IsZero() && next.After(out.WorkStops)) {
		return
	}
	p.headsDue.Push(PlaceMoment{At: out.WorkSince.Add(next.Sub(out.WorkAt)), Place: place, Stamp: p.stamps[place]})
}

// setHead sets the head of the pull request at place, a change where it moved.
func (p *pullsReading) setHead(place int, head string) {
	if head != p.pulls[place].Head {
		p.pulls[place].Head = head
		p.change(place)
	}
}

// rerank reads each pull request's place in the delivery order again (queueRun.rankOf): a pull
// request of an issue the order does not place ranks last. Only the places of the issues the
// order moved change, unless the place of an issue it does not place changed.
func (p *pullsReading) rerank(queue *queueRun) {
	if p.rankOf == nil || p.unranked != queue.unranked {
		for place := range p.pulls {
			rank := queue.unranked
			if at, ranked := queue.rankedAt[p.issues[place]]; ranked {
				rank = queue.rankOf[at]
			}
			if rank != p.pulls[place].Rank {
				p.pulls[place].Rank = rank
				p.change(place)
			}
		}
	} else {
		for at, rank := range queue.rankOf {
			if rank != p.rankOf[at] {
				for _, place := range p.byIssue[queue.ranked[at].key] {
					p.pulls[place].Rank = rank
					p.change(place)
				}
			}
		}
	}
	p.rankOf = append(p.rankOf[:0], queue.rankOf...)
	p.unranked, p.ranksGen = queue.unranked, queue.ranksGen
}

// merge marks the pull requests of number merged.
func (p *pullsReading) merge(number int) {
	for _, place := range p.byNumber[number] {
		if !p.pulls[place].Merged {
			p.pulls[place].Merged = true
			p.change(place)
		}
	}
}

// touch notes that the run has changed the work of iss, whose pull requests the next step reads
// again.
func (p *pullsReading) touch(iss *issueRun) {
	if p.pulls == nil || p.touched[iss] {
		return
	}
	if p.touched == nil {
		p.touched = map[*issueRun]bool{}
	}
	p.touched[iss] = true
	p.dirty = append(p.dirty, iss)
}

// change notes the pull request at place among the changes the rule has still to read.
func (p *pullsReading) change(place int) {
	if !p.changedMark[place] {
		p.changedMark[place] = true
		p.changed = append(p.changed, place)
	}
}

// takeChanged is each pull request read again with a change since the last call, in the
// record's order, and forgets them.
func (p *pullsReading) takeChanged() []int {
	changed := p.changed
	slices.Sort(changed)
	for _, place := range changed {
		p.changedMark[place] = false
	}
	p.changed = p.changed[:0]
	return changed
}
