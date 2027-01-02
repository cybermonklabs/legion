package wakepace

import (
	"fmt"
	"slices"
	"strconv"
	"sync"
	"time"
)

type Queue int

const (
	Second Queue = iota
	First
)

const firstRun = 3

func (q Queue) String() string {
	switch q {
	case First:
		return "message"
	case Second:
		return "other"
	}
	return "Queue(" + strconv.Itoa(int(q)) + ")"
}

type Pacer struct {
	limiter *Limiter
	now     func() time.Time
	at      func(time.Time, func())

	mu       sync.Mutex
	boot     int64
	queues   [2][]*Place
	run      int
	seq      uint64
	turns    int
	pending  time.Time
	held     bool
	timer    uint64
	capacity capacityState
}

func NewPacer(l *Limiter, now func() time.Time, at func(time.Time, func())) *Pacer {
	return &Pacer{limiter: l, now: now, at: at}
}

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

type Let struct {
	At        time.Time
	Queue     Queue
	Turns     int
	Late      time.Duration
	KeptPlace bool
	JoinedAt  time.Time
}

func (p *Pacer) Join(q Queue) *Place {
	return p.join(q, nil)
}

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

func (kept KeptPlace) IsZero() bool {
	if kept.pacer == nil {
		return true
	}
	kept.pacer.mu.Lock()
	defer kept.pacer.mu.Unlock()
	return kept.token.spent
}

type SavedPlace struct {
	Boot     int64     `json:"boot"`
	TurnBoot int64     `json:"turn_boot"`
	Sequence uint64    `json:"sequence"`
	Queue    Queue     `json:"queue"`
	JoinedAt time.Time `json:"joined_at"`
	Joined   int       `json:"joined"`
}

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

func (p *Pacer) Restore(saved SavedPlace) (KeptPlace, error) {
	if saved.Boot < 0 || saved.TurnBoot < 0 || saved.Sequence == 0 || (saved.Queue != First && saved.Queue != Second) ||
		saved.JoinedAt.IsZero() || saved.Joined < 0 {
		return KeptPlace{}, fmt.Errorf("invalid saved wake position")
	}
	return KeptPlace{pacer: p, boot: saved.Boot, turnBoot: saved.TurnBoot, seq: saved.Sequence, Queue: saved.Queue,
		JoinedAt: saved.JoinedAt, joined: saved.Joined, token: &keptToken{}}, nil
}

func (kept KeptPlace) Rejoin(q Queue) *Place {
	return kept.pacer.join(q, &kept)
}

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
	if p.held || p.capacity.hold != nil {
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
	p.held = true
	arm := p.schedule(turn)
	p.wait(pl)
	p.mu.Unlock()

	arm()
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
	if hold := p.capacity.hold; hold != nil {
		return hold.Until.Add(time.Duration(turns) * p.limiter.Pace())
	}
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

func (p *Pacer) schedule(at time.Time) func() {
	p.pending = at
	p.timer++
	timer := p.timer
	return func() { p.at(at, func() { p.turn(timer) }) }
}

func (p *Pacer) turn(timer uint64) {
	p.mu.Lock()
	if timer != p.timer {
		p.mu.Unlock()
		return
	}
	now := p.now().Round(0)
	head := p.head()
	ended := false
	if hold := p.capacity.hold; hold != nil {
		if now.Before(hold.Until) {
			arm := p.schedule(hold.Until)
			p.mu.Unlock()
			arm()
			return
		}
		if p.capacity.opening {
			p.capacity.closing = true
			p.mu.Unlock()
			return
		}
		p.capacity.hold = nil
		p.noteCapacityEvent(capacityEnded)
		ended = true
		p.limiter.resume(now)
		if head != nil {
			p.limiter.Reserve(now)
		}
	}
	var (
		release func(Let)
		let     Let
		arm     func()
	)
	if p.held || head != nil {
		p.turns++
	}
	p.held = false
	if head != nil {
		p.letOut(head, now, p.turns-head.joined, now.Sub(p.pending))
		release, let, head.release = head.release, head.let, nil
	}
	var rest []func()
	for ended && p.head() != nil {
		next := p.head()
		p.letOut(next, now, p.turns-next.joined, 0)
		free, out := next.release, next.let
		next.release = nil
		rest = append(rest, func() {
			if free != nil {
				free(out)
			}
		})
	}
	if p.head() != nil {
		p.held = true
		arm = p.schedule(p.limiter.Reserve(now))
	}
	p.mu.Unlock()

	if arm != nil {
		arm()
	}
	if ended {
		p.deliverCapacityEvents()
	}
	if release != nil {
		release(let)
	}
	for _, free := range rest {
		free()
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

func (pl *Place) JoinedAt() time.Time {
	p := pl.pacer
	p.mu.Lock()
	defer p.mu.Unlock()
	return pl.joinedAt
}

func (pl *Place) Passes() int {
	p := pl.pacer
	p.mu.Lock()
	defer p.mu.Unlock()
	return pl.joinPassed
}

func (pl *Place) Waited() (passed, left int) {
	p := pl.pacer
	p.mu.Lock()
	defer p.mu.Unlock()
	return pl.passed, pl.left
}

type Joined struct {
	Waited bool
	Ahead  int
	Due    time.Time
}

func (pl *Place) Joined() Joined {
	p := pl.pacer
	p.mu.Lock()
	defer p.mu.Unlock()
	return pl.join
}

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

func (p *Pacer) Lengths() (first, second int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.queues[First]), len(p.queues[Second])
}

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

func (pl *Place) Queue() Queue {
	p := pl.pacer
	p.mu.Lock()
	defer p.mu.Unlock()
	return pl.queue
}

func (pl *Place) Let() (Let, bool) {
	p := pl.pacer
	p.mu.Lock()
	defer p.mu.Unlock()
	return pl.let, pl.state == stateLetOut
}
