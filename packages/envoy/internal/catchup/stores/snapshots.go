package stores

import (
	"context"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

const (
	infoWait      = 2 * time.Second
	infoAgainWait = 4 * time.Second

	indexQuestions = 8
)

type storeSnapshots struct {
	last  bus.StreamInfo
	known bool
	asks  bus.LeaderAsks
	kinds [kindCount]kindSnapshots
}

type kindSnapshots struct {
	infos     readings[bus.StreamInfo]
	standing  standingReadings
	questions chan struct{}
}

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
		infos := &state.kinds[s.kind].infos
		flight := infos.current
		if flight == nil {
			flight = infos.queue(ctx, s, wait, 0, lookAt(stream))
		} else {
			flight.waiters++
		}
		p.snapshotMu.Unlock()
		info, err := flight.await(ctx)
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
	return nextReading(ctx, s, &s.snapshotsOf(stream).infos, 0, lookAt(stream))
}

func (s *Store) snapshotsOf(stream string) *kindSnapshots {
	s.places.snapshotMu.Lock()
	defer s.places.snapshotMu.Unlock()
	return &s.places.snapshotsFor(stream).kinds[s.kind]
}

func lookAt(stream string) readWith[bus.StreamInfo] {
	return func(ctx context.Context, s *Store) (bus.StreamInfo, error) {
		info, err := bus.ReadStreamInfo(ctx, s.infoAPI, stream)
		if err == nil {
			s.places.snapshotMu.Lock()
			state := s.places.snapshotsFor(stream)
			state.last, state.known = info, true
			s.places.snapshotMu.Unlock()
		}
		return info, err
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
	questions := s.snapshotsOf(stream).questions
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
