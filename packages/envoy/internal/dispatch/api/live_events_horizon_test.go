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
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func awaitRelayStart(t *testing.T, relay *eventStreamRelay) {
	t.Helper()
	testwait.Until(t, "the relay's first start to read the log", func() (int, bool) {
		started := relayStartsRead(relay)
		return started, started > 0
	})
}

type relayReads struct {
	mu       sync.Mutex
	held     chan struct{}
	underWay int
}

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
	testcleanup.Add(t, reads.release)
	return reads
}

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

func (reads *relayReads) release() {
	reads.mu.Lock()
	defer reads.mu.Unlock()
	if reads.held != nil {
		close(reads.held)
		reads.held = nil
	}
}

func beatPings(t *testing.T, pings *clocktest.Fake, sockets int, what string) {
	t.Helper()
	next := pings.Now().Add(defaultStreamHeartbeat)
	pings.AwaitArmedCountAt(t, what, next, sockets)
	pings.Set(next)
}

func awaitHeartbeat(t *testing.T, client *socketClient, while string) {
	t.Helper()
	data := client.take(t, "a heartbeat "+while)
	if _, beat := decodeSocketFrame(t, data).(LiveHeartbeat); !beat {
		t.Fatalf("the socket sent %.200s %s, want nothing but its heartbeat", data, while)
	}
}

type relayRead struct {
	safe int64
	gap  events.Gap
}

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

func drainRelayReads[T any](reads <-chan T) {
	for len(reads) > 0 {
		<-reads
	}
}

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

func TestAColdSubscriptionIsSentAnIdStillOpenWhenItSubscribed(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{liveSocketClock: clocktest.Held()}, nil)
	reads := reportRelayReads(rig.served.eventRelay)
	first := createPlainIssue(t, rig.handler, "TEST")
	second := createPlainIssue(t, rig.handler, "OTHER")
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

func TestAnEventsSubscriptionStaysAliveWhileTheHorizonIsHeld(t *testing.T) {
	t.Parallel()
	pings := clocktest.New(time.Now())
	rig := newLiveSocketRig(t, testServerOptions{liveSocketPingClock: pings, liveSocketClock: clocktest.Held()}, nil)
	issue := createPlainIssue(t, rig.handler, "TEST")
	since := eventHead(t, rig.database)

	release := holdEventWrite(t, rig.database)
	first := rig.dial(t, withBearer("agent-token"))
	sendEventsSubscribe(t, first, "events", &since)
	beatPings(t, pings, 1, "the first socket's heartbeat")
	awaitHeartbeat(t, first, "while the horizon is held")
	second := rig.dial(t, withBearer("agent-token"))
	sendEventsSubscribe(t, second, "events", &since)
	beatPings(t, pings, 2, "the next heartbeat of both sockets")
	awaitHeartbeat(t, second, "while the first subscription waits on the held horizon")
	sendMarker(t, first)
	sendMarker(t, second)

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

	first := rig.dial(t, withBearer("agent-token"))
	subscribeEvents(t, first, "events", nil)
	renameIssue(t, rig.handler, issue, "Renamed before the reset")
	old := eventHead(t, rig.database)
	expectEventsInOrder(t, first, "events", old)
	reads.hold(t)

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
	release := holdEventWrite(t, rig.database)
	second := rig.dial(t, withBearer("agent-token"))
	sendEventsSubscribe(t, second, "events", since)
	testwait.Until(t, "the subscription to take its relay subscription on the generation still on the replaced log", func() (int, bool) {
		subscribers := relaySubscribers(rig.served.eventRelay)
		return subscribers, subscribers == 2
	})
	beatPings(t, pings, 2, "the heartbeat of the first socket and of the subscription's")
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

func TestAColdSubscriptionThatStartsTheRelayIsSentAnEventCommittedWhileItStarts(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{liveSocketClock: clocktest.Held(), clock: clocktest.Held()}, nil)
	issue := createPlainIssue(t, rig.handler, "TEST")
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

func TestTheFirstColdSubscriptionIsSentAnEventCommittedWhileAWriteFromBeforeBootHoldsTheStart(t *testing.T) {
	t.Parallel()
	var release func()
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

func countEventsRead(t *testing.T, database *store.Store, project string) func() int64 {
	t.Helper()
	ctx := testwait.Context(t)
	conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("open the connection that counts the reads of events: %v", err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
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

func countedStore(t *testing.T) *store.Store {
	t.Helper()
	return storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) {
		config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return true }
	})
}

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
	if err := testdb.ExecSetupMaintenance(t.Context(), rig.database.Pool, `analyze events`); err != nil {
		t.Fatalf("analyze events: %v", err)
	}
	testwait.Receive(t, "the server's boot mark", rig.served.bootMark)
	readSince := countEventsRead(t, rig.database, "TEST")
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

func TestTheRelaysFirstStartDoesNotReadTheWholeEventLogWhileAWriterFromBeforeBootIsOpen(t *testing.T) {
	t.Parallel()
	const logSize = 200_000
	rig := newLiveSocketRig(t, testServerOptions{store: countedStore(t), liveSocketClock: clocktest.Held(), persistence: func(database *store.Store) docs.VersionedStore {
		holdTransactionIDWithoutAnEvent(t, database)
		return nil
	}}, nil)
	testwait.Receive(t, "the server's boot mark", rig.served.bootMark)
	issue := createPlainIssue(t, rig.handler, "TEST")
	// The fill writes 200,000 events in one statement, a fixture no production statement writes,
	// so it runs with the statement_timeout off in a transaction of its own.
	if err := storetest.WithoutStatementTimeout(t.Context(), rig.database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `
		insert into events (seq, type, actor, payload, notify, published_at)
		select 0, 'test.filler', '{"kind":"system","id":"test"}', '{}', false, now()
		from generate_series(1, $1)
	`, logSize)
		return err
	}); err != nil {
		t.Fatalf("fill the event log: %v", err)
	}
	if err := testdb.ExecSetupMaintenance(t.Context(), rig.database.Pool, `analyze events`); err != nil {
		t.Fatalf("analyze events: %v", err)
	}
	readSince := countEventsRead(t, rig.database, "TEST")
	client := rig.dial(t, withBearer("agent-token"))
	subscribeEvents(t, client, "events", nil)
	renameIssue(t, rig.handler, issue, "Renamed after the start")
	if id, live := nextEventID(t, client, "events"), eventHead(t, rig.database); id != live {
		t.Fatalf("the first cold subscription's first event after its start is %d, want %d, the one committed after it started", id, live)
	}
	if read := readSince(); read > logSize/10 {
		t.Fatalf("the relay's first start and its first read after it read %d rows of events on a log of %d events while a writer from before the boot mark was open, want at most %d: it read the whole log", read, logSize, logSize/10)
	}
}

func TestTheFirstColdSubscriptionIsSentAnEventThatDrewItsIdBeforeIt(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{liveSocketClock: clocktest.Held()}, nil)
	issue := createPlainIssue(t, rig.handler, "TEST")
	other := createPlainIssue(t, rig.handler, "OTHER")

	low, _, commitLow := appendOutOfOrder(t, rig.database, rig.served.deps.Events, issue, other)
	client := rig.dial(t, withBearer("agent-token"))
	sendEventsSubscribe(t, client, "events", nil)
	awaitRelayStart(t, rig.served.eventRelay)
	commitLow()

	eventsStartID(t, client, "events")
	if id := mustEventFrameID(t, eventFeedEvent(t, client, "events")); id != low {
		t.Fatalf("the first cold subscription was sent event %d first, want %d, which committed after it subscribed", id, low)
	}
}

func TestTheFirstColdSubscriptionSkipsAnIdThatRolledBack(t *testing.T) {
	t.Parallel()
	rig := newLiveSocketRig(t, testServerOptions{liveSocketClock: clocktest.Held()}, nil)
	issue := createPlainIssue(t, rig.handler, "TEST")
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

func TestShutdownEndsAnEventsSubscriptionWaitingOnTheHorizon(t *testing.T) {
	t.Parallel()
	pings := clocktest.New(time.Now())
	rig := newLiveSocketRig(t, testServerOptions{liveSocketPingClock: pings, liveSocketClock: clocktest.Held()}, nil)
	createPlainIssue(t, rig.handler, "TEST")
	since := eventHead(t, rig.database)

	holdEventWrite(t, rig.database)
	client := rig.dial(t, withBearer("agent-token"))
	sendEventsSubscribe(t, client, "events", &since)
	beatPings(t, pings, 1, "the socket's heartbeat")
	awaitHeartbeat(t, client, "while the horizon is held")

	rig.stop()
	if code, _ := client.closeCode(t); code != 1012 {
		t.Fatalf("the socket of a subscription waiting on the horizon closed with %d, want 1012", code)
	}
}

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
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	return id, release
}

func TestTheRelaysFirstStartReadsAboveThePersistedHorizonWhileAnEventInsertFromBeforeBootIsOpen(t *testing.T) {
	t.Parallel()
	const logSize = 200_000
	first, database, _ := newTestServer(t, testServerOptions{store: countedStore(t)})
	issue := createPlainIssue(t, first, "TEST")
	// The fill writes 200,000 events in one statement, a fixture no production statement writes,
	// so it runs with the statement_timeout off in a transaction of its own.
	if err := storetest.WithoutStatementTimeout(t.Context(), database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `
		insert into events (seq, type, actor, payload, notify, published_at)
		select 0, 'test.filler', '{"kind":"system","id":"test"}', '{}', false, now()
		from generate_series(1, $1)
	`, logSize)
		return err
	}); err != nil {
		t.Fatalf("fill the event log: %v", err)
	}
	if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, `analyze events`); err != nil {
		t.Fatalf("analyze events: %v", err)
	}
	before := events.NewHorizon(database.Pool)
	before.PersistProven()
	horizontest.AwaitPersisted(t, before, eventHead(t, database), database)

	open, release := holdEventInsert(t, database)
	readSince := countEventsRead(t, database, "TEST")
	handler, relay := secondProcess(t, database)
	server := httptest.NewServer(handler)
	testcleanup.Add(t, server.Close)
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
	testwait.Returns(t, "every goroutine of the second process's relay to return after the socket closed", relay.running.Wait)
	if read := readSince(); read > logSize/10 {
		t.Fatalf("the relay's first start read %d rows of events on a log of %d events while an event insert from before boot was open, want at most %d: it read the whole log, not above the persisted horizon", read, logSize, logSize/10)
	}
}
