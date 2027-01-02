package stores

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

const (
	infoWait      = 2 * time.Second
	infoAgainWait = 4 * time.Second

	formerLeads = 30 * time.Second

	indexQuestions = 8
)

type storeSnapshots struct {
	last  bus.StreamInfo
	known bool

	highest    bus.StreamInfo
	lowerSince time.Time

	asks  bus.LeaderAsks
	kinds [kindCount]kindSnapshots
}

type kindSnapshots struct {
	current   *snapshotFlight
	next      *snapshotFlight
	running   bool
	questions chan struct{}
}

type snapshotFlight struct {
	done       chan struct{}
	store      *Store
	ctx        context.Context
	wait       time.Duration
	info       bus.StreamInfo
	err        error
	unanswered bool
	waiters    int
}

func (s *storeSnapshots) raise(info bus.StreamInfo) {
	switch {
	case !errors.Is(sameStore(s.highest, info), bus.ErrStreamWentBack), !s.lowerSince.IsZero() && time.Since(s.lowerSince) >= formerLeads:
		s.highest, s.lowerSince = info, time.Time{}
	case s.lowerSince.IsZero():
		s.lowerSince = time.Now()
	}
}

func (s *Store) highestInfo(stream string) bus.StreamInfo {
	s.places.snapshotMu.Lock()
	defer s.places.snapshotMu.Unlock()
	return s.places.snapshotsFor(stream).highest
}

func (f *snapshotFlight) sharesConnectionWith(s *Store) bool { return f.store.conns == s.conns }

func (p *Places) snapshotsFor(stream string) *storeSnapshots {
	if p.snapshots == nil {
		p.snapshots = make(map[string]*storeSnapshots)
	}
	state := p.snapshots[stream]
	if state == nil {
		state = new(storeSnapshots)
		for kind := range state.kinds {
			state.kinds[kind].questions = make(chan struct{}, indexQuestions)
		}
		p.snapshots[stream] = state
	}
	return state
}

func snapshotLimit(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, limited := ctx.Deadline(); limited {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, bus.RequestTimeout)
}

func (s *Store) beforeInfo(ctx context.Context, stream string) (bus.StreamInfo, error) {
	ctx, cancel := snapshotLimit(ctx)
	defer cancel()
	p := s.places
	for wait := infoWait; ; wait = infoAgainWait {
		if err := ctx.Err(); err != nil {
			return bus.StreamInfo{}, err
		}
		p.snapshotMu.Lock()
		state := p.snapshotsFor(stream)
		if state.known {
			info := state.last
			p.snapshotMu.Unlock()
			return info, nil
		}
		flight := state.kinds[s.kind].current
		if flight == nil {
			flight = s.queueSnapshot(ctx, stream, state, wait)
		} else {
			flight.waiters++
		}
		p.snapshotMu.Unlock()
		info, err := s.awaitSnapshot(ctx, flight)
		switch {
		case err == nil || ctx.Err() != nil:
			return info, err
		case flight.unanswered:
		case flight.sharesConnectionWith(s):
			return info, err
		default:
			return s.afterInfo(ctx, stream)
		}
	}
}

func (s *Store) afterInfo(ctx context.Context, stream string) (bus.StreamInfo, error) {
	ctx, cancel := snapshotLimit(ctx)
	defer cancel()
	p := s.places
	for wait := infoWait; ; wait = infoAgainWait {
		if err := ctx.Err(); err != nil {
			return bus.StreamInfo{}, err
		}
		p.snapshotMu.Lock()
		state := p.snapshotsFor(stream)
		flight := s.queueSnapshot(ctx, stream, state, wait)
		p.snapshotMu.Unlock()
		info, err := s.awaitSnapshot(ctx, flight)
		if err == nil || ctx.Err() != nil || (!flight.unanswered && flight.sharesConnectionWith(s)) {
			return info, err
		}
	}
}

func (s *Store) queueSnapshot(ctx context.Context, stream string, state *storeSnapshots, wait time.Duration) *snapshotFlight {
	of := &state.kinds[s.kind]
	if of.next == nil {
		of.next = &snapshotFlight{done: make(chan struct{}), store: s, ctx: context.WithoutCancel(ctx)}
		if !of.running {
			of.running = true
			go s.places.runSnapshots(stream, state, of)
		}
	}
	of.next.wait = max(of.next.wait, wait)
	of.next.waiters++
	return of.next
}

func (p *Places) runSnapshots(stream string, state *storeSnapshots, of *kindSnapshots) {
	p.snapshotMu.Lock()
	for of.next != nil {
		flight := of.next
		of.next, of.current = nil, flight
		if flight.waiters == 0 {
			flight.err = context.Canceled
			close(flight.done)
			of.current = nil
			continue
		}
		p.snapshotMu.Unlock()
		ctx, cancel := context.WithTimeout(flight.ctx, flight.wait)
		deadline, _ := ctx.Deadline()
		info, err := bus.ReadStreamInfo(ctx, flight.store.infoAPI, stream)
		unanswered := silent(err, deadline)
		cancel()
		p.snapshotMu.Lock()
		flight.info, flight.err, flight.unanswered = info, err, unanswered
		if err == nil {
			state.last, state.known = info, true
			state.raise(info)
		}
		close(flight.done)
		of.current = nil
	}
	of.running = false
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
	conn, err := r.store.conns.toStreamOf(subject)
	if err != nil {
		return nil, err
	}
	return inPlace(ctx, r.store.places, r.store.kind, func() (*nats.Msg, error) {
		return r.store.requestInfo(ctx, conn, subject, body)
	})
}

const infoRequest = ".STREAM.INFO."

func (s *Store) askIndex(ctx context.Context, conn *nats.Conn, stream, subject string, body []byte) (*nats.Msg, error) {
	s.places.snapshotMu.Lock()
	questions := s.places.snapshotsFor(stream).kinds[s.kind].questions
	s.places.snapshotMu.Unlock()
	reply, _, err := bus.Bounded(ctx, conn, func() (*nats.Msg, error) {
		select {
		case questions <- struct{}{}:
			defer func() { <-questions }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		return inPlace(ctx, s.places, s.kind, func() (*nats.Msg, error) {
			return askInfo(ctx, func(question context.Context) (*nats.Msg, error) {
				return s.requestInfo(question, conn, subject, body)
			})
		})
	})
	return reply, err
}

func askInfo(ctx context.Context, ask func(context.Context) (*nats.Msg, error)) (*nats.Msg, error) {
	limit, limited := ctx.Deadline()
	for wait := infoWait; ; wait = infoAgainWait {
		question, cancel := context.WithTimeout(ctx, wait)
		deadline, _ := question.Deadline()
		reply, err := ask(question)
		cancel()
		last := limited && !deadline.Before(limit)
		if last || ctx.Err() != nil || !silent(err, deadline) {
			return reply, err
		}
	}
}

func silent(err error, deadline time.Time) bool {
	return err != nil && !time.Now().Before(deadline)
}

func (s *Store) requestInfo(ctx context.Context, conn *nats.Conn, subject string, body []byte) (*nats.Msg, error) {
	_, stream, _ := strings.Cut(subject, infoRequest)
	s.places.snapshotMu.Lock()
	state := s.places.snapshotsFor(stream)
	s.places.snapshotMu.Unlock()
	reply, err := state.asks.Request(ctx, "STREAM.INFO", func(ctx context.Context) (*nats.Msg, error) {
		return bus.RequestConfirmedOnConn(ctx, conn, subject, body)
	})
	if err == nil {
		state.asks.LeaderAnswered()
	}
	return reply, err
}
