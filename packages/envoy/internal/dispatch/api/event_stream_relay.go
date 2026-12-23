package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	eventRelayCoalesce = 2 * time.Millisecond
	eventRelayRetry    = time.Second
	eventRelayGapMin   = 10 * time.Millisecond
	eventRelayGapMax   = 250 * time.Millisecond
	relayLagEvery      = time.Second
)

// RelayLagMeasurement is the message a generation's read logs with its lag behind the head. A
// dashboard reads its lag_ms and lag_ids fields; rewording it is a contract change.
const RelayLagMeasurement = "dispatch: event stream relay lag behind the head"

// EventsChannel carries no payload and is notified as an event commit announces itself
// (events_notify, migration 0107), whichever process committed it. Of the live paths the relay
// alone listens on it, while something subscribes to it, and the delivery hub takes the events
// from the relay's feed; it is also the channel whose pglisten.Hub wake cmd/dispatch passes to
// RunSuggestionOutcomeSweep.
const EventsChannel = "dispatch_events"

type eventGapReread struct {
	first time.Duration
	clock clock.Clock
	timer clock.Timer
	now   bool
	wait  time.Duration
	safe  int64
	held  bool
	eager bool
}

var gapRereadNow = func() <-chan time.Time {
	now := make(chan time.Time)
	close(now)
	return now
}()

func (g *eventGapReread) schedule(safe int64, gap events.Gap) {
	g.stop()
	if gap == events.GapNone {
		g.wait, g.held, g.eager = 0, false, false
		return
	}
	backoff := eventGapBackoff(g.first)
	moved := g.wait == 0 || safe != g.safe
	g.safe = safe
	if gap == events.GapUnproven && moved {
		g.now, g.wait, g.held, g.eager = true, backoff.Next(0), false, true
		return
	}
	if moved || !g.held {
		g.wait, g.eager = backoff.Next(0), true
	} else {
		g.wait, g.eager = backoff.Next(g.wait), false
	}
	g.held = true
	g.timer = cmp.Or[clock.Clock](g.clock, clock.Real()).NewTimer(g.wait)
}

func eventGapBackoff(first time.Duration) retry.Backoff {
	return retry.Backoff{Base: cmp.Or(first, eventRelayGapMin), Cap: eventRelayGapMax}
}

func (g *eventGapReread) stop() {
	g.now = false
	if g.timer != nil {
		g.timer.Stop()
		g.timer = nil
	}
}

func (g *eventGapReread) due() <-chan time.Time {
	switch {
	case g.now:
		return gapRereadNow
	case g.timer != nil:
		return g.timer.C()
	}
	return nil
}

type relayedEvent struct {
	Event   model.Event
	Encoded []byte
}

type eventStreamRelay struct {
	server   *server
	lifetime context.Context

	dial                  func(ctx context.Context) (*pgx.Conn, error)
	coalesce, gapFallback time.Duration
	clock                 clock.Clock
	aroundPage            func() (ended func())
	aroundRead            func() (ended func())
	afterRead             func(safe int64, gap events.Gap)
	lagEvery              time.Duration

	running duty.Work

	mu         sync.Mutex
	starting   chan struct{}
	startsRead int
	generation *relayGeneration
}

type relayGeneration struct {
	stop   context.CancelFunc
	ended  <-chan struct{}
	stream *events.Stream[relayedEvent]
	wake   chan struct{}

	cursor      int64
	cursorAt    time.Time
	subscribers int
	lagLoggedAt time.Time
	behindSince time.Time
}

func newEventStreamRelay(s *server, lifetime context.Context) *eventStreamRelay {
	return &eventStreamRelay{server: s, lifetime: lifetime}
}

type relaySubscription struct {
	events <-chan relayedEvent
	ended  <-chan struct{}
	head   int64
	headAt time.Time
	wake   func()
	cancel func()
}

func (r *eventStreamRelay) subscribe(ctx context.Context, buffer int) (relaySubscription, error) {
	for {
		r.mu.Lock()
		if r.running.Stopped() || r.lifetime.Err() != nil {
			r.mu.Unlock()
			return relaySubscription{}, errorf(apicode.ShuttingDown, "the server is shutting down")
		}
		if g := r.generation; g != nil {
			defer r.mu.Unlock()
			return r.joinLocked(g, buffer), nil
		}
		if starting := r.starting; starting != nil {
			r.mu.Unlock()
			select {
			case <-starting:
				continue
			case <-ctx.Done():
				return relaySubscription{}, fmt.Errorf("wait for the event stream relay to start: %w", ctx.Err())
			}
		}
		starting := make(chan struct{})
		r.starting = starting
		r.mu.Unlock()

		cursor, cursorAt, err := r.server.firstRelayCursor(ctx, func() {
			r.mu.Lock()
			r.startsRead++
			r.mu.Unlock()
		})

		r.mu.Lock()
		r.starting = nil
		close(starting)
		if err != nil {
			r.mu.Unlock()
			return relaySubscription{}, fmt.Errorf("read the event stream relay's cursor: %w", err)
		}
		if r.lifetime.Err() != nil || !r.running.Begin(2) {
			r.mu.Unlock()
			return relaySubscription{}, errorf(apicode.ShuttingDown, "the server is shutting down")
		}
		g := r.startLocked(cursor, cursorAt)
		subscription := r.joinLocked(g, buffer)
		r.mu.Unlock()
		return subscription, nil
	}
}

func (r *eventStreamRelay) joinLocked(g *relayGeneration, buffer int) relaySubscription {
	feed, unsubscribe := g.stream.Subscribe(buffer)
	g.subscribers++
	cancel := sync.OnceFunc(func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		unsubscribe()
		g.subscribers--
		if g.subscribers == 0 && r.generation == g {
			r.generation = nil
			g.stop()
		}
	})
	return relaySubscription{
		events: feed, ended: g.ended, head: g.cursor, headAt: g.cursorAt,
		wake: func() { signal(g.wake) }, cancel: cancel,
	}
}

func (r *eventStreamRelay) startLocked(cursor int64, cursorAt time.Time) *relayGeneration {
	runCtx, stop := context.WithCancel(r.lifetime)
	g := &relayGeneration{
		stop:     stop,
		ended:    runCtx.Done(),
		stream:   events.NewStream[relayedEvent](),
		wake:     make(chan struct{}, 1),
		cursor:   cursor,
		cursorAt: cursorAt,
	}
	dial := r.dial
	if dial == nil {
		dial = r.server.listen
	}
	listener := &pglisten.Listener{
		Owner:       "dispatch",
		Dial:        dial,
		Channels:    []string{EventsChannel},
		Clock:       r.clock,
		OnConnected: g.onConnected,
		OnNotify:    g.onNotify,
	}
	go func() { defer r.running.Done(); listener.Run(runCtx) }()
	go func() { defer r.running.Done(); r.run(runCtx, g) }()
	r.generation = g
	return g
}

func (r *eventStreamRelay) wait() {
	r.mu.Lock()
	r.running.Stop()
	r.mu.Unlock()
	r.running.Wait()
}

func (r *eventStreamRelay) endLocked(g *relayGeneration) {
	if r.generation == g {
		r.generation = nil
	}
	g.stop()
	g.stream.CloseAll()
}

func (g *relayGeneration) onNotify(_, _ string) { signal(g.wake) }

func (g *relayGeneration) onConnected() { signal(g.wake) }

func (r *eventStreamRelay) run(ctx context.Context, g *relayGeneration) {
	timers := cmp.Or[clock.Clock](r.clock, clock.Real())
	gaps := eventGapReread{first: r.gapFallback, clock: timers}
	defer gaps.stop()
	for {
		checkReset := true
		select {
		case <-ctx.Done():
			return
		case <-g.wake:
			if !gaps.eager && timers.Sleep(ctx, r.window()) != nil {
				return
			}
		case <-gaps.due():
			checkReset = false
			if gaps.eager {
				select {
				case <-g.wake:
					checkReset = true
				default:
				}
			}
		}
		gaps.stop()
		var ended func()
		if r.aroundRead != nil {
			ended = r.aroundRead()
		}
		started := timers.Now()
		safe, gap, ok := r.read(ctx, g, checkReset)
		for !ok {
			r.measureLag(g, timers.Now(), timers.Now().Sub(started))
			if timers.Sleep(ctx, eventRelayRetry) != nil {
				if ended != nil {
					ended()
				}
				return
			}
			safe, gap, ok = r.read(ctx, g, checkReset)
		}
		if ended != nil {
			ended()
		}
		gaps.schedule(safe, gap)
		r.measureLag(g, timers.Now(), timers.Now().Sub(started))
		if r.afterRead != nil {
			r.afterRead(safe, gap)
		}
	}
}

func (r *eventStreamRelay) read(ctx context.Context, g *relayGeneration, checkReset bool) (safe int64, gap events.Gap, ok bool) {
	tracked := poolguard.WithTransactionTracking(ctx)
	horizon := r.server.horizon()
	if checkReset {
		if reset, ok := r.resetCursor(tracked, g); reset || !ok {
			return 0, events.GapNone, ok
		}
	}
	safe, err := horizon.Safe(tracked)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("dispatch: the event stream relay could not observe the event log's safe horizon; retrying", "error", err)
		}
		return 0, events.GapNone, false
	}
	for {
		cursor, at := r.at(g)
		if cursor >= safe {
			return safe, horizon.Gap(), true
		}
		committed, err := r.page(tracked, cursor, at, safe)
		if err != nil {
			if ctx.Err() == nil {
				slog.Warn("dispatch: the event stream relay could not read the committed events; retrying", "error", err)
			}
			return 0, events.GapNone, false
		}
		if len(committed) == 0 {
			if reset, ok := r.resetCursor(tracked, g); reset || !ok {
				return 0, events.GapNone, ok
			}
			return safe, horizon.Gap(), true
		}
		relayed := make([]relayedEvent, len(committed))
		for index, event := range committed {
			encoded, err := encodeLiveEvent(event)
			if err != nil {
				slog.Warn("dispatch: the event stream relay could not encode a committed event; retrying", "id", event.ID, "error", err)
				return 0, events.GapNone, false
			}
			relayed[index] = relayedEvent{Event: event, Encoded: encoded}
		}
		r.publish(g, relayed)
		if len(committed) < maxEventReplay {
			return safe, horizon.Gap(), true
		}
	}
}

func (r *eventStreamRelay) page(ctx context.Context, after int64, afterAt time.Time, through int64) ([]model.Event, error) {
	if r.aroundPage != nil {
		if ended := r.aroundPage(); ended != nil {
			defer ended()
		}
	}
	return r.server.readEventsAfterIDOnLog(ctx, model.Actor{}, after, afterAt, through, maxEventReplay)
}

func (r *eventStreamRelay) publish(g *relayGeneration, page []relayedEvent) {
	if len(page) == 0 {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, event := range page {
		g.stream.Publish(event)
	}
	last := page[len(page)-1].Event
	g.cursor, g.cursorAt = last.ID, last.CreatedAt
}

func (r *eventStreamRelay) resetCursor(ctx context.Context, g *relayGeneration) (reset, ok bool) {
	cursor, at := r.at(g)
	maxID, cursorAt, err := events.EventCursorCheck(ctx, r.server.deps.Store.Pool, cursor)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("dispatch: the event stream relay could not check its cursor against the event log; retrying", "error", err)
		}
		return false, false
	}
	if !events.EventLogWasReset(cursor, at, maxID, cursorAt) {
		return false, true
	}
	r.server.resetEventHorizon()
	r.mu.Lock()
	r.endLocked(g)
	r.mu.Unlock()
	slog.Warn("dispatch: the event log was reset; the event stream relay forgot its horizon and ended its open subscriptions",
		"cursor", cursor, "newest", maxID)
	return true, true
}

func (r *eventStreamRelay) at(g *relayGeneration) (int64, time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return g.cursor, g.cursorAt
}

func (r *eventStreamRelay) measureLag(g *relayGeneration, now time.Time, read time.Duration) {
	cursor, _ := r.at(g)
	horizon := r.server.horizon()
	newest := horizon.Newest()
	if newest < cursor {
		g.behindSince = time.Time{}
		return
	}
	switch {
	case newest == cursor:
		g.behindSince = time.Time{}
	case g.behindSince.IsZero():
		g.behindSince = now
	}
	if !g.lagLoggedAt.IsZero() && now.Sub(g.lagLoggedAt) < cmp.Or(r.lagEvery, relayLagEvery) {
		return
	}
	g.lagLoggedAt = now
	lagMs := int64(0)
	if !g.behindSince.IsZero() {
		lagMs = now.Sub(g.behindSince).Milliseconds()
	}
	r.server.log().Info(RelayLagMeasurement,
		"lag_ms", lagMs, "lag_ids", newest-cursor, "read_ms", read.Milliseconds(),
		"cursor", cursor, "safe_horizon", horizon.Proven(), "newest", newest)
}

func (r *eventStreamRelay) window() time.Duration {
	if r.coalesce == 0 {
		return eventRelayCoalesce
	}
	return r.coalesce
}

func (s *server) firstRelayCursor(ctx context.Context, read func()) (int64, time.Time, error) {
	pool := s.deps.Store.Pool
	floor, err := s.firstRelayFloor(ctx)
	if err != nil {
		return 0, time.Time{}, err
	}
	newest, gaps, err := eventLogGapsAbove(ctx, pool, floor)
	if err != nil {
		return 0, time.Time{}, err
	}
	read()
	if _, err := s.horizon().Await(ctx); err != nil {
		return 0, time.Time{}, err
	}
	through := newest
	if len(gaps.from) > 0 {
		late, err := firstEventInGaps(ctx, pool, gaps)
		if err != nil {
			return 0, time.Time{}, err
		}
		if late > 0 {
			through = late - 1
		}
	}
	return lastEventThrough(ctx, pool, through)
}

func (s *server) firstRelayFloor(ctx context.Context) (int64, error) {
	if s.bootMark != nil {
		select {
		case <-s.bootMark:
		case <-ctx.Done():
			return 0, ctx.Err()
		}
	}
	floor, ok, _, err := s.writerFloor(ctx)
	if err != nil {
		return 0, err
	}
	if !ok && floor == 0 {
		slog.Warn("dispatch: the event stream relay's start reads the whole event log: an event insert of this database has been open since before every mark it keeps, and no horizon is proven or persisted")
	}
	return floor, nil
}

func (s *server) takeBootMark() {
	if s.deps.Store == nil || s.deps.Store.Pool == nil {
		return
	}
	s.bootMark = make(chan struct{})
	go func() {
		defer close(s.bootMark)
		mark, err := s.horizon().Mark(s.lifetime)
		if err != nil {
			if s.lifetime.Err() == nil {
				slog.Warn("dispatch: could not take the event log's boot mark; readers of the event log mark it themselves", "error", err)
			}
			return
		}
		s.eventMarks.setBoot(mark)
	}()
}

type eventLogGaps struct {
	from, to []int64
}

func eventLogGapsAbove(ctx context.Context, q queryer, floor int64) (int64, eventLogGaps, error) {
	var newest int64
	var gaps eventLogGaps
	err := q.QueryRow(ctx, `
		with ids as (
			select id, coalesce(lag(id) over (order by id), $1) as prev from events where id > $1
		)
		select (select coalesce(max(id), 0) from events),
			coalesce(array_agg(prev + 1 order by id) filter (where id > prev + 1), '{}'),
			coalesce(array_agg(id - 1 order by id) filter (where id > prev + 1), '{}')
		from ids
	`, floor).Scan(&newest, &gaps.from, &gaps.to)
	if err == nil && floor > newest {
		return eventLogGapsAbove(ctx, q, 0)
	}
	return newest, gaps, err
}

func firstEventInGaps(ctx context.Context, q queryer, gaps eventLogGaps) (int64, error) {
	var id int64
	err := q.QueryRow(ctx, `
		select coalesce(min(e.id), 0)
		from unnest($1::bigint[], $2::bigint[]) as gap(first, last)
		join events e on e.id between gap.first and gap.last
	`, gaps.from, gaps.to).Scan(&id)
	return id, err
}

// listen dials a LISTEN connection of its own on the server's listener pool (Deps.Listen),
// hijacked so it holds no pooled connection (store.Hijack): the event stream relay's, the delivery
// hub's and the test hooks' listeners dial here.
func (s *server) listen(ctx context.Context) (*pgx.Conn, error) {
	return store.Hijack(ctx, s.deps.Store.Pool, s.deps.Listen)
}

func (s *server) horizon() *events.Horizon {
	if s.deps.Horizon == nil {
		panic("api: the server has no event horizon pool (Deps.Horizon); Register declares one for a Store given none")
	}
	s.horizonOnce.Do(func() {
		pool, err := s.deps.Horizon.Open()
		if err != nil && !errors.Is(err, store.ErrPoolClosed) {
			slog.Error("dispatch: could not open the event horizon's pool; the event log's live readers observe through the shared request pool, behind the API's requests, until the process restarts",
				"error", err)
		}
		if err == nil {
			s.eventHorizon = events.NewHorizon(pool)
		} else {
			s.eventHorizon = events.NewHorizon(s.deps.Store.Pool)
		}
		s.eventHorizon.PersistProven()
		s.eventHorizon.SetStallWarning(s.deps.HorizonStallAfter, s.deps.HorizonWarnEvery)
	})
	return s.eventHorizon
}

func (s *server) resetEventHorizon() {
	s.horizon().Reset()
	s.eventMarks.forget()
}

func lastEventThrough(ctx context.Context, q queryer, through int64) (int64, time.Time, error) {
	var id int64
	var at time.Time
	err := q.QueryRow(ctx, `select id, created_at from events where id <= $1 order by id desc limit 1`, through).Scan(&id, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, time.Time{}, nil
	}
	return id, at, err
}
