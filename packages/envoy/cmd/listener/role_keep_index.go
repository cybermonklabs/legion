package main

import (
	"context"
	"errors"
	"fmt"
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
}

type keptIndexView struct {
	ready     bool
	stream    string
	through   uint64
	throughAt time.Time
	copies    []uint64
	open      keptOpenRange
}

func newKeptLaneIndex() *keptLaneIndex {
	return &keptLaneIndex{}
}

func (x *keptLaneIndex) publish(walk keptCopyWalk, through uint64, throughAt time.Time, stream string) {
	if x == nil {
		return
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	x.published, x.stream, x.through, x.throughAt, x.walk = true, stream, through, throughAt, walk
}

func (x *keptLaneIndex) clear() {
	if x == nil {
		return
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	x.published, x.stream, x.through, x.throughAt, x.walk = false, "", 0, time.Time{}, keptCopyWalk{}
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
	return x.walk.view(lane, x.stream, x.through, x.throughAt)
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
	state := keptSweepState{through: start.Through, throughAt: start.ThroughAt}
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

// nextKeptCopy is lane's first copy past after. It reads the copies the sweep held by exact
// sequence, a lane's open stretch by subject, and past the sweep's end by subject from there; with
// no sweep state for the stream it reads by subject from after.
func nextKeptCopy(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, after uint64) (bus.StoredMessage, error) {
	subject := lane.subject()
	stream, first, last, err := cfg.client.StreamPosition(ctx)
	if err != nil {
		return bus.StoredMessage{}, err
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
			// No pass named this lane's copies: the read by subject from after walks to its next
			// copy, so it waits its turn with the sweep's stretch reads (keptReadPacer).
			if err := cfg.keptReads.wait(ctx); err != nil {
				return bus.StoredMessage{}, err
			}
			return cfg.client.NextStoredMessage(ctx, subject, after+1)
		}
		index = state.held.view(lane, stream, state.through, state.throughAt)
	}
	var named []uint64
	for _, seq := range index.copies {
		if seq > after && seq >= first {
			named = append(named, seq)
		}
	}
	if index.open.from != 0 && after < index.open.through {
		// A read by subject finds the lane's first copy from where it starts, a named one included,
		// so it may start in the open stretch only when no named copy comes before that start.
		if start := max(after+1, index.open.from); len(named) == 0 || start < named[0] {
			return heldLaneRead(ctx, cfg, lane, start, named)
		}
	}
	for i, seq := range named {
		stored, err := cfg.client.StoredMessageAt(ctx, seq)
		switch {
		case errors.Is(err, nats.ErrMsgNotFound):
			// The stream removed the copy from inside its range, or cannot read the block that holds
			// it: a read by subject from there finds the lane's next copy, and fails on such a block.
			return heldLaneRead(ctx, cfg, lane, seq, named[i+1:])
		case err == nil && stored.Subject != subject:
			return bus.StoredMessage{}, fmt.Errorf("read role %s's kept copy at %d: the stream holds %s there", lane.role, seq, stored.Subject)
		}
		return stored, err
	}
	return cfg.client.NextStoredMessage(ctx, subject, max(after, index.through)+1)
}

// heldLaneRead reads lane by subject from start. An answer of no message while the sweep holds a
// later copy of the lane (later) is no proof the lane is drained, so it fails rather than reading
// as drained.
func heldLaneRead(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, start uint64, later []uint64) (bus.StoredMessage, error) {
	if err := cfg.keptReads.wait(ctx); err != nil {
		return bus.StoredMessage{}, err
	}
	stored, err := cfg.client.NextStoredMessage(ctx, lane.subject(), start)
	if errors.Is(err, nats.ErrMsgNotFound) && len(later) != 0 {
		return bus.StoredMessage{}, fmt.Errorf("read role %s's kept lane from %d: the stream answers no message, though the sweep holds the lane's copy at %d (%v)", lane.role, start, later[0], err)
	}
	return stored, err
}
