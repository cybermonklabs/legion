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

// keptLaneIndex is the kept copies the listener's last sweep pass held, by exact sequence, which
// a drain and the wake scan read instead of reading a lane by subject from its cursor: a read by
// subject walks every block from its start to the lane's next copy under the stream's read lock.
type keptLaneIndex struct {
	mu        sync.Mutex
	stream    string
	through   uint64
	throughAt time.Time
	walk      keptCopyWalk
	published bool
	// found is what drains read by subject in an open stretch since the last publish: per lane,
	// the copies they found and where the stretch now starts, for the next pass to take
	// (takeFound), so it does not read that part of the stretch again.
	found map[keptLane]keptFound
	// floor is the read floor of floorStream (readKeptLaneBySubject) that a pass or a drain read
	// at floorRead.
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
	through   uint64
	throughAt time.Time
	copies    []uint64
	open      keptOpenRange
	lost      uint64
	inMemory  bool
}

// provenEmpty is the last sequence through which v proves its lane holds no copy past after, or
// after when it proves none. At or below through, a pass named every copy of the lane the stream
// still held past the lane's cursor, or kept it inside the open stretch, and below the stream's
// first sequence the stream holds nothing; a copy or stretch a pass held there that the stream
// removed by age before the cursor passed it stays as lost. A cursor never moves back, and one
// that left the stream left every copy at or below it, so that holds past a cursor read since.
func (v keptIndexView) provenEmpty(after uint64) uint64 {
	end := v.through
	for _, seq := range v.copies {
		if seq > after {
			end = min(end, seq-1)
		}
	}
	if v.open.from != 0 && v.open.through > after {
		end = min(end, max(v.open.from, after+1)-1)
	}
	if v.lost > after {
		end = min(end, v.lost-1)
	}
	return max(end, after)
}

func newKeptLaneIndex() *keptLaneIndex {
	return &keptLaneIndex{}
}

func (x *keptLaneIndex) publish(walk keptCopyWalk, through uint64, throughAt time.Time, stream string) {
	if x == nil {
		return
	}
	var copied keptCopyWalk
	walk.each(copied.add)
	for lane, open := range walk.open {
		copied.openLane(lane, open)
	}
	for lane, lost := range walk.lost {
		copied.loseFrom(lane, lost)
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.stream != stream {
		x.found = nil
	}
	// What drains found since the sweep last took it still holds: the new state keeps it, and the
	// next pass takes it (takeFound).
	applyFound(&copied, x.found)
	x.published, x.stream, x.through, x.throughAt, x.walk = true, stream, through, throughAt, copied
}

// applyFound moves each open stretch of walk past the copies drains found in it (found), naming
// them. It is idempotent: a stretch already past what a drain found is left as it is.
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

// noteFound records that a drain's read by subject of lane from start found stored inside the
// lane's open stretch: no copy of the lane lies from start to stored, so the stretch starts past
// it.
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

// takeFound hands the sweep, and forgets, what drains found in the open stretches of stream. What
// a drain found is a fact about the stream (no copy of the lane lies before the sequence it
// found), so it holds for any state the sweep holds of that stream, also one a failed walk moved
// past the state last published.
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

// foundIn is what drains found in lane's open stretch of stream since the sweep last took it,
// read without forgetting it: a pass reads it just before it reads the lane's stretch, so it
// does not read again what a drain read meanwhile, and the next pass still takes it.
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
	x.published, x.stream, x.through, x.throughAt, x.walk, x.found = false, "", 0, time.Time{}, keptCopyWalk{}, nil
	x.floorStream, x.floor, x.floorRead = "", keptFloor{}, time.Time{}
}

// keepFloor keeps floor, the read floor of stream read at at, for the drains' reads by subject.
func (x *keptLaneIndex) keepFloor(stream string, floor keptFloor, at time.Time) {
	if x == nil {
		return
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	x.floorStream, x.floor, x.floorRead = stream, floor, at
}

// keptFloorReuse is how long a read floor serves the drains' reads, one sweep pass interval. The
// cached floor only decides whether a read by subject may start where it would; a drain that is
// refused reads the floor afresh before it gives anything up (roleKeepLaneCursor.giveUp).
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
	view := x.walk.view(lane, x.stream, x.through, x.throughAt)
	view.inMemory = true
	return view
}

func storedAtStands(ctx context.Context, client *bus.Client, seq uint64, at time.Time) (bool, error) {
	if seq == 0 {
		return false, nil
	}
	stored, err := client.StoredMessageAt(ctx, seq)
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
	through   uint64
	throughAt time.Time
	// relist is set when the record left its unseen lanes out (bus.KeptSweepStart.Relist): a lane
	// it does not hold may hold copies at or below through that no pass named.
	relist bool
}

// recordedSweep is the state the last completed sweep pass of any listener recorded
// (bus.KeptSweepStart), found when it names stream, ends at or before last, and the stream still
// holds at its Through the message that pass read there.
func recordedSweep(ctx context.Context, client *bus.Client, stream string, last uint64) (keptSweepState, bool, error) {
	start, found, err := client.ReadKeptSweepStart(ctx)
	if err != nil || !found || stream == "" || start.Stream != stream || start.Through == 0 || start.Through > last {
		return keptSweepState{}, false, err
	}
	stands, err := storedAtStands(ctx, client, start.Through, start.ThroughAt)
	if err != nil || !stands {
		return keptSweepState{}, false, err
	}
	state := keptSweepState{through: start.Through, throughAt: start.ThroughAt, relist: start.Relist}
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
		if held.Lost <= start.Through {
			state.held.loseFrom(lane, held.Lost)
		}
	}
	return state, true, nil
}

// Sites of readKeptLaneBySubject, which its slow-read line names.
const (
	keptReadSiteStretch = "stretch"
	keptReadSiteDrain   = "drain"
)

// keptBelowFloor refuses a read by subject of a kept lane that would start below the read floor,
// in the stream named stream: the caller gives the lane up from its cursor to below before, or to
// the floor when before is 0 (roleKeepLaneCursor.giveUp), and then reads on from there. empty is
// the last sequence through which the sweep proves the lane holds no copy past that cursor
// (keptIndexView.provenEmpty), 0 when no sweep state served the read.
type keptBelowFloor struct {
	stream string
	start  uint64
	floor  keptFloor
	before uint64
	empty  uint64
}

func (e *keptBelowFloor) Error() string {
	return fmt.Sprintf("a read by subject from %d would start below the read floor %d", e.start, e.floor.seq)
}

// readKeptLaneBySubject reads lane's first copy at or after start by the lane's subject. A read by
// subject loads every block from its start to the lane's next copy under the stream's read lock,
// which every publish waits behind, and nothing else bounds how far back its start lies, so a
// start below floor, the read floor (keptReadFloor), is refused (*keptBelowFloor) and never moved
// up: the caller decides what the stretch below the floor becomes. A read over roleKeepSlowRead
// holds the listener's next paced read for roleKeepReadSpacingMax and is logged with its subject,
// start, floor and site.
func readKeptLaneBySubject(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, start uint64, floor keptFloor, site string) (bus.StoredMessage, time.Duration, error) {
	if start < floor.seq {
		return bus.StoredMessage{}, 0, &keptBelowFloor{start: start, floor: floor}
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

// keptReadBytesMax is how many of the stream's newest bytes one read by subject of a kept lane may
// walk: the hub's disk read bound of about 5 MB a second, over one minute.
const keptReadBytesMax = 300_000_000

// keptFloor is the read floor of a pass: the lowest sequence a read by subject of a kept lane
// starts at, and the store time of the message there (zero when the stream no longer holds it).
type keptFloor struct {
	seq uint64
	at  time.Time
}

// readKeptFloor reads the read floor: the stream's newest cfg.keptReadFloorAge() and, by its mean
// message size, its newest cfg.keptReadBytesBound() bytes (bus.Client.ReadFloor); 0 when the
// stream holds no message.
func readKeptFloor(ctx context.Context, cfg listenerDeliveryHandlerConfig) (keptFloor, error) {
	seq, at, _, err := cfg.client.ReadFloor(ctx, cfg.keptReadFloorAge(), cfg.keptReadBytesBound())
	if err != nil {
		return keptFloor{}, fmt.Errorf("read the floor of the reads of the kept lanes: %w", err)
	}
	return keptFloor{seq: seq, at: at}, nil
}

// keptReadFloor is the floor of every read by subject of a kept lane (readKeptFloor). It reuses a
// floor a pass or a drain of this listener read within keptFloorReuse.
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

// keptPassFloor reads the floor of a pass's stretch reads, fresh, and reports whether it read
// one; a pass with none reads no stretch.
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

// nextKeptCopy is lane's first copy past after. It reads the copies the sweep held by exact
// sequence, a lane's open stretch by subject, and past the sweep's end by subject from there; with
// no sweep state for the stream, or a record that left the lane out to be listed again, it reads by
// subject from after. A read by subject that would start below the read floor, and a lane whose
// copies past after the stream removed by age, are refused with *keptBelowFloor, bounded by the
// next copy the sweep named, which is still read at its sequence.
func nextKeptCopy(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, after uint64) (bus.StoredMessage, error) {
	subject := lane.subject()
	stream, first, last, err := cfg.client.StreamPosition(ctx)
	if err != nil {
		return bus.StoredMessage{}, err
	}
	unnamed := func() (bus.StoredMessage, error) {
		// No pass named this lane's copies: the read by subject from after walks to its next copy,
		// so it waits its turn with the sweep's stretch reads (keptReadPacer).
		if err := cfg.keptReads.wait(ctx); err != nil {
			return bus.StoredMessage{}, err
		}
		return drainLaneRead(ctx, cfg, stream, lane, after+1, nil)
	}
	index := cfg.keptIndex.view(lane)
	if index.ready && index.stream == stream && last >= index.through {
		stands, err := storedAtStands(ctx, cfg.client, index.through, index.throughAt)
		if err != nil {
			return bus.StoredMessage{}, err
		}
		index.ready = stands
	} else {
		index.ready = false
	}
	if !index.ready {
		state, found, err := recordedSweep(ctx, cfg.client, stream, last)
		if err != nil {
			return bus.StoredMessage{}, err
		}
		if !found {
			return unnamed()
		}
		index = state.held.view(lane, stream, state.through, state.throughAt)
		if state.relist && len(index.copies) == 0 && index.open.from == 0 {
			return unnamed()
		}
	}
	var named []uint64
	for _, seq := range index.copies {
		if seq > after && seq >= first {
			named = append(named, seq)
		}
	}
	proven := func(stored bus.StoredMessage, err error) (bus.StoredMessage, error) {
		var below *keptBelowFloor
		if errors.As(err, &below) {
			below.empty = index.provenEmpty(after)
		}
		return stored, err
	}
	if after+1 < first {
		below := &keptBelowFloor{stream: stream, start: after + 1}
		if len(named) != 0 {
			below.before = named[0]
		}
		return proven(bus.StoredMessage{}, below)
	}
	if index.open.from != 0 && after < index.open.through {
		// A read by subject finds the lane's first copy from where it starts, a named one included,
		// so it may start in the open stretch only when no named copy comes before that start.
		if start := max(after+1, index.open.from); len(named) == 0 || start < named[0] {
			stored, err := heldLaneRead(ctx, cfg, stream, lane, start, named)
			if err == nil && index.inMemory {
				cfg.keptIndex.noteFound(lane, start, stored)
			}
			return proven(stored, err)
		}
	}
	for i, seq := range named {
		stored, err := cfg.client.StoredMessageAt(ctx, seq)
		switch {
		case errors.Is(err, nats.ErrMsgNotFound):
			// The stream removed the copy from inside its range, or cannot read the block that holds
			// it: a read by subject from there finds the lane's next copy, and fails on such a block.
			return proven(heldLaneRead(ctx, cfg, stream, lane, seq, named[i+1:]))
		case err == nil && stored.Subject != subject:
			return bus.StoredMessage{}, fmt.Errorf("read role %s's kept copy at %d: the stream holds %s there", lane.role, seq, stored.Subject)
		}
		return stored, err
	}
	return proven(drainLaneRead(ctx, cfg, stream, lane, max(after, index.through)+1, nil))
}

// heldLaneRead reads lane by subject from start. An answer of no message while the sweep holds a
// later copy of the lane (later) is no proof the lane is drained, so it fails rather than reading
// as drained.
func heldLaneRead(ctx context.Context, cfg listenerDeliveryHandlerConfig, stream string, lane keptLane, start uint64, later []uint64) (bus.StoredMessage, error) {
	if err := cfg.keptReads.wait(ctx); err != nil {
		return bus.StoredMessage{}, err
	}
	stored, err := drainLaneRead(ctx, cfg, stream, lane, start, later)
	if errors.Is(err, nats.ErrMsgNotFound) && len(later) != 0 {
		return bus.StoredMessage{}, fmt.Errorf("read role %s's kept lane from %d: the stream answers no message, though the sweep holds the lane's copy at %d (%v)", lane.role, start, later[0], err)
	}
	return stored, err
}

// drainLaneRead is a drain's read of lane by subject from start. A start below the read floor is
// refused (*keptBelowFloor), bounded by later[0], the next copy the sweep named, when there is one.
func drainLaneRead(ctx context.Context, cfg listenerDeliveryHandlerConfig, stream string, lane keptLane, start uint64, later []uint64) (bus.StoredMessage, error) {
	floor, err := keptReadFloor(ctx, cfg, stream)
	if err != nil {
		return bus.StoredMessage{}, err
	}
	stored, _, err := readKeptLaneBySubject(ctx, cfg, lane, start, floor, keptReadSiteDrain)
	var below *keptBelowFloor
	if errors.As(err, &below) {
		below.stream = stream
		if len(later) != 0 {
			below.before = later[0]
		}
	}
	return stored, err
}
