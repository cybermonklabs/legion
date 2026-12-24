package main

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

type keptLaneIndex struct {
	mu      sync.Mutex
	ready   bool
	stream  string
	through uint64
	copies  map[keptLane][]uint64
}

func newKeptLaneIndex() *keptLaneIndex {
	return &keptLaneIndex{}
}

func (x *keptLaneIndex) publish(walk keptCopyWalk, through uint64, stream string) {
	if x == nil {
		return
	}
	copies := make(map[keptLane][]uint64)
	walk.each(func(lane keptLane, walked walkedKeptCopy) {
		copies[lane] = append(copies[lane], walked.seq)
	})
	x.mu.Lock()
	defer x.mu.Unlock()
	x.ready, x.stream, x.through, x.copies = stream != "", stream, through, copies
}

func (x *keptLaneIndex) clear() {
	if x == nil {
		return
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	x.ready, x.stream, x.through, x.copies = false, "", 0, nil
}

func (x *keptLaneIndex) after(lane keptLane, after uint64, stream string, last uint64) (seq uint64, exact, ready bool) {
	if x == nil {
		return 0, false, false
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if !x.ready || stream != x.stream || last < x.through {
		return 0, false, false
	}
	for _, kept := range x.copies[lane] {
		if kept > after {
			return kept, true, true
		}
	}
	return max(after, x.through) + 1, false, true
}

func recordedWalkStart(ctx context.Context, client *bus.Client, stream string, last uint64) (uint64, error) {
	start, found, err := client.ReadKeptSweepStart(ctx)
	if err != nil || !found || stream == "" || start.Stream != stream || start.From > last+1 {
		return 0, err
	}
	return start.From, nil
}

func nextKeptCopy(ctx context.Context, cfg listenerDeliveryHandlerConfig, lane keptLane, after uint64) (bus.StoredMessage, error) {
	subject := lane.subject()
	stream, first, last, err := cfg.client.StreamPosition(ctx)
	if err != nil {
		return bus.StoredMessage{}, err
	}
	for {
		seq, exact, ready := cfg.keptIndex.after(lane, after, stream, last)
		switch {
		case !ready:
			from, err := recordedWalkStart(ctx, cfg.client, stream, last)
			if err != nil {
				return bus.StoredMessage{}, err
			}
			return cfg.client.NextStoredMessage(ctx, subject, max(after+1, from))
		case !exact:
			return cfg.client.NextStoredMessage(ctx, subject, seq)
		}
		stored, err := cfg.client.StoredMessageAt(ctx, seq)
		switch {
		case errors.Is(err, nats.ErrMsgNotFound) && seq < first:
			after = seq
			continue
		case errors.Is(err, nats.ErrMsgNotFound):
			return bus.StoredMessage{}, fmt.Errorf("read role %s's kept copy at %d, which the sweep found and the stream still spans: %w", lane.role, seq, err)
		case err == nil && stored.Subject != subject:
			return bus.StoredMessage{}, fmt.Errorf("read role %s's kept copy at %d: the stream holds %s there", lane.role, seq, stored.Subject)
		}
		return stored, err
	}
}
