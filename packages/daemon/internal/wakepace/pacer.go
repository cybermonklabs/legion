package wakepace

import (
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"
)

// Queue is which of a Pacer's two queues a wake waits in.
type Queue int

const (
	// Second is the queue of every paced wake nothing marks: a rule resume, a catch-up, a
	// displaced relaunch. It is the zero value, so a wake goes ahead only when its caller says it
	// must.
	Second Queue = iota
	// First is the queue of the wakes that must not wait behind a backlog: the merger's start
	// after the owner's sign-off, a wake for a role with an Envoy message waiting, which Envoy
	// drops once its keep window ends, and the relaunch after a death charged to the role's own
	// process.
	First
)

const firstRun = 3

// String is the queue's name in a log line: "message" for First and "other" for Second. "message"
// is the first queue's name in the log, whichever wake waits there — the merger's start after the
// owner's sign-off and the relaunch after a charged death as well as a message wake — and the
// line a first-queue wake writes names that wake's reason beside it (supervise's WakeRanFields).
func (q Queue) String() string {
	switch q {
	case First:
		return "message"
	case Second:
		return "other"
	}
	return "Queue(" + strconv.Itoa(int(q)) + ")"
}

// Pacer is two queues in front of one Limiter. A Join takes the back of its queue, a Mark moves a
// Second place to the back of First, and an unspent kept position returns before every later join
// of its queue (KeptPlace.Rejoin). A returned place's let-out spends the position; its next Rejoin
// joins afresh. The limiter's token bucket gives the turns and so keeps the rate; the pacer
// decides only which waiting wake takes each turn. A turn goes to the head of First, except that
// while both queues hold places the turn after three First let-outs in a row goes to the head of
// Second: First takes three turns in a row and Second the fourth while both wait.
//
// A place that enters First — at its Join, a later Mark, or the return of a kept place
// (KeptPlace.Rejoin) — is let out within k+2+floor(k/3) turns of that entry, whatever Second
// holds, while it stays in First until its let-out. k counts the First let-outs ahead of it: those
// after that entry and strictly before its own let-out, returned kept places among them. A returned
// kept place goes ahead of every place of its queue whose original join came after its own, so it
// can delay a newer one. JoinedAt names the original join. Turns counts from that join within a
// daemon boot, or from the position's return after a restart.
//
// No rank orders either queue. Where a shared effective delivery rank orders a queue, a kept
// place's saved join sequence breaks ties only among the places of its own rank there, and a place
// of higher rank goes first.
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

	mu      sync.Mutex
	boot    int64
	queues  [2][]*Place
	run     int
	seq     uint64
	turns   int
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

// SetBoot names the daemon boot whose fresh joins this pacer orders.
func (p *Pacer) SetBoot(boot int64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.boot = boot
	for _, queue := range p.queues {
		for _, place := range queue {
			if place.boot == 0 && place.kept == nil {
				place.boot = boot
				place.turnBoot = boot
			}
		}
	}
}

// Place is one wake's place in a Pacer's queues, from its Join until it is let out or leaves.
type Place struct {
	pacer *Pacer

	queue      Queue
	state      placeState
	boot       int64
	turnBoot   int64
	seq        uint64
	joinedAt   time.Time
	kept       *keptToken
	joined     int
	passed     int
	left       int
	joinPassed int
	join       Joined
	wasAhead   bool
	let        Let
	release    func(Let)
}

type placeState int

const (
	stateWaiting placeState = iota
	stateLetOut
	stateGone
)

// Let is how a place was let out.
type Let struct {
	At        time.Time
	Queue     Queue
	Turns     int
	Late      time.Duration
	KeptPlace bool
	JoinedAt  time.Time
}

// Join takes a place at the back of q. On a pacer with both queues empty and no turn pending it
// reserves a turn, and when that turn is now — a fresh limiter, a burst still open, a bucket that
// refilled while nothing waited, the pacing off — the place is let out at once, which Bind and Let
// then report. Otherwise the place waits: the turn it reserved becomes the pending turn, or the
// turn already pending stands.
func (p *Pacer) Join(q Queue) *Place {
	return p.join(q, nil)
}

// KeptPlace is the position Keep gave up: its queue, boot, join sequence, time and turn.
// Copies and returned places share one token; its let-out spends that position.
type KeptPlace struct {
	pacer    *Pacer
	Queue    Queue
	JoinedAt time.Time
	seq      uint64
	boot     int64
	turnBoot int64
	joined   int
	token    *keptToken
}

type keptToken struct {
	spent bool
	live  *Place
}

// IsZero reports whether kept is the zero KeptPlace or its position has been spent.
func (kept KeptPlace) IsZero() bool {
	if kept.pacer == nil {
		return true
	}
	kept.pacer.mu.Lock()
	defer kept.pacer.mu.Unlock()
	return kept.token.spent
}

// SavedPlace is a kept position that can be stored with a claim.
type SavedPlace struct {
	Boot     int64     `json:"boot"`
	TurnBoot int64     `json:"turn_boot"`
	Sequence uint64    `json:"sequence"`
	Queue    Queue     `json:"queue"`
	JoinedAt time.Time `json:"joined_at"`
	Joined   int       `json:"joined"`
}

// Save returns the position while it is unspent, or nil once it has been spent.
func (kept KeptPlace) Save() *SavedPlace {
	if kept.pacer == nil {
		return nil
	}
	kept.pacer.mu.Lock()
	defer kept.pacer.mu.Unlock()
	if kept.token.spent {
		return nil
	}
	return &SavedPlace{Boot: kept.boot, TurnBoot: kept.turnBoot, Sequence: kept.seq, Queue: kept.Queue, JoinedAt: kept.JoinedAt, Joined: kept.joined}
}

// Restore binds a stored position to this pacer.
func (p *Pacer) Restore(saved SavedPlace) (KeptPlace, error) {
	if saved.Boot < 0 || saved.TurnBoot < 0 || saved.Sequence == 0 || (saved.Queue != First && saved.Queue != Second) ||
		saved.JoinedAt.IsZero() || saved.Joined < 0 {
		return KeptPlace{}, fmt.Errorf("invalid saved wake position")
	}
	return KeptPlace{pacer: p, boot: saved.Boot, turnBoot: saved.TurnBoot, seq: saved.Sequence, Queue: saved.Queue,
		JoinedAt: saved.JoinedAt, joined: saved.Joined, token: &keptToken{}}, nil
}

// Rejoin returns an unspent position in q, or in First if kept there, retaining its original join
// time and, within a boot, its turns. Any earlier returned place still waiting leaves first. The
// new place goes before the first later join of its queue, or at the back if none; a Mark can leave
// earlier joins behind it. Its Let names the return (Let.KeptPlace). A spent position instead joins
// afresh in q, as Join does. The spend check, departure and queue choice are one decision under mu.
func (kept KeptPlace) Rejoin(q Queue) *Place {
	return kept.pacer.join(q, &kept)
}

// ReplaceLaterBootPlace atomically replaces a waiting later-boot place with this saved position.
// A spent position, a place already let out, or a place from the same boot is left unchanged.
func (kept KeptPlace) ReplaceLaterBootPlace(carried *Place, q Queue) (*Place, bool) {
	if kept.pacer == nil || carried == nil || kept.pacer != carried.pacer {
		return nil, false
	}
	p := kept.pacer
	p.mu.Lock()
	defer p.mu.Unlock()
	if kept.token.spent || kept.boot >= carried.boot || carried.state != stateWaiting {
		return nil, false
	}
	if carried.queue == First {
		q = First
	}
	p.leave(carried)
	pl := &Place{pacer: p, queue: q}
	p.bindKept(pl, &kept)
	p.enqueue(pl)
	p.wait(pl)
	return pl, true
}

func (p *Pacer) bindKept(pl *Place, kept *KeptPlace) {
	if previous := kept.token.live; previous != nil {
		p.leave(previous)
	}
	if kept.Queue == First {
		pl.queue = First
	}
	pl.boot, pl.turnBoot, pl.seq, pl.joinedAt, pl.joined, pl.kept = kept.boot, kept.turnBoot, kept.seq, kept.JoinedAt, kept.joined, kept.token
	if kept.turnBoot != p.boot {
		pl.joined, pl.turnBoot = p.turns, p.boot
	}
	pl.kept.live = pl
}

func (p *Pacer) join(q Queue, kept *KeptPlace) *Place {
	now := p.now().Round(0)
	pl := &Place{pacer: p, queue: q}

	p.mu.Lock()
	if kept != nil && !kept.token.spent {
		p.bindKept(pl, kept)
	} else {
		p.seq++
		pl.boot, pl.turnBoot, pl.seq, pl.joinedAt, pl.joined = p.boot, p.boot, p.seq, now, p.turns
	}
	p.enqueue(pl)
	if p.held {
		p.wait(pl)
		p.mu.Unlock()
		return pl
	}
	turn := p.limiter.Reserve(now)
	if !turn.After(now) {
		p.letOut(pl, now, p.turns-pl.joined, 0)
		p.mu.Unlock()
		return pl
	}
	p.pending, p.held = turn, true
	p.wait(pl)
	p.mu.Unlock()

	p.at(turn, p.turn)
	return pl
}

func (p *Pacer) enqueue(pl *Place) {
	queue := p.queues[pl.queue]
	i := len(queue)
	if pl.kept != nil {
		if later := slices.IndexFunc(queue, func(other *Place) bool {
			return other.boot > pl.boot || other.boot == pl.boot && other.seq > pl.seq
		}); later >= 0 {
			i = later
		}
	}
	p.queues[pl.queue] = slices.Insert(queue, i, pl)
}

func (p *Pacer) wait(pl *Place) {
	pl.joinPassed = p.pass(pl)
	ahead, _ := p.ahead(pl)
	pl.join = Joined{Waited: true, Ahead: ahead, Due: p.dueAfter(ahead)}
}

func (p *Pacer) dueAfter(turns int) time.Time {
	return p.pending.Add(time.Duration(turns) * p.limiter.Pace())
}

func (p *Pacer) letOut(pl *Place, now time.Time, turns int, late time.Duration) {
	pl.let = Let{At: now, Queue: pl.queue, Turns: turns, Late: max(late, 0), KeptPlace: pl.kept != nil, JoinedAt: pl.joinedAt}
	if pl.kept != nil {
		pl.kept.spent, pl.kept.live = true, nil
	}
	queue := p.queues[pl.queue]
	queue[0] = nil
	p.queues[pl.queue] = queue[1:]
	pl.state = stateLetOut
	if pl.queue == First {
		p.run++
	} else {
		p.run = 0
	}
}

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
		p.letOut(pl, now, p.turns-pl.joined, now.Sub(p.pending))
		release, let, pl.release = pl.release, pl.let, nil
	}
	if len(p.queues[First])+len(p.queues[Second]) > 0 {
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

func share(first, second, run int) (Queue, bool) {
	switch {
	case first > 0 && (second == 0 || run < firstRun):
		return First, true
	case second > 0:
		return Second, true
	}
	return Second, false
}

func (p *Pacer) head() *Place {
	q, ok := share(len(p.queues[First]), len(p.queues[Second]), p.run)
	if !ok {
		return nil
	}
	return p.queues[q][0]
}

func (p *Pacer) ahead(pl *Place) (int, bool) {
	i := slices.Index(p.queues[pl.queue], pl)
	if i < 0 {
		return 0, false
	}
	first, second, run := len(p.queues[First]), len(p.queues[Second]), p.run
	for n := 0; ; n++ {
		q, _ := share(first, second, run)
		if q == pl.queue {
			if i == 0 {
				return n, true
			}
			i--
		}
		if q == First {
			first, run = first-1, run+1
		} else {
			second, run = second-1, 0
		}
	}
}

func (p *Pacer) remove(pl *Place) bool {
	q := p.queues[pl.queue]
	i := slices.Index(q, pl)
	if i < 0 {
		return false
	}
	p.queues[pl.queue] = slices.Delete(q, i, i+1)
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
//
// Every place still waiting that the share rule would have let out after it counts the leave, in
// either queue, since each of them had it ahead (Place.left): a wake that runs earlier than its
// join was told reads that count for the reason.
func (pl *Place) Leave() {
	p := pl.pacer
	p.mu.Lock()
	defer p.mu.Unlock()
	p.leave(pl)
}

func (p *Pacer) leave(pl *Place) bool {
	if pl.state != stateWaiting {
		return false
	}
	p.countLeave(pl)
	p.remove(pl)
	pl.state, pl.release = stateGone, nil
	if pl.kept != nil {
		pl.kept.live = nil
	}
	return true
}

func (p *Pacer) countLeave(pl *Place) {
	found := false
	p.walk(func(next *Place) {
		switch {
		case found:
			next.left++
		case next == pl:
			found = true
		}
	})
}

func (p *Pacer) walk(f func(*Place)) {
	var taken [2]int
	run := p.run
	for {
		q, ok := share(len(p.queues[First])-taken[First], len(p.queues[Second])-taken[Second], run)
		if !ok {
			return
		}
		next := p.queues[q][taken[q]]
		taken[q]++
		if q == First {
			run++
		} else {
			run = 0
		}
		f(next)
	}
}

func (p *Pacer) pass(pl *Place) int {
	passed, found := 0, false
	p.walk(func(next *Place) {
		switch {
		case found:
			next.passed++
			passed++
		case next == pl:
			found = true
		}
	})
	return passed
}

// Mark moves a place waiting in Second to the back of First, and reports whether it moved: false
// for a place in First already, let out, or gone. It is how a wake a later report marks — the
// listener's message for a claim already waiting — goes ahead without starting its wait again:
// its turns still count from its Join.
//
// The move counts through reorder: each place the share rule let out before it as the queues
// stood, and lets out after it once it has moved, counts the pass, as it does for a join (pass),
// and its Passes grows by that count; each place the share rule let out after it, and lets out
// before it once it has moved, counts the place it gave up ahead of that one (Place.left).
func (pl *Place) Mark() bool {
	p := pl.pacer
	p.mu.Lock()
	defer p.mu.Unlock()
	if pl.queue != Second || !slices.Contains(p.queues[Second], pl) {
		return false
	}
	p.reorder(pl, func() {
		p.remove(pl)
		pl.queue = First
		p.queues[First] = append(p.queues[First], pl)
	})
	return true
}

func (p *Pacer) reorder(pl *Place, move func()) {
	found := false
	p.walk(func(next *Place) {
		if next == pl {
			found = true
		}
		next.wasAhead = !found
	})
	move()
	found = false
	p.walk(func(next *Place) {
		switch {
		case next == pl:
			found = true
		case found && next.wasAhead:
			next.passed++
			pl.joinPassed++
		case !found && !next.wasAhead:
			next.left++
		}
		next.wasAhead = false
	})
}

// Keep gives up a waiting place and answers its position, or false for a place let out or gone.
// A returned place shares its position's token; a fresh place gets a new one. Like Leave it charges
// nothing, gives its turn to the next head and never calls its release. Later waiting places count
// the departure (countLeave); the position's return counts its passes as a join does (pass).
func (pl *Place) Keep() (KeptPlace, bool) {
	p := pl.pacer
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.leave(pl) {
		return KeptPlace{}, false
	}
	if pl.kept == nil {
		pl.kept = &keptToken{}
	}
	return KeptPlace{pacer: p, boot: pl.boot, turnBoot: pl.turnBoot, Queue: pl.queue, JoinedAt: pl.joinedAt, seq: pl.seq, joined: pl.joined, token: pl.kept}, true
}

// JoinedAt is the caller's now at the place's original join: for a returned kept place, the join
// of the place Keep gave up (Let.JoinedAt).
func (pl *Place) JoinedAt() time.Time {
	p := pl.pacer
	p.mu.Lock()
	defer p.mu.Unlock()
	return pl.joinedAt
}

// Passes is how many waiting places this one went ahead of as it took its place: the places of
// the other queue that the share rule lets out after it once it has joined, and for a returned
// kept place the later joins of its own queue too (pass). A Mark adds the places it passed on its
// way to the first queue (reorder).
func (pl *Place) Passes() int {
	p := pl.pacer
	p.mu.Lock()
	defer p.mu.Unlock()
	return pl.joinPassed
}

// Waited is what happened to this place's line after it joined: how many wakes went ahead of it
// (passed) and how many waiting ahead of it gave their place up (left). The two are what move a
// due time while the place itself does nothing, and the line a wake writes when it runs names
// them beside the due time its join was given (supervise's wakeRan).
func (pl *Place) Waited() (passed, left int) {
	p := pl.pacer
	p.mu.Lock()
	defer p.mu.Unlock()
	return pl.passed, pl.left
}

// Joined is how a place stood as it joined its queue, taken under the pacer's lock inside Join,
// before anything can let the place out: whether it waited, and for a place that did, the turns
// the share rule gave ahead of it and the moment those turns made its estimate. It is the due time
// a caller logs for the join and against which its run is later measured (supervise's wakeQueued
// and wakeRan, the daemon's catch-up let-out). A read after Join cannot stand in for it: the
// pending turn's timer may run before Join returns, on the joining goroutine or on another, and a
// place let out then estimates its let-out moment, which is not the moment its join was given,
// and reads as one the burst let out at once though it waited a turn.
//
// A place let out at its Join — a fresh limiter, a burst still open, a bucket that refilled, the
// pacing off — did not wait, and is the zero Joined.
type Joined struct {
	Waited bool
	Ahead  int
	Due    time.Time
}

// Joined is how this place stood as it joined its queue (Joined, the type).
func (pl *Place) Joined() Joined {
	p := pl.pacer
	p.mu.Lock()
	defer p.mu.Unlock()
	return pl.join
}

// Estimate is the moment the place is let out: its let-out moment once it is, and while it waits,
// the pending turn plus what one turn of the limiter costs for each turn the share rule, played
// over the queues as they stand, gives ahead of it. A turn costs the limiter's pace, the interval
// and the mean of its jitter (Limiter.Pace), because the estimate is read by an operator as the
// moment a role starts.
//
// It holds while the queues stand; a Join, a returned kept place, a Mark or a Leave moves it, and
// so does a turn whose timer comes late. The daemon logs each where it can see it: a join's own
// line (supervise's wakeQueued), a mark's (markMessage), and the passes, leaves and lateness a
// wake's line names when it runs (wakeRan). A place that left estimates the zero time.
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
	return p.dueAfter(n)
}

// Lengths is how many places each queue holds now, First then Second. The daemon writes both in
// the line of a wake that begins to wait (supervise's wakeQueued), so a reader of that line sees how
// long each queue stood beside the turns ahead of the wake.
func (p *Pacer) Lengths() (first, second int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.queues[First]), len(p.queues[Second])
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
