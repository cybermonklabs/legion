package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
)

const (
	// One search passed 68,451 messages in 3.2 seconds on a disk that reads 110 MiB/s, so this is
	// about one second of that disk. A slower disk makes the search longer, not wrong.
	keptSearchReach = 20_000

	keptWalkLeaderRecheck = time.Second
	keptWalkRestartPause  = time.Second
	keptWalkLeaderWait    = 10 * time.Second
)

type walkedKeptCopy struct {
	bus.KeptPosition
	window time.Duration
}

type keptCopyWalk struct {
	lanes   map[string]map[time.Duration][]walkedKeptCopy
	copies  int
	last    walkedKeptCopy
	through uint64
	end     bus.KeptPosition
	leader  bus.StreamLeader
}

func (w *keptCopyWalk) endStands(ctx context.Context, client *bus.Client) bool {
	_, stands, err := client.KeptMessageAt(ctx, w.end)
	return err == nil && stands
}

type keptWalks struct {
	mu       sync.Mutex
	asked    chan struct{}
	finished *keptCopyWalk
	latest   *keptCopyWalk
	running  bool
	failed   bool
	news     map[string]chan struct{}
	unbegun  bus.StreamLeader
	rests    time.Time
	term     *keptSweepTerm
}

type keptSweepTerm struct {
	ctx      context.Context
	sweep    *keptRoleSweep
	sweeping sync.WaitGroup
}

func (w *keptWalks) startTerm(ctx context.Context) *keptSweepTerm {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.term = &keptSweepTerm{ctx: ctx, sweep: newKeptRoleSweep()}
	return w.term
}

func (w *keptWalks) endTerm(term *keptSweepTerm) {
	w.mu.Lock()
	if w.term == term {
		w.term = nil
	}
	w.mu.Unlock()
	term.sweeping.Wait()
}

func (w *keptWalks) currentTerm() *keptSweepTerm {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.term
}

func (w *keptWalks) sweepIn(term *keptSweepTerm) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if term == nil || term.ctx.Err() != nil {
		return false
	}
	term.sweeping.Add(1)
	return true
}

func (w *keptWalks) wakes() <-chan struct{} {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.asked == nil {
		w.asked = make(chan struct{}, 1)
	}
	return w.asked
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

func (w *keptWalks) ask(news <-chan struct{}) {
	w.mu.Lock()
	defer w.mu.Unlock()
	select {
	case <-news:
		return
	default:
	}
	if w.running {
		return
	}
	select {
	case w.asked <- struct{}{}:
	default:
	}
}

func (w *keptWalks) begin(from uint64, end bus.KeptPosition, leader bus.StreamLeader) *keptCopyWalk {
	w.mu.Lock()
	defer w.mu.Unlock()
	select {
	case <-w.asked:
	default:
	}
	if w.finished != nil && !w.finished.leader.Is(leader) {
		w.finished = nil
	}
	walk := &keptCopyWalk{through: max(from, 1) - 1, end: end, leader: leader}
	if leader.Name == "" {
		w.endLocked(true)
		return walk
	}
	w.latest, w.running, w.failed = walk, true, false
	return walk
}

func (w *keptWalks) found(walk *keptCopyWalk, stored bus.StoredMessage) {
	w.mu.Lock()
	defer w.mu.Unlock()
	walk.through = stored.Sequence
	lane, ok := keptLaneOf(stored.Subject)
	if !ok {
		return
	}
	walk.last = walkedKeptCopy{KeptPosition: bus.KeptPosition{Sequence: stored.Sequence, Stored: stored.Time}, window: keptCopyWindow(stored)}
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

func (w *keptWalks) finish(walk *keptCopyWalk) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.unbegun = bus.StreamLeader{}
	if walk.leader.Name == "" {
		w.endLocked(true)
		return
	}
	if walk.end.Sequence != 0 {
		walk.through = walk.end.Sequence
		w.finished = walk
	}
	w.latest = nil
	w.endLocked(false)
}

func (w *keptWalks) fail(followed bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.endLocked(!followed)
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
	w.running, w.failed = false, failed
	for _, news := range w.news {
		close(news)
	}
	clear(w.news)
}

type keptWalkPart struct {
	walk    *keptCopyWalk
	copies  []walkedKeptCopy
	through uint64
}

type keptWalkView struct {
	parts   []keptWalkPart
	running bool
	alone   bool
	news    <-chan struct{}
}

func (w *keptWalks) view(lane keptLane, after uint64) keptWalkView {
	w.mu.Lock()
	defer w.mu.Unlock()
	view := keptWalkView{running: w.running, alone: !w.running && (w.failed || w.asked == nil)}
	for _, walk := range []*keptCopyWalk{w.finished, w.latest} {
		if walk == nil {
			continue
		}
		copies := walk.lanes[lane.role][lane.keepFor]
		next := slices.IndexFunc(copies, func(c walkedKeptCopy) bool { return c.Sequence > after })
		if next < 0 {
			next = len(copies)
		}
		view.parts = append(view.parts, keptWalkPart{walk: walk, copies: copies[next:len(copies):len(copies)], through: walk.through})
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
	if v.alone && !cfg.sweeping {
		return math.MaxUint64
	}
	if v.running && v.parts[len(v.parts)-1].through >= start {
		return 0
	}
	return cfg.keptSearchBound()
}

type keptWalkAwaited struct{ news <-chan struct{} }

func (e *keptWalkAwaited) Error() string {
	return "the lane's next copy can lie far past its cursor, and the listener's walk has yet to find it"
}

func (p keptWalkPart) goesPast(ctx context.Context, client *bus.Client, after uint64, searched bus.KeptSearch) bool {
	switch {
	case p.through <= after:
		return false
	case !searched.Covers(after), searched.Leader.Since.Before(p.walk.leader.Since):
		return true
	}
	return p.through > searched.Through && searched.Leader.Is(p.walk.leader) && p.walk.endStands(ctx, client)
}

func nextKeptCopyOn(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, after uint64, searched bus.KeptSearch) (bus.StoredMessage, bus.KeptSearch, error) {
	owned := bus.WithStoredReadOwner(ctx, bus.KeptRoleReadOwner, lane.role)
	for {
		view := cfg.roleKeepDrains.walks.view(lane, after)
		var unled error
	parts:
		for _, part := range view.parts {
			if len(part.copies) == 0 {
				if part.goesPast(ctx, cfg.client, after, searched) {
					searched = bus.KeptSearch{After: after, Through: part.through, Witness: part.walk.end, Leader: part.walk.leader}
				}
				continue
			}
			for _, listed := range part.copies {
				stored, stands, err := cfg.client.KeptMessageAt(owned, listed.KeptPosition)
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
		}
		var stored bus.StoredMessage
		var err error
		stored, searched, err = cfg.client.NextKeptMessageWithin(ctx, lane.subject(), after, searched, view.reach(cfg, max(after, searched.Through)))
		switch {
		case !errors.Is(err, bus.ErrKeptSearchFar):
			return stored, searched, err
		case unled == nil:
			return bus.StoredMessage{}, searched, &keptWalkAwaited{view.news}
		case ctx.Err() != nil || !errors.Is(unled, context.DeadlineExceeded):
			return bus.StoredMessage{}, searched, unled
		}
	}
}

var errKeptWalkLeaderChanged = errors.New("another server leads the stream than when the walk began, or the same one again")

func walkKeptCopies(ctx context.Context, cfg listenerDeliveryHandlerConfig, walk *keptCopyWalk, from uint64) error {
	filter := bus.KeptTopicPrefix + ">"
	clk := cfg.clk()
	asked := clk.Now()
	for next := from; next <= walk.end.Sequence; {
		stored, err := cfg.client.NextStoredMessage(ctx, filter, next)
		if err == nil && stored.Sequence >= walk.end.Sequence && !walk.end.Is(stored) {
			err = nats.ErrMsgNotFound
		}
		if err == nil && walk.leader.Name != "" && clk.Now().Sub(asked) >= keptWalkLeaderRecheck {
			asked = clk.Now()
			if leader, askErr := cfg.client.StreamLeader(ctx); askErr == nil && !leader.Is(walk.leader) {
				err = errKeptWalkLeaderChanged
			}
		}
		if err != nil {
			return fmt.Errorf("read the kept messages on %s from %d to the one at %d: %w", filter, next, walk.end.Sequence, err)
		}
		cfg.roleKeepDrains.walks.found(walk, stored)
		next = stored.Sequence + 1
	}
	return nil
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
