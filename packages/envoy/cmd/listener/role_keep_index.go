package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

type keptLaneIndex struct {
	mu        sync.Mutex
	stream    string
	base      uint64
	through   uint64
	throughAt time.Time
	walk      keptIndexWalk
	published bool
	found     map[keptLane]keptFound
	leader    bus.StreamLeader
	// retired is set where a pass keeps the index for the drains while it carries names: the index
	// takes no search progress until it is published again.
	retired bool
	// gen moves where the index is cleared or retired, or published for another stream or on another
	// leader's reads. A view carries the generation it was read at, and a note of search progress
	// counts only with the generation of the index that stands. A pass publishes twice under one
	// leader, before it hands the roles over and with its state, and the drains it started read
	// across the second publish: a note of theirs rests on that leader's disk, as the index does.
	gen uint64
}

type keptFound struct {
	copies []keptIndexCopy
	from   uint64
}

type keptIndexView struct {
	ready     bool
	stream    string
	base      uint64
	through   uint64
	throughAt time.Time
	copies    []uint64
	named     []keptIndexCopy
	open      keptOpenRange
	passed    []bus.KeptGap
	inMemory  bool
	unread    error
	leader    bus.StreamLeader
	gen       uint64
}

// underAnotherLeader is what the view still says when the stream's leader is not the one whose
// reads it rests on: the copies it names, each of which a read at its sequence with its store time
// proves, and nothing of the stretches it holds no copy in, since a leader passes over a message
// that is damaged on its own disk.
func (v keptIndexView) underAnotherLeader() keptIndexView {
	return keptIndexView{named: v.named, unread: v.unread}
}

// leads answers whether the stream's leader is the one the index rests on, and the error of a
// leader check that got no leader.
func (v keptIndexView) leads(ctx context.Context, client *bus.Client) (bool, error) {
	leader, err := client.StreamLeader(ctx)
	return err == nil && leader.Is(v.leader), err
}

type keptCover struct {
	after, through uint64
}

func (c keptCover) reaching(start, through uint64) keptCover {
	if start <= c.through+1 {
		c.through = max(c.through, through)
	}
	return c
}

func (v keptIndexView) coverBySweep(after uint64) keptCover {
	cover := keptCover{after: after, through: after}
	if !v.ready || after+1 < v.base {
		return cover
	}
	end := v.through
	for _, seq := range v.copies {
		if seq > after {
			end = min(end, seq-1)
		}
	}
	if v.open.from != 0 && v.open.through > after {
		end = min(end, max(v.open.from, after+1)-1)
	}
	if stretch, passed := v.passedIn(after, end); passed {
		end = stretch.From - 1
	}
	cover.through = max(end, after)
	return cover
}

// passedIn is the first stretch the pass read through unread (keptIndexWalk.passed) that holds a
// sequence past after and at or before before, cut to start past after.
func (v keptIndexView) passedIn(after, before uint64) (bus.KeptGap, bool) {
	for _, stretch := range v.passed {
		if stretch.Through > after && stretch.From <= before {
			stretch.From = max(stretch.From, after+1)
			return stretch, true
		}
	}
	return bus.KeptGap{}, false
}

func (v keptIndexView) holdsPast(kept uint64, empty bool) bool {
	if slices.ContainsFunc(v.copies, func(seq uint64) bool { return seq > kept }) {
		return true
	}
	if _, passed := v.passedIn(kept, ^uint64(0)); passed && empty {
		return true
	}
	return empty && v.open.from != 0 && v.open.through > kept
}

func newKeptLaneIndex() *keptLaneIndex {
	return &keptLaneIndex{}
}

func (x *keptLaneIndex) publish(walk keptIndexWalk, base, through uint64, throughAt time.Time, stream string, leader bus.StreamLeader) {
	if x == nil {
		return
	}
	var copied keptIndexWalk
	walk.each(copied.add)
	for lane, open := range walk.open {
		copied.openLane(lane, open)
	}
	copied.passed = slices.Clone(walk.passed)
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.stream != stream {
		x.found = nil
	}
	applyFound(&copied, x.found)
	if !x.published || x.retired || x.stream != stream || !x.leader.Is(leader) {
		x.gen++
	}
	x.published, x.stream, x.base, x.through, x.throughAt, x.walk, x.leader, x.retired = true, stream, base, through, throughAt, copied, leader, false
}

func applyFound(walk *keptIndexWalk, found map[keptLane]keptFound) {
	for lane, noted := range found {
		applyFoundLane(walk, lane, noted)
	}
}

func applyFoundLane(walk *keptIndexWalk, lane keptLane, noted keptFound) {
	open, ok := walk.open[lane]
	if !ok || open.unseen || noted.from <= open.from {
		return
	}
	for _, walked := range noted.copies {
		if walked.seq >= open.from {
			walk.add(lane, walked)
		}
	}
	slices.SortFunc(walk.lanes[lane.role][lane.keepFor], func(a, b keptIndexCopy) int { return cmp.Compare(a.seq, b.seq) })
	if noted.from > open.through {
		delete(walk.open, lane)
	} else {
		walk.open[lane] = keptOpenRange{from: noted.from, through: open.through}
	}
}

// noteFound notes search progress a drain made on the index it read at generation gen. A note of
// another generation does not count: a drain that read under a former leader can note its progress
// after the next leader's pass published.
func (x *keptLaneIndex) noteFound(lane keptLane, start uint64, stored bus.StoredMessage, gen uint64) {
	if x == nil {
		return
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	open, ok := x.walk.open[lane]
	if !x.published || x.retired || gen != x.gen || !ok || open.unseen || start > open.from || stored.Sequence < open.from || stored.Sequence > open.through {
		return
	}
	found := keptIndexCopy{seq: stored.Sequence, stored: stored.Time, window: bus.KeptCopyWindow(stored, listenerRoleKeepWindow)}
	x.walk.add(lane, found)
	slices.SortFunc(x.walk.lanes[lane.role][lane.keepFor], func(a, b keptIndexCopy) int { return cmp.Compare(a.seq, b.seq) })
	open.from = stored.Sequence + 1
	if open.from > open.through {
		delete(x.walk.open, lane)
	} else {
		x.walk.open[lane] = open
	}
	if x.found == nil {
		x.found = make(map[keptLane]keptFound)
	}
	noted := x.found[lane]
	noted.copies, noted.from = append(noted.copies, found), open.from
	x.found[lane] = noted
}

func (x *keptLaneIndex) takeFound(stream string) map[keptLane]keptFound {
	if x == nil {
		return nil
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	found := x.found
	x.found = nil
	if x.stream != stream {
		return nil
	}
	return found
}

func (x *keptLaneIndex) foundIn(stream string, lane keptLane) (keptFound, bool) {
	if x == nil {
		return keptFound{}, false
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.stream != stream {
		return keptFound{}, false
	}
	noted, ok := x.found[lane]
	return keptFound{copies: slices.Clone(noted.copies), from: noted.from}, ok
}

// forgetFound drops the search progress drains noted under the index, and the index takes none
// until it is published again: progress a former leader's reads made can pass over a message
// damaged on that leader's disk alone, and a drain that read under that leader can note its
// progress after the pass that keeps the index began.
func (x *keptLaneIndex) forgetFound() {
	if x == nil {
		return
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	x.found, x.retired = nil, true
}

// publishedNamed is the copies the index names, with the message its reads rested on, where it was
// published for stream. A pass can publish its index and end before it records its state, so the
// index can name copies the sweep's own state does not, under any leader: a leader can fail to read
// back a copy its own reads named.
func (x *keptLaneIndex) publishedNamed(stream string) (keptIndexWalk, keptIndexCopy, bool) {
	if x == nil {
		return keptIndexWalk{}, keptIndexCopy{}, false
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if !x.published || x.stream != stream {
		return keptIndexWalk{}, keptIndexCopy{}, false
	}
	var named keptIndexWalk
	x.walk.each(named.add)
	return named, keptIndexCopy{seq: x.through, stored: x.throughAt}, true
}

func (x *keptLaneIndex) clear() {
	if x == nil {
		return
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	x.gen++
	x.published, x.stream, x.base, x.through, x.throughAt, x.walk, x.found, x.leader, x.retired = false, "", 0, 0, time.Time{}, keptIndexWalk{}, nil, bus.StreamLeader{}, false
}

func (x *keptLaneIndex) view(lane keptLane) keptIndexView {
	if x == nil {
		return keptIndexView{}
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if !x.published {
		return keptIndexView{}
	}
	view := x.walk.view(lane, x.stream, x.base, x.through, x.throughAt)
	view.inMemory, view.leader, view.gen = true, x.leader, x.gen
	return view
}

// storedAtStands reports whether the kept message stored at seq at the time at still stands there.
// Main's read refuses an answer whose subject lies outside the kept lanes (bus.RefuseOutside,
// bus.ErrOtherAnswer). A stream whose sequences went back can hold another subject's message at seq,
// and then the kept message does not stand there: storedAtGone tells that apart with a read of its
// own.
func storedAtStands(ctx context.Context, client *bus.Client, seq uint64, at time.Time) (bool, error) {
	if seq == 0 {
		return false, nil
	}
	stored, err := client.StoredMessageAtOn(ctx, bus.KeptTopicPrefix+">", seq)
	if errors.Is(err, nats.ErrMsgNotFound) || errors.Is(err, bus.ErrOtherAnswer) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return stored.Time.Equal(at), nil
}

// storedAtGone answers, for a message that storedAtStands did not find standing at seq, whether the
// stream shows that its sequences went back past it or that age took it: another message holds seq,
// the stream ends before seq, or its first sequence lies past seq. A leader that answers that it
// holds nothing at seq, in a stream that holds seq's place, shows only that it cannot read the
// message: the message can be damaged on that leader's disk alone. Sequence 0 is no message: an
// index or a record that rests on it rests on nothing a leader could fail to read, so it counts as
// gone, with no read, since the server refuses a read at sequence 0.
func storedAtGone(ctx context.Context, client *bus.Client, seq uint64, at time.Time) (bool, error) {
	if seq == 0 {
		return true, nil
	}
	stored, err := client.KeptMessageAtInTurn(ctx, seq)
	switch {
	case err == nil:
		return !stored.Time.Equal(at), nil
	case !errors.Is(err, nats.ErrMsgNotFound):
		return false, err
	}
	_, first, last, err := client.StreamPosition(ctx)
	if err != nil {
		return false, err
	}
	return last < seq || first > seq, nil
}

type keptSweepState struct {
	held      keptIndexWalk
	base      uint64
	through   uint64
	throughAt time.Time
	relist    bool
	leader    bus.StreamLeader
	// unproven is set where the message the record's pass read through cannot be read here and the
	// stream does not show that it left (storedAtGone): the record's named copies still count as
	// copies to read at their sequences, and nothing else in it does.
	unproven bool
}

func recordedSweep(ctx context.Context, client *bus.Client, stream string, last uint64) (keptSweepState, bool, error) {
	start, found, err := client.ReadKeptSweepStart(ctx)
	if err != nil || !found || stream == "" || start.Stream != stream || start.Through == 0 || start.Through > last {
		return keptSweepState{}, false, err
	}
	stands, err := storedAtStands(ctx, client, start.Through, start.ThroughAt)
	// An answer that the server cannot read a message, the record's end or the newest kept message
	// that a read which misses the end reads next (bus.Client.StoredMessageAtOn), shows neither that
	// the end stands nor that it left. storedAtGone tells those apart: an end that did not leave is
	// unproven, and the pass walks every kept copy again (keptRoleSweep.adopt). A damaged newest kept
	// message so stops no pass, as it stops none of main's.
	if errors.Is(err, bus.ErrUnreadableSubject) {
		stands, err = false, nil
	}
	if err != nil {
		return keptSweepState{}, false, err
	}
	unproven := false
	if !stands {
		gone, err := storedAtGone(ctx, client, start.Through, start.ThroughAt)
		if err != nil || gone {
			return keptSweepState{}, false, err
		}
		unproven = true
	}
	state := keptSweepState{base: start.Base, through: start.Through, throughAt: start.ThroughAt, relist: start.Relist, leader: start.StreamLeader(), unproven: unproven}
	for _, held := range start.Held {
		lane, ok := keptLaneOf(held.Subject)
		if !ok {
			continue
		}
		for _, kept := range held.Copies {
			if kept.Seq != 0 && kept.Seq <= start.Through {
				state.held.add(lane, keptIndexCopy{seq: kept.Seq, stored: kept.Stored, window: kept.Window})
			}
		}
		if held.Open != 0 && held.Open <= held.OpenThrough && held.OpenThrough <= start.Through {
			state.held.openLane(lane, keptOpenRange{from: held.Open, through: held.OpenThrough, unseen: held.Unseen})
		}
	}
	for _, stretch := range start.Passed {
		if stretch.From != 0 && stretch.From <= stretch.Through && stretch.From <= start.Through {
			state.held.passed = append(state.held.passed, bus.KeptGap{From: stretch.From, Through: min(stretch.Through, start.Through)})
		}
	}
	return state, true, nil
}

const (
	keptReadSiteStretch = "stretch"
	keptReadSiteDrain   = "drain"
)

type keptGap struct {
	stream string
	start  uint64
	to     uint64
	reason string
	cover  keptCover
}

func (e *keptGap) Error() string {
	switch e.reason {
	case bus.KeptGivenUpMissing:
		return fmt.Sprintf("the stream no longer holds the kept copy at %d", e.to)
	case "":
		return fmt.Sprintf("the stream's leader cannot read the kept copy at %d, which the drain passes over", e.to)
	}
	return fmt.Sprintf("a read of the lane from %d would start below the stream's first sequence", e.start)
}

// readKeptLane reads the lane's first copy from start on, and goes on where searched says an
// earlier search of the lane stopped. A drain's read (keptReadSiteDrain) goes the way a claim's
// does (nextKeptCopyOn): it takes a copy the listener's walks found, searches a bounded stretch
// past them, and else answers keptWalkAwaited, so the listener's one walk reads on for it. The
// sweep's read of an open stretch (keptReadSiteStretch) reads with NextKeptMessage, which reads
// from one kept message of any role to the next, so no request crosses more of the stream than the
// way to the next kept message; the sweep's budget and pacer bound those reads. One read can still
// cross every message stored since the last kept message, which the sweep's record
// (KeptSweepSubject) bounds to the time since a listener last finished a pass. A read over one
// second is logged with the lane, its start and the sequence it answered, and a sweep's read over
// one second holds the sweep's next read of a kept lane, never a drain's.
func readKeptLane(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, start uint64, searched bus.KeptSearch, site string) (bus.StoredMessage, bus.KeptSearch, time.Duration, error) {
	began := time.Now()
	var stored bus.StoredMessage
	var err error
	if site == keptReadSiteDrain {
		stored, searched, err = nextKeptCopyOn(ctx, cfg, lane, max(start, 1)-1, searched)
	} else {
		stored, searched, err = cfg.client.NextKeptMessage(ctx, lane.subject(), max(start, 1)-1, searched)
	}
	took := time.Since(began)
	if took > roleKeepSlowRead {
		if site == keptReadSiteStretch {
			cfg.keptReads.holdFor(roleKeepReadSpacingMax)
		}
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role read a lane slowly; a read by the sweep holds the sweep's next read of a kept lane",
			slog.String("role", lane.role),
			slog.Duration("keep_for", lane.keepFor),
			slog.String("subject", lane.subject()),
			slog.Uint64("start", start),
			slog.Uint64("answered", stored.Sequence),
			slog.String("site", site),
			slog.Duration("took", took))
	}
	return stored, searched, took, err
}

const keptReadBytesMax = 300_000_000

type keptFloor struct {
	seq uint64
	at  time.Time
}

func readKeptFloor(ctx context.Context, cfg listenerDeliveryHandlerConfig) (keptFloor, error) {
	seq, at, _, err := cfg.client.ReadFloor(ctx, cfg.keptReadFloorAge(), cfg.keptReadBytesBound())
	if err != nil {
		return keptFloor{}, fmt.Errorf("read the floor of the sweep's stretch reads: %w", err)
	}
	return keptFloor{seq: seq, at: at}, nil
}

// keptPassFloor is the floor of a pass's own reads: the pass reads no open stretch below it and
// lists the lanes in place of a walk that would start below it. It bounds what one pass reads
// alone: a drain reads a lane from its cursor, however old, and nothing below it is given up.
func keptPassFloor(ctx context.Context, cfg listenerDeliveryHandlerConfig) (keptFloor, bool) {
	floor, err := readKeptFloor(ctx, cfg)
	if err != nil {
		if ctx.Err() == nil {
			cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read the floor of its stretch reads, so this pass reads no open stretch",
				slog.String("error", err.Error()))
		}
		return keptFloor{}, false
	}
	return floor, true
}

type keptNext struct {
	stream string
	stored bus.StoredMessage
	cover  keptCover
}

// keptLaneView is the lane's view of the listener's index, or else of the sweep's record. Where the
// message the index or the record rests on cannot be read here and the stream does not show that it
// left, the view keeps only the copies they named, as under another leader: a new leader can hold
// that message, and a named copy, damaged on its own disk, while the stream still holds both.
func keptLaneView(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, stream string, last uint64) (keptIndexView, error) {
	var unread error
	index := cfg.keptIndex.view(lane)
	if index.ready && index.stream == stream && last >= index.through {
		stands, err := storedAtStands(ctx, cfg.client, index.through, index.throughAt)
		if errors.Is(err, bus.ErrUnreadableSubject) {
			unread, err = err, nil
		}
		if err != nil || stands {
			return index, err
		}
		if unread == nil {
			gone, err := storedAtGone(ctx, cfg.client, index.through, index.throughAt)
			if err != nil {
				return keptIndexView{}, err
			}
			if !gone {
				return index.underAnotherLeader(), nil
			}
		}
	}
	state, found, err := recordedSweep(ctx, cfg.client, stream, last)
	if errors.Is(err, bus.ErrUnreadableSubject) {
		return keptIndexView{unread: err}, nil
	}
	if err != nil || !found {
		return keptIndexView{unread: unread}, err
	}
	view := state.held.view(lane, stream, state.base, state.through, state.throughAt)
	view.leader = state.leader
	if state.unproven {
		return view.underAnotherLeader(), nil
	}
	if state.relist && len(view.copies) == 0 && view.open.from == 0 {
		return keptIndexView{}, nil
	}
	return view, nil
}

// nextKeptCopy reads the lane's first copy past after. Under the leader whose reads the sweep's
// index rests on, it reads a copy the index names at its sequence, reads an open stretch before it
// and the lane past the index's end the way a claim does (drainLaneRead, nextKeptCopyOn), and
// passes over a stretch the index shows holds no copy. It asks who leads after those reads, so a
// leader that changed during them is seen. Under another leader, or with no index, it reads a copy
// the index names right after after at its sequence, and else the lane from after the way a claim
// does, however old after is, so the order of the lane's copies stays; a copy the index names keeps
// its place once a read at its sequence with its store time shows the stream still holds it. Where
// the stream holds that copy and the server cannot read it, the drain passes over it, as main's does
// (readNamedKeptCopy). Where the lane's next copy can lie far past after and the listener's walks
// have yet to find it, it answers keptWalkAwaited.
func nextKeptCopy(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, after uint64, searched bus.KeptSearch) (keptNext, bus.KeptSearch, error) {
	return readNextKeptCopy(ctx, cfg, lane, after, searched, true)
}

// keptCopyUnled is what main's drain (nextKeptCopyOn) does once it read a copy a walk listed and the
// leader check after that read answered another leader, or no leader (unled): it reads no listed copy
// again but searches the lane under the leader that leads, a bounded stretch. Where that search says
// the next copy can lie far, the drain waits for a walk (keptWalkAwaited), or, where the check got no
// answer in time, it takes main's next turn (nextKeptCopyOnTurns), which reads the whole lane.
func keptCopyUnled(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, after uint64, searched bus.KeptSearch, unled error) (bus.StoredMessage, bus.KeptSearch, error) {
	view := cfg.roleKeepDrains.walks.view(lane, after)
	reach := view.reach(cfg, max(after, searched.Through))
	stored, searched, err := cfg.client.NextKeptMessageWithin(bus.WithUnreadableUnreported(ctx), lane.subject(), after, searched, reach, keptSearchMessages)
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
	return nextKeptCopyOnTurns(ctx, cfg, lane, after, searched, true)
}

// drainNextKeptCopy is nextKeptCopy for a drain, which reads a copy once, as main's drain does
// (nextKeptCopyOn). Where the index and the walks both last read under one leader, the read found a
// copy, and then the leader check answered another leader or no answer, the drain does not read
// that copy again at its sequence under the new leader: it goes on as main's drain does after such a
// check (keptCopyUnled), which searches a bounded stretch under the leader that leads, or the whole
// lane where no leader answered, and waits for a walk where that search answers that the next copy
// can lie far. As in main's drain, no read of the stream's first sequence follows that read. Where
// the index already rested on another leader's reads before the read, the drain reads again under
// the leader that leads, as nextKeptCopy does.
func drainNextKeptCopy(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, after uint64, searched bus.KeptSearch) (keptNext, bus.KeptSearch, error) {
	return readNextKeptCopy(ctx, cfg, lane, after, searched, false)
}

func readNextKeptCopy(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, after uint64, searched bus.KeptSearch, again bool) (keptNext, bus.KeptSearch, error) {
	stream, first, last, err := cfg.client.StreamPosition(ctx)
	if err != nil {
		return keptNext{}, searched, err
	}
	index, err := keptLaneView(ctx, cfg, lane, stream, last)
	if err != nil {
		return keptNext{}, searched, err
	}
	if index.ready {
		next, read, err := nextKeptCopyIn(ctx, cfg, lane, stream, first, after, searched, index)
		leads, unled := index.leads(ctx, cfg.client)
		if leads {
			return next, read, err
		}
		if !again && err == nil {
			if view := cfg.roleKeepDrains.walks.view(lane, after); index.leader.Is(view.led.leader) {
				stored, past, readErr := keptCopyUnled(ctx, cfg, lane, after, read, unled)
				if readErr != nil {
					return keptNext{}, past, readErr
				}
				return keptNext{stream: stream, stored: stored, cover: keptCover{after: after, through: stored.Sequence - 1}}, past, nil
			}
		}
		index, searched = index.underAnotherLeader(), read
	}
	return nextKeptCopyIn(ctx, cfg, lane, stream, first, after, searched, index)
}

func nextKeptCopyIn(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, stream string, first, after uint64, searched bus.KeptSearch, index keptIndexView) (keptNext, bus.KeptSearch, error) {
	var named []keptIndexCopy
	for _, walked := range index.named {
		if walked.seq > after {
			named = append(named, walked)
		}
	}
	slices.SortFunc(named, func(a, b keptIndexCopy) int { return cmp.Compare(a.seq, b.seq) })
	swept := index.coverBySweep(after)
	if after+1 < first {
		return keptNext{}, searched, &keptGap{stream: stream, start: after + 1, to: first - 1, reason: bus.KeptGivenUpBelowBase, cover: swept}
	}
	if !index.ready {
		return drainLaneRead(ctx, cfg, stream, lane, swept, after+1, named, searched)
	}
	bound := index.through
	if len(named) != 0 {
		bound = named[0].seq
	}
	if stretch, passed := index.passedIn(after, bound); passed {
		// The pass read through a stretch the stream's leader could not read, as main's walk does,
		// so the index names none of the lane's copies in it. While the walks hold the stretch as one
		// this leader cannot read, the drain answers keptUnreadAhead, as main's drain does
		// (nextKeptCopyOnTurns), and reads no block of it. The reader then goes past the stretch or
		// notes its gap (keptLaneReader.goPast). Otherwise, for example under another leader, the
		// drain reads the lane from after the way main's drain does, and reads the copies in it.
		if ahead, err := unreadBeforeNamed(ctx, cfg, lane, after, stretch.From); err != nil {
			return keptNext{}, searched, err
		} else if ahead != nil {
			return keptNext{}, searched, ahead
		}
		return drainLaneRead(ctx, cfg, stream, lane, swept, after+1, named, searched)
	}
	if index.open.from != 0 && after < index.open.through {
		if start := max(after+1, index.open.from); len(named) == 0 || start < named[0].seq {
			next, searched, err := drainLaneRead(ctx, cfg, stream, lane, swept, start, named, searched)
			if err == nil && index.inMemory {
				cfg.keptIndex.noteFound(lane, start, next.stored, index.gen)
			}
			return next, searched, err
		}
	}
	if len(named) == 0 {
		// The pass reads through a stretch the stream's leader cannot read, as main's walk does, so
		// the lane's next copy can lie in one the walks noted inside what the index covers. The read
		// then answers keptUnreadAhead, as nextKeptCopyOn does (unreadBeforeNamed).
		if after < index.through {
			if ahead, err := unreadBeforeNamed(ctx, cfg, lane, after, index.through); err != nil {
				return keptNext{}, searched, err
			} else if ahead != nil {
				return keptNext{}, searched, ahead
			}
		}
		return drainLaneRead(ctx, cfg, stream, lane, swept, max(after, index.through)+1, nil, searched)
	}
	next, err := readNamedKeptCopy(ctx, cfg, stream, lane, named[0], swept)
	return next, searched, err
}

// readNamedKeptCopy reads the copy the sweep named at its sequence alone (StoredMessageAt), so the
// leader loads the one block that holds it; a read by subject from there walks, where the copy has
// left, every block to the next kept message under the stream's lock. A message of the lane at that
// sequence is the lane's next copy: the named one, or, where its store time differs, a copy the
// stream took at that sequence once its sequences went back past the named one. The copy is given
// up as missing where a message of another subject holds its sequence, its keep time is over, or the
// stream's first sequence lies past it.
//
// Main's gaps come first (#19899). Where the walks noted a stretch the server cannot read before or
// at the copy, the read answers keptUnreadAhead, as nextKeptCopyOn does (unreadBeforeNamed), and the
// drain notes a gap or passes the stretch (keptLaneReader.nextAtEnd). Where the leader answers it
// holds nothing at the copy, main's read at its sequence (KeptMessageAt) asks the leader's state,
// with its list of removed messages, whether the stream holds it. A copy the stream no longer holds
// left: it is given up as missing, as main's drain passes a listed copy that does not stand. A copy
// it holds that the server cannot read answers ErrUnreadableSubject where a walk still lists it:
// the walks walk anew, as nextKeptCopyOn has them do, so they note its stretch (walkAnewAt), and the
// read ends with that error, as main's does, so the drain's cursor stays before the copy. Where the
// walks' reads returned it but no walk lists it any more (a drain before dropped that walk, as
// nextKeptCopyOn does), main's drain searches past it and the server passes over it: walkAnewAt
// forgets the read, and the drain passes over the copy as below, so a copy costs one such error, as
// on main. Else the drain passes over it, as main's walk passes over a message it cannot load: the sweep
// tells it as missing (reportMissingKept), and the copies behind it go out. The gap it answers
// covers the stretch up to it (keptGap.cover), and the drain reads on past it
// (keptLaneReader.nextAtEnd), so the cursor moves past it with a later copy and stores no given-up
// notice, as on main, unless a claim or a forward names it.
func readNamedKeptCopy(ctx context.Context, cfg listenerDeliveryHandlerConfig, stream string, lane keptLane, named keptIndexCopy, cover keptCover) (keptNext, error) {
	ahead, err := unreadBeforeNamed(ctx, cfg, lane, cover.after, named.seq)
	if err != nil {
		return keptNext{}, err
	}
	if ahead != nil {
		return keptNext{}, ahead
	}
	stored, err := cfg.client.KeptMessageAtInTurn(bus.WithStoredReadOwner(ctx, bus.KeptRoleReadOwner, lane.role), named.seq)
	missing := &keptGap{stream: stream, start: named.seq, to: named.seq, reason: bus.KeptGivenUpMissing, cover: cover}
	switch {
	case err == nil && stored.Subject == lane.subject():
		return keptNext{stream: stream, stored: stored, cover: cover}, nil
	case err == nil && !named.position().Is(stored):
		return keptNext{}, missing
	case err == nil:
		return keptNext{}, fmt.Errorf("read role %s's kept copy at %d: the stream holds %s there", lane.role, named.seq, stored.Subject)
	case !errors.Is(err, nats.ErrMsgNotFound):
		return keptNext{}, err
	}
	window := named.window
	if window <= 0 {
		window = maxRoleKeepWindow
	}
	now := time.Now()
	if cfg.now != nil {
		now = cfg.now()
	}
	if now.After(named.stored.Add(window)) {
		return keptNext{}, missing
	}
	in, first, _, err := cfg.client.StreamPosition(ctx)
	switch {
	case err != nil:
		return keptNext{}, fmt.Errorf("read the stream's first sequence after a read of role %s's kept copy at %d found nothing: %w", lane.role, named.seq, err)
	case in != stream:
		return keptNext{}, fmt.Errorf("read role %s's kept copy at %d: the stream is %q, not %q, which the read began in", lane.role, named.seq, in, stream)
	case first > named.seq:
		return keptNext{}, missing
	}
	unreported := bus.WithUnreadableUnreported(bus.WithStoredReadOwner(ctx, bus.KeptRoleReadOwner, lane.role))
	stored, _, err = cfg.client.KeptMessageAt(unreported, named.position())
	walks := &cfg.roleKeepDrains.walks
	switch {
	case err == nil && stored.Subject == lane.subject():
		return keptNext{stream: stream, stored: stored, cover: cover}, nil
	case err == nil:
		return keptNext{}, missing
	case !errors.Is(err, bus.ErrUnreadableSubject):
		return keptNext{}, err
	case walks.returned(lane, named.seq) && walks.walkAnewAt(lane, named.seq, &keptWalkAwaited{news: walks.view(lane, cover.after).news, from: cover.after + 1}):
		return keptNext{}, err
	case cover.through+1 < named.seq:
		return keptNext{}, missing
	}
	return keptNext{}, &keptGap{stream: stream, start: named.seq, to: named.seq, cover: keptCover{after: cover.after, through: named.seq}}
}

// unreadBeforeNamed is main's answer for a lane whose next copy lies past a stretch the server
// cannot read (nextKeptCopyOn, keptWalkView.ahead): the first stretch the walks noted, under the
// leader that leads the stream, that holds a sequence past after and at or before seq, the copy the
// index names. It is nil where the walks noted none, and then it asks the stream nothing.
func unreadBeforeNamed(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, after, seq uint64) (*keptUnreadAhead, error) {
	view := cfg.roleKeepDrains.walks.view(lane, after)
	if _, noted := view.led.next(view.led.leader, after, seq); !noted {
		return nil, nil
	}
	leader, err := cfg.client.StreamLeader(ctx)
	if err != nil {
		return nil, err
	}
	stretch, noted := view.led.next(leader, after, seq)
	if !noted {
		return nil, nil
	}
	ahead := &keptUnreadAhead{stretch: stretch, leader: leader, lack: view.led.lack[lane]}
	if !view.led.counted {
		ahead.awaited = &keptWalkAwaited{news: view.news, unread: &stretch}
	}
	return ahead, nil
}

// returned reports whether the walks' reads, under the leader they remember, returned the lane's copy
// at seq and no later walk passed over it (keptUnderLeader.subjects).
func (w *keptWalks) returned(lane keptLane, seq uint64) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, read := slices.BinarySearch(w.led.subjects[lane.subject()], seq)
	return read
}

// walkAnewAt is walkAnew for a copy the index names, which no walk part hands the reader: it drops
// each walk that listed the lane's copy at seq, as nextKeptCopyOn drops the walk that listed a copy
// the server cannot read, forgets the read that returned it, as a walk that passes over it does
// (loseLocked), so the next drain does not ask again, and asks for the walk awaited names. It
// reports whether a walk listed the copy.
func (w *keptWalks) walkAnewAt(lane keptLane, seq uint64, awaited *keptWalkAwaited) bool {
	w.mu.Lock()
	held := len(w.walks)
	w.walks = slices.DeleteFunc(w.walks, func(walk *keptCopyWalk) bool {
		return slices.ContainsFunc(walk.lanes[lane.role][lane.keepFor], func(listed walkedKeptCopy) bool { return listed.Sequence == seq })
	})
	listed := len(w.walks) != held
	w.loseLocked(bus.KeptGap{From: seq, Through: seq}, nil)
	w.mu.Unlock()
	w.ask(awaited)
	return listed
}

// drainLaneRead reads the lane from start. Where start is the sequence of the first copy in later,
// it reads that copy at its sequence alone (readNamedKeptCopy) and searches nothing. Else it reads
// the lane the way a claim does (readKeptLane, nextKeptCopyOn), and answers keptWalkAwaited where
// that read does. A first sequence read after it past start gives the stretch the stream no longer
// holds up (below_base). Where the read answers past the first copy in later, or answers none, that
// copy is the next one when a read at its sequence with its store time shows the stream still holds
// it (readNamedKeptCopy).
func drainLaneRead(ctx context.Context, cfg listenerDeliveryHandlerConfig, stream string, lane keptLane, cover keptCover, start uint64, later []keptIndexCopy, searched bus.KeptSearch) (keptNext, bus.KeptSearch, error) {
	if len(later) != 0 && later[0].seq == start {
		next, err := readNamedKeptCopy(ctx, cfg, stream, lane, later[0], cover)
		return next, searched, err
	}
	stored, searched, _, err := readKeptLane(ctx, cfg, lane, start, searched, keptReadSiteDrain)
	drained := errors.Is(err, nats.ErrMsgNotFound)
	if err != nil && !drained {
		return keptNext{}, searched, err
	}
	now, first, _, posErr := cfg.client.StreamPosition(ctx)
	switch {
	case posErr != nil:
		return keptNext{}, searched, fmt.Errorf("read the stream's first sequence after role %s's kept lane from %d: %w", lane.role, start, posErr)
	case now != stream:
		return keptNext{}, searched, fmt.Errorf("read role %s's kept lane from %d: the stream is %q, not %q, which the read began in", lane.role, start, now, stream)
	case first > start:
		return keptNext{}, searched, &keptGap{stream: stream, start: start, to: first - 1, reason: bus.KeptGivenUpBelowBase, cover: cover}
	case len(later) != 0 && (drained || stored.Sequence > later[0].seq):
		next, err := readNamedKeptCopy(ctx, cfg, stream, lane, later[0], cover.reaching(start, later[0].seq-1))
		return next, searched, err
	case drained:
		return keptNext{}, searched, err
	}
	return keptNext{stream: stream, stored: stored, cover: cover.reaching(start, stored.Sequence-1)}, searched, nil
}

// drainLaneReadFrom reads the lane past after the way a claim does (readKeptLane, nextKeptCopyOn),
// with no index, as nextKeptCopyIn does before the index is ready.
func drainLaneReadFrom(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, after uint64, searched bus.KeptSearch) (keptNext, bus.KeptSearch, error) {
	stream, _, _, err := cfg.client.StreamPosition(ctx)
	if err != nil {
		return keptNext{}, searched, err
	}
	return drainLaneRead(ctx, cfg, stream, lane, keptCover{after: after, through: after}, after+1, nil, searched)
}
