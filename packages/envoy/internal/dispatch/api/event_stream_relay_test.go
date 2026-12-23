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

func secondProcessHandler(t *testing.T, database *store.Store) http.Handler {
	t.Helper()
	handler, _ := secondProcess(t, database)
	return handler
}

func secondProcess(t *testing.T, database *store.Store) (http.Handler, *eventStreamRelay) {
	t.Helper()
	second := storetest.SecondProcess(t, database)
	broker := events.NewBroker()
	documentService := docs.New(docs.Deps{Store: second, Events: broker, Origins: testOrigins, Settle: 20 * time.Millisecond})
	shutDownAtEnd(t, documentService)
	deps, err := NewDeps(DepsInput{
		Store:             second,
		Identity:          headerIdentity(second),
		AgentTokens:       sharedAgentTokens(t, "agent-token"),
		ServerURL:         "https://dispatch.example",
		Docs:              documentService,
		Events:            broker,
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

type relayClock struct {
	*clocktest.Fake

	mu                    sync.Mutex
	statements, idle, own map[time.Time]int
	generation            uint64
}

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

func (c *relayClock) Sleep(ctx context.Context, d time.Duration) error {
	at := c.Now().Add(d)
	defer c.hold(c.own, at)()
	waitCtx, cancel := c.Fake.WithDeadline(ctx, at)
	defer cancel()
	<-waitCtx.Done()
	return ctx.Err()
}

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

func (c *relayClock) inFlight() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, count := range c.statements {
		n += count
	}
	return n
}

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

func (c *relayClock) awaitNoStatement(t *testing.T, what string) {
	t.Helper()
	testwait.Until(t, "no statement of the relay's listener in flight before the relay's clock moves to "+what, func() (int, bool) {
		n := c.inFlight()
		return n, n == 0
	})
}

func (c *relayClock) moveTo(t *testing.T, what string, at time.Time) {
	t.Helper()
	c.awaitNoStatement(t, what)
	c.AwaitArmedAt(t, what, at)
	c.Set(at)
}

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

func subscribeRelay(t *testing.T, relay *eventStreamRelay) (<-chan relayedEvent, func(), int64) {
	t.Helper()
	subscription, err := relay.subscribe(context.Background(), liveEventsBuffer)
	if err != nil {
		t.Fatalf("subscribe to the relay: %v", err)
	}
	testcleanup.Add(t, subscription.cancel)
	return subscription.events, subscription.cancel, subscription.head
}

type relayReceipt struct {
	event relayedEvent
	open  bool
}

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

func relayPublished(relay *eventStreamRelay) int64 {
	relay.mu.Lock()
	defer relay.mu.Unlock()
	if relay.generation == nil {
		return 0
	}
	return relay.generation.cursor
}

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

func recordRelayDials(relay *eventStreamRelay, deps Deps) *listenerDials {
	dials := &listenerDials{}
	relay.dial = dials.wrap(deps.Store.Pool.Listener)
	return dials
}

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

func waitRelayStopped(t *testing.T, database *store.Store, relay *eventStreamRelay, dials *listenerDials, when string) {
	t.Helper()
	testwait.Returns(t, "every goroutine of the relay to return "+when, relay.running.Wait)
	for _, conn := range dials.dialed() {
		if !conn.IsClosed() {
			t.Fatalf("the relay's listener connection to backend %d is still open %s", conn.PgConn().PID(), when)
		}
	}
	testwait.Until(t, "every backend of the relay's listener connections to exit "+when+" (the backends still connected)", func() ([]int32, bool) {
		connected := relayBackends(t, database, dials)
		return connected, len(connected) == 0
	})
}

func endRelayGeneration(relay *eventStreamRelay) {
	relay.mu.Lock()
	defer relay.mu.Unlock()
	if relay.generation != nil {
		relay.endLocked(relay.generation)
	}
}

func relaySubscribers(relay *eventStreamRelay) int {
	relay.mu.Lock()
	defer relay.mu.Unlock()
	if relay.generation == nil {
		return 0
	}
	return relay.generation.stream.SubscriberCount()
}

func relayStartsRead(relay *eventStreamRelay) int {
	relay.mu.Lock()
	defer relay.mu.Unlock()
	return relay.startsRead
}

func TestEventStreamRelayReadsNothingWithoutASubscriber(t *testing.T) {
	t.Parallel()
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

func TestEventStreamRelayReadsEachCommitOnceForEverySubscriber(t *testing.T) {
	t.Parallel()
	const subscribers = 3
	handler, database, deps := newTestServer(t, testServerOptions{})
	issue := createPlainIssue(t, handler, "TEST")
	relay, reads, fake := newCountedRelay(t, deps)
	dials := recordRelayDials(relay, deps)
	subscriptions := make([]<-chan relayedEvent, subscribers)
	for index := range subscriptions {
		subscriptions[index], _, _ = subscribeRelay(t, relay)
	}
	waitListening(t, database, "the relay's listener holding a LISTEN", dials)
	quietRelayReads(t, fake, relay, database, reads)

	committed := seedEvents(t, database, issue, 1, 0)
	for index, subscription := range subscriptions {
		event := receiveRelayedOn(t, fake, database, subscription)
		if event.Event.ID != committed {
			t.Fatalf("subscriber %d received event %d, want the committed %d", index, event.Event.ID, committed)
		}
	}
	if count := len(reads); count != 1 {
		t.Fatalf("the relay read the event log %d times for one commit with %d subscribers, want once", count, subscribers)
	}
}

func TestEventStreamRelaySubscribeRacingTheLastCancelReceivesTheNextEvent(t *testing.T) {
	t.Parallel()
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

	drainRelayReads(held)
	low, high, commitLow := appendOutOfOrder(t, database, events.NewBroker(), issue, other)
	awaitRelayReadBelow(t, relayB, held, low, events.GapUnproven)
	expectNoEventAbove(t, client, "events", low-1, "on process B while process A's lower id is open")
	commitLow()
	expectEventsInOrder(t, client, "events", low, high)
}

func TestARelayGapRereadTakesNoSharedConnectionWhileTheHorizonStandsStill(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	deps.Store = storetest.SecondProcess(t, database)
	issue := createPlainIssue(t, handler, "TEST")
	other := createPlainIssue(t, handler, "OTHER")
	relay, reads, fake := newCountedRelay(t, deps)
	held := reportRelayReads(relay)
	dials := recordRelayDials(relay, deps)
	subscription, _, opened := subscribeRelay(t, relay)
	waitListening(t, database, "the relay's listener holding a LISTEN", dials)
	fake.moveTo(t, "the relay's initial catch-up coalescing window", fake.Now().Add(relay.window()))
	testwait.Receive(t, "the relay's initial catch-up read to finish", held)
	quietRelayReads(t, fake, relay, database, reads)

	drainRelayReads(held)
	low, high, commitLow := appendOutOfOrder(t, database, deps.Events, issue, other)
	fake.moveTo(t, "the relay's coalescing window for the higher id's commit", fake.Now().Add(relay.window()))
	awaitRelayReadBelow(t, relay, held, low, events.GapHeld)
	select {
	case event := <-subscription:
		t.Fatalf("the relay published event %d while the lower id %d was still open", event.Event.ID, low)
	default:
	}
	before := acquires(deps.Store)
	first := cmp.Or(relay.gapFallback, eventRelayGapMin)
	delays := []time.Duration{first, 2 * first, 4 * first}
	for n, delay := range delays {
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

func TestEventStreamRelayCatchesUpWhenItsListenerReconnects(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	issue := createPlainIssue(t, handler, "TEST")
	relay, _, fake := newCountedRelay(t, deps)
	var down atomic.Bool
	down.Store(true)
	var dials listenerDials
	relay.dial = dials.wrap(func(ctx context.Context) (*pgx.Conn, error) {
		if down.Load() {
			return nil, errors.New("the listener has no connection")
		}
		return database.Pool.Listener(ctx)
	})
	subscription, _, opened := subscribeRelay(t, relay)

	committed := seedEvents(t, database, issue, 1, 0)
	backoff := fake.awaitOneTimer(t, "the backoff the relay's listener waits after its dial failed")
	if armed := fake.Armed(); len(armed) != 1 {
		t.Fatalf("the relay had %v armed on its clock before it ever listened, want its listener's redial backoff alone", armed)
	}
	down.Store(false)
	fake.moveTo(t, "the backoff the relay's listener waits after its dial failed", backoff)
	fake.AwaitArmedAt(t, "the catch-up the relay's redial wakes to wait its coalescing window", fake.Now().Add(relay.window()))
	idle := backoff.Add(pglisten.DefaultListenIdle)
	fake.AwaitArmedAt(t, "the redialed listener's wait for a notification, one idle period after its LISTEN", idle)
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

	dialed := dials.dialed()
	if len(dialed) == 0 {
		t.Fatal("the relay published with no listener connection dialed")
	}
	listening := dialed[len(dialed)-1].PgConn().PID()
	var terminated bool
	if err := database.Pool.QueryRow(context.Background(), `select pg_terminate_backend($1)`, int32(listening)).Scan(&terminated); err != nil || !terminated {
		t.Fatalf("terminate the relay's LISTEN backend, pid %d: terminated %t (%v), want true", listening, terminated, err)
	}
	again := fake.awaitOneTimer(t, "the backoff the relay's listener waits after its connection was terminated")
	fake.moveTo(t, "the backoff the relay's listener waits after its connection was terminated", again)
	testwait.Until(t, "the relay to redial after its connection was terminated", func() (int, bool) {
		n := len(dials.dialed())
		return n, n > len(dialed)
	})
	next := seedEvents(t, database, issue, 1, 0)
	receiveRelayedThroughOn(t, fake, database, subscription, committed, next)
}

func TestEventStreamRelayRecoversWhenTheEventLogIsReset(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	issue := createPlainIssue(t, handler, "TEST")
	relay, _, fake := newCountedRelay(t, deps)
	dials := recordRelayDials(relay, deps)
	subscription, _, opened := subscribeRelay(t, relay)

	committed := seedEvents(t, database, issue, 1, 0)
	receiveRelayedThroughOn(t, fake, database, subscription, opened, committed)

	if _, err := database.Pool.Exec(t.Context(), `truncate events restart identity cascade`); err != nil {
		t.Fatalf("reset the event log: %v", err)
	}
	refilled := seedEvents(t, database, issue, 1, 0)
	if refilled >= committed {
		t.Fatalf("event %d committed after the reset is not below the pre-reset %d: the reset reused no id, so this test proves nothing", refilled, committed)
	}

	requireResetEndsTheSubscriptionAndTheNextReadsTheNewLog(t, fake, database, relay, dials, subscription, issue, refilled, "the reset")
}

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

func TestARelayReadOvertakenByAResetPublishesNothingOfTheNewLog(t *testing.T) {
	t.Parallel()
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
	testcleanup.Add(t, releaseHeld)
	dials := recordRelayDials(relay, deps)
	subscription, _, opened := subscribeRelay(t, relay)
	committed := seedEvents(t, database, issue, 1, 0)
	receiveRelayedThroughOn(t, fake, database, subscription, opened, committed)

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

	refill := next + 5
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the reset: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), `truncate events restart identity cascade`); err != nil {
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

	across := dial()
	subscribeEvents(t, across, "events", nil)
	renameIssue(t, first, issue, "Renamed before the reset")
	head := eventHead(t, database)
	expectEventsInOrder(t, across, "events", head)

	if _, err := database.Pool.Exec(t.Context(), `truncate events restart identity cascade`); err != nil {
		t.Fatalf("reset the event log: %v", err)
	}
	low, high, commitLow := appendOutOfOrder(t, database, events.NewBroker(), issue, other)
	if high >= head {
		t.Fatalf("event %d committed after the reset is not below the pre-reset head %d: the reset reused no id, so this test proves nothing", high, head)
	}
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
	reads := relayStartsRead(relay)
	waiting := dial()
	sendEventsSubscribe(t, waiting, "events", nil)
	testwait.Until(t, "the start of B's relay for the subscription made while a is open to read the log", func() (int, bool) {
		got := relayStartsRead(relay)
		return got, got > reads
	})
	commitLow()
	renameIssue(t, first, issue, "Renamed after the reset")

	eventsStartID(t, waiting, "events")
	if id := mustEventFrameID(t, eventFeedEvent(t, waiting, "events")); id != low {
		t.Fatalf("the subscription made while %d was open was sent event %d first, want %d, which committed after it subscribed", low, id, low)
	}

	after := dial()
	subscribeEvents(t, after, "events", nil)
	renameIssue(t, first, issue, "Renamed for the subscription made after the reset")
	expectEventsInOrder(t, after, "events", eventHead(t, database))
}

func mustEventFrameID(t *testing.T, frame LiveEventFrame) int64 {
	t.Helper()
	var event feedEvent
	if err := json.Unmarshal(frame.Event, &event); err != nil {
		t.Fatalf("decode the event of frame %+v: %v", frame, err)
	}
	return event.ID
}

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

type refusedAcquires struct {
	store    *store.Store
	refusing atomic.Bool
}

var errAcquireRefused = errors.New("the test refuses every connection of this pool")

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

func TestARelayReadThatFailsIsReadAgainAfterItsRetryOnItsClock(t *testing.T) {
	t.Parallel()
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

func TestTheEventFeedHeadWaitsOnThePollClockAndGivesUpAtItsBound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	holdEventWrite(t, database)
	polls := clocktest.New(time.Now())
	served := directServer(Deps{Store: database, PollClock: polls})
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
