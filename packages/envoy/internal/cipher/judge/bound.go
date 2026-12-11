package judge

import (
	"sync"
	"time"

	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/clock"
)

// The bounds of one judge process (R3). A run takes one model-call slot for each key it asks
// before its first call and keeps them to its end, so modelSlots is also the most keys one
// request may ask the judge for. runsPerRequester bounds the runs in flight of one requester, the
// enrollment that made the request (wire.JudgeRequester.EnrollmentID), since the load the judge meets
// is a session asking again; queueLength bounds the requests that wait for a run, first in, first
// out, and queuedPerRequester how many of them one requester may hold.
const (
	modelSlots         = 8
	runsPerRequester   = 2
	queueLength        = 16
	queuedPerRequester = 2
)

// The bounds a request can meet before any run of it starts are wire's (wire.BoundKeys,
// wire.BoundQueue, wire.BoundRequesterQueue and wire.BoundHold), as its hand-over verdict names
// them: a request with more keys for the judge than modelSlots, one that found the queue holding
// queueLength, one whose requester already holds queuedPerRequester places in the queue, and one
// that cannot start with runBudget of its hold left, on offer or when the queue is walked.

// request is one request the judge holds, as a run and the scheduler read it: the held answer's
// record (wire.JudgeHeldRecord), and the names of it that need a decision, the judge keys the judge
// decides, in names' order. The rest are keys the session gets at once, which the grant releases
// beside them.
type request struct {
	wire.JudgeHeldRecord
	decided []string
}

// newRequest is rec as a run reads it: its decided names are those its check facts mark decided.
func newRequest(rec wire.JudgeHeldRecord) request {
	p := request{JudgeHeldRecord: rec}
	for _, facts := range rec.Checks {
		if facts.Decided {
			p.decided = append(p.decided, facts.Name)
		}
	}
	return p
}

// scheduler decides, for each request offered to one judge process, whether a run of it starts
// now, waits in the queue, or goes to its person at once, and starts the queued runs as the
// running ones end (the plan's state table "The scheduler"). It runs nothing itself: start begins
// a run and handOver posts a hand-over verdict, each on a goroutine of its own, so neither an offer
// nor the end of a run waits on Dispatch, the model or cipherd.
type scheduler struct {
	clock clock.Clock
	// start begins one run of p, which waited in the queue when queued is set, and calls done
	// once, at the run's end, which frees what the run holds.
	start func(p request, queued bool, done func())
	// handOver posts p's hand-over verdict, naming the bound p met.
	handOver func(p request, bound string)
	// slots are the model-call slots: a run takes one for each key before it starts
	// (tryStart) and gives them back at its end (done).
	slots *semaphore.Weighted

	mu sync.Mutex
	// running is how many runs of each requester are in flight.
	running map[string]int
	// queue is the requests that wait for a run, oldest first, and queued how many of them
	// each requester holds.
	queue  []request
	queued map[string]int
	// seen is each record offered while its hold lasts, keyed by the record and the hold's end,
	// so a record is taken once for a hold: started, queued or handed over.
	seen map[heldRecord]struct{}
}

// heldRecord is one record under one hold: its id, and the hold's end on the database's clock
// (wire.JudgeHeldRecord.HoldEnds) in UTC and with no monotonic reading, so two readings of one moment
// are one key.
type heldRecord struct {
	record string
	ends   time.Time
}

func newScheduler(c clock.Clock, start func(request, bool, func()), handOver func(request, string)) *scheduler {
	return &scheduler{
		clock: c, start: start, handOver: handOver,
		slots:   semaphore.NewWeighted(modelSlots),
		running: map[string]int{}, queued: map[string]int{}, seen: map[heldRecord]struct{}{},
	}
}

// step is one thing the scheduler decided to do, which it does once it has let go of its lock: a
// run to start, or a hand-over to write.
type step struct {
	p      request
	start  bool
	queued bool
	bound  string
}

// offer is one request cipherd holds for the judge, as a poll of the held answer read it. A record
// already taken under the same hold is nothing, however many polls answer it; else, in order: a
// request with more keys for the judge than modelSlots, or with less than runBudget of its hold
// left, goes to its person; one whose run can start, starts; and one that cannot waits in the
// queue, unless the queue is full or its requester already holds its places there, and then it
// goes to its person. The queue is walked first (walk), so no request starts before an older one
// that could.
func (s *scheduler) offer(p request) {
	s.mu.Lock()
	now := s.clock.Now()
	for held := range s.seen {
		if !held.ends.After(now) {
			delete(s.seen, held)
		}
	}
	key := heldRecord{record: p.RecordID, ends: p.HoldEnds.UTC().Round(0)}
	if _, taken := s.seen[key]; taken {
		s.mu.Unlock()
		return
	}
	s.seen[key] = struct{}{}
	steps := s.walk(now)
	switch {
	case len(p.decided) > modelSlots:
		steps = append(steps, step{p: p, bound: wire.BoundKeys})
	case p.HoldEnds.Sub(now) < runBudget:
		steps = append(steps, step{p: p, bound: wire.BoundHold})
	case s.tryStart(p):
		steps = append(steps, step{p: p, start: true})
	case len(s.queue) >= queueLength:
		steps = append(steps, step{p: p, bound: wire.BoundQueue})
	case s.queued[p.Requester.EnrollmentID] >= queuedPerRequester:
		steps = append(steps, step{p: p, bound: wire.BoundRequesterQueue})
	default:
		s.queue = append(s.queue, p)
		s.queued[p.Requester.EnrollmentID]++
	}
	s.mu.Unlock()
	s.take(steps)
}

// done is the end of p's run: it gives back p's slots and its requester's run, and walks the
// queue, which starts the oldest queued requests that can start now.
func (s *scheduler) done(p request) {
	s.mu.Lock()
	s.slots.Release(int64(len(p.decided)))
	if s.running[p.Requester.EnrollmentID]--; s.running[p.Requester.EnrollmentID] <= 0 {
		delete(s.running, p.Requester.EnrollmentID)
	}
	steps := s.walk(s.clock.Now())
	s.mu.Unlock()
	s.take(steps)
}

// walk goes through the queue, oldest first, and answers what it decided for each request it took
// out: one whose hold has ended leaves with nothing written, since the request is its person's
// already; one with less than runBudget of its hold left goes to its person; one whose run can
// start starts; and every other stays, in its place. The next is tried after each, so a request
// that cannot start holds back none behind it that can. s.mu is held.
func (s *scheduler) walk(now time.Time) []step {
	var steps []step
	kept := s.queue[:0]
	for _, q := range s.queue {
		switch left := q.HoldEnds.Sub(now); {
		case left <= 0:
		case left < runBudget:
			steps = append(steps, step{p: q, bound: wire.BoundHold})
		case s.tryStart(q):
			steps = append(steps, step{p: q, start: true, queued: true})
		default:
			kept = append(kept, q)
			continue
		}
		if s.queued[q.Requester.EnrollmentID]--; s.queued[q.Requester.EnrollmentID] <= 0 {
			delete(s.queued, q.Requester.EnrollmentID)
		}
	}
	clear(s.queue[len(kept):])
	s.queue = kept
	return steps
}

// tryStart takes, for p's run, its requester's run and one model-call slot for each key it asks,
// and answers whether it could: a requester with runsPerRequester runs in flight, or fewer slots
// free than p has keys, takes nothing. s.mu is held.
func (s *scheduler) tryStart(p request) bool {
	if s.running[p.Requester.EnrollmentID] >= runsPerRequester {
		return false
	}
	if !s.slots.TryAcquire(int64(len(p.decided))) {
		return false
	}
	s.running[p.Requester.EnrollmentID]++
	return true
}

// take does what offer, done and walk decided, with s.mu let go.
func (s *scheduler) take(steps []step) {
	for _, st := range steps {
		if st.start {
			p := st.p
			s.start(p, st.queued, func() { s.done(p) })
			continue
		}
		s.handOver(st.p, st.bound)
	}
}

// waiting is how many requests wait in the queue now.
func (s *scheduler) waiting() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.queue)
}
