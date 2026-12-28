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
	walk      keptCopyWalk
	published bool
	found     map[keptLane]keptFound
	leader    bus.StreamLeader
}

type keptFound struct {
	copies []walkedKeptCopy
	from   uint64
}

type keptIndexView struct {
	ready     bool
	stream    string
	base      uint64
	through   uint64
	throughAt time.Time
	copies    []uint64
	named     []walkedKeptCopy
	open      keptOpenRange
	inMemory  bool
	unread    error
	leader    bus.StreamLeader
}

// underAnotherLeader is what the view still says when the stream's leader is not the one whose
// reads it rests on: the copies it names, each of which a read at its sequence with its store time
// proves, and nothing of the stretches it holds no copy in, since a leader passes over a message
// that is damaged on its own disk.
func (v keptIndexView) underAnotherLeader() keptIndexView {
	return keptIndexView{named: v.named, unread: v.unread}
}

func (v keptIndexView) leads(ctx context.Context, client *bus.Client) bool {
	leader, err := client.StreamLeader(ctx)
	return err == nil && leader.Is(v.leader)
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
	cover.through = max(end, after)
	return cover
}

func (v keptIndexView) holdsPast(kept uint64, empty bool) bool {
	if slices.ContainsFunc(v.copies, func(seq uint64) bool { return seq > kept }) {
		return true
	}
	return empty && v.open.from != 0 && v.open.through > kept
}

func newKeptLaneIndex() *keptLaneIndex {
	return &keptLaneIndex{}
}

func (x *keptLaneIndex) publish(walk keptCopyWalk, base, through uint64, throughAt time.Time, stream string, leader bus.StreamLeader) {
	if x == nil {
		return
	}
	var copied keptCopyWalk
	walk.each(copied.add)
	for lane, open := range walk.open {
		copied.openLane(lane, open)
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.stream != stream {
		x.found = nil
	}
	applyFound(&copied, x.found)
	x.published, x.stream, x.base, x.through, x.throughAt, x.walk, x.leader = true, stream, base, through, throughAt, copied, leader
}

func applyFound(walk *keptCopyWalk, found map[keptLane]keptFound) {
	for lane, noted := range found {
		applyFoundLane(walk, lane, noted)
	}
}

func applyFoundLane(walk *keptCopyWalk, lane keptLane, noted keptFound) {
	open, ok := walk.open[lane]
	if !ok || open.unseen || noted.from <= open.from {
		return
	}
	for _, walked := range noted.copies {
		if walked.seq >= open.from {
			walk.add(lane, walked)
		}
	}
	slices.SortFunc(walk.lanes[lane.role][lane.keepFor], func(a, b walkedKeptCopy) int { return cmp.Compare(a.seq, b.seq) })
	if noted.from > open.through {
		delete(walk.open, lane)
	} else {
		walk.open[lane] = keptOpenRange{from: noted.from, through: open.through}
	}
}

func (x *keptLaneIndex) noteFound(lane keptLane, start uint64, stored bus.StoredMessage) {
	if x == nil {
		return
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	open, ok := x.walk.open[lane]
	if !x.published || !ok || open.unseen || start > open.from || stored.Sequence < open.from || stored.Sequence > open.through {
		return
	}
	found := walkedKeptCopy{seq: stored.Sequence, stored: stored.Time, window: keptCopyWindow(stored)}
	x.walk.add(lane, found)
	slices.SortFunc(x.walk.lanes[lane.role][lane.keepFor], func(a, b walkedKeptCopy) int { return cmp.Compare(a.seq, b.seq) })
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

func (x *keptLaneIndex) clear() {
	if x == nil {
		return
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	x.published, x.stream, x.base, x.through, x.throughAt, x.walk, x.found, x.leader = false, "", 0, 0, time.Time{}, keptCopyWalk{}, nil, bus.StreamLeader{}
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
	view.inMemory, view.leader = true, x.leader
	return view
}

func storedAtStands(ctx context.Context, client *bus.Client, seq uint64, at time.Time) (bool, error) {
	if seq == 0 {
		return false, nil
	}
	stored, err := client.StoredMessageAtOn(ctx, bus.KeptTopicPrefix+">", seq)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return stored.Time.Equal(at), nil
}

type keptSweepState struct {
	held      keptCopyWalk
	base      uint64
	through   uint64
	throughAt time.Time
	relist    bool
	leader    bus.StreamLeader
}

func recordedSweep(ctx context.Context, client *bus.Client, stream string, last uint64) (keptSweepState, bool, error) {
	start, found, err := client.ReadKeptSweepStart(ctx)
	if err != nil || !found || stream == "" || start.Stream != stream || start.Through == 0 || start.Through > last {
		return keptSweepState{}, false, err
	}
	stands, err := storedAtStands(ctx, client, start.Through, start.ThroughAt)
	if err != nil || !stands {
		return keptSweepState{}, false, err
	}
	state := keptSweepState{base: start.Base, through: start.Through, throughAt: start.ThroughAt, relist: start.Relist, leader: start.StreamLeader()}
	for _, held := range start.Held {
		lane, ok := keptLaneOf(held.Subject)
		if !ok {
			continue
		}
		for _, kept := range held.Copies {
			if kept.Seq != 0 && kept.Seq <= start.Through {
				state.held.add(lane, walkedKeptCopy{seq: kept.Seq, stored: kept.Stored, window: kept.Window})
			}
		}
		if held.Open != 0 && held.Open <= held.OpenThrough && held.OpenThrough <= start.Through {
			state.held.openLane(lane, keptOpenRange{from: held.Open, through: held.OpenThrough, unseen: held.Unseen})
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
	if e.reason == bus.KeptGivenUpMissing {
		return fmt.Sprintf("the stream no longer holds the kept copy at %d", e.to)
	}
	return fmt.Sprintf("a read of the lane from %d would start below the stream's first sequence", e.start)
}

// readKeptLane reads the lane's first copy from start on with NextKeptMessage, which reads from one
// kept message of any role to the next, so no request crosses more of the stream than the way to
// the next kept message, and goes on where searched says an earlier search of the lane stopped.
// One read can still cross every message stored since the last kept message, which the sweep's
// record (KeptSweepSubject) bounds to the time since a listener last finished a pass. A read over
// one second is logged with the lane, its start and the sequence it answered, and a sweep's read
// over one second holds the sweep's next read of a kept lane, never a drain's.
func readKeptLane(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, start uint64, searched bus.KeptSearch, site string) (bus.StoredMessage, bus.KeptSearch, time.Duration, error) {
	began := time.Now()
	stored, searched, err := cfg.client.NextKeptMessage(ctx, lane.subject(), max(start, 1)-1, searched)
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
	if state.relist && len(view.copies) == 0 && view.open.from == 0 {
		return keptIndexView{}, nil
	}
	return view, nil
}

// nextKeptCopy reads the lane's first copy past after. Under the leader whose reads the sweep's
// index rests on, it reads a copy the index names at its sequence, an open stretch before it and the
// lane past the index's end with NextKeptMessage, and passes over a stretch the index shows holds no
// copy. It asks who leads after those reads, so a leader that changed during them is seen. Under
// another leader, or with no index, it reads the lane from after with NextKeptMessage, however old
// after is, so the order of the lane's copies stays, and a copy the index names keeps its place
// once a read at its sequence with its store time shows the stream still holds it.
func nextKeptCopy(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, after uint64, searched bus.KeptSearch) (keptNext, bus.KeptSearch, error) {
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
		if index.leads(ctx, cfg.client) {
			return next, read, err
		}
		index, searched = index.underAnotherLeader(), read
	}
	return nextKeptCopyIn(ctx, cfg, lane, stream, first, after, searched, index)
}

func nextKeptCopyIn(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, stream string, first, after uint64, searched bus.KeptSearch, index keptIndexView) (keptNext, bus.KeptSearch, error) {
	var named []walkedKeptCopy
	for _, walked := range index.named {
		if walked.seq > after {
			named = append(named, walked)
		}
	}
	slices.SortFunc(named, func(a, b walkedKeptCopy) int { return cmp.Compare(a.seq, b.seq) })
	swept := index.coverBySweep(after)
	if after+1 < first {
		return keptNext{}, searched, &keptGap{stream: stream, start: after + 1, to: first - 1, reason: bus.KeptGivenUpBelowBase, cover: swept}
	}
	if !index.ready {
		return drainLaneRead(ctx, cfg, stream, lane, swept, after+1, named, searched)
	}
	if index.open.from != 0 && after < index.open.through {
		if start := max(after+1, index.open.from); len(named) == 0 || start < named[0].seq {
			next, searched, err := drainLaneRead(ctx, cfg, stream, lane, swept, start, named, searched)
			if err == nil && index.inMemory {
				cfg.keptIndex.noteFound(lane, start, next.stored)
			}
			return next, searched, err
		}
	}
	if len(named) == 0 {
		return drainLaneRead(ctx, cfg, stream, lane, swept, max(after, index.through)+1, nil, searched)
	}
	stored, stands, err := cfg.client.KeptMessageAt(bus.WithStoredReadOwner(ctx, bus.KeptRoleReadOwner, lane.role), named[0].position())
	switch {
	case err != nil:
		return keptNext{}, searched, err
	case !stands:
		return keptNext{}, searched, &keptGap{stream: stream, start: named[0].seq, to: named[0].seq, reason: bus.KeptGivenUpMissing, cover: swept}
	case stored.Subject != lane.subject():
		return keptNext{}, searched, fmt.Errorf("read role %s's kept copy at %d: the stream holds %s there", lane.role, named[0].seq, stored.Subject)
	}
	return keptNext{stream: stream, stored: stored, cover: swept}, searched, nil
}

// drainLaneRead reads the lane from start with NextKeptMessage. A first sequence read after it past
// start gives the stretch the stream no longer holds up (below_base). Where the read answers past
// the first copy in later, or answers none, that copy is the next one when a read at its sequence
// with its store time shows the stream still holds it, and is given up as missing when not.
func drainLaneRead(ctx context.Context, cfg listenerDeliveryHandlerConfig, stream string, lane keptLane, cover keptCover, start uint64, later []walkedKeptCopy, searched bus.KeptSearch) (keptNext, bus.KeptSearch, error) {
	// MUTANT floor_kept: the drain gives up the stretch below the read floor.
	if floor, err := readKeptFloor(ctx, cfg); err != nil {
		return keptNext{}, searched, err
	} else if start < floor.seq {
		return keptNext{}, searched, &keptGap{stream: stream, start: start, to: floor.seq - 1, reason: bus.KeptGivenUpBelowFloor, cover: cover}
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
		named := later[0]
		before := cover.reaching(start, named.seq-1)
		held, stands, err := cfg.client.KeptMessageAt(bus.WithStoredReadOwner(ctx, bus.KeptRoleReadOwner, lane.role), named.position())
		switch {
		case err != nil:
			return keptNext{}, searched, err
		case !stands:
			return keptNext{}, searched, &keptGap{stream: stream, start: named.seq, to: named.seq, reason: bus.KeptGivenUpMissing, cover: before}
		case held.Subject != lane.subject():
			return keptNext{}, searched, fmt.Errorf("read role %s's kept copy at %d: the stream holds %s there", lane.role, named.seq, held.Subject)
		}
		return keptNext{stream: stream, stored: held, cover: before}, searched, nil
	case drained:
		return keptNext{}, searched, err
	}
	return keptNext{stream: stream, stored: stored, cover: cover.reaching(start, stored.Sequence-1)}, searched, nil
}
