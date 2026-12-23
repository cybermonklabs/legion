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
	// eventRelayCoalesce is how long a notification waits before the relay reads what it
	// announced. One transaction commonly commits several events (an issue write and its
	// children's), and the trigger notifies once per statement; Postgres delivers all of a
	// transaction's notifications at its commit, back to back, so a window of a couple of
	// milliseconds collapses them into one read, and a longer one only delays the frame. It was
	// 25 ms; under the event horizon every read already pays a reset check and an observation
	// after the window, and at half the 2026-10-26 load the 25 ms window put a live frame 14 ms
	// further behind its commit than it was before the horizon (INFRA-636). A notification
	// arriving during a read leaves one signal, which becomes one more read after it, so a burst
	// of commits still costs at most one read per read's own duration. A read that left a gap
	// open takes the next notification without the window (eventGapReread.eager): that read is
	// the one that closes the gap.
	eventRelayCoalesce = 2 * time.Millisecond
	// eventRelayRetry is how long the relay waits before reading again after a read failed, the
	// delivery hub's retry (catchUp). The notification that woke the failed read does not come
	// again, so nothing but the relay itself will ask for those rows.
	eventRelayRetry = time.Second
	// eventRelayGapMin and eventRelayGapMax bound the fallback re-read a generation schedules
	// while a gap stands open above the safe horizon held by an older transaction
	// (events.GapHeld): it first waits eventRelayGapMin, doubles the wait up to eventRelayGapMax
	// while the horizon stays where it was (eventGapBackoff), and starts again from
	// eventRelayGapMin each time the horizon moves. The transaction holding the gap is an event
	// write whose commit notifies, and that notification reads at once; the fallback is for one
	// that ends without notifying (an event write that rolls back, or one that only updated
	// events), which nothing else would announce. It runs only while a gap is open.
	// eventRelayGapMin is how soon a generation re-reads a gap whose write ended without
	// notifying just after the read that found it held, so such a write holds its events back
	// about 10 ms; eventRelayGapMax bounds what a gap held open costs, one observation of the
	// horizon every 250 ms for as long as its write stays open, and how late past such a write's
	// end the generation publishes what it held back.
	eventRelayGapMin = 10 * time.Millisecond
	eventRelayGapMax = 250 * time.Millisecond
	// relayLagEvery bounds how often a generation's read logs its lag behind the head
	// (RelayLagMeasurement): at most once a second, so a relay reading a burst of commits records
	// its lag without a line per read. The horizon's own gauge (events.LagMeasurement) records how
	// far the safe horizon is behind the head; this one records how far the relay's published
	// cursor is behind the head, and how long the read that left it there took (read_ms), which is
	// what a slow page, a retry or a redial adds on top of the horizon's lag.
	relayLagEvery = time.Second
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

// eventGapReread schedules a generation's re-read while a gap stands open above the safe horizon
// (run), on the cadence the horizon's package documentation describes ("Cadence"): at once when
// the read's own observation is the only one unproven (events.GapUnproven), since observing again
// proves it unless an event write of this database older than its observer is still open;
// otherwise (events.GapHeld) on the next commit notification, read without the coalescing window
// (eager), or after the fallback delay (eventRelayGapMin to eventRelayGapMax), whichever comes
// first. Nothing is scheduled while no gap is open, so an idle generation observes nothing.
//
// The re-reads it asks for at once are bounded by the event log's own commits: a read gets one
// only when the horizon moved since the read before (or the gap is new), and the horizon moves
// only past ids that committed, so a gap an older transaction holds open falls back to the
// notification and the timer. Likewise a notification skips the coalescing window only on the
// first read after the gap is found held or the horizon moved: one that leaves the horizon where
// it was sends the next back through the window.
//
// first is the fallback's first delay, zero for eventRelayGapMin (a test sets it); clock is what
// the fallback is armed on, the relay's (eventStreamRelay.clock), and the real clock where it is
// nil; timer is the fallback, nil while none is scheduled, and now an immediate re-read; wait the
// fallback's current delay, zero while no gap is open; safe the horizon the read that scheduled
// it read through; held whether that read found the gap held; eager whether the next notification
// reads without the coalescing window. Its one generation's read goroutine alone touches it, and
// receives the re-read from due.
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

// gapRereadNow is the channel due returns for an immediate re-read: closed, so it always delivers.
var gapRereadNow = func() <-chan time.Time {
	now := make(chan time.Time)
	close(now)
	return now
}()

// schedule replaces the scheduled re-read, if any, with the one a read through safe that left gap
// needs (see eventGapReread): none for no gap; at once for a gap only the read's own observation
// holds, when the horizon moved or the gap is new; otherwise the fallback, from its first delay
// when the horizon moved or the gap was not held before, else after the last delay doubled up to
// eventRelayGapMax (eventGapBackoff).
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

// eventGapBackoff is the schedule of a held gap's fallback re-read, read by the delay it last used
// (Next): first, the fallback's first delay (eventGapReread.first, zero for eventRelayGapMin),
// doubling up to eventRelayGapMax, or standing at first when first is the longer (a Backoff reads a
// Cap below its Base as the Base).
func eventGapBackoff(first time.Duration) retry.Backoff {
	return retry.Backoff{Base: cmp.Or(first, eventRelayGapMin), Cap: eventRelayGapMax}
}

// stop drops the scheduled re-read, if any; a stopped one delivers nothing on due afterwards.
func (g *eventGapReread) stop() {
	g.now = false
	if g.timer != nil {
		g.timer.Stop()
		g.timer = nil
	}
}

// due delivers the scheduled re-read: at once for an immediate one, once its delay has passed for
// the fallback, and never (nil) while none is scheduled.
func (g *eventGapReread) due() <-chan time.Time {
	switch {
	case g.now:
		return gapRereadNow
	case g.timer != nil:
		return g.timer.C()
	}
	return nil
}

// relayedEvent is one committed event as the relay publishes it: the event and its own JSON
// encoding, made once for every subscriber (encodeLiveEvent). Every subscriber receives the same
// event and the same bytes, so none of them modifies either.
type relayedEvent struct {
	Event   model.Event
	Encoded []byte
}

// eventStreamRelay is the live source of every events subscription on this process (the event
// feed, live_events.go) and of the delivery hub's intake: while anyone subscribes, it holds a
// `listen dispatch_events` connection of its own (migration 0107 notifies on each commit) and
// publishes every committed event into its stream, whichever process committed it. While nobody
// subscribes it holds no connection and reads nothing.
//
// Two envoy-dispatch processes serve one Postgres. The broker's fan-out reaches only the process
// that appended the event, so a page whose socket landed on the other one would see nothing of it
// until it subscribed again. Re-sourcing the live feed from the database carries both processes'
// events on the one path, and makes the live frame and the replayed frame the same bytes: both
// carry encodeLiveEvent of an event read through readEventRows, with an ask event's read-time
// fields attached.
//
// Each run of the relay is a generation (relayGeneration): the first subscription starts one, and
// the cancellation of its last subscription stops it, at once, with no grace period. A stopped
// generation's goroutines end with its context; the next subscription starts a new generation,
// which reads its first cursor afresh (firstRelayCursor).
type eventStreamRelay struct {
	server   *server
	lifetime context.Context

	// dial is the listener's (pglisten.Listener). Nil dial is the shared pool's Listener, taken
	// when a generation starts rather than when the relay is built: Register mounts a relay on
	// every server, a storeless one included (the route table's).
	dial func(ctx context.Context) (*pgx.Conn, error)
	// coalesce is the window a notification waits before its read; zero is eventRelayCoalesce.
	// gapFallback is the first delay of a held gap's fallback re-read (eventGapReread.first);
	// zero is eventRelayGapMin.
	coalesce, gapFallback time.Duration
	// clock is what the coalescing window, the retry's wait, the gap's fallback re-read and every
	// wait of the relay's listener (pglisten.Listener.Clock: its LISTEN, its idle period, its ping,
	// its close and its redial backoff) run on; nil is the real clock. A test sets a fake it moves,
	// so a row reads what the relay has armed rather than waiting a span of the relay's out on the
	// wall clock.
	clock clock.Clock
	// aroundPage runs before each page a read takes of the event log (page), and the function it
	// answers runs once that page's read has returned; nil in production. The read itself is
	// always the production one: a test counts the pages through the hook, or holds one before
	// its read.
	aroundPage func() (ended func())
	// aroundRead runs before each read of a generation's loop (run), and the function it answers
	// runs once that read has ended, its retries included; nil in production. A test holds the
	// reads back and counts the ones under way through it, so it orders a reset of the log
	// against them by what the relay is doing rather than by a sleep.
	aroundRead func() (ended func())
	// afterRead is called by run once a read has returned and its re-read is scheduled, with the
	// horizon it read through and the gap it left open. Nil in production; tests wait on it for
	// a read the relay's own goroutine makes and then read the relay's published cursor or timers.
	afterRead func(safe int64, gap events.Gap)
	// lagEvery bounds how often a read logs its lag (measureLag); zero is relayLagEvery. A test
	// sets it below the span between its reads so each one logs.
	lagEvery time.Duration

	// running counts every generation's goroutines, and refuses once wait has stopped it, so no
	// generation starts after. subscribe counts a generation's two under mu, the lock wait stops it
	// under, so a start still finishing has either counted them by then or starts none.
	running duty.Work

	// mu guards starting, startsRead, generation, and the running generation's cursor and
	// subscriber count. It is held across publishing a page and moving the cursor over it, and
	// across a new subscription and its read of that cursor (subscribe), so the cursor a
	// subscriber reads covers exactly the events published before its subscription existed.
	mu sync.Mutex
	// starting is open while one caller runs a generation's first cursor read, which runs without
	// mu so that no other caller's subscribe waits on the database while holding it: that read
	// waits for a safe horizon, which any open event write of this database can hold back.
	starting chan struct{}
	// startsRead counts the generation starts that have read the log (firstRelayCursor's newest id
	// and gaps) and so await the horizon or are past it: an event that commits after a start's read
	// stands above the cursor that start answers. A test orders its writes after that read by it.
	startsRead int
	// generation is the running generation, nil while nobody subscribes.
	generation *relayGeneration
}

// relayGeneration is one run of the relay. Its goroutines run on a context of their own, which
// stop cancels; stream, wake and stop are set once at its start, and the rest is guarded by the
// relay's mu.
//
// cursor is the id the generation has published through, and cursorAt the created_at of the event
// it stands at. Event ids are not commit order: writes to different owners take no lock in common
// (events.Broker.Append), so a lower id can still be open after a higher one has committed, and a
// read of `id > cursor` that moved its cursor past the higher one would never publish the lower.
// A generation therefore reads only up to the safe horizon H of the server's events.Horizon, at or
// below which every event is final, and keeps its cursor on the last existing row at or below an
// H, never above one: everything at or below the cursor is final and was published, in id order,
// and everything above it is yet to be. Its first cursor is firstRelayCursor's, which leaves
// nothing that commits after the subscription that started the generation at or below it. The
// cursor may lag the database — a notification not yet read, a gap not yet closed, a connection
// being redialled — and never runs ahead of the horizon.
//
// cursorAt is what tells an event log that was reset from one that has merely gone quiet: see
// resetCursor. The cursor is always an existing row's id (or 0 before the first), so the row at it
// carries that created_at until the log is reset.
type relayGeneration struct {
	stop context.CancelFunc
	// ended is the generation context's Done: closed once the generation has stopped.
	ended  <-chan struct{}
	stream *events.Stream[relayedEvent]
	// wake holds at most one signal: what a read answers covers every notification before it.
	wake chan struct{}

	cursor      int64
	cursorAt    time.Time
	subscribers int
	// lagLoggedAt is when this generation's read last logged its lag (RelayLagMeasurement), so the
	// line comes at most once every relayLagEvery, and behindSince when a read first left an
	// observed id above its cursor, zero while it is caught up (measureLag). Only run's goroutine
	// touches them.
	lagLoggedAt time.Time
	behindSince time.Time
}

// newEventStreamRelay is s's relay. Nothing runs and no connection is held until the first
// subscription starts a generation on lifetime.
func newEventStreamRelay(s *server, lifetime context.Context) *eventStreamRelay {
	return &eventStreamRelay{server: s, lifetime: lifetime}
}

// relaySubscription is one consumer's live feed from the relay (subscribe).
type relaySubscription struct {
	// events carries every event above head, in id order, until it closes. It closes for one of
	// two reasons: the consumer fell its buffer behind (Stream.Publish drops it) while its
	// generation runs on, or its generation ended (a reset, the lifetime).
	events <-chan relayedEvent
	// ended is closed once the subscription's generation has ended, and always before that end
	// closes events (endLocked stops the generation, then closes its subscriptions): events closed
	// while ended is still open is an overflow.
	ended <-chan struct{}
	// head is the id the generation had published through when the subscription was made, and
	// headAt the created_at of the event it stands on. Every event at or below head is final, so
	// the consumer reads those from the log itself; every event above it arrives here.
	head   int64
	headAt time.Time
	// wake asks the generation to read now, which is also how a consumer that finds the relay
	// standing on a replaced log's cursor has its reset check run (feedEvents).
	wake func()
	// cancel ends the subscription; it is idempotent.
	cancel func()
}

// subscribe answers one consumer its live feed on a channel of buffer slots (relaySubscription).
//
// The subscription, the head and the start of a generation when none runs happen under mu, which
// the read loop also holds across publishing a page and moving the cursor over it: a page is
// either published into this subscription or already at or below its head, never neither.
//
// A generation's first cursor read (firstRelayCursor) waits for a safe horizon, which an open
// event write of this database can hold back, so it runs outside mu: the caller running it marks
// starting, and every other caller waits on starting (or its own ctx) rather than on mu or a spin.
// A read that fails starts nothing and is the caller's error; the next subscription tries again.
// Once the lifetime has ended, or a read ends after it has, subscribe refuses.
//
// Cancelling the last subscription of the running generation stops that generation: its listening
// connection closes and it reads nothing more. An overflowed subscription still counts until it is
// cancelled, so a consumer that subscribes again before cancelling it keeps the generation running.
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

// joinLocked gives one consumer its feed on g, with mu held.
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

// startLocked runs a new generation's listener and read loop from the cursor its start read, with
// mu held and both goroutines already counted in running (subscribe's Begin(2)).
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
	// The listener's waits run on the relay's clock, as run's timers do (one clock, so a test on a
	// fake moves the relay through a redial as it moves it through a coalescing window).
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

// wait stops the relay's count, so no generation starts again, then returns once every
// generation's goroutines have. It is called after the lifetime ended, which ends them all. It
// stops the count under mu, so a start still finishing has either counted its goroutines by then
// or will find the count stopped and start none (subscribe), and waits after releasing mu, which a
// generation's read loop takes to publish and a subscription's cancel takes to leave.
func (r *eventStreamRelay) wait() {
	r.mu.Lock()
	r.running.Stop()
	r.mu.Unlock()
	r.running.Wait()
}

// endLocked stops g and closes every subscription it holds, with mu held. Those subscribers'
// cancels then find g ended and touch nothing else.
func (r *eventStreamRelay) endLocked(g *relayGeneration) {
	if r.generation == g {
		r.generation = nil
	}
	g.stop()
	g.stream.CloseAll()
}

// onNotify wakes a read for one event commit, on the listener's goroutine. The relay's connection
// listens on dispatch_events alone: the delivery hub's other two channels say nothing about the
// event log, and a relay that heard them would read the log for every settings write.
func (g *relayGeneration) onNotify(_, _ string) { signal(g.wake) }

// onConnected catches up from the cursor after each LISTEN succeeds, which is what covers the
// notifications sent while the generation had no connection, the commits between its cursor read
// and its first LISTEN among them. It moves the cursor to no head of its own: a redial reads from
// where the generation published through, so nothing committed in that window is skipped.
func (g *relayGeneration) onConnected() { signal(g.wake) }

// run publishes what each wake announced, until ctx ends. A wake waits the coalescing window
// before its read, unless a gap is open and the read is the one that can close it (eager); a
// notification arriving during a read leaves the one signal the channel holds, which becomes
// exactly one more read after it. A read that fails is read again eventRelayRetry later. The
// window and that retry wait on the relay's clock (eventStreamRelay.clock).
//
// A read that leaves a gap open above the horizon (an observed id the horizon does not yet cover)
// schedules a re-read of its own on the horizon's cadence (eventGapReread): at once when its own
// observation is the only one unproven, which the next observation proves unless an event write
// of this database older than its observer is still open; and while such an older event write
// holds the gap, on that write's commit notification, read at once, or after the fallback delay,
// eventRelayGapMin doubling to eventRelayGapMax while the horizon stands still and back to
// eventRelayGapMin whenever it moves. Nothing is scheduled while no gap is open, so an idle
// generation observes nothing. A gap re-read skips the separate reset check: it asks only whether
// the horizon has moved, on the horizon's own connection, and reads the shared pool only once
// there is something to publish, so a gap held open by a long event write costs no request a
// connection. Each page it reads is still checked against a reset in its own statement (read): a
// page the check refuses publishes nothing, and the read's check of the cursor that follows ends
// the generation.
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
			// A notification that arrived while this re-read was due is answered by this read:
			// the re-read runs at once, as that notification's own read would (eager), so the
			// notification has nothing left to wait for, and its reset check rides along rather
			// than running a coalescing window after it. Without this the relay reads twice, and
			// the second read, which carries the check, lands a window later.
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
			// A read that failed leaves the cursor where it was while the head moves on, so log the
			// lag through the retry wait too, not only once the read finally succeeds.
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

// read publishes every event after g's cursor and at or below the safe horizon, in id order, each
// with its frame encoded once, and moves the cursor over each page as it publishes it. It holds mu
// across publishing a page and moving the cursor, so a subscription made meanwhile either receives
// the page or has a head past it. Nothing but this goroutine writes g's cursor, and a generation
// stopped while its read was in flight publishes only into its own stream, which has no subscriber
// left. It pages until a short page or until the cursor stands on the horizon, all through the one
// horizon it read first: what commits meanwhile is the next read's. A log that was reset under the
// cursor is answered first, and publishes nothing (resetCursor); checkReset false skips that
// separate check (run's gap re-read).
//
// Each page is read only while the row at the cursor still carries the created_at the relay read
// (readEventsAfterIDOnLog), in the page's own statement. The reset check above is a statement of
// its own, so a reset can commit after it and before a page. Read without that guard, the page
// would hold the new log's rows above the old cursor: the relay would publish them as the events
// after the ones it published, and move its cursor onto a row of the new log, so no later reset
// check could tell the log was reset, and no subscription would ever be ended. A page the guard
// refuses is empty: the read then checks the cursor and, on a reset, ends the generation.
//
// It answers the horizon it read through and what a gap open above it waits for (Horizon.Gap):
// an event observed above the horizon that this read could not publish, which run re-reads for.
// ok false is a read that failed.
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
			// Every id up to safe is final, so a page with none of them read either rolled-back ids
			// or a log whose row at the cursor the guard no longer found. Only a check tells them
			// apart.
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

// page reads the committed events in (after, through] while the event at after still carries
// afterAt: the relay's one read of the event log's rows (readEventsAfterIDOnLog). An events
// subscription's catch-up pages through the same rows (readEventsAfterID).
//
// The relay reads one page for every subscriber at once and resolves no credential, so it reads
// as one that proves no author (refs' visibility registry).
func (r *eventStreamRelay) page(ctx context.Context, after int64, afterAt time.Time, through int64) ([]model.Event, error) {
	if r.aroundPage != nil {
		if ended := r.aroundPage(); ended != nil {
			defer ended()
		}
	}
	return r.server.readEventsAfterIDOnLog(ctx, model.Actor{}, after, afterAt, through, maxEventReplay)
}

// publish fans one page out to g's subscribers and moves g's cursor to its last event, under mu.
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

// resetCursor tells an event log that was reset under g's cursor from one that has merely gone
// quiet, and answers a reset by forgetting the horizon the old log proved and ending g with every
// subscription it holds. The check reads events.EventCursorCheck and events.EventLogWasReset,
// which the events subscriptions and the keyword fill share: a log whose newest id is below the
// cursor, or whose row at the cursor is gone or carries another created_at, is a log the cursor no
// longer names a position in. e2e/reset.ts resets the log between browser scenarios by deleting
// its rows and restarting its ids, and the next scenario's writes refill it; `truncate events
// restart identity` does the same. Nothing of the first kind of reset would ever be published: the
// new log's ids start again at 1, far below the cursor, so `id > cursor` matches no row until they
// have climbed back past it, and the stream falls silent for every reader.
//
// The horizon is the old log's too: its H stands among the old ids, above every id the new log has
// handed out, so read as it stands it would cap nothing until the new log climbed past it, and a
// cursor taken under it could step over a lower id the refill still holds open. Forgetting it
// (resetEventHorizon) is what makes the next generation's first cursor the last event at or below
// a horizon proven after the reset, which waits for every write open at the reset to end.
//
// A reset is the one thing the relay cannot publish its way out of, because its ids have been
// reused: the rows it would read as `id > cursor` are not the ones it published, and every open
// subscription's since (live_events.go) is a position in a log that no longer exists, so no frame
// it sent could mean what its reader would take it to mean. Ending the subscriptions is the
// honest answer: the generation ends, so each events subscription ends with an ended frame
// (behind) rather than catching up as it does after an overflow, and its page subscribes again
// from the last id it applied, a since the new subscription clamps to the log as it now stands.
//
// The delivery hub, one of those subscriptions, answers the closed feed by subscribing again and
// marking every view dirty rather than by dropping anything, because it holds a projection of its
// own that it can recompute from the database; an events subscription holds nothing but a
// reader's feed, which only that reader can rebuild.
//
// It answers ok false for a check that failed, which it logs, so run reads again.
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

// at is the id g has published through and that event's created_at.
func (r *eventStreamRelay) at(g *relayGeneration) (int64, time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return g.cursor, g.cursorAt
}

// measureLag records the generation's lag behind the head after each read and each failed try, and
// logs it (RelayLagMeasurement) at most once every relayLagEvery. lag_ids is the head (the
// horizon's newest observed id) minus the cursor the relay has published through. lag_ms is how
// long the relay has stood behind the head: from the first read that left an observed id above its
// cursor, zero while it is caught up, so a quiet feed reads zero rather than the age of its last
// event, and both ends are read on the relay's clock. read_ms is how long the read that just ended
// took, its failed tries and their waits included: a slow page or a retry shows there even where
// the read ends caught up. now is the relay's clock. A held event write that caps the horizon below
// a committed id makes lag_ids positive; it returns to zero once the write ends and the relay
// publishes up to the head. A read that reset the log leaves newest below the old cursor; such a
// line names no honest lag, so it is skipped.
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

// firstRelayCursor is a generation's first cursor, which is the start point of the subscription
// that starts it, so no event that commits after that subscription began may stand at or below it.
// It reads the log as it stands at the start, in one statement: its newest id and every gap among
// its ids above a floor at or below which no event can still be open (firstRelayFloor). An event
// that commits after that read stands above the newest id, or in one of those gaps: an id it drew
// before the read, while its transaction was still open. A gap can also be an id whose transaction
// rolled back. Below the floor no gap can fill.
//
// It then waits for a horizon proven after the read (Horizon.Await), past which every id at or
// below that newest one is final, and reads which of the gaps have filled since: those are events
// that committed after the start began. The cursor is the last event below the lowest of them, or
// at the newest id when none filled, so the first subscription is sent every event that committed
// after the read and none committed before it, but those between the lowest late one and the
// newest id. A gap still empty then is a rollback, and moves the cursor nowhere.
//
// The wait is the start's: as long as an event write of this database holds the horizon back,
// with the subscription's events_start not yet sent (feedEvents). The gap read covers the ids above
// the floor, which are the ids written since a recent mark, however long the log. An event that
// commits between the subscription's start and this read, a round trip apart, counts as committed
// before it. read runs once the log has been read, before the wait.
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

// firstRelayFloor is the id a generation's start reads the log's gaps above (firstRelayCursor):
// one at or below which no event can still be open, so no gap there can fill (server.writerFloor:
// the newest of the server's marks that counts, or else the horizon already proven or persisted).
// A mark counts once every transaction that holds a write lock on events took its transaction id
// after the mark, so the floor is the newest mark that counts, and the read covers only the ids
// written since it, whatever the size of the log. A transaction that holds a transaction id but
// has inserted no event (a read in a transaction, a write to another table, another database's
// job) holds no event id and keeps no mark from counting.
//
// The floor is read once, when the start begins, with the newest id and the gaps above it, so
// everything that commits after the start began stands above the newest id or in one of those
// gaps. When no mark counts, an event insert of this database has been open since before every
// mark kept, the boot mark included, and may hold an id below all of them; no later mark could
// bound it without skipping what commits meanwhile. The floor is then the horizon this process
// proved or the newest one any process persisted (events.Horizon.Persisted), every id at or below
// which is final: on a deploy, the horizon the process before it proved before that insert began.
// Only with neither, a first boot or a log reset, does the read cover the whole log, which is
// logged.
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

// takeBootMark takes the server's boot mark (eventMarks' boot) on a goroutine of its own, so
// register, which must not touch the Store, returns at once; a server with no Store pool takes
// none. It is one statement that waits on no transaction; bootMark closes once it has run, and a
// mark that fails leaves none, so the marks the readers take themselves are all there are.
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

// eventLogGaps are runs of ids missing from the event log, from[i] through to[i].
type eventLogGaps struct {
	from, to []int64
}

// eventLogGapsAbove reads, in one statement and so one snapshot, the event log's newest id and
// every run of ids missing from it above floor and below that newest id. It reads the ids above
// floor, in id order, through the primary key, and so as many as were written since floor. A
// floor above the newest id is a horizon of a log that was reset since it was proven, which says
// nothing of the new one, so the read is made again from 0.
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

// firstEventInGaps is the lowest id of an event that now stands in one of gaps, 0 when none does.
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

// horizon is the server's one events.Horizon (eventHorizon), built by the first reader that asks
// for it and observing through the event horizon's pool (Deps.Horizon), so an observation never
// queues behind the requests holding the shared pool. Every global-id reader of the event log on
// this server reads through it: one per process is what lets concurrent readers share an
// observation, each of which consumes a transaction id, rather than each reader observing on its
// own.
//
// The horizon pool refuses to open once it is closed (store.ErrPoolClosed), which the process does
// as it shuts down, just before it closes the shared pool. A Horizon built then observes through
// the shared pool, which is closing too, so every observation fails with its error: that fallback
// says nothing worth logging. Any other failure to open the pool also falls back to the shared
// pool, so the process still serves its live readers, but now their observations queue behind the
// API's requests, which is what the horizon pool exists to prevent, and horizonOnce keeps that
// choice for the process's lifetime; so it is logged, once, with its cause. A server with no
// horizon pool panics naming Deps.Horizon, which Register gives every server over a Store; only a
// server built around Register can lack it.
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

// resetEventHorizon forgets what this process proved of an event log that was reset under its
// readers (events.EventLogWasReset): the horizon (Horizon.Reset) and the marks, each of which names
// a position in a log that no longer exists. The next generation's first cursor is then taken
// under a horizon proven after the reset, which waits for every write open at the reset to end.
// The relay's reset check is its one caller (resetCursor); the delivery hub, which reads no event
// log of its own, answers the same reset by recomputing its views.
func (s *server) resetEventHorizon() {
	s.horizon().Reset()
	s.eventMarks.forget()
}

// lastEventThrough answers the newest event whose id is at or below through, with its
// created_at: 0 and the zero time when there is none.
func lastEventThrough(ctx context.Context, q queryer, through int64) (int64, time.Time, error) {
	var id int64
	var at time.Time
	err := q.QueryRow(ctx, `select id, created_at from events where id <= $1 order by id desc limit 1`, through).Scan(&id, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, time.Time{}, nil
	}
	return id, at, err
}
