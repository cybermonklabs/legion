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
	mu          sync.Mutex
	stream      string
	base        uint64
	through     uint64
	throughAt   time.Time
	walk        keptCopyWalk
	published   bool
	found       map[keptLane]keptFound
	floorStream string
	floor       keptFloor
	floorRead   time.Time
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
	open      keptOpenRange
	inMemory  bool
	unread    error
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

func (x *keptLaneIndex) publish(walk keptCopyWalk, base, through uint64, throughAt time.Time, stream string) {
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
	x.published, x.stream, x.base, x.through, x.throughAt, x.walk = true, stream, base, through, throughAt, copied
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
	x.published, x.stream, x.base, x.through, x.throughAt, x.walk, x.found = false, "", 0, 0, time.Time{}, keptCopyWalk{}, nil
	x.floorStream, x.floor, x.floorRead = "", keptFloor{}, time.Time{}
}

func (x *keptLaneIndex) keepFloor(stream string, floor keptFloor, at time.Time) {
	if x == nil {
		return
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	x.floorStream, x.floor, x.floorRead = stream, floor, at
}

const keptFloorReuse = roleWakeInterval

func (x *keptLaneIndex) cachedFloor(stream string, now time.Time) (keptFloor, bool) {
	if x == nil {
		return keptFloor{}, false
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.floorRead.IsZero() || x.floorStream != stream || now.Sub(x.floorRead) >= keptFloorReuse {
		return keptFloor{}, false
	}
	return x.floor, true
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
	view.inMemory = true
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
	state := keptSweepState{base: start.Base, through: start.Through, throughAt: start.ThroughAt, relist: start.Relist}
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
	floor  keptFloor
	before uint64
	to     uint64
	reason string
	cover  keptCover
}

func (e *keptGap) Error() string {
	switch e.reason {
	case bus.KeptGivenUpMissing:
		return fmt.Sprintf("the stream no longer holds the kept copy at %d", e.to)
	case bus.KeptGivenUpBelowBase:
		return fmt.Sprintf("a read by subject from %d would start below the stream's first sequence", e.start)
	}
	return fmt.Sprintf("a read by subject from %d would start below the read floor %d", e.start, e.floor.seq)
}

func (e *keptGap) end(floor uint64) uint64 {
	if e.to != 0 {
		return e.to
	}
	end := floor
	if e.before != 0 {
		end = min(end, e.before)
	}
	return max(end, 1) - 1
}

func readKeptLaneBySubject(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, start uint64, floor keptFloor, site string) (bus.StoredMessage, time.Duration, error) {
	if start < floor.seq {
		return bus.StoredMessage{}, 0, &keptGap{start: start, floor: floor, reason: bus.KeptGivenUpBelowFloor}
	}
	began := time.Now()
	stored, err := cfg.client.NextStoredMessage(ctx, lane.subject(), start)
	took := time.Since(began)
	if took > roleKeepSlowRead {
		cfg.keptReads.holdFor(roleKeepReadSpacingMax)
		cfg.logger.LogEvent(slog.LevelWarn, "listener kept role read a lane by subject slowly, so it holds the listener's next read of a kept lane",
			slog.String("role", lane.role),
			slog.Duration("keep_for", lane.keepFor),
			slog.String("subject", lane.subject()),
			slog.Uint64("start", start),
			slog.Uint64("floor", floor.seq),
			slog.String("site", site),
			slog.Duration("took", took))
	}
	return stored, took, err
}

const keptReadBytesMax = 300_000_000

type keptFloor struct {
	seq uint64
	at  time.Time
}

func readKeptFloor(ctx context.Context, cfg listenerDeliveryHandlerConfig) (keptFloor, error) {
	seq, at, _, err := cfg.client.ReadFloor(ctx, cfg.keptReadFloorAge(), cfg.keptReadBytesBound())
	if err != nil {
		return keptFloor{}, fmt.Errorf("read the floor of the reads of the kept lanes: %w", err)
	}
	return keptFloor{seq: seq, at: at}, nil
}

func keptReadFloor(ctx context.Context, cfg listenerDeliveryHandlerConfig, stream string) (keptFloor, error) {
	if floor, ok := cfg.keptIndex.cachedFloor(stream, time.Now()); ok {
		return floor, nil
	}
	read := time.Now()
	floor, err := readKeptFloor(ctx, cfg)
	if err != nil {
		return keptFloor{}, err
	}
	cfg.keptIndex.keepFloor(stream, floor, read)
	return floor, nil
}

func keptPassFloor(ctx context.Context, cfg listenerDeliveryHandlerConfig, stream string) (keptFloor, bool) {
	read := time.Now()
	floor, err := readKeptFloor(ctx, cfg)
	if err != nil {
		if ctx.Err() == nil {
			cfg.logger.LogEvent(slog.LevelWarn, "listener kept role sweep could not read the floor of its stretch reads, so this pass reads no open stretch",
				slog.String("error", err.Error()))
		}
		return keptFloor{}, false
	}
	cfg.keptIndex.keepFloor(stream, floor, read)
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
	if state.relist && len(view.copies) == 0 && view.open.from == 0 {
		return keptIndexView{}, nil
	}
	return view, nil
}

func nextKeptCopy(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, after uint64) (keptNext, error) {
	subject := lane.subject()
	stream, first, last, err := cfg.client.StreamPosition(ctx)
	if err != nil {
		return keptNext{}, err
	}
	index, err := keptLaneView(ctx, cfg, lane, stream, last)
	if err != nil {
		return keptNext{}, err
	}
	var named []uint64
	for _, seq := range index.copies {
		if seq > after {
			named = append(named, seq)
		}
	}
	slices.Sort(named)
	swept := index.coverBySweep(after)
	if after+1 < first {
		gap := &keptGap{stream: stream, start: after + 1, reason: bus.KeptGivenUpBelowBase, cover: swept}
		switch i := slices.IndexFunc(named, func(seq uint64) bool { return seq >= first }); {
		case index.unread != nil:
			// The index that may name a copy from the stream's first sequence cannot be read, so the
			// stretch the stream no longer holds is all that is given up here; the read from first
			// meets the guard below, as a read below the read floor does.
			gap.to = first - 1
		case i >= 0:
			gap.before = named[i]
		}
		return keptNext{}, gap
	}
	if !index.ready {
		if err := cfg.keptReads.wait(ctx); err != nil {
			return keptNext{}, err
		}
		next, err := drainLaneRead(ctx, cfg, stream, lane, swept, after+1, nil)
		var gap *keptGap
		if index.unread != nil && errors.As(err, &gap) && gap.reason == bus.KeptGivenUpBelowFloor {
			return keptNext{}, fmt.Errorf("read role %s's kept lane from %d, below the read floor %d, while the index that may name a copy there cannot be read: %w", lane.role, after+1, gap.floor.seq, index.unread)
		}
		return next, err
	}
	if index.open.from != 0 && after < index.open.through {
		if start := max(after+1, index.open.from); len(named) == 0 || start < named[0] {
			if err := cfg.keptReads.wait(ctx); err != nil {
				return keptNext{}, err
			}
			next, err := drainLaneRead(ctx, cfg, stream, lane, swept, start, named)
			if err == nil && index.inMemory {
				cfg.keptIndex.noteFound(lane, start, next.stored)
			}
			return next, err
		}
	}
	if len(named) == 0 {
		return drainLaneRead(ctx, cfg, stream, lane, swept, max(after, index.through)+1, nil)
	}
	seq := named[0]
	stored, err := cfg.client.StoredMessageAt(ctx, seq)
	switch {
	case errors.Is(err, nats.ErrMsgNotFound):
		return keptNext{}, &keptGap{stream: stream, start: seq, to: seq, reason: bus.KeptGivenUpMissing, cover: swept}
	case err != nil:
		return keptNext{}, err
	case stored.Subject != subject:
		return keptNext{}, fmt.Errorf("read role %s's kept copy at %d: the stream holds %s there", lane.role, seq, stored.Subject)
	}
	return keptNext{stream: stream, stored: stored, cover: swept}, nil
}

func drainLaneRead(ctx context.Context, cfg listenerDeliveryHandlerConfig, stream string, lane keptLane, cover keptCover, start uint64, later []uint64) (keptNext, error) {
	var before uint64
	if len(later) != 0 {
		before = later[0]
	}
	floor, err := keptReadFloor(ctx, cfg, stream)
	if err != nil {
		return keptNext{}, err
	}
	stored, _, err := readKeptLaneBySubject(ctx, cfg, lane, start, floor, keptReadSiteDrain)
	var gap *keptGap
	if errors.As(err, &gap) {
		gap.stream, gap.before, gap.cover = stream, before, cover
		return keptNext{}, gap
	}
	drained := errors.Is(err, nats.ErrMsgNotFound)
	if err != nil && !drained {
		return keptNext{}, err
	}
	now, first, _, posErr := cfg.client.StreamPosition(ctx)
	switch {
	case posErr != nil:
		return keptNext{}, fmt.Errorf("read the stream's first sequence after role %s's kept lane from %d: %w", lane.role, start, posErr)
	case now != stream:
		return keptNext{}, fmt.Errorf("read role %s's kept lane from %d: the stream is %q, not %q, which the read began in", lane.role, start, now, stream)
	case first > start:
		return keptNext{}, &keptGap{stream: stream, start: start, to: first - 1, reason: bus.KeptGivenUpBelowBase, cover: cover}
	case before != 0 && (drained || stored.Sequence > before):
		return keptNext{}, &keptGap{stream: stream, start: before, to: before, reason: bus.KeptGivenUpMissing, cover: cover.reaching(start, before-1)}
	case drained:
		return keptNext{}, err
	}
	return keptNext{stream: stream, stored: stored, cover: cover.reaching(start, stored.Sequence-1)}, nil
}
