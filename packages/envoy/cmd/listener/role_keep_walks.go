package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
)

const (
	keptSearchReach    = 20_000
	keptSearchMessages = 200

	keptWalkLeaderRecheck = time.Second
	keptWalkRestartPause  = time.Second
	keptWalkLeaderWait    = 10 * time.Second
)

func startKeptRoleWalks(ctx context.Context, cfg listenerDeliveryHandlerConfig, interval, phase time.Duration) <-chan struct{} {
	if cfg.edge != nil {
		return endedKeptRoleLoop()
	}
	walks, clk := &cfg.roleKeepDrains.walks, cfg.clk()
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := clk.NewTimer(untilPhase(clk.Now(), interval, phase))
		defer func() { tick.Stop() }()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C():
				tick = clk.NewTimer(untilPhase(clk.Now(), interval, phase))
				if !walks.sweepComesDue() {
					continue
				}
			case <-walks.asked:
			}
			if !walks.rested(ctx, clk) {
				return
			}
			walkForClaims(ctx, cfg)
			if term, sweep := walks.nextSweep(); term != nil {
				if walk, walked := walkKeptRoles(ctx, cfg, &sweep); walk != nil {
					walks.handToSweep(term, keptSweepPass{sweep: sweep, walk: walk, walked: walked})
				}
			}
			if countUnreadKept(ctx, cfg) {
				walks.sweepAgain()
			}
		}
	}()
	return done
}

type walkedKeptCopy struct {
	bus.KeptPosition
	window time.Duration
}

type keptCopyWalk struct {
	lanes   map[string]map[time.Duration][]walkedKeptCopy
	cursors map[string][]uint64
	copies  int
	last    walkedKeptCopy
	began   uint64
	from    uint64
	through uint64
	until   uint64
	end     bus.KeptPosition
	leader  bus.StreamLeader
	running bool
}

func (w *keptCopyWalk) endStands(ctx context.Context, client *bus.Client) bool {
	_, stands, err := client.KeptMessageAt(bus.WithUnreadableUnreported(ctx), w.end)
	return err == nil && stands
}

type keptWalks struct {
	mu          sync.Mutex
	asked       chan struct{}
	wanted      uint64
	wantedWhole uint64
	serving     uint64
	walks       []*keptCopyWalk
	failed      bool
	news        map[string]chan struct{}
	unbegun     bus.StreamLeader
	rests       time.Time
	term        *keptSweepTerm

	led         keptUnderLeader
	known       keptOnStream
	notes       int
	reopened    bool
	uncounted   bool
	lookedAgain bool
}

type keptSweepTerm struct {
	sweep        keptRoleSweep
	walked       chan keptSweepPass
	due, passing bool
}

type keptSweepPass struct {
	sweep  keptRoleSweep
	walk   *keptCopyWalk
	walked bool
}

func (w *keptWalks) startTerm() *keptSweepTerm {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.term = &keptSweepTerm{sweep: *newKeptRoleSweep(), walked: make(chan keptSweepPass, 1)}
	return w.term
}

func (w *keptWalks) endTerm(term *keptSweepTerm) {
	w.mu.Lock()
	if w.term == term {
		w.term = nil
	}
	w.mu.Unlock()
	for range cap(term.sweep.slots) {
		term.sweep.slots <- struct{}{}
	}
}

func (w *keptWalks) sweepComesDue() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lookedAgain = false
	return w.dueLocked()
}

func (w *keptWalks) dueLocked() bool {
	if w.term == nil {
		return false
	}
	w.term.due = true
	return !w.term.passing
}

func (w *keptWalks) sweepAgain() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.dueLocked() {
		w.wake()
	}
}

func (w *keptWalks) nextSweep() (*keptSweepTerm, keptRoleSweep) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.term == nil || !w.term.due || w.term.passing {
		return nil, keptRoleSweep{}
	}
	w.term.due = false
	return w.term, w.term.sweep
}

func (w *keptWalks) handToSweep(term *keptSweepTerm, pass keptSweepPass) {
	w.mu.Lock()
	defer w.mu.Unlock()
	term.passing = true
	term.walked <- pass
}

func (w *keptWalks) swept(term *keptSweepTerm, sweep keptRoleSweep) {
	w.mu.Lock()
	defer w.mu.Unlock()
	term.sweep, term.passing = sweep, false
	if term.due {
		w.wake()
	}
}

func (w *keptWalks) wake() {
	select {
	case w.asked <- struct{}{}:
	default:
	}
}

func (w *keptWalks) rest(clk clock.Clock, pause time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.rests = clk.Now().Add(pause)
}

func (w *keptWalks) rested(ctx context.Context, clk clock.Clock) bool {
	w.mu.Lock()
	wait := w.rests.Sub(clk.Now())
	w.mu.Unlock()
	return wait <= 0 || clk.Sleep(ctx, wait) == nil
}

func (w *keptWalks) ask(awaited *keptWalkAwaited) {
	w.mu.Lock()
	defer w.mu.Unlock()
	select {
	case <-awaited.news:
		return
	default:
	}
	if awaited.from == 0 || w.serving != 0 && w.serving <= awaited.from {
		return
	}
	w.wantLocked(awaited.from, awaited.whole)
}

func (w *keptWalks) wantLocked(from uint64, whole bool) {
	wanted := &w.wanted
	if whole {
		wanted = &w.wantedWhole
	}
	if *wanted == 0 || from < *wanted {
		*wanted = from
	}
	w.wake()
}

func (w *keptWalks) askWaits(clk clock.Clock) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return (w.wanted != 0 || w.wantedWhole != 0) && !clk.Now().Before(w.rests)
}

func (w *keptWalks) takeAsk() (from, below uint64, whole bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	wanted := &w.wanted
	if whole = w.wantedWhole != 0; whole {
		wanted = &w.wantedWhole
	}
	from, below, *wanted = *wanted, w.serving, 0
	if from == 0 || below != 0 && below <= from {
		return 0, 0, false
	}
	select {
	case <-w.asked:
	default:
	}
	if w.wanted != 0 {
		w.wake()
	}
	w.serving = from
	return from, below, whole
}

func (w *keptWalks) ends(leader bus.StreamLeader) []bus.KeptPosition {
	w.mu.Lock()
	defer w.mu.Unlock()
	var ends []bus.KeptPosition
	for _, walk := range w.walks {
		if walk.leader.Is(leader) && !slices.Contains(ends, walk.end) {
			ends = append(ends, walk.end)
		}
	}
	return ends
}

func (w *keptWalks) addLocked(walk *keptCopyWalk) {
	w.walks = append(w.walks, walk)
	slices.SortStableFunc(w.walks, func(a, b *keptCopyWalk) int { return cmp.Compare(a.from, b.from) })
}

// begin begins a walk at the sweep's start. Where the walks found the stream answering again, or a
// new leader (beginLocked), it resets the sweep first, so the walk reads every kept copy again.
func (w *keptWalks) begin(sweep *keptRoleSweep, end bus.KeptPosition, leader bus.StreamLeader) *keptCopyWalk {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.walks = slices.DeleteFunc(w.walks, func(walk *keptCopyWalk) bool { return !walk.leader.Is(leader) })
	w.leadLocked(leader)
	if w.reopened {
		sweep.reset()
		w.reopened = false
	}
	return w.startLocked(sweep.from, end, leader)
}

// beginAt begins a sweep pass's walk at from, the start the pass chose (walkStart). A pass that
// found the stream answering again (openedAgain, acted) walks every kept copy from the stream's
// start itself, so the walk it begins ends that reopening. One the walks learn of here (a new
// leader, beginLocked) stays for the next pass, unless this walk too begins at the stream's start:
// it then reads every kept copy again, and ends the reopening as main's begin does. A walk from the
// stream's start that a new leader cuts short leaves it standing again (keepReopened).
func (w *keptWalks) beginAt(from uint64, end bus.KeptPosition, leader bus.StreamLeader, acted bool) *keptCopyWalk {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.walks = slices.DeleteFunc(w.walks, func(walk *keptCopyWalk) bool { return !walk.leader.Is(leader) })
	if acted {
		w.reopened = false
	}
	w.leadLocked(leader)
	if from == 0 {
		w.reopened = false
	}
	return w.startLocked(from, end, leader)
}

func (w *keptWalks) startLocked(from uint64, end bus.KeptPosition, leader bus.StreamLeader) *keptCopyWalk {
	if w.led.closed != end.Sequence {
		w.led.closed = 0
	}
	walk := &keptCopyWalk{began: from, from: from, through: max(from, 1) - 1, until: end.Sequence, end: end, leader: leader}
	if leader.Name == "" {
		w.endLocked(true)
		return walk
	}
	walk.running, w.failed = true, false
	w.addLocked(walk)
	return walk
}

func (w *keptWalks) beginForClaims(from, below, first uint64, whole bool, end bus.KeptPosition, left []bus.KeptPosition, leader bus.StreamLeader) []*keptCopyWalk {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.walks = slices.DeleteFunc(w.walks, func(walk *keptCopyWalk) bool {
		return !walk.leader.Is(leader) || slices.Contains(left, walk.end) || !walk.running && walk.through < first
	})
	w.leadLocked(leader)
	for i, walk := range w.walks {
		if !walk.running && walk.end != end {
			moved := *walk
			moved.end = end
			w.walks[i] = &moved
		}
	}
	through := end.Sequence
	if below != 0 {
		through = below - 1
	}
	var stretches []*keptCopyWalk
	stretch := func(from, until uint64) {
		if from <= until {
			stretches = append(stretches, &keptCopyWalk{began: from, from: from, through: from - 1, until: until, end: end, leader: leader, running: true})
		}
	}
	starts := func(walk *keptCopyWalk) uint64 {
		if whole {
			return walk.began
		}
		return walk.from
	}
	next := from
	for _, walk := range slices.SortedStableFunc(slices.Values(w.walks), func(a, b *keptCopyWalk) int { return cmp.Compare(starts(a), starts(b)) }) {
		if walk.through < next {
			continue
		}
		if starts(walk) > next {
			stretch(next, min(starts(walk)-1, through))
		}
		next = walk.through + 1
	}
	stretch(next, through)
	for _, walk := range stretches {
		w.addLocked(walk)
	}
	return stretches
}

func (w *keptWalks) found(walk *keptCopyWalk, stored bus.StoredMessage) {
	w.mu.Lock()
	defer w.mu.Unlock()
	walk.through = stored.Sequence
	lane, ok := keptLaneOf(stored.Subject)
	if !ok {
		if walk.cursors == nil {
			walk.cursors = make(map[string][]uint64)
		}
		walk.cursors[stored.Subject] = append(walk.cursors[stored.Subject], stored.Sequence)
		return
	}
	walk.last = walkedKeptCopy{KeptPosition: bus.KeptPosition{Sequence: stored.Sequence, Stored: stored.Time}, window: bus.KeptCopyWindow(stored, listenerRoleKeepWindow)}
	walk.copies++
	if walk.lanes == nil {
		walk.lanes = make(map[string]map[time.Duration][]walkedKeptCopy)
	}
	lanes := walk.lanes[lane.role]
	if lanes == nil {
		lanes = make(map[time.Duration][]walkedKeptCopy)
		walk.lanes[lane.role] = lanes
	}
	lanes[lane.keepFor] = append(lanes[lane.keepFor], walk.last)
	if news := w.news[lane.role]; news != nil {
		close(news)
		delete(w.news, lane.role)
	}
}

func (w *keptWalks) reached(walk *keptCopyWalk, seq uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	walk.through = seq
}

func (w *keptWalks) finish(walk *keptCopyWalk) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.unbegun = bus.StreamLeader{}
	w.replaceFormerLocked(walk)
	w.endLocked(walk.leader.Name == "")
}

func (w *keptWalks) fail(walk *keptCopyWalk, followed bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.replaceFormerLocked(walk)
	w.endLocked(!followed)
}

// replaceFormerLocked drops every former walk that got no further than walk, as main's #15424 does.
// The sweep's walk begins past the stretch its last pass walked, so it also replaces that pass's
// walk: the sweep keeps one walk, and one end for a claim to read (stretchesForClaims). A claim
// below the sweep's walk reads the copies its index names, then main's bounded search.
func (w *keptWalks) replaceFormerLocked(walk *keptCopyWalk) {
	if slices.Contains(w.walks, walk) {
		w.walks = slices.DeleteFunc(w.walks, func(former *keptCopyWalk) bool { return former != walk && former.through <= walk.through })
	}
}

func (w *keptWalks) served(stretches []*keptCopyWalk, below uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stopLocked(stretches)
	w.unbegun, w.failed = bus.StreamLeader{}, false
	if below == 0 {
		w.serving = 0
	}
	w.tellLocked()
}

func (w *keptWalks) unserved(stretches []*keptCopyWalk, below uint64, whole, again bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stopLocked(stretches)
	from := w.serving
	w.serving = below
	if again {
		w.wantLocked(from, whole)
		return
	}
	w.failed = true
	w.tellLocked()
}

func (w *keptWalks) walksAgain(ctx context.Context, cfg listenerDeliveryHandlerConfig, under bus.StreamLeader) bool {
	leader, err := streamLeaderNow(ctx, cfg)
	if err != nil {
		return true
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if under.Name == "" {
		under, w.unbegun = w.unbegun, leader
	} else {
		w.unbegun = bus.StreamLeader{}
	}
	return leader.Name != "" && !leader.Is(under)
}

func (w *keptWalks) endLocked(failed bool) {
	w.failed = failed
	w.stopLocked(w.walks)
	w.tellLocked()
}

func (w *keptWalks) stopLocked(walks []*keptCopyWalk) {
	for _, walk := range walks {
		walk.running = false
	}
	w.walks = slices.DeleteFunc(w.walks, func(walk *keptCopyWalk) bool { return !walk.running && walk.through < max(walk.from, 1) })
}

func (w *keptWalks) tellLocked() {
	for _, news := range w.news {
		close(news)
	}
	clear(w.news)
}

type keptWalkPart struct {
	walk                 *keptCopyWalk
	copies               []walkedKeptCopy
	began, from, through uint64
	newestCursor         uint64
	running              bool
}

type keptWalkView struct {
	parts []keptWalkPart
	led   keptUnderLeader
	alone bool
	news  <-chan struct{}
}

func (w *keptWalks) view(lane keptLane, after uint64) keptWalkView {
	w.mu.Lock()
	defer w.mu.Unlock()
	view := keptWalkView{led: w.led, alone: w.failed && w.serving == 0, parts: make([]keptWalkPart, 0, len(w.walks))}
	for _, walk := range w.walks {
		copies, newestCursor := walk.lanes[lane.role][lane.keepFor], uint64(0)
		if cursors := walk.cursors[lane.cursorSubject()]; len(cursors) != 0 {
			newestCursor = cursors[len(cursors)-1]
		}
		next := slices.IndexFunc(copies, func(c walkedKeptCopy) bool { return c.Sequence > after })
		if next < 0 {
			next = len(copies)
		}
		view.alone = view.alone && !walk.running
		view.parts = append(view.parts, keptWalkPart{walk: walk, copies: copies[next:len(copies):len(copies)],
			began: walk.began, from: walk.from, through: walk.through, newestCursor: newestCursor, running: walk.running})
	}
	news := w.news[lane.role]
	if news == nil {
		if w.news == nil {
			w.news = make(map[string]chan struct{})
		}
		news = make(chan struct{})
		w.news[lane.role] = news
	}
	view.news = news
	return view
}

func (v keptWalkView) reach(cfg listenerDeliveryHandlerConfig, start uint64) uint64 {
	switch {
	case v.alone && !cfg.sweeping:
		return math.MaxUint64
	case slices.ContainsFunc(v.parts, func(p keptWalkPart) bool { return p.running && p.from <= start+1 && p.through >= start }):
		return 0
	}
	return cfg.keptSearchBound()
}

type keptWalkAwaited struct {
	news   <-chan struct{}
	from   uint64
	whole  bool
	unread *bus.KeptGap
}

func (e *keptWalkAwaited) Error() string {
	if e.unread != nil {
		return fmt.Sprintf("the server cannot read the kept messages from %d to %d, and the listener has yet to count whether one of the lane lies there", e.unread.From, e.unread.Through)
	}
	return "the lane's next copy can lie far past its cursor, and the listener's walk has yet to find it"
}

func (p keptWalkPart) follows(after uint64, searched bus.KeptSearch) bool {
	if searched.Covers(after) && searched.Leader.Is(p.walk.leader) {
		after = searched.Through
	}
	return p.from <= after+1
}

func (p keptWalkPart) goesPast(ctx context.Context, client *bus.Client, after uint64, searched bus.KeptSearch) bool {
	switch {
	case p.through <= after, searched.Alone && searched.Covers(after) && searched.Leader.Is(p.walk.leader):
		return false
	case !searched.Covers(after), searched.Leader.Since.Before(p.walk.leader.Since):
		return true
	}
	return p.through > searched.Through && searched.Leader.Is(p.walk.leader) && p.walk.endStands(ctx, client)
}

func nextKeptCopyOn(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, after uint64, searched bus.KeptSearch) (bus.StoredMessage, bus.KeptSearch, error) {
	return nextKeptCopyOnTurns(ctx, cfg, lane, after, searched, false)
}

// nextKeptCopyOnTurns is nextKeptCopyOn from its first turn, or, with slow set, from the turn after
// one whose leader check got no answer in time (keptCopyUnled).
func nextKeptCopyOnTurns(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, after uint64, searched bus.KeptSearch, slow bool) (bus.StoredMessage, bus.KeptSearch, error) {
	ctx = bus.WithUnreadableUnreported(ctx)
	owned := bus.WithStoredReadOwner(ctx, bus.KeptRoleReadOwner, lane.role)
	for ; ; slow = true {
		view := cfg.roleKeepDrains.walks.view(lane, after)
		var unled error
	parts:
		for _, part := range view.parts {
			if !part.follows(after, searched) {
				continue
			}
			passed := after
			if part.from > after+1 {
				passed = part.from - 1
				_, stands, err := cfg.client.KeptMessageAt(ctx, searched.Witness)
				if err != nil && !errors.Is(err, bus.ErrUnreadableSubject) {
					return bus.StoredMessage{}, searched, err
				}
				if !stands {
					searched = bus.KeptSearch{}
					continue
				}
			}
			ahead := view.ahead(lane, part, passed, part.through)
			for _, listed := range part.copies {
				if ahead != nil && ahead.stretch.From <= listed.Sequence {
					break
				}
				stored, stands, err := cfg.client.KeptMessageAt(owned, listed.KeptPosition)
				if errors.Is(err, bus.ErrUnreadableSubject) {
					cfg.roleKeepDrains.walks.walkAnew(part.walk, &keptWalkAwaited{news: view.news, from: after + 1})
				}
				if err != nil {
					return bus.StoredMessage{}, searched, err
				}
				if !stands {
					continue
				}
				if stored.Sequence != part.walk.end.Sequence && !part.walk.endStands(ctx, cfg.client) {
					continue parts
				}
				leader, err := cfg.client.StreamLeader(ctx)
				if err == nil && leader.Is(part.walk.leader) {
					return stored, searched, nil
				}
				unled = err
				continue parts
			}
			if ahead != nil {
				stands, err := part.stands(ctx, cfg.client)
				if stands {
					return bus.StoredMessage{}, searched, ahead
				}
				unled = err
				continue
			}
			if part.goesPast(ctx, cfg.client, after, searched) {
				searched = bus.KeptSearch{After: after, Through: part.through, Witness: part.walk.end, Leader: part.walk.leader}
			}
		}
		var stored bus.StoredMessage
		var err error
		reach := view.reach(cfg, max(after, searched.Through))
		if slow && errors.Is(unled, context.DeadlineExceeded) {
			reach = math.MaxUint64
		}
		stored, searched, err = cfg.client.NextKeptMessageWithin(ctx, lane.subject(), after, searched, reach, keptSearchMessages)
		if unread, blocked := errors.AsType[*bus.UnreadKeptError](err); blocked {
			cfg.roleKeepDrains.walks.ask(&keptWalkAwaited{news: view.news, from: unread.From})
		}
		switch {
		case !errors.Is(err, bus.ErrKeptSearchFar) && !errors.Is(err, bus.ErrKeptSearchYield):
			return stored, searched, err
		case unled == nil:
			awaited := &keptWalkAwaited{news: view.news}
			if reach != 0 {
				awaited.from = after + 1
			}
			return bus.StoredMessage{}, searched, awaited
		case ctx.Err() != nil || !errors.Is(unled, context.DeadlineExceeded):
			return bus.StoredMessage{}, searched, unled
		}
	}
}

var (
	errKeptWalkLeaderChanged = errors.New("another server leads the stream than when the walk began, or the same one again")
	errKeptWalkLeaderUnnamed = errors.New("the stream's leader gives no name, so no claim can use what a walk finds")
	// errKeptWalkEndGone is a read at or past the walk's end that answered another message than the
	// one the walk reads to: the stream no longer holds that message with its stored time. It is
	// nats.ErrMsgNotFound, as before; the sweep tells it apart, since a pass whose end the stream
	// lost under it keeps none of what its walk read (walkKeptRoles).
	errKeptWalkEndGone = fmt.Errorf("%w", nats.ErrMsgNotFound)
)

func walkKeptCopies(ctx context.Context, cfg listenerDeliveryHandlerConfig, walk *keptCopyWalk, from uint64) error {
	_, err := walkKeptCopiesPaced(ctx, cfg, walk, from, nil)
	return err
}

// keptWalkPace is the pace of the sweep's walk (walkKeptPass). past is the message the last pass
// read through: the walk reads the held range up to it again at main's pace, as main's walk from its
// hold does, and the rest of this pace applies to the stretch past it alone. There, after a hop past
// far from one read to the next, the read after it waits for the kept-read pacer. read is the last
// message the walk read, of any subject. As main's walk, the walk goes on past a stretch the
// stream's leader cannot read (nextReadableKept), and the pass reads through it: the walks note the
// stretch, the count tells each lane that lacks a copy in it (countUnreadKept), and a drain that
// comes to it passes it as main's does (unreadBeforeNamed).
type keptWalkPace struct {
	far  uint64
	past uint64
	read bus.KeptPosition
}

// walkKeptCopiesPaced is walkKeptCopies at pace, where pace is not nil. Past pace.past, a read slower
// than roleKeepSlowRead (cfg.keptWalkSlowReadBound), which the server's read lock can make, ends the
// walk there with ended set, and holds the kept-read pacer at its widest spacing, so the sweep reads
// on from there on its next pass. A slow read of the held range ends no walk: each pass that holds a
// copy reads that range again, and would end at the same place, reading nothing past it.
func walkKeptCopiesPaced(ctx context.Context, cfg listenerDeliveryHandlerConfig, walk *keptCopyWalk, from uint64, pace *keptWalkPace) (ended bool, err error) {
	walks, clk := &cfg.roleKeepDrains.walks, cfg.clk()
	asked := clk.Now()
	paced := false
	for next := from; next <= walk.until; {
		if walks.askWaits(clk) {
			walkForClaims(ctx, cfg)
		}
		if paced {
			if err := cfg.keptReads.wait(ctx); err != nil {
				return false, fmt.Errorf("read the kept messages from %d to the one at %d: %w", next, walk.end.Sequence, err)
			}
		}
		began := time.Now()
		stored, err := nextReadableKept(ctx, cfg, walk.leader, next, walk.end.Sequence)
		took := time.Since(began)
		if walks.closedAt(walk.leader) == walk.end.Sequence && (errors.Is(err, nats.ErrMsgNotFound) || err == nil && stored.Sequence > walk.end.Sequence) {
			walks.reached(walk, walk.until)
			return false, nil
		}
		if err == nil && stored.Sequence >= walk.end.Sequence && !walk.end.Is(stored) {
			err = errKeptWalkEndGone
		}
		if err == nil && walk.leader.Name != "" && clk.Now().Sub(asked) >= keptWalkLeaderRecheck {
			asked = clk.Now()
			if leader, askErr := cfg.client.StreamLeader(ctx); askErr == nil && !leader.Is(walk.leader) {
				err = errKeptWalkLeaderChanged
			}
		}
		if err != nil {
			return false, fmt.Errorf("read the kept messages from %d to the one at %d: %w", next, walk.end.Sequence, err)
		}
		if stored.Sequence > walk.until {
			walks.reached(walk, walk.until)
			return false, nil
		}
		walks.found(walk, stored)
		start := next
		next = stored.Sequence + 1
		if pace == nil {
			continue
		}
		pace.read = bus.KeptPosition{Sequence: stored.Sequence, Stored: stored.Time}
		if stored.Sequence <= pace.past {
			continue
		}
		if took > cfg.keptWalkSlowReadBound() {
			cfg.keptReads.holdFor(roleKeepReadSpacingMax)
			cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep ended its walk of the kept copies at a slow read, so the next pass reads on from there",
				slog.String("filter", bus.KeptFilter()),
				slog.Uint64("start", start),
				slog.Uint64("read_through", stored.Sequence),
				slog.Uint64("last", walk.end.Sequence),
				slog.Duration("took", took))
			return true, nil
		}
		paced = stored.Sequence-start > pace.far
		if paced {
			cfg.keptReads.after()
		}
	}
	return false, nil
}

// unreadBetween is each stretch the walks noted, under leader, that the server cannot read, cut to
// the sequences past after and at or before through.
func (w *keptWalks) unreadBetween(leader bus.StreamLeader, after, through uint64) []bus.KeptGap {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.led.leader.Is(leader) {
		return nil
	}
	var stretches []bus.KeptGap
	for _, stretch := range w.led.stretches {
		if stretch.Through > after && stretch.From <= through {
			stretches = append(stretches, bus.KeptGap{From: max(stretch.From, after+1), Through: min(stretch.Through, through)})
		}
	}
	return stretches
}

// unreadIn is the first stretch the walks noted, under leader, that the server cannot read and
// that holds a sequence past after and at or before before.
func (w *keptWalks) unreadIn(leader bus.StreamLeader, after, before uint64) (bus.KeptGap, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.led.next(leader, after, before)
}

// rememberedFrom is where a walk that would begin at from begins, so that the walks remember what it
// reads (remember): at from, where the reads they remember under leader (led) run on to it; at the
// message past the last of those reads, where they end before it; and at the stream's start, where
// they are another leader's or none. The report of kept copies that went bad after they were read
// (reportMissingKept) rests on reads of every kept copy under one leader, from the stream's start. A
// leader that gives no name has no reads remembered, so its walk begins at from.
func (w *keptWalks) rememberedFrom(leader bus.StreamLeader, from uint64) uint64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case leader.Name == "":
		return from
	case !w.led.leader.Is(leader):
		return 0
	}
	return min(from, w.led.through+1)
}

func (w *keptWalks) goesUncounted(refused bool) (since bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	since, w.uncounted = refused && !w.uncounted, refused
	return since
}

func walkForClaims(ctx context.Context, cfg listenerDeliveryHandlerConfig) {
	walks := &cfg.roleKeepDrains.walks
	from, below, whole := walks.takeAsk()
	if from == 0 {
		return
	}
	stretches, leader, err := stretchesForClaims(ctx, cfg, from, below, whole)
	found := false
	for _, stretch := range stretches {
		if err = walkKeptCopies(ctx, cfg, stretch, stretch.from); err != nil {
			found = found || stretch.through >= stretch.from
			break
		}
		found = true
	}
	if err == nil {
		walks.served(stretches, below)
		if below == 0 {
			walks.rest(cfg.clk(), keptWalkRestartPause)
		}
		return
	}
	if ctx.Err() == nil {
		cfg.logger.LogEvent(slog.LevelWarn, "listener could not read the kept copies that a claim waits for",
			slog.Uint64("from", from),
			slog.String("error", err.Error()))
	}
	again, pause := walks.walksAgain(ctx, cfg, leader), keptWalkRestartPause
	if again && found {
		pause = 0
	}
	walks.unserved(stretches, below, whole, again)
	walks.rest(cfg.clk(), pause)
}

func stretchesForClaims(ctx context.Context, cfg listenerDeliveryHandlerConfig, from, below uint64, whole bool) ([]*keptCopyWalk, bus.StreamLeader, error) {
	walks := &cfg.roleKeepDrains.walks
	end, leader, err := keptWalkEnd(ctx, cfg)
	if err != nil {
		return nil, bus.StreamLeader{}, fmt.Errorf("read the newest kept message: %w", err)
	}
	if leader.Name == "" {
		return nil, bus.StreamLeader{}, errKeptWalkLeaderUnnamed
	}
	first, err := cfg.client.FirstStoredSequence(ctx)
	if err != nil {
		return nil, bus.StreamLeader{}, fmt.Errorf("read the stream's first sequence: %w", err)
	}
	var left []bus.KeptPosition
	for _, held := range walks.ends(leader) {
		_, stands, err := cfg.client.KeptMessageAt(bus.WithUnreadableUnreported(ctx), held)
		switch {
		case err != nil && !errors.Is(err, bus.ErrUnreadableSubject):
			return nil, bus.StreamLeader{}, err
		case !stands:
			left = append(left, held)
		case held.Sequence > end.Sequence:
			end = held
		}
	}
	return walks.beginForClaims(from, below, first, whole, end, left, leader), leader, nil
}

func streamLeaderNow(ctx context.Context, cfg listenerDeliveryHandlerConfig) (bus.StreamLeader, error) {
	ctx, cancel := clock.WithShownTimeout(cfg.clk(), ctx, keptWalkLeaderWait)
	defer cancel()
	for {
		leader, err := cfg.client.StreamLeader(ctx)
		if err == nil || ctx.Err() != nil || !errors.Is(err, context.DeadlineExceeded) {
			return leader, err
		}
	}
}
