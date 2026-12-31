package main

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
)

const presenceInterval = 60 * time.Second

var presenceIntervalBuild string

var listenerPresenceInterval = listenerBuildDuration("presenceIntervalBuild", presenceIntervalBuild, presenceInterval)

const presenceReadLimit = 256

type presenceReads interface {
	StreamPresence(ctx context.Context) (bus.StreamPresence, error)
	ReadSequencePresence(ctx context.Context, stream string, binding bus.SequenceBinding, targets []bus.SequenceTarget) []bus.SequenceResult
}

type streamPresenceReads struct {
	consumers *bus.SessionConsumers
	client    *bus.Client
}

func (r streamPresenceReads) StreamPresence(ctx context.Context) (bus.StreamPresence, error) {
	return r.consumers.StreamPresence(ctx)
}

func (r streamPresenceReads) ReadSequencePresence(ctx context.Context, stream string, binding bus.SequenceBinding, targets []bus.SequenceTarget) []bus.SequenceResult {
	return r.client.ReadSequencePresence(ctx, stream, binding, targets)
}

type presenceObserver struct {
	relays   *sessionRelays
	reads    presenceReads
	logger   *logging.Logger
	state    bus.StreamPresence
	present  map[uint64]struct{}
	clock    clock.Clock
	walkHeld bool
}

func startPresenceObserver(ctx context.Context, relays *sessionRelays, reads presenceReads, clk clock.Clock, interval time.Duration, logger *logging.Logger) (done <-chan struct{}) {
	o := &presenceObserver{relays: relays, reads: reads, logger: logger, present: map[uint64]struct{}{}, clock: clk}
	ended := make(chan struct{})
	ticks := clock.NewTicker(clk, interval, false)
	go func() {
		defer close(ended)
		defer observeBeforePresenceExit()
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
	o.walkExpiry(ctx)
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
	if state.NumDeleted == 0 {
		o.relays.outcomes().presenceBacklog(0)
		return
	}
	queue := slices.DeleteFunc(owed, func(seq uint64) bool {
		_, present := o.present[seq]
		return present
	})
	if len(queue) == 0 {
		o.relays.outcomes().presenceBacklog(0)
		return
	}
	targets := make([]bus.SequenceTarget, min(len(queue), presenceReadLimit))
	for i := range targets {
		targets[i].Sequence = queue[i]
	}
	results := o.reads.ReadSequencePresence(ctx, bus.Stream, bus.SequenceBinding{StreamID: state.StreamID}, targets)
	waiting := len(queue)
	var unresolved *bus.SequenceResult
	for i := range results {
		result := &results[i]
		switch result.Presence {
		case bus.SequencePresent:
			o.present[result.Sequence] = struct{}{}
			waiting--
		case bus.SequenceAbsent:
			o.relays.presenceRemoved(state.StreamID, result.Sequence)
			waiting--
		default:
			if unresolved == nil {
				unresolved = result
			}
		}
	}
	o.relays.outcomes().presenceBacklog(waiting)
	if unresolved != nil && ctx.Err() == nil {
		o.logger.Warn("presence observer could not resolve an owed message; unresolved messages wait for the next cycle",
			slog.Uint64("stream_seq", unresolved.Sequence), slog.Int("waiting", waiting), slog.String("error", unresolved.Err.Error()))
	}
}

func (o *presenceObserver) walkExpiry(ctx context.Context) {
	err := o.relays.walkExpiry(ctx, cmp.Or[clock.Clock](o.clock, clock.Real()).Now())
	if ctx.Err() != nil {
		return
	}
	if err != nil && !o.walkHeld {
		o.logger.Warn("expiry walk stopped early because a read or write it needs failed; each cycle goes on from the last message whose recipients are all recorded", slog.String("error", err.Error()))
	}
	o.walkHeld = err != nil
}

func (m *sessionRelays) presenceSweep(streamID string, firstSeq uint64) []uint64 {
	var owed []uint64
	var removed map[string]uint64
	m.framesMu.Lock()
	for record := range m.records {
		for key, identity := range record.identities {
			switch {
			case key.streamID != streamID:
				m.retireLocked(record, identity)
			case identity.sends == 0:
			case key.seq < firstSeq:
				m.settleLocked(record, identity)
				removed = removedOf(removed, record.sessionID)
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
	m.expiredRemoved(removed)
	slices.Sort(owed)
	return slices.Compact(owed)
}

func (m *sessionRelays) presenceRemoved(streamID string, seq uint64) {
	key := relayIdentityKey{streamID: streamID, seq: seq}
	var removed map[string]uint64
	m.framesMu.Lock()
	for record := range m.records {
		if identity := record.identities[key]; identity != nil && identity.sends > 0 {
			m.settleLocked(record, identity)
			removed = removedOf(removed, record.sessionID)
		}
	}
	m.framesMu.Unlock()
	m.expiredRemoved(removed)
}

func removedOf(removed map[string]uint64, session string) map[string]uint64 {
	if removed == nil {
		removed = map[string]uint64{}
	}
	removed[session]++
	return removed
}

func (m *sessionRelays) expiredRemoved(removed map[string]uint64) {
	for session, n := range removed {
		m.outcomes().expired(session, expiryStreamRemoved, n)
	}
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
