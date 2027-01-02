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
	flights[bus.StreamInfo]
	questions chan struct{}
}

type flights[T any] struct {
	current *flight[T]
	next    *flight[T]
	running bool
}

type flight[T any] struct {
	done    chan struct{}
	store   *Store
	ctx     context.Context
	got     T
	err     error
	waiters int
	end     context.CancelFunc
}

func (f *flight[T]) sharesConnectionWith(s *Store) bool { return f.store.conns == s.conns }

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
	info, err := await(ctx, s, flight)
	if err == nil || ctx.Err() != nil || flight.sharesConnectionWith(s) {
		return info, err
	}
	return s.afterInfo(ctx, stream)
}

func (s *Store) afterInfo(ctx context.Context, stream string) (bus.StreamInfo, error) {
	ctx, cancel := snapshotLimit(ctx)
	defer cancel()
	return takesNext(ctx, s, func() *flight[bus.StreamInfo] {
		return s.queueSnapshot(ctx, stream, s.places.snapshotsFor(stream))
	})
}

func takesNext[T any](ctx context.Context, s *Store, queue func() *flight[T]) (T, error) {
	for {
		if err := ctx.Err(); err != nil {
			var none T
			return none, err
		}
		s.places.snapshotMu.Lock()
		flight := queue()
		s.places.snapshotMu.Unlock()
		got, err := await(ctx, s, flight)
		if err == nil || ctx.Err() != nil || flight.sharesConnectionWith(s) {
			return got, err
		}
	}
}

func (s *Store) queueSnapshot(ctx context.Context, stream string, state *storeSnapshots) *flight[bus.StreamInfo] {
	of := &state.kinds[s.kind].flights
	return queue(ctx, s, of, func(_ context.Context, flight *flight[bus.StreamInfo]) (bus.StreamInfo, error) {
		info, err := s.places.askState(stream, of, flight)
		if err == nil {
			s.places.snapshotMu.Lock()
			state.last, state.known = info, true
			s.places.snapshotMu.Unlock()
		}
		return info, err
	})
}

func queue[T any](ctx context.Context, s *Store, of *flights[T], ask func(context.Context, *flight[T]) (T, error)) *flight[T] {
	if of.next == nil {
		of.next = &flight[T]{done: make(chan struct{}), store: s, ctx: context.WithoutCancel(ctx)}
		if !of.running {
			of.running = true
			go run(s.places, of, ask)
		}
	}
	of.next.waiters++
	return of.next
}

func run[T any](p *Places, of *flights[T], ask func(awaited context.Context, flight *flight[T]) (T, error)) {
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
		awaited, end := context.WithCancel(flight.ctx)
		flight.end = end
		p.snapshotMu.Unlock()
		got, err := ask(awaited, flight)
		end()
		p.snapshotMu.Lock()
		flight.got, flight.err = got, err
		close(flight.done)
		of.current = nil
	}
	of.running = false
	p.snapshotMu.Unlock()
}

func (p *Places) askState(stream string, of *flights[bus.StreamInfo], flight *flight[bus.StreamInfo]) (bus.StreamInfo, error) {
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
		if p.endsUnawaited(of, flight) {
			return bus.StreamInfo{}, context.Canceled
		}
	}
}

func (p *Places) endsUnawaited(of *flights[bus.StreamInfo], flight *flight[bus.StreamInfo]) bool {
	p.snapshotMu.Lock()
	defer p.snapshotMu.Unlock()
	if flight.waiters != 0 {
		return false
	}
	of.current = nil
	return true
}

func await[T any](ctx context.Context, s *Store, flight *flight[T]) (T, error) {
	defer func() {
		s.places.snapshotMu.Lock()
		if flight.waiters--; flight.waiters == 0 && flight.end != nil {
			flight.end()
		}
		s.places.snapshotMu.Unlock()
	}()
	defer s.NotesWait(time.Now())
	select {
	case <-flight.done:
		return flight.got, flight.err
	case <-ctx.Done():
		var none T
		return none, ctx.Err()
	}
}

type valueQuestion struct {
	kind    Kind
	subject string
	body    string
}

type sharedValues struct {
	store *Store
}

func (v sharedValues) RequestWithContext(ctx context.Context, subject string, body []byte) (*nats.Msg, error) {
	s := v.store
	if !strings.HasPrefix(subject, valueRequest) {
		return s.api.Requests.RequestWithContext(ctx, subject, body)
	}
	return takesNext(ctx, s, func() *flight[*nats.Msg] {
		return queue(ctx, s, s.places.valueFor(valueQuestion{s.kind, subject, string(body)}), func(awaited context.Context, flight *flight[*nats.Msg]) (*nats.Msg, error) {
			ctx, cancel := context.WithTimeout(context.WithValue(awaited, ownAsks{}, new(bus.LeaderAsks)), bus.RequestTimeout)
			defer cancel()
			return flight.store.api.Requests.RequestWithContext(ctx, subject, body)
		})
	})
}

type ownAsks struct{}

func (s *Store) asksOf(ctx context.Context) *bus.LeaderAsks {
	if own, shared := ctx.Value(ownAsks{}).(*bus.LeaderAsks); shared {
		return own
	}
	return s.asks
}

func (p *Places) valueFor(question valueQuestion) *flights[*nats.Msg] {
	if p.values == nil {
		p.values = make(map[valueQuestion]*flights[*nats.Msg])
	}
	of := p.values[question]
	if of == nil {
		of = new(flights[*nats.Msg])
		p.values[question] = of
	}
	return of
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
