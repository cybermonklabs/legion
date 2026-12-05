package sim

import (
	"cmp"
	"math/bits"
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
	// (queueRun.ranksGen), and ranks that reading.
	ranksGen uint64
	ranks    map[string]int
	// moving is each pull request whose issue's work moves on with the clock, whose WorkAt and
	// head are read at each step from its work's clock (workClock), kept in clocks. dirty is each
	// issue the run has changed the work of since the last step (run.touch), marked in touched.
	moving  issueSet
	clocks  []workClockAt
	dirty   []*issueRun
	touched map[*issueRun]bool
	// headTimes is the moment of each head of each clockless pull request, in time order, and
	// headsRead how many of them the run's moment has reached.
	headTimes []placeMoment
	headsRead int
	// ordered is each pull request whose issue records an explicit merge order, read again at
	// each step since its links stand over spans of the record.
	ordered []int
	// changed is each pull request read again with a change since the rule last asked
	// (Queue.PullsChanged), marked in changedMark.
	changed     []int
	changedMark []bool
}

// workClockAt is how the run's clock moves the work of a pull request's issue (workClock).
type workClockAt struct {
	from, was, until time.Time
}

// placeMoment is one moment of the pull request at place.
type placeMoment struct {
	at    time.Time
	place int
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
	ranks := r.ranks(queue)
	p := &queue.reading
	if p.pulls == nil {
		r.readPulls(queue, repo, ranks)
		return p.pulls
	}
	if p.ranksGen != queue.ranksGen {
		p.rerank(queue, ranks)
	}
	for _, iss := range p.dirty {
		for _, place := range p.byIssue[iss.key] {
			r.readPull(queue, repo, place)
		}
	}
	p.dirty = p.dirty[:0]
	clear(p.touched)
	for place := 0; place < len(p.pulls); {
		word := p.moving[place>>6] >> (place & 63)
		if word == 0 {
			place = (place | 63) + 1
			continue
		}
		place += bits.TrailingZeros64(word)
		pull, out, clock := &repo.PullRequests[place], &p.pulls[place], &p.clocks[place]
		out.WorkAt = ranOn(clock.from, clock.was, r.now, clock.until)
		p.setHead(place, p.heads[place].at(pull, cmp.Or(out.WorkAt, r.now)))
		place++
	}
	for p.headsRead < len(p.headTimes) && !p.headTimes[p.headsRead].at.After(r.now) {
		place := p.headTimes[p.headsRead].place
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
func (r *run) readPulls(queue *queueRun, repo *window.Repository, ranks map[string]int) {
	p := &queue.reading
	size := len(repo.PullRequests)
	p.pulls = make([]QueuePull, size)
	p.issues = make([]*issueRun, size)
	p.clockless = make([]bool, size)
	p.heads = make([]headSpan, size)
	p.byIssue = make(map[string][]int, size)
	p.byNumber = make(map[int][]int, size)
	p.moving = newIssueSet(size)
	p.clocks = make([]workClockAt, size)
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
					p.headTimes = append(p.headTimes, placeMoment{at: head.At, place: place})
				}
			}
		}
		if iss != nil && len(iss.in.Predecessors) > 0 {
			p.ordered = append(p.ordered, place)
		}
		p.pulls[place].Merged = queue.merged[pull.Number]
		r.readPull(queue, repo, place)
		p.change(place)
	}
	slices.SortStableFunc(p.headTimes, func(a, b placeMoment) int { return a.at.Compare(b.at) })
	p.ranks, p.ranksGen = nil, queue.ranksGen
	p.rerank(queue, ranks)
	for _, place := range p.ordered {
		p.pulls[place].Predecessors = r.predecessors(p.pulls[place].Issue, queue.ofIssue)
	}
}

// readPull reads the work of the pull request at place again: the moment of the record its work
// stands at, how that work moves on, and the head it has reached.
func (r *run) readPull(queue *queueRun, repo *window.Repository, place int) {
	p := &queue.reading
	pull, out := &repo.PullRequests[place], &p.pulls[place]
	iss := p.issues[place]
	out.WorkAt, out.WorkStill, out.WorkStops = time.Time{}, false, time.Time{}
	if !p.clockless[place] {
		clock := &p.clocks[place]
		clock.from, clock.was, clock.until = workClock(iss)
		out.WorkAt = ranOn(clock.from, clock.was, r.now, clock.until)
		out.WorkStill, out.WorkStops = workRuns(iss)
	}
	if p.clockless[place] || out.WorkStill {
		p.moving.drop(place)
	} else {
		p.moving.add(place)
	}
	out.Head = p.heads[place].at(pull, cmp.Or(out.WorkAt, r.now))
	p.change(place)
}

// setHead sets the head of the pull request at place, a change where it moved.
func (p *pullsReading) setHead(place int, head string) {
	if head != p.pulls[place].Head {
		p.pulls[place].Head = head
		p.change(place)
	}
}

// rerank reads each pull request's place in the delivery order again from ranks: a pull request
// of an issue the order does not place ranks last. Only the places of the issues the order moved
// change, unless the issues it places changed.
func (p *pullsReading) rerank(queue *queueRun, ranks map[string]int) {
	whole := p.ranks == nil || len(p.ranks) != len(ranks)
	if !whole {
		for key := range ranks {
			if _, held := p.ranks[key]; !held {
				whole = true
				break
			}
		}
	}
	if whole {
		for place := range p.pulls {
			rank, ranked := ranks[p.pulls[place].Issue]
			if !ranked {
				rank = len(ranks)
			}
			if rank != p.pulls[place].Rank {
				p.pulls[place].Rank = rank
				p.change(place)
			}
		}
	} else {
		for _, iss := range queue.ranked {
			if rank := ranks[iss.key]; rank != p.ranks[iss.key] {
				for _, place := range p.byIssue[iss.key] {
					p.pulls[place].Rank = rank
					p.change(place)
				}
			}
		}
	}
	p.ranks, p.ranksGen = ranks, queue.ranksGen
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
