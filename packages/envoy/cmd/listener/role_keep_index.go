package main

import (
	"context"
	"errors"
	"sync"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

type keptLaneIndex struct {
	mu      sync.Mutex
	ready   bool
	through uint64
	copies  map[keptLane][]uint64
	window  uint64
}

func newKeptLaneIndex() *keptLaneIndex {
	return &keptLaneIndex{}
}

func (x *keptLaneIndex) publish(walk keptCopyWalk, through uint64) {
	if x == nil {
		return
	}
	copies := make(map[keptLane][]uint64)
	walk.each(func(lane keptLane, walked walkedKeptCopy) {
		copies[lane] = append(copies[lane], walked.seq)
	})
	x.mu.Lock()
	defer x.mu.Unlock()
	x.ready, x.through, x.copies, x.window = true, through, copies, 0
}

func (x *keptLaneIndex) clear() {
	if x == nil {
		return
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	x.ready, x.through, x.copies = false, 0, nil
}

func (x *keptLaneIndex) after(lane keptLane, after uint64) (seq uint64, exact, ready bool) {
	if x == nil {
		return 0, false, false
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if !x.ready {
		return 0, false, false
	}
	for _, kept := range x.copies[lane] {
		if kept > after {
			return kept, true, true
		}
	}
	return max(after, x.through) + 1, false, true
}

func (x *keptLaneIndex) windowStart(ctx context.Context, client *bus.Client) (uint64, error) {
	if x != nil {
		x.mu.Lock()
		window := x.window
		x.mu.Unlock()
		if window != 0 {
			return window, nil
		}
	}
	first, found, err := client.FirstSequenceWithin(ctx, keptSweepFirstWalk)
	if err != nil {
		return 0, err
	}
	if !found {
		return 1, nil
	}
	if x != nil {
		x.mu.Lock()
		if !x.ready {
			x.window = first
		}
		x.mu.Unlock()
	}
	return first, nil
}

func nextKeptCopy(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, after uint64) (bus.StoredMessage, error) {
	subject := lane.subject()
	for {
		seq, exact, ready := cfg.keptIndex.after(lane, after)
		switch {
		case !ready:
			window, err := cfg.keptIndex.windowStart(ctx, cfg.client)
			if err != nil {
				return bus.StoredMessage{}, err
			}
			return cfg.client.NextStoredMessage(ctx, subject, max(after+1, window))
		case !exact:
			return cfg.client.NextStoredMessage(ctx, subject, seq)
		}
		stored, err := cfg.client.StoredMessageAt(ctx, seq)
		if errors.Is(err, nats.ErrMsgNotFound) || err == nil && stored.Subject != subject {
			after = seq
			continue
		}
		return stored, err
	}
}
