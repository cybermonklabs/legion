package wakepace

import (
	"slices"
	"strconv"
	"sync"
	"time"
)

// Class is the resolved-priority class of a paced wake.
type Class int

const (
	Below Class = iota
	P0
)

func (c Class) String() string {
	if c == P0 {
		return "p0"
	}
	return "below"
}

// Priority is the committed Dispatch observation the scheduler applied to a wake.
// ResolvedPriority uses Dispatch's names, P0 through P3, or "" for none.
type Priority struct {
	ResolvedPriority string
	Seq              int64
}

// Queue is which of a class's two queues a wake waits in.
type Queue int

const (
	// Second is the queue of every paced wake nothing marks: a rule resume, a catch-up, a
	// displaced relaunch. It is the zero value, so a wake goes ahead only when its caller says it
	// must.
	Second Queue = iota
	// First is the queue of the wakes that must not wait behind a backlog: a wake for a role with
	// an Envoy message waiting, which Envoy drops once its keep window ends, and the relaunch after
	// a death charged to the role's own process.
	First
)

// firstRun is how many First let-outs in a row the share lets run while Second holds a place. The
// turn after them is Second's, so First takes three turns in four while both queues wait, and
// Second, which holds the restart's backlog, still drains.
const firstRun = 3

// String is the queue's name in a log line: "message" for First, the queue of the wakes that carry
// one, and "other" for Second.
func (q Queue) String() string {
	switch q {
	case First:
		return "message"
	case Second:
		return "other"
	}
	return "Queue(" + strconv.Itoa(int(q)) + ")"
}

// Pacer holds First and Second queues in each of two classes, P0 and below P0, in front of one
// Limiter. The limiter's token bucket gives the turns and so keeps the rate; the pacer decides only
// which waiting wake takes each turn. While both classes wait, P0 takes three turns in a row and
// Below takes the fourth; a class alone takes every turn. Within each class, First takes three
// turns in a row and Second the fourth while both its queues wait.
//
// A place below P0 in First is let out within 4(k+2+floor(k/3)) total turns of the moment it
// entered First in its class: its join, a later message mark (Mark), or a change to that class
// (Reclassify). The bound holds while the place stays in that class and queue until its let-out,
// and k counts the First places of its class let out in that interval, returned kept places among
// them. A change of class starts the count again, so a place whose class changes before each of
// its turns has no bound. Below's Second queue gets at least one turn in 16 while all four queues
// wait.
//
// A turn's Let records the place's class, how many places of each class waited and how many P0
// let-outs ran in a row before the turn, its let-out moment, and the priority observation the
// place held. A returned kept place keeps its sequence and its original join time, and its Let
// says it was kept. JoinedAt and Turns always count from the place's original join, whatever moved
// it since; they are its record, not the start of the bound.
//
// The pacer reserves one turn at a time, the pending turn, and only while a place waits, so a
// waiting place has drawn no token: a message wake that passes it, or a Leave that drops it, moves
// no moment anyone was handed.
//
// A Pacer is safe for use from several goroutines. It holds no clock: now is the caller's, and at
// arms the caller's timer, so the daemon paces on its own clock and a test decides every turn.
type Pacer struct {
	limiter *Limiter
	now     func() time.Time
	at      func(time.Time, func())

	mu sync.Mutex
	// queues is indexed by Class, then Queue. Each class has its own queue run.
	queues [2][2][]*Place
	run    [2]int
	// p0Run counts every consecutive P0 let-out, including while Below is empty,
	// and resets at every Below let-out. Neither share rule banks extra credit.
	p0Run int
	seq   uint64
	// turns is how many turns have come, which is how a place counts the turns it waited.
	turns int
	// pending is the moment of the one turn reserved and not yet come, while held says one is. A
	// pending turn outlives a Leave that empties the queues: its token is drawn, so it comes and
	// lets out whoever waits then, or nobody.
	pending time.Time
	held    bool
}

// NewPacer builds a pacer over l. now is the caller's clock, and at arms a timer on it that calls f
// once the clock reaches the moment, at once when it already has, so a caller hands in the clock
// it already keeps. A limiter whose Interval is zero is the pacing off, and every place is then
// let out at its Join.
//
// The pacer never stops a timer it armed, so at answers nothing: a pending turn has drawn its
// token, and stopping it would give back nothing.
func NewPacer(l *Limiter, now func() time.Time, at func(time.Time, func())) *Pacer {
	return &Pacer{limiter: l, now: now, at: at}
}

// Place is one wake's place in a Pacer's queues, from its Join until it is let out or leaves.
type Place struct {
	pacer *Pacer

	// Every field below is the pacer's, read and written under its mu.
	class    Class
	queue    Queue
	priority Priority
	state    placeState
	seq      uint64
	joinedAt time.Time
	kept     bool
	// joined is the pacer's turns at the original Join, from which Turns counts.
	joined  int
	let     Let
	release func(Let)
}

// placeState is where a place is in its life: waiting in a queue, let out, or gone by a Leave.
type placeState int

const (
	stateWaiting placeState = iota
	stateLetOut
	stateGone
)

// Let is how a place was let out. The daemon also stores it, as the record of a catch-up's turn,
// in the outbox payload under paced_let (internal/record's Notice.PacedLet), so its JSON keys are a
// stored format: Class and Queue are stored as their integer values (Below 0 and P0 1, Second 0
// and First 1), and neither may be renumbered.
type Let struct {
	// At is the caller's now at the let-out, stripped of its monotonic reading as every moment the
	// limiter hands out is, so that it compares with what Estimate said.
	At time.Time `json:"at"`
	// Queue is the queue the place was let out of: First for a place Mark moved there.
	Queue Queue `json:"queue"`
	// Turns is how many turns came from the place's Join to its let-out, the turn that let it out
	// among them: 0 for a fresh place let out at Join. A kept place counts from its original join.
	Turns            int       `json:"turns"`
	Class            Class     `json:"class"`
	P0Waiting        int       `json:"p0_waiting"`
	BelowWaiting     int       `json:"below_waiting"`
	P0Run            int       `json:"p0_run"`
	ResolvedPriority string    `json:"resolved_priority"`
	PrioritySeq      int64     `json:"priority_seq"`
	KeptPlace        bool      `json:"kept_place"`
	JoinedAt         time.Time `json:"joined_at"`
}

// Join takes a place at the back of class's queue q, with the committed priority
// observation used by the scheduler. An idle pacer reserves its next turn and
// lets the place out immediately when that turn is already due.
func (p *Pacer) Join(class Class, q Queue, priority Priority) *Place {
	return p.join(class, q, priority, nil)
}

// KeptPlace is a waiting launch's memory-only position after a suspension or
// stop. Keeping removes the place without spending a turn; rejoining restores
// its sequence and original join time, in the issue's current class.
type KeptPlace struct {
	pacer    *Pacer
	Queue    Queue
	JoinedAt time.Time
	seq      uint64
	joined   int
}

func (kept KeptPlace) Rejoin(class Class, q Queue, priority Priority) *Place {
	return kept.pacer.join(class, q, priority, &kept)
}

func (p *Pacer) join(class Class, q Queue, priority Priority, kept *KeptPlace) *Place {
	now := p.now().Round(0)
	p.mu.Lock()
	p.seq++
	pl := &Place{pacer: p, class: class, queue: q, priority: priority,
		seq: p.seq, joinedAt: now, joined: p.turns}
	if kept != nil {
		pl.seq, pl.joinedAt, pl.joined, pl.kept = kept.seq, kept.JoinedAt, kept.joined, true
	}
	p.enqueue(pl)
	if p.held {
		p.mu.Unlock()
		return pl
	}
	turn := p.limiter.Reserve(now)
	if !turn.After(now) {
		p.letOut(pl, now, p.turns-pl.joined)
		p.mu.Unlock()
		return pl
	}
	p.pending, p.held = turn, true
	p.mu.Unlock()
	// at may call turn on this goroutine, so arm outside the lock.
	p.at(turn, p.turn)
	return pl
}

// waiting counts a class's two queues. The caller holds mu.
func (p *Pacer) waiting(class Class) int {
	return len(p.queues[class][First]) + len(p.queues[class][Second])
}

// enqueue puts pl in its class's queue: at the back, or, for a returned kept place, before the
// first place there that joined after its original join, so it goes before every later join of
// its class and queue. The caller holds mu.
func (p *Pacer) enqueue(pl *Place) {
	queue := p.queues[pl.class][pl.queue]
	i := len(queue)
	if pl.kept {
		if later := slices.IndexFunc(queue, func(other *Place) bool { return other.seq > pl.seq }); later >= 0 {
			i = later
		}
	}
	p.queues[pl.class][pl.queue] = slices.Insert(queue, i, pl)
}

// letOut lets pl out at now, turns turns after its original join: it records the turn's Let while
// pl still waits, so the Let counts the places that waited when the turn came, then takes pl off
// its queue and counts it in the class run and its class's queue run. The caller holds mu, and pl
// is the head of its queue.
func (p *Pacer) letOut(pl *Place, now time.Time, turns int) {
	pl.let = Let{At: now, Queue: pl.queue, Turns: turns, Class: pl.class,
		P0Waiting: p.waiting(P0), BelowWaiting: p.waiting(Below), P0Run: p.p0Run,
		ResolvedPriority: pl.priority.ResolvedPriority, PrioritySeq: pl.priority.Seq,
		KeptPlace: pl.kept, JoinedAt: pl.joinedAt}
	queue := p.queues[pl.class][pl.queue]
	queue[0] = nil
	p.queues[pl.class][pl.queue] = queue[1:]
	pl.state = stateLetOut
	if pl.class == P0 {
		p.p0Run++
	} else {
		p.p0Run = 0
	}
	if pl.queue == First {
		p.run[pl.class]++
	} else {
		p.run[pl.class] = 0
	}
}

// turn is the pending turn come, called on the goroutine of its timer. It lets out the head the
// share gives the turn to and, while a place still waits, reserves the next turn and arms its
// timer. A next turn that is already due — a burst still open, or a timer that fired late enough
// for the bucket to refill — is armed all the same, for a moment that has come, so it is a turn of
// its own on a timer of its own: each let-out's release then runs on its own goroutine under a
// clock that gives every timer one, and no wake waits for the launch of the wake let out a turn
// before it, which a machine's release holds its goroutine for. The next timer and the release
// are called once the lock is let go, so that a release may Join or Leave.
func (p *Pacer) turn() {
	now := p.now().Round(0)
	var (
		release func(Let)
		let     Let
		next    time.Time
		arm     bool
	)

	p.mu.Lock()
	p.held = false
	p.turns++
	if pl := p.head(); pl != nil {
		p.letOut(pl, now, p.turns-pl.joined)
		release, let, pl.release = pl.release, pl.let, nil
	}
	if p.waiting(P0)+p.waiting(Below) > 0 {
		next = p.limiter.Reserve(now)
		p.pending, p.held, arm = next, true, true
	}
	p.mu.Unlock()

	if arm {
		p.at(next, p.turn)
	}
	if release != nil {
		release(let)
	}
}

// share is the queue the share rule gives the coming turn to, given how many places First and
// Second hold and how many First let-outs ran in a row before it, and false when both are empty.
// It is the one statement of the rule: head lets out by it and ahead plays it forward.
func share(first, second, run int) (Queue, bool) {
	switch {
	case first > 0 && (second == 0 || run < firstRun):
		return First, true
	case second > 0:
		return Second, true
	}
	return Second, false
}

// classShare is the one class-selection rule, used by head and ahead.
func classShare(p0, below, run int) (Class, bool) {
	switch {
	case p0 > 0 && (below == 0 || run < firstRun):
		return P0, true
	case below > 0:
		return Below, true
	}
	return Below, false
}

// head is the place the coming turn goes to, the head of the queue the class share and then its
// class's queue share give the turn to, and nil when no place waits. It leaves the place in its
// queue: letOut takes it off. The caller holds mu.
func (p *Pacer) head() *Place {
	class, ok := classShare(p.waiting(P0), p.waiting(Below), p.p0Run)
	if !ok {
		return nil
	}
	q, _ := share(len(p.queues[class][First]), len(p.queues[class][Second]), p.run[class])
	return p.queues[class][q][0]
}

// ahead is how many turns the class share and each class's queue share, played forward over the
// queues as they stand, let out before the waiting place pl, and false when pl is not waiting. It
// plays them over counts, without copying the queues. The caller holds mu.
func (p *Pacer) ahead(pl *Place) (int, bool) {
	i := slices.Index(p.queues[pl.class][pl.queue], pl)
	if i < 0 {
		return 0, false
	}
	var counts [2][2]int
	for class := range counts {
		for q := range counts[class] {
			counts[class][q] = len(p.queues[class][q])
		}
	}
	runs, p0Run := p.run, p.p0Run
	for n := 0; ; n++ {
		class, _ := classShare(counts[P0][First]+counts[P0][Second], counts[Below][First]+counts[Below][Second], p0Run)
		q, _ := share(counts[class][First], counts[class][Second], runs[class])
		if class == pl.class && q == pl.queue {
			if i == 0 {
				return n, true
			}
			i--
		}
		counts[class][q]--
		if class == P0 {
			p0Run++
		} else {
			p0Run = 0
		}
		if q == First {
			runs[class]++
		} else {
			runs[class] = 0
		}
	}
}

// remove takes the waiting place pl off its queue, and is false when pl is not waiting. The caller
// holds mu.
func (p *Pacer) remove(pl *Place) bool {
	q := p.queues[pl.class][pl.queue]
	i := slices.Index(q, pl)
	if i < 0 {
		return false
	}
	p.queues[pl.class][pl.queue] = slices.Delete(q, i, i+1)
	return true
}

// Bind hands a waiting place the release to call when it is let out. Join and Bind are two calls so
// that a caller holds its place before its release can run.
//
// A place let out already — at its Join, or at a turn before this Bind — returns its Let and true,
// and release is never called: the caller goes on with the wake itself. A waiting place returns
// false, and release is called exactly once, when the place is let out, on the goroutine of the
// timer whose turn let it out and outside the pacer's lock, so that a release may Join or Leave.
// One turn lets out one place, so a release that takes long holds back no other place's.
// Bind may be called again while the place waits, as a machine does when it detaches a waiting
// wake and takes it up again later at the same place: the newer release replaces the earlier one,
// which is then never called. A place that left returns false, and release is never called.
func (pl *Place) Bind(release func(Let)) (Let, bool) {
	p := pl.pacer
	p.mu.Lock()
	defer p.mu.Unlock()
	switch pl.state {
	case stateLetOut:
		return pl.let, true
	case stateWaiting:
		pl.release = release
	}
	return Let{}, false
}

// Leave gives up a waiting place. Nothing is charged for it, since a waiting place has drawn no
// token, and the turn it would have taken goes to the next head; its release is never called. A
// Leave of a place let out already, or gone, does nothing: a release already on its way still
// runs, and Let says which came first.
func (pl *Place) Leave() {
	p := pl.pacer
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.remove(pl) {
		pl.state, pl.release = stateGone, nil
	}
}

// Mark moves a place waiting in Second to the back of First, and reports whether it moved: false
// for a place in First already, let out, or gone. It is how a wake a later report marks — the
// listener's message for a claim already waiting — goes ahead without starting its wait again:
// its turns still count from its Join.
func (pl *Place) Mark() bool {
	p := pl.pacer
	p.mu.Lock()
	defer p.mu.Unlock()
	if pl.queue != Second || !p.remove(pl) {
		return false
	}
	pl.queue = First
	p.queues[pl.class][First] = append(p.queues[pl.class][First], pl)
	return true
}

// Reclassify applies a committed priority observation to a waiting place, and reports whether the
// place still waits. A changed class puts it in the same queue of that class (enqueue): at the
// back, or, for a returned kept place, at its kept sequence, ahead of every later join there. An
// already-let-out place is immutable, even if its release has not yet run, and neither it nor one
// that left or was kept changes.
func (pl *Place) Reclassify(class Class, priority Priority) bool {
	p := pl.pacer
	p.mu.Lock()
	defer p.mu.Unlock()
	if pl.state != stateWaiting {
		return false
	}
	pl.priority = priority
	if class != pl.class {
		p.remove(pl)
		pl.class = class
		p.enqueue(pl)
	}
	return true
}

// Keep atomically removes a waiting place and returns its position. A let-out
// that won the lock first is spent and cannot be kept.
func (pl *Place) Keep() (KeptPlace, bool) {
	p := pl.pacer
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.remove(pl) {
		return KeptPlace{}, false
	}
	pl.state, pl.release = stateGone, nil
	return KeptPlace{pacer: p, Queue: pl.queue, JoinedAt: pl.joinedAt, seq: pl.seq, joined: pl.joined}, true
}

// Class is the place's current class, or its immutable let-out class.
func (pl *Place) Class() Class {
	p := pl.pacer
	p.mu.Lock()
	defer p.mu.Unlock()
	return pl.class
}

// JoinedAt is the original join time, including for a returned kept place.
func (pl *Place) JoinedAt() time.Time {
	p := pl.pacer
	p.mu.Lock()
	defer p.mu.Unlock()
	return pl.joinedAt
}

// Estimate is the moment the place is let out: its let-out moment once it is, and while it waits,
// the pending turn plus one interval for each turn the share rule, played over the queues as they
// stand, gives ahead of it. It holds while the queues stand and the pace is exact;
// a join, returned kept place, mark, reclassification, leave, jitter or late timer
// moves it. A place that left estimates the zero time.
func (pl *Place) Estimate() time.Time {
	p := pl.pacer
	p.mu.Lock()
	defer p.mu.Unlock()
	if pl.state == stateLetOut {
		return pl.let.At
	}
	n, ok := p.ahead(pl)
	if !ok {
		return time.Time{}
	}
	return p.pending.Add(time.Duration(n) * p.limiter.Interval())
}

// Before reports whether this waiting place would be let out before other under the share rule
// over the queues as they stand. It is false unless both wait in the same pacer.
func (pl *Place) Before(other *Place) bool {
	p := pl.pacer
	if other.pacer != p {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	mine, ok := p.ahead(pl)
	if !ok {
		return false
	}
	theirs, ok := p.ahead(other)
	return ok && mine < theirs
}

// Queue is the queue the place waits in, was let out of, or left.
func (pl *Place) Queue() Queue {
	p := pl.pacer
	p.mu.Lock()
	defer p.mu.Unlock()
	return pl.queue
}

// Let is how the place was let out, and false while it waits or once it left.
func (pl *Place) Let() (Let, bool) {
	p := pl.pacer
	p.mu.Lock()
	defer p.mu.Unlock()
	return pl.let, pl.state == stateLetOut
}
