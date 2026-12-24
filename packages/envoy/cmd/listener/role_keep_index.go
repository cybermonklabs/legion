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

type keptLaneIndex struct {
	mu        sync.Mutex
	ready     bool
	stream    string
	through   uint64
	throughAt time.Time
	copies    map[keptLane][]uint64
}

type keptIndexView struct {
	ready     bool
	stream    string
	through   uint64
	throughAt time.Time
	copies    []uint64
}

func newKeptLaneIndex() *keptLaneIndex {
	return &keptLaneIndex{}
}

func (x *keptLaneIndex) publish(walk keptCopyWalk, through uint64, throughAt time.Time, stream string) {
	if x == nil {
		return
	}
	copies := make(map[keptLane][]uint64)
	walk.each(func(lane keptLane, walked walkedKeptCopy) {
		copies[lane] = append(copies[lane], walked.seq)
	})
	x.mu.Lock()
	defer x.mu.Unlock()
	x.ready, x.stream, x.through, x.throughAt, x.copies = stream != "", stream, through, throughAt, copies
}

func (x *keptLaneIndex) clear() {
	if x == nil {
		return
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	x.ready, x.stream, x.through, x.throughAt, x.copies = false, "", 0, time.Time{}, nil
}

func (x *keptLaneIndex) view(lane keptLane) keptIndexView {
	if x == nil {
		return keptIndexView{}
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	return keptIndexView{ready: x.ready, stream: x.stream, through: x.through, throughAt: x.throughAt, copies: x.copies[lane]}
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

func recordedWalkStart(ctx context.Context, client *bus.Client, stream string, last uint64) (uint64, walkedKeptCopy, error) {
	start, found, err := client.ReadKeptSweepStart(ctx)
	if err != nil || !found || stream == "" || start.Stream != stream || start.Through > last || start.From == 0 || start.From > start.Through+1 {
		return 0, walkedKeptCopy{}, err
	}
	stands, err := storedAtStands(ctx, client, start.Through, start.ThroughAt)
	if err != nil || !stands {
		return 0, walkedKeptCopy{}, err
	}
	mark := walkedKeptCopy{seq: start.Mark, stored: start.MarkAt}
	if mark.seq != 0 {
		stands, err := readBackStands(ctx, client, mark)
		if err != nil || !stands {
			return 0, walkedKeptCopy{}, err
		}
	}
	return start.From, mark, nil
}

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
		from, _, err := recordedWalkStart(ctx, cfg.client, stream, last)
		if err != nil {
			return bus.StoredMessage{}, err
		}
		return cfg.client.NextStoredMessage(ctx, subject, max(after+1, from))
	}
	for _, seq := range index.copies {
		if seq <= after {
			continue
		}
		stored, err := cfg.client.StoredMessageAt(ctx, seq)
		switch {
		case errors.Is(err, nats.ErrMsgNotFound) && seq < first:
			continue
		case errors.Is(err, nats.ErrMsgNotFound):
			return bus.StoredMessage{}, fmt.Errorf("read role %s's kept copy at %d, which the sweep found and the stream still spans: the stream answers none there (%v)", lane.role, seq, err)
		case err == nil && stored.Subject != subject:
			return bus.StoredMessage{}, fmt.Errorf("read role %s's kept copy at %d: the stream holds %s there", lane.role, seq, stored.Subject)
		}
		return stored, err
	}
	return cfg.client.NextStoredMessage(ctx, subject, max(after, index.through)+1)
}
