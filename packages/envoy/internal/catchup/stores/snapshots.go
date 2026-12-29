package stores

import (
	"context"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

type storeSnapshots struct {
	last     bus.StreamInfo
	known    bool
	current  *snapshotFlight
	next     *snapshotFlight
	running  bool
	requests chan struct{}
}

type snapshotFlight struct {
	done    chan struct{}
	store   *Store
	ctx     context.Context
	info    bus.StreamInfo
	err     error
	waiters int
}

func (f *snapshotFlight) sharesLimitsWith(s *Store) bool {
	return f.store.conn == s.conn && f.store.kind == s.kind
}

func (p *Places) snapshotsFor(stream string) *storeSnapshots {
	if p.snapshots == nil {
		p.snapshots = make(map[string]*storeSnapshots)
	}
	state := p.snapshots[stream]
	if state == nil {
		state = &storeSnapshots{requests: make(chan struct{}, 1)}
		p.snapshots[stream] = state
	}
	return state
}

func (s *Store) beforeInfo(ctx context.Context, stream string) (bus.StreamInfo, error) {
	if err := ctx.Err(); err != nil {
		return bus.StreamInfo{}, err
	}
	p := s.places
	p.snapshotMu.Lock()
	state := p.snapshotsFor(stream)
	if state.known {
		info := state.last
		p.snapshotMu.Unlock()
		return info, nil
	}
	flight := state.current
	if flight == nil {
		flight = s.queueSnapshot(ctx, stream, state)
	} else {
		flight.waiters++
	}
	p.snapshotMu.Unlock()
	info, err := s.awaitSnapshot(ctx, flight)
	if err != nil && ctx.Err() == nil && !flight.sharesLimitsWith(s) {
		return s.afterInfo(ctx, stream)
	}
	return info, err
}

func (s *Store) afterInfo(ctx context.Context, stream string) (bus.StreamInfo, error) {
	for {
		if err := ctx.Err(); err != nil {
			return bus.StreamInfo{}, err
		}
		p := s.places
		p.snapshotMu.Lock()
		state := p.snapshotsFor(stream)
		flight := s.queueSnapshot(ctx, stream, state)
		p.snapshotMu.Unlock()
		info, err := s.awaitSnapshot(ctx, flight)
		if err == nil || ctx.Err() != nil || flight.sharesLimitsWith(s) {
			return info, err
		}
	}
}

func (s *Store) queueSnapshot(ctx context.Context, stream string, state *storeSnapshots) *snapshotFlight {
	if state.next == nil {
		state.next = &snapshotFlight{done: make(chan struct{}), store: s, ctx: context.WithoutCancel(ctx)}
		if !state.running {
			state.running = true
			go s.places.runSnapshots(stream, state)
		}
	}
	state.next.waiters++
	return state.next
}

func (p *Places) runSnapshots(stream string, state *storeSnapshots) {
	p.snapshotMu.Lock()
	for state.next != nil {
		flight := state.next
		state.next, state.current = nil, flight
		if flight.waiters == 0 {
			flight.err = context.Canceled
			close(flight.done)
			state.current = nil
			continue
		}
		p.snapshotMu.Unlock()
		ctx, cancel := context.WithTimeout(flight.ctx, bus.RequestTimeout)
		info, err := bus.ReadStreamInfo(ctx, flight.store.infoAPI, stream)
		cancel()
		p.snapshotMu.Lock()
		flight.info, flight.err = info, err
		if err == nil {
			state.last, state.known = info, true
		}
		close(flight.done)
		state.current = nil
	}
	state.running = false
	p.snapshotMu.Unlock()
}

func (s *Store) awaitSnapshot(ctx context.Context, flight *snapshotFlight) (bus.StreamInfo, error) {
	defer func() {
		s.places.snapshotMu.Lock()
		flight.waiters--
		s.places.snapshotMu.Unlock()
	}()
	select {
	case <-flight.done:
		return flight.info, flight.err
	case <-ctx.Done():
		return bus.StreamInfo{}, ctx.Err()
	}
}

type infoRequests struct {
	store *Store
}

func (r infoRequests) RequestWithContext(ctx context.Context, subject string, body []byte) (*nats.Msg, error) {
	place, err := r.store.places.Take(ctx, r.store.kind)
	if err != nil {
		return nil, err
	}
	defer place.Release()
	return r.store.request(ctx, subject, body)
}

func (s *Store) request(ctx context.Context, subject string, body []byte) (*nats.Msg, error) {
	_, stream, info := strings.Cut(subject, ".STREAM.INFO.")
	if info {
		s.places.snapshotMu.Lock()
		requests := s.places.snapshotsFor(stream).requests
		s.places.snapshotMu.Unlock()
		select {
		case requests <- struct{}{}:
			defer func() { <-requests }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return bus.RequestConfirmedOnConn(ctx, s.conn, subject, body)
}
