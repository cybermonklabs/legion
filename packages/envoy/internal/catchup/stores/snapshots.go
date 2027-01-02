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
	stateWait     = 4 * time.Second

	indexQuestions = 8
)

type storeSnapshots struct {
	last    bus.StreamInfo
	known   bool
	asks    bus.LeaderAsks
	silence silence
	kinds   [kindCount]kindSnapshots
}

type kindSnapshots struct {
	current   *snapshotFlight
	next      *snapshotFlight
	running   bool
	questions chan struct{}
}

type snapshotFlight struct {
	done    chan struct{}
	store   *Store
	ctx     context.Context
	info    bus.StreamInfo
	err     error
	waiters int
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
	flight := state.kinds[s.kind].current
	if flight == nil {
		flight = s.queueSnapshot(ctx, stream, state)
	} else {
		flight.waiters++
	}
	p.snapshotMu.Unlock()
	info, err := s.awaitSnapshot(ctx, stream, flight)
	if err == nil || ctx.Err() != nil || flight.sharesConnectionWith(s) {
		return info, err
	}
	return s.afterInfo(ctx, stream)
}

func (s *Store) afterInfo(ctx context.Context, stream string) (bus.StreamInfo, error) {
	ctx, cancel := snapshotLimit(ctx)
	defer cancel()
	p := s.places
	for {
		if err := ctx.Err(); err != nil {
			return bus.StreamInfo{}, err
		}
		p.snapshotMu.Lock()
		flight := s.queueSnapshot(ctx, stream, p.snapshotsFor(stream))
		p.snapshotMu.Unlock()
		info, err := s.awaitSnapshot(ctx, stream, flight)
		if err == nil || ctx.Err() != nil || flight.sharesConnectionWith(s) {
			return info, err
		}
	}
}

func (s *Store) queueSnapshot(ctx context.Context, stream string, state *storeSnapshots) *snapshotFlight {
	of := &state.kinds[s.kind]
	if of.next == nil {
		of.next = &snapshotFlight{done: make(chan struct{}), store: s, ctx: context.WithoutCancel(ctx)}
		if !of.running {
			of.running = true
			go s.places.runSnapshots(stream, state, of)
		}
	}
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
		info, err := p.askState(stream, flight)
		p.snapshotMu.Lock()
		flight.info, flight.err = info, err
		if err == nil {
			state.last, state.known = info, true
		}
		close(flight.done)
		of.current = nil
	}
	of.running = false
	p.snapshotMu.Unlock()
}

func (p *Places) askState(stream string, flight *snapshotFlight) (bus.StreamInfo, error) {
	type answer struct {
		info bus.StreamInfo
		err  error
	}
	open, end := context.WithCancel(flight.ctx)
	defer end()
	answers := make(chan answer)
	ask := func() {
		question, cancel := context.WithTimeout(open, stateWait)
		defer cancel()
		deadline, _ := question.Deadline()
		info, err := bus.ReadStreamInfo(question, flight.store.infoAPI, stream)
		if silent(err, deadline) {
			return
		}
		select {
		case answers <- answer{info, err}:
		case <-open.Done():
		}
	}
	began := time.Now()
	again := time.NewTicker(askAgain)
	defer again.Stop()
	for {
		go ask()
		for waits := true; waits; {
			select {
			case got := <-answers:
				if !errors.Is(got.err, bus.ErrNoLeaderAnswered) || !p.isSilent(stream) {
					return got.info, got.err
				}
			case <-again.C:
				waits = false
			}
		}
		p.hearsNothing(stream, began, !flight.store.conns.lost())
		if !p.isAwaited(flight) {
			return bus.StreamInfo{}, context.Canceled
		}
	}
}

func (p *Places) isAwaited(flight *snapshotFlight) bool {
	p.snapshotMu.Lock()
	defer p.snapshotMu.Unlock()
	return flight.waiters != 0
}

func (s *Store) awaitSnapshot(ctx context.Context, stream string, flight *snapshotFlight) (bus.StreamInfo, error) {
	defer func() {
		s.places.snapshotMu.Lock()
		flight.waiters--
		s.places.snapshotMu.Unlock()
	}()
	began := time.Now()
	select {
	case <-flight.done:
		if time.Since(began) > askAgain {
			s.metSilence.Store(true)
		}
		return flight.info, flight.err
	case <-ctx.Done():
		return bus.StreamInfo{}, s.places.whyOver(ctx, stream, ctx.Err())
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
	return r.store.requestInfo(ctx, conn, subject, body)
}

const (
	infoRequest  = ".STREAM.INFO."
	valueRequest = "$JS.API.STREAM.MSG.GET."
)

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
		reply, err := bus.RequestConfirmedOnConn(ctx, conn, subject, body)
		if err == nil {
			s.places.hears(stream)
		}
		return reply, err
	})
	if err == nil {
		state.asks.LeaderAnswered()
		s.places.leaderAnswers(stream)
	}
	return reply, err
}
