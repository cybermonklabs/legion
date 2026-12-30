package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/events/relaytest"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func secondProcessHandler(t *testing.T, database *store.Store) http.Handler {
	t.Helper()
	handler, _ := secondProcess(t, database)
	return handler
}

func secondProcess(t *testing.T, database *store.Store) (http.Handler, *events.EventStreamRelay) {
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

func newRelayClock(t *testing.T, relay *events.EventStreamRelay, on *store.Store) *relaytest.Clock {
	t.Helper()
	database := on.Pool.Config().ConnConfig.Database
	if slices.ContainsFunc(quietServersOn(database), func(quiet *quietServer) bool { return quiet.relaying.Load() }) {
		t.Fatalf("an outbox runs beside a server on %s, the database this relay reads on a fake clock: its update of each event it publishes holds the relay's horizon back with no notification, so the relay waits for a fallback re-read that this clock never reaches; build the server without testServerOptions.relay (newRelayClock says why)", database)
	}
	c := relaytest.NewClock()
	relay.ClockForTest(c)
	return c
}

func subscribeRelay(t *testing.T, relay *events.EventStreamRelay) (<-chan events.RelayedEvent, func(), int64) {
	t.Helper()
	subscription, err := relay.Subscribe(context.Background(), liveEventsBuffer)
	if err != nil {
		t.Fatalf("subscribe to the relay: %v", err)
	}
	testcleanup.Add(t, subscription.Cancel)
	return subscription.Events, subscription.Cancel, subscription.Head
}

func recordRelayDials(relay *events.EventStreamRelay, deps Deps) *relaytest.ListenerDials {
	dials := &relaytest.ListenerDials{}
	relay.DialForTest(dials.Wrap(deps.Store.Pool.Listener))
	return dials
}

func relayPublished(relay *events.EventStreamRelay) int64 { return relay.StateForTest().Published }

func endRelayGeneration(relay *events.EventStreamRelay) {
	letGo := relay.HoldForTest()
	defer letGo()
	relay.EndHeldForTest()
}

func relaySubscribers(relay *events.EventStreamRelay) int { return relay.StateForTest().Subscribers }

func relayStartsRead(relay *events.EventStreamRelay) int { return relay.StateForTest().StartsRead }

func TestTheServersHorizonTakesNoSharedConnectionWhileAnEventWriteIsOpen(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	holdEventWrite(t, database)
	served := directServer(Deps{Store: database})
	before := acquires(database)
	if _, err := served.horizon().Safe(t.Context()); err != nil {
		t.Fatalf("observe the horizon while an event write is open: %v", err)
	}
	if got := acquires(database); got != before {
		t.Fatalf("the server's horizon took %d shared-pool connections while an event write was open, want none", got-before)
	}
}

func TestTheEventStreamRelayUsesTheServersLogger(t *testing.T) {
	t.Parallel()
	logged, logger := serverLog()
	_, _, _, served := newRegisteredTestServer(t, testServerOptions{logger: logger})
	subscribeRelay(t, served.eventRelay)
	testwait.Until(t, "the event stream relay's lag line on the server's logger", func() (string, bool) {
		output := logged.String()
		return output, strings.Contains(output, events.RelayLagMeasurement)
	})
}

type heldHorizonDB struct {
	*store.Pool
	asked chan struct{}
}

func (db heldHorizonDB) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	db.asked <- struct{}{}
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestASubscriptionWaitsForABootMarkTakenAfterTheRelayWasMade(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	served := directServer(Deps{Store: database})
	served.lifetime = t.Context()
	asked := make(chan struct{}, 2)
	served.horizonOnce.Do(func() {
		served.eventHorizon = events.NewHorizon(heldHorizonDB{Pool: database.Pool, asked: asked})
	})
	relay := newEventStreamRelay(served, t.Context())
	served.takeBootMark()
	testwait.Receive(t, "the server's boot mark to ask for its connection", asked)

	left, leave := context.WithCancel(t.Context())
	leave()
	if _, err := relay.Subscribe(left, liveEventsBuffer); !errors.Is(err, context.Canceled) {
		t.Fatalf("a subscription whose caller left while the boot mark was being taken answered %v, want context.Canceled", err)
	}
	if len(asked) != 0 {
		t.Fatal("the relay marked the event log itself while the server's boot mark was being taken, want it to wait for the boot mark")
	}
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
	testwait.Returns(t, "the relay's wait, with no generation running", relay.Wait)

	subscription, err := relay.Subscribe(t.Context(), liveEventsBuffer)
	if err == nil {
		subscription.Cancel()
		t.Fatal("a subscribe after the relay's wait began was served; want it refused SHUTTING_DOWN")
	}
	var refusal *apiError
	if !errors.As(err, &refusal) || refusal.code != apicode.ShuttingDown {
		t.Fatalf("a subscribe after the relay's wait began answered %v; want SHUTTING_DOWN", err)
	}
	if state := relay.StateForTest(); state.Running || state.Starting || state.StartsRead != 0 {
		t.Fatal("the refused subscribe began a generation of the relay; want none started")
	}
	if dialed := len(dials.Dialed()); dialed != 0 {
		t.Fatalf("the relay dialed %d listener connections for a refused subscribe, want none", dialed)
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

	drainRelayReads(held)
	low, high, commitLow := appendOutOfOrder(t, database, events.NewBroker(), issue, other)
	awaitRelayReadBelow(t, relayB, held, low, events.GapUnproven)
	expectNoEventAbove(t, client, "events", low-1, "on process B while process A's lower id is open")
	commitLow()
	expectEventsInOrder(t, client, "events", low, high)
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

// TestARelayReadThatFailsIsReadAgainAfterItsRetryOnItsClock: a generation's read that fails is read
// again events.EventRelayRetry later, and that wait runs on the relay's clock, not on the server's.
// The relay reads through a pool of its own that refuses every connection while the test says
// (refusedAcquires), which it says only while the generation waits out the coalescing window of
// the read its LISTEN woke, so that read is the one that fails. The relay then arms its retry on
// the fake, begins no other read while the fake stands still, and reads again once the test moves
// the fake to the retry. The relay's server holds its own clock (Deps.Clock) still, with nothing
// armed on it, so no move of that clock is what ends the retry.
func TestARelayReadThatFailsIsReadAgainAfterItsRetryOnItsClock(t *testing.T) {
	t.Parallel()
	_, database, deps := newTestServer(t, testServerOptions{})
	refused := newRefusedAcquires(t, database)
	held := clocktest.Held()
	deps.Store, deps.Clock = refused.store, held
	lifetime, stop := context.WithCancel(t.Context())
	relay := newEventStreamRelay(directServer(deps), lifetime)
	polls := newRelayClock(t, relay, database)
	testcleanup.Add(t, func() {
		stop()
		testwait.Returns(t, "the relay's generation goroutines (its listener and its run) to return once its lifetime ended", relay.Wait)
	})
	var begun atomic.Int32
	ended := make(chan struct{}, 16)
	relay.AroundReadForTest(func() func() {
		begun.Add(1)
		return func() { ended <- struct{}{} }
	})
	subscribeRelay(t, relay)

	window := polls.Now().Add(relay.WindowForTest())
	polls.AwaitNoStatement(t, "the coalescing window of the read the relay's LISTEN woke")
	polls.AwaitArmedAt(t, "the coalescing window of the read the relay's LISTEN woke", window)
	refused.refusing.Store(true)
	polls.Set(window)
	retry := window.Add(events.EventRelayRetry)
	polls.AwaitArmedAt(t, "the relay's retry of the read its pool refused", retry)
	refused.refusing.Store(false)
	if reads, done := begun.Load(), len(ended); reads != 1 || done != 0 {
		t.Fatalf("with its retry armed the relay has begun %d reads and ended %d, want the one read that failed, still waiting for its retry", reads, done)
	}
	if armed := held.Armed(); len(armed) != 0 {
		t.Fatalf("the relay's server's own clock has %v armed, want nothing: the relay's retry runs on the relay's clock", armed)
	}

	polls.MoveTo(t, "the relay's retry of the read its pool refused", retry)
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
