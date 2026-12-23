package api

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// secondProcessHandler mounts a second API stack on the database the first one is on, as the
// second envoy-dispatch task of a deployment is: its own pool (storetest.SecondProcess), its own
// broker, its own document service and its own event stream relay. The two share Postgres and
// nothing else, which is the whole point -- an in-process fan-out cannot cross between them.
func secondProcessHandler(t *testing.T, database *store.Store) http.Handler {
	t.Helper()
	handler, _ := secondProcess(t, database)
	return handler
}

// secondProcess is secondProcessHandler and the second process's event stream relay, for a test
// that orders its writes against that relay's start (awaitRelayStart).
func secondProcess(t *testing.T, database *store.Store) (http.Handler, *eventStreamRelay) {
	t.Helper()
	second := storetest.SecondProcess(t, database)
	broker := events.NewBroker()
	documentService := docs.New(docs.Deps{Store: second, Dedicated: storetest.Dedicated(t, second.Pool), Events: broker, Origins: testOrigins, Settle: 20 * time.Millisecond})
	shutDownAtEnd(t, documentService)
	deps, err := NewDeps(DepsInput{
		Store:       second,
		Listen:      storetest.ListenerPool(t, second.Pool),
		Identity:    headerIdentity(second),
		AgentTokens: sharedAgentTokens(t, "agent-token"),
		ServerURL:   "https://dispatch.example",
		Docs:        documentService,
		Events:      broker,
		// Its horizon warns as the first process's does (newRegisteredTestServer).
		HorizonStallAfter: horizontest.StallWarning,
		HorizonWarnEvery:  horizontest.StallWarning,
	})
	if err != nil {
		t.Fatalf("new API dependencies for the second process: %v", err)
	}
	mux := http.NewServeMux()
	served := register(mux, t.Context(), deps)
	testcleanup.Add(t, served.waitBackground)
	return mux, served.eventRelay
}

// TestEventCommittedOnAnotherProcessReachesAnOpenEventFeed is what the live feed is for with two
// envoy-dispatch processes on one Postgres: a page whose socket landed on process B sees an event
// process A committed, on the subscription it already has. Nothing of A's reaches B but the row
// itself -- B's relay hears the commit on `listen dispatch_events` (migration 0107) and reads it
// back out of the log. The broker fan-out the feed used to read would have ended at A.
func TestEventCommittedOnAnotherProcessReachesAnOpenEventFeed(t *testing.T) {
	t.Parallel()
	first, database := newTestHandlerWithStore(t)
	issue := createPlainIssue(t, first, "TEST")
	second := httptest.NewServer(secondProcessHandler(t, database))
	testcleanup.Add(t, second.Close)
	client := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(second.URL, "http")+"/ws/live", withBearer("agent-token")).servedBy(database).read()
	subscribeEvents(t, client, "events", nil)

	renameIssue(t, first, issue, "Renamed on the other process")
	committed := eventHead(t, database)

	for id := int64(0); id != committed; {
		id = nextEventID(t, client, "events")
		if id > committed {
			t.Fatalf("the feed on the second process sent id %d before the event %d committed on the first", id, committed)
		}
	}
}

// newCountedRelay is a relay of its own on deps' database, on a lifetime the test ends and waits
// out, whose every page read is reported on reads after it returns. It watches the relay's own
// read through aroundPage rather than replacing it, so what it counts is the read production
// makes. Its timers run on the relayClock it returns (eventStreamRelay.clock), which moves only as
// the test moves it: production's coalescing window (eventRelayCoalesce), read retry and gap
// re-reads, and every wait of its listener at production's durations (pglisten.Listener.Clock),
// the redial backoff among them. A test moves the clock only to the deadline it means (relayClock),
// so no row waits a timer of the relay's out on the wall clock or shortens one, and no move ends a
// statement of the listener.
func newCountedRelay(t *testing.T, deps Deps) (*eventStreamRelay, chan struct{}, *relayClock) {
	t.Helper()
	lifetime, stop := context.WithCancel(t.Context())
	relay := newEventStreamRelay(directServer(deps), lifetime)
	fake := newRelayClock(t, relay)
	reads := make(chan struct{}, 1024)
	relay.aroundPage = func() func() {
		return func() { reads <- struct{}{} }
	}
	testcleanup.Add(t, func() {
		stop()
		testwait.Returns(t, "the counted relay's generation goroutines (its listener and its run) to return once its lifetime ended", relay.wait)
	})
	return relay, reads, fake
}

// relayClock is the clock a test drives a relay on (eventStreamRelay.clock), set on relay by
// newRelayClock before its first generation starts: a clocktest.Fake that the relay's own waits and
// every wait of its listener (pglisten.Listener.Clock) run on, which also records which waits are
// armed on it, so a test moves it only to the deadline it means:
//
//   - The relay's own waits are its coalescing window and its read's retry, the two the relay's
//     run sleeps (Sleep); the helpers move to those alone, never to the first deadline armed. A
//     context that code other than the listener arms on this clock is a wait of the relay's own
//     too (WithTimeout), so nothing the relay arms passes for one of the listener's.
//   - The listener's waits are its contexts (WithTimeout, called from internal/pglisten): a
//     statement (its LISTEN, its ping and the close of a connection it gives up) runs under a
//     deadline of the ping timeout, and its wait for a notification under what is left of its idle
//     period. Before every move the test waits until no statement is in flight, so no move ends a
//     LISTEN, a ping or a close.
//   - What NewTimer arms is either the gap's fallback re-read or the listener's redial backoff,
//     which a row that means one reads with awaitOneTimer.
//
// A move may pass the listener's idle wait and start a ping, as time passing does in production.
// An idle wait armed with exactly the ping timeout left (which needs exactly the idle period less
// the ping timeout to have passed since the connection's last round trip) counts as a statement:
// the test then waits for it, and fails at the shared wait's give-up rather than passing.
type relayClock struct {
	*clocktest.Fake

	mu sync.Mutex
	// statements and idle are the deadlines of the listener's statements in flight and of its wait
	// for a notification, own those of the relay's waits in progress, each counted by its moment.
	statements, idle, own map[time.Time]int
	// generation counts every change of those three maps: hold adds one as it counts a wait in,
	// and the function it answers adds one more as it counts that wait out. Each wait is counted in
	// before its deadline is armed and counted out after it is disarmed, so a reading that finds
	// the generation the same before it reads what is armed and after it copies the counted waits
	// saw no wait come or go between those reads (awaitOneTimer).
	generation uint64
}

// newRelayClock makes relay's clock a relayClock, at the fake's present of now, and returns it.
//
// It fails t when an outbox runs beside a server on the database relay reads (buildTestServer's
// relaying, which a test server has when it sets testServerOptions.relay). That outbox records
// each event it publishes by an update of the event's row (outbox's recordBatch), and that update
// holds the event horizon back as an insert does, but it sends no notification (events_notify
// runs only on an insert). A read of the relay's that such an update holds back re-reads at once,
// and when the update is still open the re-read finds the gap held (events.GapHeld). The relay
// then waits for the next notification or for its fallback re-read (eventGapReread). The fallback
// is a timer on this clock, and the relay's helpers never move the clock to it (stepOwn), so the
// relay publishes nothing more until another event commits, and a test waiting for its next event
// waits until the run's deadline. A test that drives a relay on this clock therefore builds its
// server without the relay.
func newRelayClock(t *testing.T, relay *eventStreamRelay) *relayClock {
	t.Helper()
	database := relay.server.deps.Store.Pool.Config().ConnConfig.Database
	if slices.ContainsFunc(quietServersOn(database), func(quiet *quietServer) bool { return quiet.relaying.Load() }) {
		t.Fatalf("an outbox runs beside a server on %s, the database this relay reads on a fake clock: its update of each event it publishes holds the relay's horizon back with no notification, so the relay waits for a fallback re-read that this clock never reaches; build the server without testServerOptions.relay (newRelayClock says why)", database)
	}
	c := &relayClock{
		Fake:       clocktest.New(time.Now()),
		statements: map[time.Time]int{},
		idle:       map[time.Time]int{},
		own:        map[time.Time]int{},
	}
	relay.clock = c
	return c
}

// WithTimeout is the fake's, at the moment d after the present the call reads, counted from before
// the deadline is armed until the context's cancel returns. A call from internal/pglisten is the
// listener's: a statement when d is its ping timeout (pglisten.DefaultPingTimeout, which the
// relay's listener runs), and its wait for a notification otherwise. A call from anywhere else is
// a wait of the relay's own, which the relay's code arms none of today: a context it came to arm
// is held as its sleeps are (requireCadenceRelayAtRest), and is never taken for the listener's.
// The caller is read from the stack (runtime.Caller), since the span alone cannot tell a wait of
// the relay's from the listener's wait for a notification, whose span is whatever its idle period
// has left.
func (c *relayClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	at := c.Now().Add(d)
	waits := c.own
	if _, file, _, ok := runtime.Caller(1); ok && strings.Contains(file, "/internal/pglisten/") {
		waits = c.idle
		if d == pglisten.DefaultPingTimeout {
			waits = c.statements
		}
	}
	release := c.hold(waits, at)
	waitCtx, cancel := c.Fake.WithDeadline(ctx, at)
	var once sync.Once
	return waitCtx, func() {
		cancel()
		once.Do(release)
	}
}

// Sleep is the fake's, recorded as a wait of the relay's own from before its deadline is armed
// until it returns: on this clock only the relay's run sleeps, for its coalescing window or its
// read's retry.
func (c *relayClock) Sleep(ctx context.Context, d time.Duration) error {
	at := c.Now().Add(d)
	defer c.hold(c.own, at)()
	waitCtx, cancel := c.Fake.WithDeadline(ctx, at)
	defer cancel()
	<-waitCtx.Done()
	return ctx.Err()
}

// hold counts at in waits, and answers the function that counts it out again; each count moves
// the generation.
func (c *relayClock) hold(waits map[time.Time]int, at time.Time) func() {
	c.mu.Lock()
	waits[at]++
	c.generation++
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if waits[at]--; waits[at] == 0 {
			delete(waits, at)
		}
		c.generation++
	}
}

// inFlight is how many statements of the listener are in flight.
func (c *relayClock) inFlight() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, count := range c.statements {
		n += count
	}
	return n
}

// stepOwn moves the clock to the earliest deadline of the relay's own waits in progress that is
// still to come and armed, so that wait comes due, and does nothing while a statement of the
// listener is in flight or no such wait is armed: a step of a wait the caller runs through
// testwait, which asks again. Each deadline it moves to is at most the retry past the present,
// under the listener's ping timeout, so a statement that starts between its read and the move is
// not ended by the move either.
func (c *relayClock) stepOwn() {
	if c.inFlight() > 0 {
		return
	}
	now := c.Now()
	c.mu.Lock()
	var next time.Time
	for at := range c.own {
		if at.After(now) && (next.IsZero() || at.Before(next)) {
			next = at
		}
	}
	c.mu.Unlock()
	if next.IsZero() || !slices.ContainsFunc(c.Armed(), next.Equal) {
		return
	}
	c.Set(next)
}

// awaitNoStatement waits until no statement of the listener is in flight; what names the move it
// waits to make.
func (c *relayClock) awaitNoStatement(t *testing.T, what string) {
	t.Helper()
	testwait.Until(t, "no statement of the relay's listener in flight before the relay's clock moves to "+what, func() (int, bool) {
		n := c.inFlight()
		return n, n == 0
	})
}

// moveTo moves the clock to at, once no statement of the listener is in flight and a timer is armed
// for at; what names the deadline the test means.
func (c *relayClock) moveTo(t *testing.T, what string, at time.Time) {
	t.Helper()
	c.awaitNoStatement(t, what)
	c.AwaitArmedAt(t, what, at)
	c.Set(at)
}

// awaitOneTimer waits until no statement of the listener is in flight and exactly one deadline is
// armed that none of the listener's contexts and none of the relay's sleeps holds, and answers
// it: a timer NewTimer armed, the gap's fallback re-read or the listener's redial backoff. The
// caller says which, and why it stands alone; what names it.
//
// Its reading is three reads apart: the count of statements in flight, what is armed, and a copy
// of the counted waits. A statement can start after the first and end before the last (the close
// of a terminated connection, just before the backoff it waits), which leaves its deadline in what
// is armed and in none of the counted waits, as if it were the one timer. So the reading reads the
// generation before the count and again with the copy, and holds only where the generation did not
// move between them; otherwise the wait reads again.
func (c *relayClock) awaitOneTimer(t *testing.T, what string) time.Time {
	t.Helper()
	return testwait.Until(t, what+" (the one timer armed beside the listener's contexts and the relay's sleeps, none of the listener's statements in flight; the deadlines armed)", func() ([]time.Time, bool) {
		c.mu.Lock()
		generation := c.generation
		c.mu.Unlock()
		if c.inFlight() > 0 {
			return c.Armed(), false
		}
		armed := c.Armed()
		c.mu.Lock()
		held := map[time.Time]int{}
		for _, waits := range []map[time.Time]int{c.statements, c.idle, c.own} {
			for at, n := range waits {
				held[at] += n
			}
		}
		moved := c.generation != generation
		c.mu.Unlock()
		if moved {
			return armed, false
		}
		timers := slices.DeleteFunc(slices.Clone(armed), func(at time.Time) bool {
			if held[at] > 0 {
				held[at]--
				return true
			}
			return false
		})
		if len(timers) != 1 {
			return armed, false
		}
		return timers, true
	})[0]
}

// subscribeRelay subscribes to the relay, cancelled when the test ends if not before.
func subscribeRelay(t *testing.T, relay *eventStreamRelay) (<-chan relayedEvent, func(), int64) {
	t.Helper()
	subscription, err := relay.subscribe(context.Background(), liveEventsBuffer)
	if err != nil {
		t.Fatalf("subscribe to the relay: %v", err)
	}
	testcleanup.Add(t, subscription.cancel)
	return subscription.events, subscription.cancel, subscription.head
}

// relayReceipt is one receive from a relay subscription: the event, or open false once it ended.
type relayReceipt struct {
	event relayedEvent
	open  bool
}

// receiveRelayedOn is the subscription's next event, for a relay whose timers run on fake
// (eventStreamRelay.clock). The relay publishes an event only once the event horizon of
// database's server has passed it, so the wait is the horizon's. While it waits it moves fake
// to the relay's own coalescing window or read retry each time one is armed and no statement of
// the listener is in flight (relayClock.stepOwn), so the read that publishes comes due.
func receiveRelayedOn(t *testing.T, fake *relayClock, database *store.Store, subscription <-chan relayedEvent) relayedEvent {
	t.Helper()
	var receipt relayReceipt
	horizontest.PollInProcess(t, "the relay's next event", database, func() bool {
		select {
		case event, open := <-subscription:
			receipt = relayReceipt{event: event, open: open}
			return true
		default:
		}
		fake.stepOwn()
		return false
	})
	if !receipt.open {
		t.Fatal("the relay's subscription ended")
	}
	return receipt.event
}

// receiveRelayedThroughOn reads the subscription until the event last, failing on an id out of
// order or at or below after, and moves fake, the relay's clock, as receiveRelayedOn does.
func receiveRelayedThroughOn(t *testing.T, fake *relayClock, database *store.Store, subscription <-chan relayedEvent, after, last int64) {
	t.Helper()
	for previous := after; previous != last; {
		id := receiveRelayedOn(t, fake, database, subscription).Event.ID
		if id <= previous {
			t.Fatalf("the relay published %d after %d; it publishes each event once, in id order", id, previous)
		}
		previous = id
	}
}

// quietRelayReads waits until the relay has published through the event log's head and drains the
// page reads it made by then, so a count of the reads one commit costs counts that commit's alone.
// The generation's cursor starts at the newest id (firstRelayCursor), so the wait can hold at once,
// while the catch-up its LISTEN wakes, or a re-read a gap scheduled, is still to run. The count
// stays clean because a read takes no page while the cursor stands at the safe horizon (read):
// once the relay has published through the head, a later read takes a page only for an event
// above it. The relay publishes up to the safe horizon, so the wait is the horizon's
// (horizontest.PollInProcess); while the relay stands below the head it moves fake, the relay's
// clock, to the relay's own window or retry, as receiveRelayedOn does, so the read that publishes
// an event committed after the generation's start comes due.
func quietRelayReads(t *testing.T, fake *relayClock, relay *eventStreamRelay, database *store.Store, reads <-chan struct{}) {
	t.Helper()
	head := eventHead(t, database)
	horizontest.PollInProcess(t, fmt.Sprintf("the relay to have published through event %d, the log's head", head), database, func() bool {
		if relayPublished(relay) >= head {
			return true
		}
		fake.stepOwn()
		return false
	})
	drainRelayReads(reads)
}

// relayPublished is the id the relay's running generation has published through, and 0 while none
// runs.
func relayPublished(relay *eventStreamRelay) int64 {
	relay.mu.Lock()
	defer relay.mu.Unlock()
	if relay.generation == nil {
		return 0
	}
	return relay.generation.cursor
}

// untilOn waits until holds reports true, moving fake, the relay's clock, to the relay's own window
// or retry each time it does not (relayClock.stepOwn): for a fact the relay reaches once a wait of
// its own has come due and that no event horizon holds back, where receiveRelayedOn waits on the
// horizon instead. Its failure prints the deadlines still armed.
func untilOn(t *testing.T, fake *relayClock, what string, holds func() bool) {
	t.Helper()
	testwait.Until(t, what+" (the deadlines still armed on the relay's clock)", func() ([]time.Time, bool) {
		if holds() {
			return nil, true
		}
		fake.stepOwn()
		return fake.Armed(), false
	})
}

// recordRelayDials has relay dial its listener connections on deps' pool, as it does by default,
// and records each one (listenerDials), so a test reads the relay's own connections and their
// backends alone. A predicate on a backend's last statement, `listen events`, stops naming the
// relay's connection once its listener has pinged it, one pglisten.DefaultListenIdle after its last
// round trip, which a wait behind a held event horizon outlasts: a count that wants none then reads
// none while the connection stands open, and one that wants it finds nothing to terminate.
func recordRelayDials(relay *eventStreamRelay, deps Deps) *listenerDials {
	dials := &listenerDials{}
	relay.dial = dials.wrap(func(ctx context.Context) (*pgx.Conn, error) {
		return store.Hijack(ctx, deps.Store.Pool, deps.Listen)
	})
	return dials
}

// relayBackends is the pid of every backend still connected for a listener connection the relay
// dialed (recordRelayDials), read from pg_stat_activity, so a test can read it while a listener of
// the relay's may still be running: a connection's pid is fixed once its dial returns, where its
// other state is the listener's own.
func relayBackends(t *testing.T, database *store.Store, dials *listenerDials) []int32 {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `select pid from pg_stat_activity where pid = any($1) order by pid`, dials.pids())
	if err != nil {
		t.Fatalf("read the backends of the relay's listener connections: %v", err)
	}
	connected, err := pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil {
		t.Fatalf("read the backends of the relay's listener connections: %v", err)
	}
	return connected
}

// waitRelayStopped waits for every goroutine of the relay's generations to return, and so for every
// listener connection it dialed to close (a listener's Run returns only once it has closed its
// connection), failing the test naming a connection still open, and then for each of those
// connections' backends to exit. The backends' wait reads pg_stat_activity through testwait.Until,
// whose one bound is the test binary's deadline.
func waitRelayStopped(t *testing.T, database *store.Store, relay *eventStreamRelay, dials *listenerDials, when string) {
	t.Helper()
	testwait.Returns(t, "every goroutine of the relay to return "+when, relay.running.Wait)
	for _, conn := range dials.dialed() {
		// Read after the wait above, which orders each listener's close before this read.
		if !conn.IsClosed() {
			t.Fatalf("the relay's listener connection to backend %d is still open %s", conn.PgConn().PID(), when)
		}
	}
	testwait.Until(t, "every backend of the relay's listener connections to exit "+when+" (the backends still connected)", func() ([]int32, bool) {
		connected := relayBackends(t, database, dials)
		return connected, len(connected) == 0
	})
}

// endRelayGeneration ends the relay's running generation, which closes every subscription it
// holds, as a reset of the event log does (resetCursor).
func endRelayGeneration(relay *eventStreamRelay) {
	relay.mu.Lock()
	defer relay.mu.Unlock()
	if relay.generation != nil {
		relay.endLocked(relay.generation)
	}
}

// relaySubscribers is how many subscriptions the relay's running generation holds, and none while
// no generation runs.
func relaySubscribers(relay *eventStreamRelay) int {
	relay.mu.Lock()
	defer relay.mu.Unlock()
	if relay.generation == nil {
		return 0
	}
	return relay.generation.stream.SubscriberCount()
}

// relayStartsRead is how many generation starts of the relay have read the log
// (eventStreamRelay.startsRead).
func relayStartsRead(relay *eventStreamRelay) int {
	relay.mu.Lock()
	defer relay.mu.Unlock()
	return relay.startsRead
}

// TestEventStreamRelayReadsNothingWithoutASubscriber: a process nobody streams from holds no
// LISTEN connection for the event log and reads none of it, before its first stream and after its
// last one closes. A relay that kept running after its last subscriber left would read the log
// after every commit until the process exited.
func TestEventStreamRelayReadsNothingWithoutASubscriber(t *testing.T) {
	t.Parallel()
	// No outbox beside the server: the relay runs on a fake clock (newRelayClock says why).
	handler, database, deps := newTestServer(t, testServerOptions{})
	issue := createPlainIssue(t, handler, "TEST")
	relay, reads, fake := newCountedRelay(t, deps)
	dials := recordRelayDials(relay, deps)
	commit := func() {
		t.Helper()
		for range 3 {
			seedEvents(t, database, issue, 1, 0)
		}
	}
	idle := func(when string) {
		t.Helper()
		dialed := len(dials.dialed())
		commit()
		if count := len(reads); count != 0 {
			t.Fatalf("the relay read the event log %d times %s", count, when)
		}
		if got := len(dials.dialed()); got != dialed {
			t.Fatalf("the relay dialed %d listener connections %s, want none", got-dialed, when)
		}
		if backends := relayBackends(t, database, dials); len(backends) != 0 {
			t.Fatalf("the relay's listener connections hold backends %v %s, want none", backends, when)
		}
	}

	if dialed := len(dials.dialed()); dialed != 0 {
		t.Fatalf("the relay dialed %d listener connections before anyone subscribed, want none", dialed)
	}
	idle("before anyone subscribed")

	subscription, cancel, head := subscribeRelay(t, relay)
	waitListening(t, database, "the relay's listener holding a LISTEN", dials)
	last := seedEvents(t, database, issue, 1, 0)
	receiveRelayedThroughOn(t, fake, database, subscription, head, last)
	cancel()
	waitRelayStopped(t, database, relay, dials, "after its last subscriber left")
	drainRelayReads(reads)

	idle("after its last subscriber left")
}

// A relay whose wait has begun refuses every later subscribe with SHUTTING_DOWN, though the
// server's lifetime has not ended, and starts no generation for it: shutdown waits for the
// relay's goroutines before the pool closes (server.waitBackground), and a generation started once
// that wait has returned would read the event log while the pool closes.
func TestASubscribeAfterTheRelayClosedIsRefusedShuttingDown(t *testing.T) {
	t.Parallel()
	_, _, deps := newTestServer(t, testServerOptions{})
	relay := newEventStreamRelay(directServer(deps), t.Context())
	dials := recordRelayDials(relay, deps)
	testwait.Returns(t, "the relay's wait, with no generation running", relay.wait)

	subscription, err := relay.subscribe(t.Context(), liveEventsBuffer)
	if err == nil {
		subscription.cancel()
		t.Fatal("a subscribe after the relay's wait began was served; want it refused SHUTTING_DOWN")
	}
	var refusal *apiError
	if !errors.As(err, &refusal) || refusal.code != apicode.ShuttingDown {
		t.Fatalf("a subscribe after the relay's wait began answered %v; want SHUTTING_DOWN", err)
	}
	relay.mu.Lock()
	started := relay.generation != nil || relay.starting != nil || relay.startsRead != 0
	relay.mu.Unlock()
	if started {
		t.Fatal("the refused subscribe began a generation of the relay; want none started")
	}
	if dialed := len(dials.dialed()); dialed != 0 {
		t.Fatalf("the relay dialed %d listener connections for a refused subscribe, want none", dialed)
	}
}

// TestEventStreamRelayReadsEachCommitOnceForEverySubscriber: one commit costs the process one read
// of the event log and one encoding of its frame, however many streams are open. Every subscriber
// receives the same frame bytes.
func TestEventStreamRelayReadsEachCommitOnceForEverySubscriber(t *testing.T) {
	t.Parallel()
	const subscribers = 3
	// No outbox beside the server: the relay runs on a fake clock (newRelayClock says why).
	handler, database, deps := newTestServer(t, testServerOptions{})
	issue := createPlainIssue(t, handler, "TEST")
	relay, reads, fake := newCountedRelay(t, deps)
	dials := recordRelayDials(relay, deps)
	subscriptions := make([]<-chan relayedEvent, subscribers)
	for index := range subscriptions {
		subscriptions[index], _, _ = subscribeRelay(t, relay)
	}
	// The generation's start, its catch-up after its LISTEN and any re-read a gap above the
	// horizon scheduled, none of which this commit paid for.
	waitListening(t, database, "the relay's listener holding a LISTEN", dials)
	quietRelayReads(t, fake, relay, database, reads)

	committed := seedEvents(t, database, issue, 1, 0)
	frames := make([][]byte, subscribers)
	for index, subscription := range subscriptions {
		event := receiveRelayedOn(t, fake, database, subscription)
		if event.Event.ID != committed {
			t.Fatalf("subscriber %d received event %d, want the committed %d", index, event.Event.ID, committed)
		}
		frames[index] = event.Encoded
	}
	if count := len(reads); count != 1 {
		t.Fatalf("the relay read the event log %d times for one commit with %d subscribers, want once", count, subscribers)
	}
	for index := 1; index < subscribers; index++ {
		if &frames[index][0] != &frames[0][0] {
			t.Fatalf("subscriber %d received a frame encoded apart from subscriber 0's", index)
		}
	}
}

// TestEventStreamRelaySubscribeRacingTheLastCancelReceivesTheNextEvent: a subscription made while
// the last one is being cancelled either joins the running generation before it stops or starts a
// new one; either way it receives the next commit.
func TestEventStreamRelaySubscribeRacingTheLastCancelReceivesTheNextEvent(t *testing.T) {
	t.Parallel()
	// No outbox beside the server: the relay runs on a fake clock (newRelayClock says why).
	handler, database, deps := newTestServer(t, testServerOptions{})
	issue := createPlainIssue(t, handler, "TEST")
	relay, _, fake := newCountedRelay(t, deps)
	for range 20 {
		_, cancelFirst, _ := subscribeRelay(t, relay)
		cancelled := make(chan struct{})
		go func() {
			defer close(cancelled)
			cancelFirst()
		}()
		subscription, cancelSecond, head := subscribeRelay(t, relay)
		testwait.Receive(t, "the first subscription's cancel to return", cancelled)
		committed := seedEvents(t, database, issue, 1, 0)
		receiveRelayedThroughOn(t, fake, database, subscription, head, committed)
		cancelSecond()
	}
}

// TestOutOfOrderCommitsOnAnotherProcessReachAnOpenSubscriptionInIDOrder: process A commits two
// events out of id order -- tx A appends on issue X (id a) and stays open while tx B appends on
// issue Y (id b > a) and commits -- and the page's socket is on process B. B's relay hears B's
// commit and must not publish b while a is open: a relay that read `id > cursor` and moved its
// cursor to b would never publish a, and the page would miss it for good. B's relay reads only up
// to its own process's horizon, which A's open transaction holds below a however far the two
// processes are apart, so the subscription on B is sent nothing past a while A is open, and a and
// then b once A commits.
func TestOutOfOrderCommitsOnAnotherProcessReachAnOpenSubscriptionInIDOrder(t *testing.T) {
	t.Parallel()
	first, database := newTestHandlerWithStore(t)
	issue := createPlainIssue(t, first, "TEST")
	other := createPlainIssue(t, first, "OTHER")
	handler, relayB := secondProcess(t, database)
	held := reportRelayReads(relayB)
	second := httptest.NewServer(handler)
	testcleanup.Add(t, second.Close)
	client := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(second.URL, "http")+"/ws/live", withBearer("agent-token")).servedBy(database).read()
	subscribeEvents(t, client, "events", nil)

	// Appended through a broker of process A's own: B learns of them only from the rows.
	drainRelayReads(held)
	low, high, commitLow := appendOutOfOrder(t, database, events.NewBroker(), issue, other)
	awaitRelayReadBelow(t, relayB, held, low, events.GapUnproven)
	expectNoEventAbove(t, client, "events", low-1, "on process B while process A's lower id is open")
	commitLow()
	expectEventsInOrder(t, client, "events", low, high)
}

// A gap held open above the safe horizon (an id still open below one that committed) has the relay
// re-read the event log every 10-250 ms until the gap closes, for as long as the transaction
// holding it stays open. That re-read asks only the horizon, on the horizon's own connections, and
// reads the shared pool once the horizon has moved past the generation's cursor, so a gap a long
// transaction holds open takes no connection a request needs. The reset check, a shared-pool
// query, runs on the reads a notification wakes. Each fallback re-read is armed for its delay: the
// first delay, then each one doubled, while the horizon stands still.
func TestARelayGapRereadTakesNoSharedConnectionWhileTheHorizonStandsStill(t *testing.T) {
	t.Parallel()
	// No outbox beside the server: the relay runs on a fake clock (newRelayClock says why).
	handler, database, deps := newTestServer(t, testServerOptions{})
	// The relay reads through a pool of its own, so its acquires are its alone.
	deps.Store = storetest.SecondProcess(t, database)
	issue := createPlainIssue(t, handler, "TEST")
	other := createPlainIssue(t, handler, "OTHER")
	relay, reads, fake := newCountedRelay(t, deps)
	held := reportRelayReads(relay)
	dials := recordRelayDials(relay, deps)
	subscription, _, opened := subscribeRelay(t, relay)
	waitListening(t, database, "the relay's listener holding a LISTEN", dials)
	// Complete the listener's initial onConnected catch-up read before counting acquires or reads.
	fake.moveTo(t, "the relay's initial catch-up coalescing window", fake.Now().Add(relay.window()))
	testwait.Receive(t, "the relay's initial catch-up read to finish", held)
	quietRelayReads(t, fake, relay, database, reads)

	drainRelayReads(held)
	low, high, commitLow := appendOutOfOrder(t, database, deps.Events, issue, other)
	// The higher id's commit notifies: its coalescing window arms on fake. Once fired, that read
	// checks for a reset on the shared pool, takes the horizon and leaves the gap unproven
	// (publishing nothing), and the immediate re-read it asks for finds the lower id's write still
	// running and holds the gap (GapHeld), arming the fallback timer on fake. The shared pool's
	// connections are counted from there, across three gap re-reads driven on fake. Each move is to
	// the deadline the test means, once no statement of the listener is in flight (relayClock).
	fake.moveTo(t, "the relay's coalescing window for the higher id's commit", fake.Now().Add(relay.window()))
	awaitRelayReadBelow(t, relay, held, low, events.GapHeld)
	select {
	case event := <-subscription:
		t.Fatalf("the relay published event %d while the lower id %d was still open", event.Event.ID, low)
	default:
	}
	before := acquires(deps.Store)
	// The fallback's delays while the gap stays held and the horizon stands still: its first delay
	// (eventRelayGapMin where the relay leaves gapFallback zero), then each one doubled, all three
	// under eventRelayGapMax.
	first := cmp.Or(relay.gapFallback, eventRelayGapMin)
	delays := []time.Duration{first, 2 * first, 4 * first}
	for n, delay := range delays {
		// The listener stays connected, so the one timer armed beside its wait for a notification
		// and the relay's sleeps is the gap's fallback re-read, which the held read just scheduled.
		// The fake stands still between moves, so the read that scheduled it reported at the fake's
		// present, and the fallback is armed delay past it.
		what := fmt.Sprintf("the relay's gap re-read %d of %d timer", n+1, len(delays))
		scheduled := fake.Now()
		armed := fake.awaitOneTimer(t, what)
		if want := scheduled.Add(delay); !armed.Equal(want) {
			t.Fatalf("the relay armed gap re-read %d of %d at %s, %s after the read that scheduled it, want %s, %s after it",
				n+1, len(delays), armed.Format(time.RFC3339Nano), armed.Sub(scheduled), want.Format(time.RFC3339Nano), delay)
		}
		fake.moveTo(t, what, armed)
		read := testwait.Receive(t, fmt.Sprintf("the relay's gap re-read %d of %d to report", n+1, len(delays)), held)
		if read.gap != events.GapHeld || read.safe >= low {
			t.Fatalf("gap re-read %d of %d reported %+v, want GapHeld with safe < %d", n+1, len(delays), read, low)
		}
	}
	if got := acquires(deps.Store); got != before {
		t.Fatalf("the relay's %d gap re-reads took %d shared-pool connections while %d stayed open, want none", len(delays), got-before, low)
	}
	if len(reads) != 0 {
		t.Fatalf("the relay read the event log %d times while the gap below %d stood open, want none", len(reads), high)
	}

	commitLow()
	receiveRelayedThroughOn(t, fake, database, subscription, opened, high)
}

// TestEventStreamRelayCatchesUpWhenItsListenerReconnects covers the window a redial leaves: a
// notification sent while the relay has no connection reaches nobody, and nothing sends it again.
// What covers it is the catch-up the listener's onConnected runs after every LISTEN, from the
// cursor the relay has published through rather than from the log's head -- a cursor reset there
// would silently swallow exactly the events the window dropped from every open page's feed.
func TestEventStreamRelayCatchesUpWhenItsListenerReconnects(t *testing.T) {
	t.Parallel()
	// No outbox beside the server: the relay runs on a fake clock (newRelayClock says why).
	handler, database, deps := newTestServer(t, testServerOptions{})
	issue := createPlainIssue(t, handler, "TEST")
	// The relay's coalescing window, its read's retry, its gap re-reads and its listener's redial
	// backoff run on this fake, which moves only as the test moves it: a read a timer of the
	// relay's own would make, a poll, is a deadline armed on it first (Armed).
	relay, _, fake := newCountedRelay(t, deps)
	var down atomic.Bool
	down.Store(true)
	// The relay's own connections, so the test terminates the one it listens on by its backend's
	// pid (recordRelayDials says why not by its last statement).
	var dials listenerDials
	relay.dial = dials.wrap(func(ctx context.Context) (*pgx.Conn, error) {
		if down.Load() {
			return nil, errors.New("the listener has no connection")
		}
		return store.Hijack(ctx, database.Pool, deps.Listen)
	})
	subscription, _, opened := subscribeRelay(t, relay)

	// Committed while the relay has no connection: its notification reaches nobody, and the
	// redial's catch-up is what sends it. The relay reads only on a notification, a LISTEN's
	// catch-up, a gap's re-read or a read's retry, and each of the last two, as a poll would,
	// waits on the fake first. The catch-up the redial's LISTEN wakes waits the coalescing window
	// on the fake (eventStreamRelay.window): by then the relay has waited for a wake since its
	// generation began, and the fake has moved only to the redial's backoff, so every timer it
	// armed while it had no connection is still armed beside the window. The listener's waits run
	// on the same fake (pglisten.Listener.Clock), and once its LISTEN has returned it waits for a
	// notification until one idle period after that LISTEN: beside that wait, the window must be
	// the only deadline armed.
	committed := seedEvents(t, database, issue, 1, 0)
	// The failed dial has the listener wait production's backoff (pglisten.RedialBackoff) on the
	// fake before it dials again. Its jitter is the listener's own, so the test reads the moment
	// off the fake, where it must stand alone: only a LISTEN or a notification wakes the relay's
	// first read, so nothing else of the relay's is armed while it has never listened.
	backoff := fake.awaitOneTimer(t, "the backoff the relay's listener waits after its dial failed")
	if armed := fake.Armed(); len(armed) != 1 {
		t.Fatalf("the relay had %v armed on its clock before it ever listened, want its listener's redial backoff alone", armed)
	}
	down.Store(false)
	fake.moveTo(t, "the backoff the relay's listener waits after its dial failed", backoff)
	fake.AwaitArmedAt(t, "the catch-up the relay's redial wakes to wait its coalescing window", fake.Now().Add(relay.window()))
	// The fake has stood at the backoff's moment since the LISTEN, so the listener's wait for a
	// notification ends one idle period after that moment.
	idle := backoff.Add(pglisten.DefaultListenIdle)
	fake.AwaitArmedAt(t, "the redialed listener's wait for a notification, one idle period after its LISTEN", idle)
	// The relay waits on its window, so it has read nothing since the redial: had it read the log
	// with no connection, the subscription would hold the event already.
	select {
	case event := <-subscription:
		t.Fatalf("the relay published event %d before its redial's catch-up read, while it had no listening connection", event.Event.ID)
	default:
	}
	fake.awaitNoStatement(t, "the redial's catch-up coalescing window")
	if armed, moved := fake.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
		window := now.Add(relay.window())
		return window, slices.EqualFunc(armed, []time.Time{window, idle}, time.Time.Equal)
	}); !moved {
		t.Fatalf("the relay had %v armed on its clock as its redial's catch-up waited its %s coalescing window, want that window and its listener's wait for a notification until %v alone: "+
			"a timer it armed while it had no connection reads the log by itself, a poll", armed, relay.window(), idle)
	}
	receiveRelayedThroughOn(t, fake, database, subscription, opened, committed)

	// Every later LISTEN catches up the same way, from the cursor as it stands: a redial that
	// reset it would send every open page the whole log again.
	dialed := dials.dialed()
	if len(dialed) == 0 {
		t.Fatal("the relay published with no listener connection dialed")
	}
	listening := dialed[len(dialed)-1].PgConn().PID()
	var terminated bool
	if err := database.Pool.QueryRow(context.Background(), `select pg_terminate_backend($1)`, int32(listening)).Scan(&terminated); err != nil || !terminated {
		t.Fatalf("terminate the relay's LISTEN backend, pid %d: terminated %t (%v), want true", listening, terminated, err)
	}
	// This row means to test a redial, so it ends the listener's connection itself, above. The
	// listener closes that connection and waits its backoff again before it redials, on the fake:
	// with its connection closed and no gap open, that backoff is the one timer armed, and the test
	// moves the fake to it and no further.
	again := fake.awaitOneTimer(t, "the backoff the relay's listener waits after its connection was terminated")
	fake.moveTo(t, "the backoff the relay's listener waits after its connection was terminated", again)
	testwait.Until(t, "the relay to redial after its connection was terminated", func() (int, bool) {
		n := len(dials.dialed())
		return n, n > len(dialed)
	})
	next := seedEvents(t, database, issue, 1, 0)
	receiveRelayedThroughOn(t, fake, database, subscription, committed, next)
}

// TestEventStreamRelayRecoversWhenTheEventLogIsReset: the browser suite empties the event log
// between its scenarios (e2e/reset.ts deletes its rows and restarts its ids; this test truncates it
// with `restart identity`, which does the same), so the new rows' ids restart at 1, below the
// cursor the relay has published through, and `id > cursor` matches nothing. A relay that only
// ever published forward would fall silent there for good: every live
// update of every later scenario would be lost, with no error anywhere. The relay reads the reset
// through events.EventCursorCheck and ends its generation with every subscription it holds -- the
// stream's answer to a reader it can no longer serve in order, which ends each open events
// subscription with an ended frame (behind) and sends its page through a resubscribe
// (TestTheEventFeedResumesAfterTheEventLogIsResetBeneathTheReader) -- and the next subscription
// starts a generation on the new log.
func TestEventStreamRelayRecoversWhenTheEventLogIsReset(t *testing.T) {
	t.Parallel()
	// No outbox beside the server: the relay runs on a fake clock (newRelayClock says why).
	handler, database, deps := newTestServer(t, testServerOptions{})
	issue := createPlainIssue(t, handler, "TEST")
	relay, _, fake := newCountedRelay(t, deps)
	dials := recordRelayDials(relay, deps)
	subscription, _, opened := subscribeRelay(t, relay)

	// A cursor well above the ids the reset log will hand out.
	committed := seedEvents(t, database, issue, 1, 0)
	receiveRelayedThroughOn(t, fake, database, subscription, opened, committed)

	if _, err := database.Pool.Exec(t.Context(), `truncate events restart identity cascade;`+storetest.ClearEventHistory); err != nil {
		t.Fatalf("reset the event log: %v", err)
	}
	// TRUNCATE notifies nobody: it is the refill's own insert that fires migration 0107's trigger
	// and wakes the relay onto a log that restarts at id 1.
	refilled := seedEvents(t, database, issue, 1, 0)
	if refilled >= committed {
		t.Fatalf("event %d committed after the reset is not below the pre-reset %d: the reset reused no id, so this test proves nothing", refilled, committed)
	}

	requireResetEndsTheSubscriptionAndTheNextReadsTheNewLog(t, fake, database, relay, dials, subscription, issue, refilled, "the reset")
}

// requireResetEndsTheSubscriptionAndTheNextReadsTheNewLog: the subscription open across a reset
// of the log (what names it) ends without a frame of the new log, whose ids stand for other events
// than the ones its reader was sent; the reset ends the generation, so its LISTEN connection
// closes though its subscriber has not cancelled; and the next subscription starts on the new log
// at its head, refilled, and is sent what commits after it. The relay's timers run on fake, which
// it moves while it waits for the read that finds the reset (untilOn) and for the new log's event
// (receiveRelayedThroughOn).
func requireResetEndsTheSubscriptionAndTheNextReadsTheNewLog(t *testing.T, fake *relayClock, database *store.Store, relay *eventStreamRelay, dials *listenerDials, subscription <-chan relayedEvent, issue string, refilled int64, what string) {
	t.Helper()
	var receipt relayReceipt
	untilOn(t, fake, "the end of the subscription open across "+what+", whose reader waits on a stream whose next frame can only lie", func() bool {
		select {
		case event, open := <-subscription:
			receipt = relayReceipt{event: event, open: open}
			return true
		default:
			return false
		}
	})
	if receipt.open {
		t.Fatalf("the relay published event %d into a subscription open across %s", receipt.event.Event.ID, what)
	}
	waitRelayStopped(t, database, relay, dials, "after "+what+" ended its generation")

	reopened, _, head := subscribeRelay(t, relay)
	if head != refilled {
		t.Fatalf("a subscription after %s has head %d, want the new log's %d", what, head, refilled)
	}
	next := seedEvents(t, database, issue, 1, 0)
	receiveRelayedThroughOn(t, fake, database, reopened, head, next)
}

// TestARelayReadOvertakenByAResetPublishesNothingOfTheNewLog: a read's reset check and its page of
// the log are two statements, so a reset of the log can land between them. e2e/reset.ts resets it
// by deleting its rows and restarting its ids, and the next scenario's writes refill it; once they
// pass the old cursor, a page read after the reset holds them. The test makes that window in one
// step: its read is held at its page, after whatever check it made (a gap re-read makes none),
// while it truncates the log and refills it above the cursor in one commit, and then reads its
// page. A page of the new log's rows above the old cursor would be published as the events
// after the ones the subscription was sent, and would move the cursor onto a row of the new log,
// after which no reset check sees a reset and the subscription never ends. The subscription open
// across the reset ends with no frame of the new log, as it does for a reset the check itself sees
// (TestEventStreamRelayRecoversWhenTheEventLogIsReset).
func TestARelayReadOvertakenByAResetPublishesNothingOfTheNewLog(t *testing.T) {
	t.Parallel()
	// No outbox beside the server: the relay runs on a fake clock (newRelayClock says why).
	handler, database, deps := newTestServer(t, testServerOptions{})
	issue := createPlainIssue(t, handler, "TEST")
	relay, _, fake := newCountedRelay(t, deps)
	var hold atomic.Bool
	held, release := make(chan struct{}), make(chan struct{})
	releaseHeld := sync.OnceFunc(func() { close(release) })
	relay.aroundPage = func() func() {
		if hold.CompareAndSwap(true, false) {
			close(held)
			<-release
		}
		return nil
	}
	// Cleanups run last first, so a test that fails while the read is held lets it go before the
	// relay's cleanup waits for its goroutines.
	testcleanup.Add(t, releaseHeld)
	dials := recordRelayDials(relay, deps)
	subscription, _, opened := subscribeRelay(t, relay)
	committed := seedEvents(t, database, issue, 1, 0)
	receiveRelayedThroughOn(t, fake, database, subscription, opened, committed)

	// The next read to page the log is held at its page. The seeded event's notification wakes it
	// after the coalescing window, on the fake the test moves while it waits.
	hold.Store(true)
	next := seedEvents(t, database, issue, 1, 0)
	untilOn(t, fake, "a relay read held at its page", func() bool {
		select {
		case <-held:
			return true
		default:
			return false
		}
	})

	// The reset and its refill commit in one transaction while the read is held. The refill's ids
	// restart at 1 and climb past the held read's whole range, and every row carries another
	// created_at than the relay read for its cursor.
	refill := next + 5
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the reset: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), `truncate events restart identity cascade;`+storetest.ClearEventHistory); err != nil {
		t.Fatalf("reset the event log: %v", err)
	}
	if _, err := tx.Exec(t.Context(), `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select $1, value, 'seeded', jsonb_build_object('kind', 'session', 'id', 'seed'), '{}'::jsonb, false, now() - interval '1 hour'
		from generate_series(1, $2::int) as value
	`, issue, refill); err != nil {
		t.Fatalf("refill the event log: %v", err)
	}
	if _, err := tx.Exec(t.Context(), `update issues set last_seq = $2::int where key = $1`, issue, refill); err != nil {
		t.Fatalf("move %s's sequence past the refill: %v", issue, err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit the reset: %v", err)
	}
	releaseHeld()

	requireResetEndsTheSubscriptionAndTheNextReadsTheNewLog(t, fake, database, relay, dials, subscription, issue, refill,
		fmt.Sprintf("the reset that overtook the relay's held read, after the events it published through %d", committed))
}

// TestEventLogResetClearsTheRelaysHorizon: a reset log hands out ids from 1 again, far below the
// horizon the relay read the old log through (this test truncates the log with `restart identity`;
// e2e/reset.ts deletes its rows and restarts its ids between browser scenarios). The relay forgets
// that horizon (Horizon.Reset) and takes its new
// cursor under one proven afresh, ends every subscription open across the reset as it always has,
// and serves the new log to the subscriptions made after it.
//
// The refill here commits out of id order on process A -- id a still open, id b > a committed --
// and the page's socket is on process B. Without Horizon.Reset, B's horizon stands at the old log's
// head, above every new id, so its relay takes the new log's b for its cursor at once while a is
// open, and a subscription made after that reset is never sent a when it commits, though it is sent
// the event after it. With the horizon forgotten, the relay's new cursor waits for a to end. A
// subscription made meanwhile finds the relay still on the old cursor, so it hands over only once
// the relay has reset, and is sent a, which committed after it subscribed, below that new cursor.
func TestEventLogResetClearsTheRelaysHorizon(t *testing.T) {
	t.Parallel()
	first, database := newTestHandlerWithStore(t)
	issue := createPlainIssue(t, first, "TEST")
	other := createPlainIssue(t, first, "OTHER")
	handler, relay := secondProcess(t, database)
	second := httptest.NewServer(handler)
	testcleanup.Add(t, second.Close)
	dial := func() *socketClient {
		t.Helper()
		return openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(second.URL, "http")+"/ws/live", withBearer("agent-token")).servedBy(database).read()
	}

	// B's relay publishes through the old log's head, so its cursor and horizon stand there.
	across := dial()
	subscribeEvents(t, across, "events", nil)
	renameIssue(t, first, issue, "Renamed before the reset")
	head := eventHead(t, database)
	expectEventsInOrder(t, across, "events", head)

	if _, err := database.Pool.Exec(t.Context(), `truncate events restart identity cascade;`+storetest.ClearEventHistory); err != nil {
		t.Fatalf("reset the event log: %v", err)
	}
	low, high, commitLow := appendOutOfOrder(t, database, events.NewBroker(), issue, other)
	if high >= head {
		t.Fatalf("event %d committed after the reset is not below the pre-reset head %d: the reset reused no id, so this test proves nothing", high, head)
	}
	// B's relay hears the refill's commit and finds the reset, which ends the subscription open
	// across it without an event of the new log, whose ids it has already seen stand for other
	// events.
	for ended := false; !ended; {
		switch frame := across.next(t, "the end of the subscription open across the reset").(type) {
		case LiveEventFrame:
			if id := mustEventFrameID(t, frame); id <= head {
				t.Fatalf("the subscription open across the reset was sent event %d of the new log", id)
			}
		case LiveEnded:
			if frame.Sub != "events" || frame.Reason != "behind" {
				t.Fatalf("ended = %+v, want the events subscription's, behind", frame)
			}
			ended = true
		default:
			t.Fatalf("frame = %+v, want the events subscription's end", frame)
		}
	}
	// This subscription starts B's relay again, and its start reads the log once, finding a's id
	// open below b's, before it waits for the horizon a holds back (firstRelayCursor). An event that
	// commits before that read counts as committed before the subscription began, so a commits
	// once the start has read: the count of starts that have read the log is the one fact the
	// start leaves of that read (eventStreamRelay.startsRead).
	reads := relayStartsRead(relay)
	waiting := dial()
	sendEventsSubscribe(t, waiting, "events", nil)
	testwait.Until(t, "the start of B's relay for the subscription made while a is open to read the log", func() (int, bool) {
		got := relayStartsRead(relay)
		return got, got > reads
	})
	commitLow()
	renameIssue(t, first, issue, "Renamed after the reset")

	// The subscription made while a was open is sent it first.
	eventsStartID(t, waiting, "events")
	if id := mustEventFrameID(t, eventFeedEvent(t, waiting, "events")); id != low {
		t.Fatalf("the subscription made while %d was open was sent event %d first, want %d, which committed after it subscribed", low, id, low)
	}

	// And a subscription made now is served the new log.
	after := dial()
	subscribeEvents(t, after, "events", nil)
	renameIssue(t, first, issue, "Renamed for the subscription made after the reset")
	expectEventsInOrder(t, after, "events", eventHead(t, database))
}

// mustEventFrameID is the decimal id an event frame names.
func mustEventFrameID(t *testing.T, frame LiveEventFrame) int64 {
	t.Helper()
	var event feedEvent
	if err := json.Unmarshal(frame.Event, &event); err != nil {
		t.Fatalf("decode the event of frame %+v: %v", frame, err)
	}
	return event.ID
}

// TestLiveAskEventFrameCarriesTheReadTimeFields: an ask payload cannot carry opened_event_id or
// referenced_by_count from the write that appended it, so both are attached at read time
// (attachAskEventFields). Sourcing the live feed through the same row read as the replay
// (readEventRows) and the same encoding (encodeLiveEvent) is what makes the frame a page receives
// live and the frame it receives when it resumes the same bytes; a hand-rolled live read would
// hand a page an ask without them, and only a resubscribe would repair it.
func TestLiveAskEventFrameCarriesTheReadTimeFields(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{}, nil)
	issue := createInteractionIssue(t, rig.handler, "TEST", "Ask fields", "A spec")
	since := eventHead(t, rig.database)
	live := rig.dial(t, withBearer("agent-token"))
	subscribeEvents(t, live, "events", new(since))

	created := sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which path?",
		"actor":    sessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", created.Code, created.Body.String())
	}
	liveFrame, _ := eventOfType(t, live, "events", "ask.opened")

	// The same event, replayed by a subscription resuming from before it.
	replay := rig.dial(t, withBearer("agent-token"))
	subscribeEvents(t, replay, "events", new(since))
	replayedFrame, _ := eventOfType(t, replay, "events", "ask.opened")

	if liveFrame.ID != replayedFrame.ID || !bytes.Equal(liveFrame.Event, replayedFrame.Event) {
		t.Fatalf("live ask.opened frame\n\t%s %s\ndiffers from the replayed one\n\t%s %s", liveFrame.ID, liveFrame.Event, replayedFrame.ID, replayedFrame.Event)
	}
	var event struct {
		Payload map[string]json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(liveFrame.Event, &event); err != nil {
		t.Fatalf("decode the live ask.opened event %s: %v", liveFrame.Event, err)
	}
	for _, field := range []string{"opened_event_id", "referenced_by_count"} {
		value, ok := event.Payload[field]
		if !ok || string(value) == "null" {
			t.Fatalf("live ask.opened payload = %s, want a read-time %s", liveFrame.Event, field)
		}
	}
}

// refusedAcquires is a store of a test's own on a test's database, whose every acquire of a
// connection fails while refusing is set (pgxpool.Config.PrepareConn), the separate pools opened
// from its configuration (the event horizon's, the listener's) included. A test that hands it to
// the code under test, and sets refusing while only the read it means to fail can acquire, fails
// that read through the database it reads, with no seam of the production build.
type refusedAcquires struct {
	store    *store.Store
	refusing atomic.Bool
}

// errAcquireRefused is what each acquire of a refusedAcquires store answers while it refuses.
var errAcquireRefused = errors.New("the test refuses every connection of this pool")

// newRefusedAcquires is a refusedAcquires store on database's database, closed after t ends
// (storetest.Reopened), that refuses nothing until the test sets refusing.
func newRefusedAcquires(t *testing.T, database *store.Store) *refusedAcquires {
	t.Helper()
	refused := &refusedAcquires{}
	refused.store = storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.PrepareConn = func(context.Context, *pgx.Conn) (bool, error) {
			if refused.refusing.Load() {
				return true, errAcquireRefused
			}
			return true, nil
		}
	})
	return refused
}

// TestARelayReadThatFailsIsReadAgainAfterItsRetryOnItsClock: a generation's read that fails is read
// again eventRelayRetry later, and that wait runs on the relay's clock (eventStreamRelay.clock).
// The relay reads through a pool of its own that refuses every connection while the test says
// (refusedAcquires), which it says only while the generation waits out the coalescing window of
// the read its LISTEN woke, so that read is the one that fails. The relay then arms its retry on
// the fake, begins no other read while the fake stands still, and reads again once the test moves
// the fake to the retry. The relay's server holds its own clock (Deps.Clock) still, with nothing
// armed on it, so no move of that clock is what ends the retry.
func TestARelayReadThatFailsIsReadAgainAfterItsRetryOnItsClock(t *testing.T) {
	t.Parallel()
	// No outbox beside the server: the relay runs on a fake clock (newRelayClock says why).
	_, database, deps := newTestServer(t, testServerOptions{})
	refused := newRefusedAcquires(t, database)
	held := clocktest.Held()
	deps.Store, deps.Clock = refused.store, held
	relay, _, polls := newCountedRelay(t, deps)
	var begun atomic.Int32
	ended := make(chan struct{}, 16)
	relay.aroundRead = func() func() {
		begun.Add(1)
		return func() { ended <- struct{}{} }
	}
	subscribeRelay(t, relay)

	window := polls.Now().Add(relay.window())
	polls.awaitNoStatement(t, "the coalescing window of the read the relay's LISTEN woke")
	polls.AwaitArmedAt(t, "the coalescing window of the read the relay's LISTEN woke", window)
	refused.refusing.Store(true)
	polls.Set(window)
	retry := window.Add(eventRelayRetry)
	polls.AwaitArmedAt(t, "the relay's retry of the read its pool refused", retry)
	refused.refusing.Store(false)
	if reads, done := begun.Load(), len(ended); reads != 1 || done != 0 {
		t.Fatalf("with its retry armed the relay has begun %d reads and ended %d, want the one read that failed, still waiting for its retry", reads, done)
	}
	if armed := held.Armed(); len(armed) != 0 {
		t.Fatalf("the relay's server's own clock has %v armed, want nothing: the relay's retry runs on the relay's clock", armed)
	}

	polls.moveTo(t, "the relay's retry of the read its pool refused", retry)
	testwait.Receive(t, "the end of the relay's read, read again once the fake reached its retry", ended)
	if reads := begun.Load(); reads != 1 {
		t.Fatalf("the relay began %d reads, want the one it read again after its retry", reads)
	}
}

// TestTheEventFeedHeadWaitsOnThePollClockAndGivesUpAtItsBound: a process that has proven no
// horizon, on a database whose event insert, open since before its every mark, keeps each mark
// from counting and no horizon is persisted, has no event_head to answer at once
// (eventFeedHead). It marks again after each wait of its backoff (eventFeedHeadBackoff), 10 ms
// doubling to 250 ms, on the server's poll clock (Deps.PollClock), a fake the test moves to each
// wait as it is armed, and answers ErrEventHeadUnproven once eventFeedHeadWait has passed on that
// clock: 10, 20, 40, 80 and 160 ms, then 250 ms seven times, the last of which ends past the two
// seconds. So a wrong base, cap or bound fails it. A context that ends during a wait answers its
// error.
func TestTheEventFeedHeadWaitsOnThePollClockAndGivesUpAtItsBound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	holdEventWrite(t, database)
	polls := clocktest.New(time.Now())
	horizon := store.NewPurposePool(database.Pool, events.HorizonPurpose)
	testcleanup.Add(t, horizon.Close)
	served := directServer(Deps{Store: database, PollClock: polls, Horizon: horizon})
	type answer struct {
		head int64
		err  error
	}
	head := func(ctx context.Context) <-chan answer {
		answered := make(chan answer, 1)
		go func() {
			head, err := served.eventFeedHead(ctx)
			answered <- answer{head: head, err: err}
		}()
		return answered
	}

	const ms = time.Millisecond
	want := []time.Duration{10 * ms, 20 * ms, 40 * ms, 80 * ms, 160 * ms, 250 * ms, 250 * ms, 250 * ms, 250 * ms, 250 * ms, 250 * ms, 250 * ms}
	// headStep is what the head did next: armed its next wait on the fake, or answered.
	type headStep struct {
		armed    []time.Time
		answered *answer
	}
	answered := head(t.Context())
	var waits []time.Duration
	var got answer
	for {
		step := testwait.Until(t, "the event feed head's next wait on the fake, or its answer", func() (headStep, bool) {
			select {
			case got := <-answered:
				return headStep{answered: &got}, true
			default:
			}
			armed := polls.Armed()
			return headStep{armed: armed}, len(armed) > 0
		})
		if step.answered != nil {
			got = *step.answered
			break
		}
		if waits = append(waits, step.armed[0].Sub(polls.Now())); len(waits) > len(want) {
			t.Fatalf("the event feed head waited %v and armed another wait, want it to give up after %v", waits, want)
		}
		polls.Set(step.armed[0])
	}
	if !slices.Equal(waits, want) {
		t.Errorf("the event feed head waited %v before it gave up, want %v", waits, want)
	}
	if !errors.Is(got.err, ErrEventHeadUnproven) || got.head != 0 {
		t.Errorf("the event feed head answered %d and %v past its bound, want 0 and ErrEventHeadUnproven", got.head, got.err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	answered = head(ctx)
	polls.AwaitArmedAt(t, "the first wait of an event feed head whose context the test ends", polls.Now().Add(10*ms))
	cancel()
	if got := testwait.Receive(t, "the answer of the event feed head whose context ended", answered); !errors.Is(got.err, context.Canceled) || got.head != 0 {
		t.Errorf("the event feed head whose context ended during its wait answered %d and %v, want 0 and context.Canceled", got.head, got.err)
	}
}
