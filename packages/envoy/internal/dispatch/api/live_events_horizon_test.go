package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// awaitRelayStart returns once a subscription has started relay's first generation and that start
// has read the log (eventStreamRelay.startsRead: firstRelayCursor's floor mark, newest id and
// gaps). An event committed after awaitRelayStart therefore commits after that read, and so stands
// above the cursor the start answers, which is what the tests of that cursor turn on; a sleep
// guessed at the read's length let an event commit first on a machine slower than the guess. Every
// caller holds the horizon back with an event write of this database still open, so the start is
// waiting on Horizon.Await by then and cannot finish until the caller lets it; the count reads the
// same if the start has finished since.
func awaitRelayStart(t *testing.T, relay *eventStreamRelay) {
	t.Helper()
	testwait.Until(t, "the relay's first start to read the log", func() (int, bool) {
		started := relayStartsRead(relay)
		return started, started > 0
	})
}

// relayReads holds back the reads of a relay's generations and counts the ones under way, through
// the relay's own hook (eventStreamRelay.aroundRead): a test orders a reset of the event log
// against what the relay is doing, rather than against a sleep guessed at how long it takes.
type relayReads struct {
	mu sync.Mutex
	// held is open while reads are held back, and nil while they are let through.
	held     chan struct{}
	underWay int
}

// holdRelayReads installs relay's read hook, which must happen before any subscription starts a
// generation, and lets every read through until hold. The test's end lets them through again, so
// no read the server's shutdown waits for stays held.
func holdRelayReads(t *testing.T, relay *eventStreamRelay) *relayReads {
	t.Helper()
	reads := &relayReads{}
	relay.aroundRead = func() func() {
		reads.mu.Lock()
		for held := reads.held; held != nil; held = reads.held {
			reads.mu.Unlock()
			<-held
			reads.mu.Lock()
		}
		reads.underWay++
		reads.mu.Unlock()
		return func() {
			reads.mu.Lock()
			reads.underWay--
			reads.mu.Unlock()
		}
	}
	t.Cleanup(reads.release)
	return reads
}

// hold holds back every read that begins from now on, and returns once every read already under
// way has ended: from then until release, the relay reads nothing.
func (reads *relayReads) hold(t *testing.T) {
	t.Helper()
	reads.mu.Lock()
	reads.held = make(chan struct{})
	reads.mu.Unlock()
	testwait.Until(t, "the relay's reads under way to end", func() (int, bool) {
		reads.mu.Lock()
		defer reads.mu.Unlock()
		return reads.underWay, reads.underWay == 0
	})
}

// release lets the reads held back, and every read after them, through.
func (reads *relayReads) release() {
	reads.mu.Lock()
	defer reads.mu.Unlock()
	if reads.held != nil {
		close(reads.held)
		reads.held = nil
	}
}

// beatPings moves pings, the fake the rig's sockets ping on (liveSocketPingClock), one heartbeat
// on once sockets of them have armed that heartbeat, so the heartbeat a test then waits for
// (awaitHeartbeat) is one the test moved the clock to. A socket's writer arms its first heartbeat
// one heartbeat past the moment pings stood at as it opened, and each next one once it has written
// the one before (clock.Ticker), so every socket a test opens while pings stands on a heartbeat
// arms the next one with the rest. The heartbeat is production's, the server's StreamHeartbeat:
// the sockets' read deadlines run on a held fake (liveSocketClock: clocktest.Held()), so no pong a
// loaded machine holds back ends a socket, and no test shortens the heartbeat to see one. What the
// pong deadline guarded for these rows, a read loop that keeps reading while the horizon is held,
// the stays-alive row checks by a frame the read loop must answer (awaitReadLoopAnswers).
func beatPings(t *testing.T, rig *liveSocketRig, pings *clocktest.Fake, sockets int, what string) {
	t.Helper()
	next := pings.Now().Add(rig.served.deps.StreamHeartbeat)
	pings.AwaitArmedCountAt(t, what, next, sockets)
	pings.Set(next)
}

// awaitHeartbeat waits for client's next frame, which must be a heartbeat: the socket is open and
// alive, and nothing of the subscription has arrived, since one still waiting for its relay
// subscription is owed nothing yet, its events_start included.
func awaitHeartbeat(t *testing.T, client *socketClient, while string) {
	t.Helper()
	data := client.take(t, "a heartbeat "+while)
	if _, beat := decodeSocketFrame(t, data).(LiveHeartbeat); !beat {
		t.Fatalf("the socket sent %.200s %s, want nothing but its heartbeat", data, while)
	}
}

// awaitReadLoopAnswers sends client's socket a subscribe of a view kind no socket serves, which its
// read loop refuses itself, at once (INVALID_FRAME), and waits for that refusal, letting heartbeats
// through: the read loop is reading. A socket whose read loop a subscription's start held, waiting
// on the horizon, reads no pong either, and loses its page once the hold outlasts two heartbeats;
// it sends no refusal until the hold ends, and the wait for it, the binary's (testwait.Receive),
// fails by name. Any other frame fails at once: nothing else is owed while the horizon is held.
func awaitReadLoopAnswers(t *testing.T, client *socketClient, while string) {
	t.Helper()
	const probe = "read-loop-probe"
	client.sendText(t, []byte(`{"type":"subscribe","sub":"`+probe+`","view":{"kind":"forecast"}}`))
	arrived := testwait.Receive(t, "the read loop's refusal of a view no socket serves "+while, client.arrival())
	if arrived.ended {
		t.Fatalf("the socket ended (%v) waiting for its read loop's refusal %s", arrived.err, while)
	}
	frame, ok := decodeSocketFrame(t, arrived.data).(LiveError)
	if !ok || frame.Sub != probe || frame.Code != "INVALID_FRAME" {
		t.Fatalf("the socket sent %.200s %s, want the read loop's INVALID_FRAME for %s", arrived.data, while, probe)
	}
}

// relayRead is one read reported by eventStreamRelay.afterRead: the safe horizon the read read
// through and the gap it left open above that horizon.
type relayRead struct {
	safe int64
	gap  events.Gap
}

// reportRelayReads reports every read relay's generations make, once the read has published and
// its re-read is scheduled (eventStreamRelay.afterRead). A test calls it before the relay's first
// subscription starts it. A report the buffer has no room for is dropped, so the relay never
// waits on a test that stopped reading.
func reportRelayReads(relay *eventStreamRelay) <-chan relayRead {
	reads := make(chan relayRead, 1024)
	relay.afterRead = func(safe int64, gap events.Gap) {
		select {
		case reads <- relayRead{safe: safe, gap: gap}:
		default:
		}
	}
	return reads
}

// drainRelayReads drops the reads reported so far, so a wait after it reads only later ones.
func drainRelayReads[T any](reads <-chan T) {
	for len(reads) > 0 {
		<-reads
	}
}

// awaitRelayReadBelow waits for a read of relay's that left a gap of at least least open above the
// horizon it read through, with that horizon below low: events.GapUnproven takes the read a commit
// above an id still open wakes, and events.GapHeld only a read that found the write of that id
// still open as it observed again. The relay publishes a read's events before it reports the read,
// so the relay must then stand below low: a relay that published past an id still open would never
// publish that id.
func awaitRelayReadBelow(t *testing.T, relay *eventStreamRelay, reads <-chan relayRead, low int64, least events.Gap) {
	t.Helper()
	taken := 0
	var last relayRead
	testwait.Until(t, fmt.Sprintf("the relay's read of a commit above event %d, which is still open, to leave a gap of at least %d (events.Gap)", low, least), func() (string, bool) {
		for {
			select {
			case read := <-reads:
				taken++
				last = read
				if read.gap >= least && read.safe < low {
					return fmt.Sprintf("%+v", read), true
				}
			default:
				return fmt.Sprintf("%d reads taken, none with a gap of at least %d below %d, the last %+v; the relay published through event %d",
					taken, least, low, last, relayPublished(relay)), false
			}
		}
	})
	if published := relayPublished(relay); published >= low {
		t.Fatalf("the relay published through event %d while event %d was still open", published, low)
	}
}

// expectNoEventAbove fails the test when sub has been sent an event above floor that the test has
// not read, or its socket has ended; sub's events at or below floor, and the socket's heartbeats,
// are let through. A test calls it once awaitRelayReadBelow has shown the relay ran its read.
func expectNoEventAbove(t *testing.T, client *socketClient, sub string, floor int64, while string) {
	t.Helper()
	for {
		select {
		case data := <-client.frames:
			switch frame := decodeSocketFrame(t, data).(type) {
			case LiveHeartbeat:
			case LiveEventFrame:
				if id := mustEventFrameID(t, frame); frame.Sub != sub || id > floor {
					t.Fatalf("%s was sent event %d %s, want nothing above %d", sub, id, while, floor)
				}
			default:
				t.Fatalf("%s was sent %+v %s, want nothing above event %d", sub, frame, while, floor)
			}
		default:
			if !client.open() {
				t.Fatalf("the socket ended (%v) %s", client.err, while)
			}
			return
		}
	}
}

// expectEventsInOrder reads sub's events until every id in want has arrived, in want's order, and
// fails on an id at or below one already sent (a repeat, or ids out of order), on an id above the
// next wanted one before it (the wanted one skipped), and on a subscription that ends first or
// whose next event does not come before the horizon wait ends (eventFeedFrame, which waits in the
// test's own process: the drain before the run's deadline, or a hold of this database past
// horizontest.OwnHoldBound). Ids want does not name are let through: a document settling beside
// the test's own writes appends events of its own.
func expectEventsInOrder(t *testing.T, client *socketClient, sub string, want ...int64) {
	t.Helper()
	var last int64
	for next := 0; next < len(want); {
		id := mustEventFrameID(t, eventFeedEvent(t, client, sub))
		switch {
		case id <= last:
			t.Fatalf("%s was sent event %d after %d: a repeat, or ids out of order", sub, id, last)
		case id == want[next]:
			next++
		case id > want[next]:
			t.Fatalf("%s was sent event %d before event %d, which it skipped", sub, id, want[next])
		}
		last = id
	}
}

// TestAColdSubscriptionIsSentAnIdStillOpenWhenItSubscribed: a cold subscription asks for no
// backlog, but it is owed every event that commits after it began, and a lower id still open when
// it subscribed is one of them. tx A appends on issue X (id a) and stays open, tx B appends on
// issue Y (id b > a) and commits, and the subscription starts. Started at the log's newest id (b),
// the live loop drops a when A commits, for good, since a is at or below that start. Started at the
// relay's published cursor, which never passes an id still open, it is sent a and then b.
func TestAColdSubscriptionIsSentAnIdStillOpenWhenItSubscribed(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{liveSocketClock: clocktest.Held()}, nil)
	reads := reportRelayReads(rig.served.eventRelay)
	first := createPlainIssue(t, rig.handler, "TEST")
	second := createPlainIssue(t, rig.handler, "OTHER")
	// This subscription starts the relay before A opens: a relay starting while A is open waits for
	// A to end before it answers its first subscriber.
	subscribeEvents(t, rig.dial(t, withBearer("agent-token")), "starter", nil)

	drainRelayReads(reads)
	low, high, commitLow := appendOutOfOrder(t, rig.database, rig.served.deps.Events, first, second)
	client := rig.dial(t, withBearer("agent-token"))
	if start := subscribeEvents(t, client, "cold", nil); start >= low {
		t.Fatalf("a cold subscription starts after event %d, at or above the %d still open when it subscribed", start, low)
	}
	awaitRelayReadBelow(t, rig.served.eventRelay, reads, low, events.GapUnproven)
	expectNoEventAbove(t, client, "cold", low-1, "while the lower id is still open")

	commitLow()
	expectEventsInOrder(t, client, "cold", low, high)
}

// TestAnEventsSubscriptionStaysAliveWhileTheHorizonIsHeld: the first subscription on a fresh
// process starts the relay, whose first cursor waits for a horizon proven after the call, and so
// for every event write of Dispatch's database open when it reads: another process's, or a
// migration's. A subscription's events_start waits with it -- it names the point the relay hands
// over at -- but the page's socket is its own: it stays open and heartbeats while that wait lasts,
// and its read loop keeps reading, so its page's pongs keep it, as does one made meanwhile, so no
// page is dropped for a write it has nothing to do with. Once the write ends, each is sent its
// events_start, whose replay is complete for a since of the log as it stands, and the event
// committed during the hold.
func TestAnEventsSubscriptionStaysAliveWhileTheHorizonIsHeld(t *testing.T) {
	t.Parallel()
	pings := clocktest.New(time.Now())
	rig := newLiveSocketRig(t, testServerOptions{liveSocketPingClock: pings, liveSocketClock: clocktest.Held()}, nil)
	issue := createPlainIssue(t, rig.handler, "TEST")
	since := eventHead(t, rig.database)

	release := holdEventWrite(t, rig.database)
	first := rig.dial(t, withBearer("agent-token"))
	sendEventsSubscribe(t, first, "events", &since)
	beatPings(t, rig, pings, 1, "the first socket's heartbeat")
	awaitHeartbeat(t, first, "while the horizon is held")
	second := rig.dial(t, withBearer("agent-token"))
	sendEventsSubscribe(t, second, "events", &since)
	beatPings(t, rig, pings, 2, "the next heartbeat of both sockets")
	awaitHeartbeat(t, second, "while the first subscription waits on the held horizon")
	awaitReadLoopAnswers(t, first, "while the horizon is held")
	awaitReadLoopAnswers(t, second, "while the horizon is held")

	renameIssue(t, rig.handler, issue, "Renamed while the horizon is held")
	committed := eventHead(t, rig.database)
	release()

	for name, client := range map[string]*socketClient{"the first": first, "the one made while it waited": second} {
		start := eventsStart(t, client, "events")
		if start.Since != strconv.FormatInt(since, 10) || !start.ReplayComplete {
			t.Errorf("%s subscription's events_start = %+v, want a complete replay from %d", name, start, since)
			continue
		}
		expectEventsInOrder(t, client, "events", committed)
	}
}

// TestALiveSubscriptionIsSentAnEventWhileTransactionsThatWriteNoEventAreOpen: only a transaction of
// Dispatch's own database that writes its event log can hold an event id, so a transaction open in
// another database on the Postgres instance (another service's job, an operator's psql session, a
// test database's drop) and one of Dispatch's own database that writes no event hold no live reader
// back. An event committed while both stay open reaches a subscription: the wait for it is the
// horizon's (eventFeedFrame), which a holder of another database or one that writes no event cannot
// end, so where they held the horizon it would fail at the drain before the run's deadline, naming
// the newest holder it read.
func TestALiveSubscriptionIsSentAnEventWhileTransactionsThatWriteNoEventAreOpen(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{liveSocketClock: clocktest.Held()}, nil)
	issue := createPlainIssue(t, rig.handler, "TEST")
	client := rig.dial(t, withBearer("agent-token"))
	subscribeEvents(t, client, "events", nil)

	holdClusterTransactionID(t)
	holdTransactionIDWithoutAnEvent(t, rig.database)
	renameIssue(t, rig.handler, issue, "Renamed while transactions that write no event are open")
	expectEventsInOrder(t, client, "events", eventHead(t, rig.database))
}

// TestAnEventsSubscriptionOnARelayStillOnAReplacedLogWaitsForItsReset: after the log is reset
// (e2e/seed.ts deletes its rows and restarts its ids between browser scenarios) the relay keeps the
// old log's cursor until its reset check has run, on the next read a notification or a subscriber
// wakes, so a
// subscription can take its relay subscription in between, on a published cursor above the new
// log's newest id. Served from there it would drop the new log's events up to that id, and then the
// relay's reset would end it, sending the page through a resubscribe and the whole refresh a gap
// owes. So it waits for that reset and subscribes again, with its socket open and heartbeating
// meanwhile, while the next generation's first cursor waits for a horizon proven after the reset: a
// cold subscription starts then, and one resuming from an id of the new log is replayed every event
// after it. Either way the new log's events reach the page on the subscription it already has.
//
// The new log can also have climbed past the old cursor by then, as the browser suite's next
// scenario does while it seeds: the cursor then stands at or below the new log's newest id, on an
// id whose row carries another created_at than the relay read. Started there, the subscription
// would be sent its events_start and then be ended by the relay's reset, which the page answers by
// subscribing again on the same socket. It waits for that reset too.
func TestAnEventsSubscriptionOnARelayStillOnAReplacedLogWaitsForItsReset(t *testing.T) {
	t.Parallel()
	for _, subscription := range []struct {
		name      string
		since     *int64
		climbPast bool
	}{
		{name: "cold", since: nil},
		{name: "resuming from the new log's start", since: new(int64(0))},
		{name: "cold, the new log past the old cursor", since: nil, climbPast: true},
	} {
		t.Run(subscription.name, func(t *testing.T) {
			t.Parallel()
			replacedLogConnection(t, subscription.since, subscription.climbPast)
		})
	}
}

func replacedLogConnection(t *testing.T, since *int64, climbPast bool) {
	t.Helper()
	pings := clocktest.New(time.Now())
	rig := newLiveSocketRig(t, testServerOptions{liveSocketPingClock: pings, liveSocketClock: clocktest.Held()}, nil)
	reads := holdRelayReads(t, rig.served.eventRelay)
	issue := createPlainIssue(t, rig.handler, "TEST")

	// The first subscription starts the relay; once it has been sent an event, the relay's cursor
	// stands on the old log's newest id and its start-up read is behind it.
	first := rig.dial(t, withBearer("agent-token"))
	subscribeEvents(t, first, "events", nil)
	renameIssue(t, rig.handler, issue, "Renamed before the reset")
	old := eventHead(t, rig.database)
	expectEventsInOrder(t, first, "events", old)
	// The relay's reset check is the first thing each of its reads does, a read of the log that
	// waits on nothing, so any read landing after the truncate below resets the relay at once: one
	// for a notification it has not answered yet (its LISTEN's, or the rename's when that came
	// during a read), or the one the refill's own commit wakes. Either would reset it before the
	// subscription this test is about finds it on the replaced log, and the test would prove
	// nothing. So every read is held back from here, once those under way have ended, until that
	// subscription has taken its relay subscription and been sent its heartbeat, the relay still
	// on the replaced log.
	reads.hold(t)

	// The reset, and the new log's first event, whose notification wakes a read that reads.hold
	// keeps back. A write open across the truncate would block it, so the write that holds the
	// horizon opens in the new log.
	if _, err := rig.database.Pool.Exec(t.Context(), `truncate events restart identity cascade`); err != nil {
		t.Fatalf("reset the event log: %v", err)
	}
	renameIssue(t, rig.handler, issue, "Renamed after the reset")
	afterReset := eventHead(t, rig.database)
	for i := 0; climbPast && afterReset <= old; i++ {
		renameIssue(t, rig.handler, issue, fmt.Sprintf("Renamed past the old cursor %d", i))
		afterReset = eventHead(t, rig.database)
	}
	if !climbPast && afterReset >= old {
		t.Fatalf("the new log's head %d is not below the old log's %d: the relay's cursor would not stand above it, so this test proves nothing", afterReset, old)
	}
	// Once the reads go on and the relay resets, the next generation's first cursor waits on this
	// held horizon, the subscription's socket heartbeating meanwhile. No verdict below turns on how
	// long the hold lasts: a start the hold no longer stops answers the same cursor.
	release := holdEventWrite(t, rig.database)
	second := rig.dial(t, withBearer("agent-token"))
	sendEventsSubscribe(t, second, "events", since)
	testwait.Until(t, "the subscription to take its relay subscription on the generation still on the replaced log", func() (int, bool) {
		subscribers := relaySubscribers(rig.served.eventRelay)
		return subscribers, subscribers == 2
	})
	beatPings(t, rig, pings, 2, "the heartbeat of the first socket and of the subscription's")
	awaitHeartbeat(t, second, "while the relay still stood on the replaced log")
	reads.release()
	release()
	if start := eventsStartID(t, second, "events"); start > afterReset {
		t.Fatalf("the subscription starts after event %d, above the new log's newest id %d: it was served from the replaced log's cursor", start, afterReset)
	}
	if since != nil {
		expectEventsInOrder(t, second, "events", afterReset)
	}
	renameIssue(t, rig.handler, issue, "Renamed once the relay has reset")
	expectEventsInOrder(t, second, "events", eventHead(t, rig.database))
}

// TestAColdSubscriptionThatStartsTheRelayIsSentAnEventCommittedWhileItStarts: the first
// subscription of a process starts the relay, whose first cursor is that subscription's start
// point. Here a horizon is already proven (by a since read of the references graph), so the start
// reads the log's gaps only above it, and an event write open since before the subscribe makes the
// start wait for it. The first cursor is the log's newest id as the start read it, so an event
// that commits during that wait stands above it and reaches the subscription; a cursor taken
// under the horizon proven after the wait would cover it instead.
func TestAColdSubscriptionThatStartsTheRelayIsSentAnEventCommittedWhileItStarts(t *testing.T) {
	t.Parallel()
	// The server's clock is a fake the test never moves, so the since read below waits out a
	// held-back horizon rather than answering short at referencesSinceWait (wholeSinceRead).
	rig := newLiveSocketRig(t, testServerOptions{liveSocketClock: clocktest.Held(), clock: clocktest.Held()}, nil)
	issue := createPlainIssue(t, rig.handler, "TEST")
	// A since read answers a mention only once the horizon is proven past its event, so the
	// mention's answer is the proof this test starts from.
	other := createPlainIssue(t, rig.handler, "OTHER")
	if response := sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+other+"/messages", map[string]any{
		"body": "See dispatch://" + issue, "actor": sessionActor(),
	}); response.Code != http.StatusCreated {
		t.Fatalf("create the mentioning message: status=%d body=%s", response.Code, response.Body.String())
	}
	wholeSinceRead(t, "since 0 ?to= dispatch://"+issue+" for mentions, wanting the message's mention", rig.handler,
		func(bounded http.Handler) model.GraphReferences {
			return graphEdges(t, bounded, url.Values{"to": {"dispatch://" + issue}, "since": {"0"}, "kind": {"mentions"}})
		},
		func(read model.GraphReferences) bool { return len(read.Edges) == 1 })

	release := holdEventWrite(t, rig.database)
	// An event committed before the subscribe but above the open write's id, which the hold keeps
	// from being proven: a first cursor awaited after it must wait for the hold to end.
	renameIssue(t, rig.handler, issue, "Renamed before the subscribe")

	client := rig.dial(t, withBearer("agent-token"))
	sendEventsSubscribe(t, client, "events", nil)
	awaitRelayStart(t, rig.served.eventRelay)
	renameIssue(t, rig.handler, issue, "Renamed while the relay starts")
	committed := eventHead(t, rig.database)
	release()

	eventsStartID(t, client, "events")
	expectEventsInOrder(t, client, "events", committed)
}

// TestTheFirstColdSubscriptionOfAFreshProcessIsSentAnEventCommittedWhileTheRelayStarts: the same
// start as the test above, on a process where no reader has proven a horizon yet, which is every
// process at boot. The delivery hub proves none at boot: it runs nothing until its first subscriber
// (newDeliveryHub). A page's first subscription carries no since and runs no refresh of its own, so
// an event that commits after the page's own reads and while the relay's first start waits on an
// event write of this database open since before it must still reach it, or the page never shows
// it.
func TestTheFirstColdSubscriptionOfAFreshProcessIsSentAnEventCommittedWhileTheRelayStarts(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{liveSocketClock: clocktest.Held()}, nil)
	issue := createPlainIssue(t, rig.handler, "TEST")

	release := holdEventWrite(t, rig.database)
	client := rig.dial(t, withBearer("agent-token"))
	sendEventsSubscribe(t, client, "events", nil)
	awaitRelayStart(t, rig.served.eventRelay)
	renameIssue(t, rig.handler, issue, "Renamed while the relay starts")
	committed := eventHead(t, rig.database)
	release()

	eventsStartID(t, client, "events")
	expectEventsInOrder(t, client, "events", committed)
}

// TestTheFirstColdSubscriptionIsSentAnEventCommittedWhileAWriteFromBeforeBootHoldsTheStart: the
// same start, held this time by an event write of Dispatch's own database that took its
// transaction id before the boot mark (a restart under load). No mark counts while it is open, so
// the start reads the log's gaps above the horizon proven or persisted, and waits for that write:
// an event that committed after the subscription began and before the write ended stands above
// the newest id the start read, and must still reach the subscription.
func TestTheFirstColdSubscriptionIsSentAnEventCommittedWhileAWriteFromBeforeBootHoldsTheStart(t *testing.T) {
	t.Parallel()
	var release func()
	// persistence runs on the test's database before register takes the boot mark.
	rig := newLiveSocketRig(t, testServerOptions{liveSocketClock: clocktest.Held(), persistence: func(database *store.Store) docs.VersionedStore {
		release = holdEventWrite(t, database)
		return nil
	}}, nil)
	issue := createPlainIssue(t, rig.handler, "TEST")

	client := rig.dial(t, withBearer("agent-token"))
	sendEventsSubscribe(t, client, "events", nil)
	awaitRelayStart(t, rig.served.eventRelay)
	renameIssue(t, rig.handler, issue, "Renamed while the relay starts")
	committed := eventHead(t, rig.database)
	release()

	eventsStartID(t, client, "events")
	expectEventsInOrder(t, client, "events", committed)
}

// countEventsRead starts a count of the rows of events read, by a sequential scan of the table or
// through its primary key: the cost of a read of the event log, whichever plan Postgres chose for
// it. It answers the function that reads how many were read since the count began. Its connect and
// statements run on testwait.Context(t), so one that stops answering fails the test by name at the
// drain before the binary's deadline rather than holding it to the package's timeout.
//
// A backend keeps its statistics until it has been idle for up to ten seconds or exits, so each
// reading ends every other connection to this database, and waits through testwait.Until for each
// one to exit pg_stat_activity: each flushes its statistics as it exits. The count runs on a
// connection of its own, so no connection of the server's pool, which may have done the read the
// count is for, is the one it spares. A pool hands out a connection used in the last second without
// a ping (pgxpool's default ShouldPing), and so would hand the server a connection whose backend
// the count ended; the server runs on a countedStore, whose pools ping every connection they hand
// out and dial again for each one the count ended.
//
// It ends no transaction. An issue create leaves one running past its answer: the refresh of its
// project's search term statistics (ensureSearchTermStats), whose end shows in its project's row
// of search_term_totals, written in the refresh's own transaction. So the count first waits until
// project's refresh has committed, and then spares only the transactions that hold a transaction
// id as it begins (the test's own open writer), each while it holds that same id. A backend in a
// transaction begun since, which may have done the read the count is for, is waited for until that
// transaction ends, and then ended too.
func countEventsRead(t *testing.T, database *store.Store, project string) func() int64 {
	t.Helper()
	ctx := testwait.Context(t)
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("open the connection that counts the reads of events: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	testwait.Until(t, fmt.Sprintf("the %s project's search term statistics to be refreshed (its search_term_totals row)", project), func() (bool, bool) {
		var refreshed bool
		if err := conn.QueryRow(ctx, `select exists (select 1 from search_term_totals where project_key = $1)`, project).Scan(&refreshed); err != nil {
			t.Fatalf("read search_term_totals: %v", err)
		}
		return refreshed, refreshed
	})
	spared := heldTransactionIDs(t, ctx, conn)
	before := eventsTuplesRead(t, ctx, conn, spared)
	return func() int64 { return eventsTuplesRead(t, ctx, conn, spared) - before }
}

// countedStore is a store on a database of the test's own, every pool of which pings each
// connection before it hands it out (pgxpool.Config.ShouldPing; the separate pools copy the shared
// pool's configuration, and so does a second process's, storetest.SecondProcess). A count of the
// reads of events (countEventsRead) ends every other backend of the database, so the server reads
// through this store: a connection the count ended is found dead at its next acquire and dialled
// again, never handed to the code under test.
func countedStore(t *testing.T) *store.Store {
	t.Helper()
	return storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
		config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return true }
	})
}

// heldTransactionIDs is each client backend of conn's database, other than conn's own, that holds
// a transaction id, as the pair of its pid and that id (pg_stat_activity.backend_xid).
func heldTransactionIDs(t *testing.T, ctx context.Context, conn *pgx.Conn) map[string]bool {
	t.Helper()
	rows, err := conn.Query(ctx, `
		select pid::text || ':' || backend_xid::text from pg_stat_activity
		where datname = current_database() and backend_type = 'client backend' and backend_xid is not null
			and pid <> pg_backend_pid()
	`)
	if err != nil {
		t.Fatalf("read the transactions that hold a transaction id: %v", err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("collect the transactions that hold a transaction id: %v", err)
	}
	holders := map[string]bool{}
	for _, holder := range held {
		holders[holder] = true
	}
	return holders
}

// eventsTuplesRead is how many rows of events every statement of conn's database has read, once
// every backend but conn's own and the transactions spared (countEventsRead) has exited and
// flushed its statistics.
func eventsTuplesRead(t *testing.T, ctx context.Context, conn *pgx.Conn, spared map[string]bool) int64 {
	t.Helper()
	testwait.Until(t, "every backend of the database but the spared transactions to end and flush its statistics (the transactions that hold a transaction id)", func() ([]string, bool) {
		if others := unspared(heldTransactionIDs(t, ctx, conn), spared); len(others) > 0 {
			return others, false
		}
		rows, err := conn.Query(ctx, `
			select pid from (
				select pid, pg_terminate_backend(pid) as terminated from pg_stat_activity
				where datname = current_database() and backend_type = 'client backend' and pid <> pg_backend_pid()
					and backend_xid is null
			) ended where terminated
		`)
		if err != nil {
			t.Fatalf("end the other connections so they flush their statistics: %v", err)
		}
		terminated, err := pgx.CollectRows(rows, pgx.RowTo[int32])
		if err != nil {
			t.Fatalf("collect the terminated backends: %v", err)
		}
		if len(terminated) > 0 {
			testwait.Until(t, "the terminated database backends to exit and flush their statistics", func() ([]int32, bool) {
				still, err := conn.Query(ctx, `
					select pid from pg_stat_activity
					where datname = current_database() and pid = any($1)
					order by pid
				`, terminated)
				if err != nil {
					t.Fatalf("read the terminated backends from pg_stat_activity: %v", err)
				}
				remaining, err := pgx.CollectRows(still, pgx.RowTo[int32])
				if err != nil {
					t.Fatalf("collect the terminated backends from pg_stat_activity: %v", err)
				}
				return remaining, len(remaining) == 0
			})
		}
		// A transaction that took an id while the others were ended was not ended with them, and may
		// hold a read; the next try waits for it.
		others := unspared(heldTransactionIDs(t, ctx, conn), spared)
		return others, len(others) == 0
	})
	var read int64
	if err := conn.QueryRow(ctx, `
		select coalesce((select seq_tup_read from pg_stat_user_tables where relname = 'events'), 0)
			+ coalesce((select idx_tup_read from pg_stat_user_indexes where indexrelname = 'events_pkey'), 0)
	`).Scan(&read); err != nil {
		t.Fatalf("read the events table's statistics: %v", err)
	}
	return read
}

// unspared is each of holders that spared does not hold, sorted.
func unspared(holders, spared map[string]bool) []string {
	var others []string
	for holder := range holders {
		if !spared[holder] {
			others = append(others, holder)
		}
	}
	slices.Sort(others)
	return others
}

// TestTheRelaysFirstStartDoesNotReadTheWholeEventLog: the relay's first start runs on every process
// at boot (nothing proves a horizon before the first subscription) and holds that subscription's
// events_start, and every live event, until it ends. Its cost must not grow with the log: on
// production's millions of events a read of every id from 0 keeps the first subscription and every
// resuming one's events waiting for seconds after each restart (5,000,000 ids: 3.8 s on a 2-vCPU
// pod, against 0.015 s before this change). The start may read the newest events and the ones still
// open, not the log's whole history: here it may read at most a tenth of a log of 200,000
// committed, published events, measured by the rows of events Postgres counts as read, by a
// sequential scan or through the primary key, while the first cold subscription starts.
func TestTheRelaysFirstStartDoesNotReadTheWholeEventLog(t *testing.T) {
	t.Parallel()
	const logSize = 200_000
	rig := newLiveSocketRig(t, testServerOptions{store: countedStore(t), liveSocketClock: clocktest.Held()}, nil)
	issue := createPlainIssue(t, rig.handler, "TEST")
	if _, err := rig.database.Pool.Exec(t.Context(), `
		insert into events (seq, type, actor, payload, notify, published_at)
		select 0, 'test.filler', '{"kind":"system","id":"test"}', '{}', false, now()
		from generate_series(1, $1)
	`, logSize); err != nil {
		t.Fatalf("fill the event log: %v", err)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `analyze events`); err != nil {
		t.Fatalf("analyze events: %v", err)
	}
	// The server's one read at boot is its boot mark's, which closes bootMark once it has run; the
	// relay reads nothing before its first subscription starts it.
	testwait.Receive(t, "the server's boot mark", rig.served.bootMark)
	readSince := countEventsRead(t, rig.database, "TEST")
	// subscribeEvents returns with the start's events_start, which the start sends once its reads
	// of the log have returned; the event committed after it reaches the subscription through the
	// relay's first read from the start's cursor, next in order; and the count's read ends every
	// other connection, once each transaction begun since the count began has ended, so that each
	// flushes the statistics its reads left (countEventsRead).
	client := rig.dial(t, withBearer("agent-token"))
	subscribeEvents(t, client, "events", nil)
	renameIssue(t, rig.handler, issue, "Renamed after the start")
	if id, live := nextEventID(t, client, "events"), eventHead(t, rig.database); id != live {
		t.Fatalf("the first cold subscription's first event after its start is %d, want %d, the one committed after it started", id, live)
	}
	if read := readSince(); read > logSize/10 {
		t.Fatalf("the relay's first start and its first read after it read %d rows of events on a log of %d events, want at most %d: its cost grows with the whole log", read, logSize, logSize/10)
	}
}

// TestTheRelaysFirstStartDoesNotReadTheWholeEventLogWhileAWriterFromBeforeBootIsOpen: the same
// bound when a write transaction in Dispatch's database took its transaction id before the
// server's boot mark, has inserted no event yet, and is still open when the first subscription
// starts. That is a restart under load: write transactions hold their ids for seconds, and pages
// resubscribe within a second of the new process coming up. Such a write holds no event id, so
// the boot mark counts beside it (Horizon.WriterFloor) and no horizon waits for it: the start
// neither reads every id from 0 nor waits for the write to end. On 5,000,000 ids with writers
// holding their ids for 3 s, a read from 0 made the first subscription wait 6.0 s after a
// restart, against 3.1 s when the boot mark held.
func TestTheRelaysFirstStartDoesNotReadTheWholeEventLogWhileAWriterFromBeforeBootIsOpen(t *testing.T) {
	t.Parallel()
	const logSize = 200_000
	// persistence runs on the test's database before register takes the boot mark: the writer's
	// transaction id is older than the mark, as a write open across a restart's boot is. It stays
	// open until the test ends.
	rig := newLiveSocketRig(t, testServerOptions{store: countedStore(t), liveSocketClock: clocktest.Held(), persistence: func(database *store.Store) docs.VersionedStore {
		holdTransactionIDWithoutAnEvent(t, database)
		return nil
	}}, nil)
	testwait.Receive(t, "the server's boot mark", rig.served.bootMark)
	issue := createPlainIssue(t, rig.handler, "TEST")
	if _, err := rig.database.Pool.Exec(t.Context(), `
		insert into events (seq, type, actor, payload, notify, published_at)
		select 0, 'test.filler', '{"kind":"system","id":"test"}', '{}', false, now()
		from generate_series(1, $1)
	`, logSize); err != nil {
		t.Fatalf("fill the event log: %v", err)
	}
	if _, err := rig.database.Pool.Exec(t.Context(), `analyze events`); err != nil {
		t.Fatalf("analyze events: %v", err)
	}
	readSince := countEventsRead(t, rig.database, "TEST")
	client := rig.dial(t, withBearer("agent-token"))
	subscribeEvents(t, client, "events", nil)
	// The start's reads of the log have returned once its events_start has come, and the relay's
	// first read from the start's cursor once the event committed after it has reached the
	// subscription, next in order.
	renameIssue(t, rig.handler, issue, "Renamed after the start")
	if id, live := nextEventID(t, client, "events"), eventHead(t, rig.database); id != live {
		t.Fatalf("the first cold subscription's first event after its start is %d, want %d, the one committed after it started", id, live)
	}
	if read := readSince(); read > logSize/10 {
		t.Fatalf("the relay's first start and its first read after it read %d rows of events on a log of %d events while a writer from before the boot mark was open, want at most %d: it read the whole log", read, logSize, logSize/10)
	}
}

// TestTheFirstColdSubscriptionIsSentAnEventThatDrewItsIdBeforeIt: an event can draw its id before
// the first subscription and commit after it, below an id that had already committed. The relay's
// first start must not start above it: it reads the log's gaps when it starts, and once every id is
// final starts below the lowest one that has filled, so that event reaches the subscription, first.
func TestTheFirstColdSubscriptionIsSentAnEventThatDrewItsIdBeforeIt(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{liveSocketClock: clocktest.Held()}, nil)
	issue := createPlainIssue(t, rig.handler, "TEST")
	other := createPlainIssue(t, rig.handler, "OTHER")

	low, _, commitLow := appendOutOfOrder(t, rig.database, rig.served.deps.Events, issue, other)
	client := rig.dial(t, withBearer("agent-token"))
	sendEventsSubscribe(t, client, "events", nil)
	// The start's gap read finds low missing and then waits on it: low's own transaction is an
	// event write of this database still open, so no horizon is proven while it is open.
	awaitRelayStart(t, rig.served.eventRelay)
	commitLow()

	eventsStartID(t, client, "events")
	if id := mustEventFrameID(t, eventFeedEvent(t, client, "events")); id != low {
		t.Fatalf("the first cold subscription was sent event %d first, want %d, which committed after it subscribed", id, low)
	}
}

// TestTheFirstColdSubscriptionSkipsAnIdThatRolledBack: the relay's first start reads the gaps among
// the log's ids, since an event that commits after the first subscription can stand in one, and
// starts below the lowest gap that has filled once every id is final. An id whose transaction
// rolled back leaves a gap that never fills, and must move the cursor nowhere: taken for a late
// event, it would send the subscription every event above it, the backlog a cold subscription asked
// not to get.
//
// The gap must be one the start reads, so an event write of this database is open from before the
// start's own mark, which is what has the start read every id above the boot mark's floor rather
// than only above the log's newest id (firstRelayFloor). With no event write open, no event id can
// still be open, the floor stands at the newest id and the start reads no gap at all. The open
// write's own id stands above the log's newest id, and it rolls back.
func TestTheFirstColdSubscriptionSkipsAnIdThatRolledBack(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{liveSocketClock: clocktest.Held()}, nil)
	issue := createPlainIssue(t, rig.handler, "TEST")
	// An id drawn and never written, as a rolled-back write leaves one, then an event above it.
	if _, err := rig.database.Pool.Exec(t.Context(), `select nextval('events_id_seq')`); err != nil {
		t.Fatalf("draw an event id: %v", err)
	}
	renameIssue(t, rig.handler, issue, "Renamed above the gap")
	backlog := eventHead(t, rig.database)
	release := holdEventWrite(t, rig.database)

	client := rig.dial(t, withBearer("agent-token"))
	sendEventsSubscribe(t, client, "events", nil)
	awaitRelayStart(t, rig.served.eventRelay)
	release()
	if start := eventsStartID(t, client, "events"); start != backlog {
		t.Fatalf("the first cold subscription starts after event %d, want the log's newest id %d: the gap that rolled back moved its cursor", start, backlog)
	}

	renameIssue(t, rig.handler, issue, "Renamed after the subscribe")
	live := eventHead(t, rig.database)
	for id := int64(0); id != live; {
		id = nextEventID(t, client, "events")
		if id <= backlog {
			t.Fatalf("the cold subscription was sent event %d, backlog at or below the head %d it started at, above an id that rolled back", id, backlog)
		}
	}
}

// TestShutdownEndsAnEventsSubscriptionWaitingOnTheHorizon: a live socket ends when the server's
// lifetime does (1012, as a restart does), and the shutdown waits for the hub and the relay. A
// socket whose events subscription is still waiting for the first horizon, held back by an event
// write of this database, ends then too, instead of holding the shutdown until that write ends.
func TestShutdownEndsAnEventsSubscriptionWaitingOnTheHorizon(t *testing.T) {
	t.Parallel()
	pings := clocktest.New(time.Now())
	rig := newLiveSocketRig(t, testServerOptions{liveSocketPingClock: pings, liveSocketClock: clocktest.Held()}, nil)
	createPlainIssue(t, rig.handler, "TEST")
	since := eventHead(t, rig.database)

	holdEventWrite(t, rig.database)
	client := rig.dial(t, withBearer("agent-token"))
	sendEventsSubscribe(t, client, "events", &since)
	beatPings(t, rig, pings, 1, "the socket's heartbeat")
	awaitHeartbeat(t, client, "while the horizon is held")

	rig.stop()
	if code, _ := client.closeCode(t); code != 1012 {
		t.Fatalf("the socket of a subscription waiting on the horizon closed with %d, want 1012", code)
	}
}

// holdEventInsert opens a transaction that takes its transaction id and inserts one event, as
// events.Broker.Append does, and holds it open: an event insert in flight, holding the lowest id
// not yet final. release commits it; it is rolled back when the test ends otherwise. It answers
// the event's id.
func holdEventInsert(t *testing.T, database *store.Store) (id int64, release func()) {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the event insert: %v", err)
	}
	if _, err := tx.Exec(t.Context(), `select pg_current_xact_id()`); err != nil {
		_ = tx.Rollback(context.Background())
		t.Fatalf("take the event insert's transaction id: %v", err)
	}
	if err := tx.QueryRow(t.Context(), `
		insert into events (seq, type, actor, payload, notify)
		values (0, 'test.open', '{"kind":"system","id":"test"}', '{}', false)
		returning id
	`).Scan(&id); err != nil {
		_ = tx.Rollback(context.Background())
		t.Fatalf("insert the open event: %v", err)
	}
	var once sync.Once
	release = func() {
		once.Do(func() {
			if err := tx.Commit(context.Background()); err != nil {
				t.Errorf("commit the open event: %v", err)
			}
		})
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return id, release
}

// TestTheRelaysFirstStartReadsAboveThePersistedHorizonWhileAnEventInsertFromBeforeBootIsOpen: a
// deploy under load restarts the process while an event insert is open, so no mark the new process
// takes counts until that insert ends, and the first start cannot bound its read of the log by
// one. Every event at or below the horizon the process before it proved is final, whichever process
// proved it, so the start reads only above the horizon that process persisted (event_horizon),
// not the whole log, and is still sent the open event and what committed while it waited, in id
// order. Here the log holds 200,000 events and the start may read at most a tenth of them.
func TestTheRelaysFirstStartReadsAboveThePersistedHorizonWhileAnEventInsertFromBeforeBootIsOpen(t *testing.T) {
	t.Parallel()
	const logSize = 200_000
	first, database, _ := newTestServer(t, testServerOptions{store: countedStore(t)})
	issue := createPlainIssue(t, first, "TEST")
	if _, err := database.Pool.Exec(t.Context(), `
		insert into events (seq, type, actor, payload, notify, published_at)
		select 0, 'test.filler', '{"kind":"system","id":"test"}', '{}', false, now()
		from generate_series(1, $1)
	`, logSize); err != nil {
		t.Fatalf("fill the event log: %v", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `analyze events`); err != nil {
		t.Fatalf("analyze events: %v", err)
	}
	// The process before proves and persists a horizon past the fill, as its relay or hub does. An
	// event write of this database holds the proof back, so no clock bounds the wait for it
	// (horizontest.AwaitPersisted).
	before := events.NewHorizon(database.Pool)
	before.PersistProven()
	horizontest.AwaitPersisted(t, before, eventHead(t, database), database)

	// An event insert that opened before the next process boots, and outlives its first start.
	open, release := holdEventInsert(t, database)
	readSince := countEventsRead(t, database, "TEST")
	handler, relay := secondProcess(t, database)
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client := openLiveSocketAt(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live", withBearer("agent-token")).servedBy(database).read()
	sendEventsSubscribe(t, client, "events", nil)
	awaitRelayStart(t, relay)
	renameIssue(t, first, issue, "Renamed while the insert is open")
	committed := eventHead(t, database)
	release()

	eventsStartID(t, client, "events")
	expectEventsInOrder(t, client, "events", open, committed)
	_ = client.conn.Close()
	server.Close()
	waitReturned(t, "every goroutine of the second process's relay to return after the socket closed", &relay.running)
	if read := readSince(); read > logSize/10 {
		t.Fatalf("the relay's first start read %d rows of events on a log of %d events while an event insert from before boot was open, want at most %d: it read the whole log, not above the persisted horizon", read, logSize, logSize/10)
	}
}
