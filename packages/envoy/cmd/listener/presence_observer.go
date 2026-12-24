package main

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
)

const presenceInterval = 60 * time.Second

var presenceIntervalBuild string

var listenerPresenceInterval = listenerBuildDuration("presenceIntervalBuild", presenceIntervalBuild, presenceInterval)

const presenceReadLimit = 256

type presenceReads interface {
	StreamPresence(ctx context.Context) (bus.StreamPresence, error)
	StoredMessageExists(ctx context.Context, seq uint64) (bool, error)
}

type streamPresenceReads struct {
	consumers *bus.SessionConsumers
	client    *bus.Client
}

func (r streamPresenceReads) StreamPresence(ctx context.Context) (bus.StreamPresence, error) {
	return r.consumers.StreamPresence(ctx)
}

func (r streamPresenceReads) StoredMessageExists(ctx context.Context, seq uint64) (bool, error) {
	return r.client.StoredMessageExists(ctx, seq)
}

type presenceObserver struct {
	relays  *sessionRelays
	reads   presenceReads
	logger  *logging.Logger
	state   bus.StreamPresence
	present map[uint64]struct{}
}

func startPresenceObserver(ctx context.Context, relays *sessionRelays, reads presenceReads, clk clock.Clock, interval time.Duration, logger *logging.Logger) (done <-chan struct{}) {
	o := &presenceObserver{relays: relays, reads: reads, logger: logger, present: map[uint64]struct{}{}}
	ended := make(chan struct{})
	ticks := clock.NewTicker(clk, interval, false)
	go func() {
		defer close(ended)
		defer ticks.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticks.C():
				ticks.Took()
				o.cycle(ctx)
				ticks.Next()
			}
		}
	}()
	return ended
}

func (o *presenceObserver) cycle(ctx context.Context) {
	state, err := o.reads.StreamPresence(ctx)
	if err != nil {
		if ctx.Err() == nil {
			o.logger.Warn("presence observer could not read the stream's state; no owed message is judged this cycle",
				slog.String("error", err.Error()))
		}
		return
	}
	o.relays.holdStreamFront(state.StreamID, state.FirstSeq)
	if state != o.state {
		o.state = state
		clear(o.present)
	}
	owed := o.relays.presenceSweep(state.StreamID, state.FirstSeq)
	for seq := range o.present {
		if _, found := slices.BinarySearch(owed, seq); !found {
			delete(o.present, seq)
		}
	}
	if state.NumDeleted == 0 || state.Interest {
		o.relays.outcomes().presenceBacklog(0)
		return
	}
	queue := slices.DeleteFunc(owed, func(seq uint64) bool {
		_, present := o.present[seq]
		return present
	})
	read := 0
	var removed []uint64
	defer func() { o.relays.presenceRemoved(state.StreamID, removed) }()
	for _, seq := range queue[:min(len(queue), presenceReadLimit)] {
		exists, err := o.reads.StoredMessageExists(ctx, seq)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			o.logger.Warn("presence observer could not read an owed message; it and the owed messages after it wait for the next cycle",
				slog.Uint64("stream_seq", seq), slog.Int("waiting", len(queue)-read), slog.String("error", err.Error()))
			break
		}
		read++
		if exists {
			o.present[seq] = struct{}{}
			continue
		}
		removed = append(removed, seq)
	}
	o.relays.outcomes().presenceBacklog(len(queue) - read)
}

func (m *sessionRelays) presenceSweep(streamID string, firstSeq uint64) []uint64 {
	var owed []uint64
	removed := 0
	m.framesMu.Lock()
	unseen := m.unseenLocked()
	for record := range m.records {
		for key, identity := range record.identities {
			switch {
			case key.streamID != streamID:
				m.retireLocked(record, identity)
			case !owedNow(identity, unseen):
				if identity.settled && key.seq < firstSeq {
					m.dropIdentityLocked(record, identity)
				}
			case key.seq < firstSeq:
				m.removedLocked(record, identity)
				removed++
			default:
				owed = append(owed, key.seq)
			}
		}
		for id := range record.done {
			if id != streamID {
				delete(record.done, id)
			}
		}
	}
	m.framesMu.Unlock()
	m.outcomes().expired(expiryStreamRemoved, uint64(removed))
	slices.Sort(owed)
	return slices.Compact(owed)
}

func (m *sessionRelays) presenceRemoved(streamID string, seqs []uint64) {
	if len(seqs) == 0 {
		return
	}
	removed := 0
	m.framesMu.Lock()
	var unseen map[*relayIdentity]bool
	for _, seq := range seqs {
		key := relayIdentityKey{streamID: streamID, seq: seq}
		for record := range m.records {
			identity := record.identities[key]
			if identity == nil {
				continue
			}
			if unseen == nil {
				unseen = m.unseenLocked()
			}
			if owedNow(identity, unseen) {
				m.removedLocked(record, identity)
				removed++
			}
		}
	}
	m.framesMu.Unlock()
	m.outcomes().expired(expiryStreamRemoved, uint64(removed))
}

type heldStreamFront struct {
	streamID string
	firstSeq uint64
}

func (m *sessionRelays) holdStreamFront(streamID string, firstSeq uint64) {
	if m == nil || m.delivery == nil || streamID == "" {
		return
	}
	m.delivery.heldStream.Store(&heldStreamFront{streamID: streamID, firstSeq: firstSeq})
}
