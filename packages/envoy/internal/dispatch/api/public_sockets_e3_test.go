package api

import (
	"context"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestSocketsSendWhatMainSendsWithNoPrivateProject(t *testing.T) {
	t.Parallel()
	t.Run("L7_all_public_frames_as_on_main_with_no_per_batch_read", publicEventsUseSharedRead)
	t.Run("D7_all_public_stays_open_with_no_room_read", publicRoomKeepsExistingReadPace)
	t.Run("A3_all_public_agent_view_as_on_main", publicAgentViewDoesNotReadSession)
	t.Run("V3_all_public_one_shared_view", publicDeliveryUsesOneView)
}

func publicSocketStore(t *testing.T) (*store.Store, *storetest.StatementRecorder) {
	t.Helper()
	database := storetest.Open(t)
	seedPeople(t, database, "alice@example.com", "bob@example.com")
	recorder := &storetest.StatementRecorder{}
	traced := tracePublicSocketStore(t, database, recorder)
	return traced, recorder
}

func tracePublicSocketStore(t *testing.T, database *store.Store, tracer pgx.QueryTracer) *store.Store {
	t.Helper()
	return storetest.Reopened(t, database, func(cfg *pgxpool.Config) { cfg.ConnConfig.Tracer = tracer })
}

func countSocketStatements(statements []string, contains string) int {
	var count int
	for _, stmt := range statements {
		if strings.Contains(stmt, contains) {
			count++
		}
	}
	return count
}

func publicEventsUseSharedRead(t *testing.T) {
	database, recorder := publicSocketStore(t)
	rig := newLiveSocketRig(t, testServerOptions{store: database}, nil)
	issue := createPlainIssue(t, rig.handler, "OPEN")
	alice := rig.dialBuild(t, "dev", asUser("alice@example.com"))
	bob := rig.dialBuild(t, "dev", asUser("bob@example.com"))
	start := subscribeEvents(t, alice, "events", nil)
	if got := subscribeEvents(t, bob, "events", nil); got != start {
		t.Fatalf("second start = %d, want %d", got, start)
	}
	before := len(recorder.Statements())
	head := seedEvents(t, database, issue, 6, 0)
	var frames []LiveEventFrame
	for id := head - 5; id <= head; id++ {
		a, event := nextEvent(t, alice, "events")
		b := eventFeedEvent(t, bob, "events")
		if event.ID != id || event.Type != "seeded" || event.IssueKey == nil || *event.IssueKey != issue {
			t.Fatalf("live event = %+v, want seeded event %d of %s", event, id, issue)
		}
		if !reflect.DeepEqual(a, b) {
			t.Fatalf("two public subscribers saw different frames: alice = %+v, bob = %+v", a, b)
		}
		frames = append(frames, a)
	}
	if n := countSocketStatements(recorder.Statements()[before:], "select e.id, e.issue_key,"); n != 1 {
		t.Errorf("two subscribers to one batch read the log %d times, want one shared read", n)
	}
	if replay := subscribeEventsStart(t, alice, "events", &start); !replay.ReplayComplete {
		t.Fatalf("six-event public replay was incomplete: %+v", replay)
	}
	for _, want := range frames {
		if got := eventFeedEvent(t, alice, "events"); !reflect.DeepEqual(got, want) {
			t.Fatalf("replay = %+v, want the live frame %+v", got, want)
		}
	}
	t.Logf("workload: %d live sockets, %d public events, one replay", len(rig.sockets(t, 2)), len(frames))
}

func publicRoomKeepsExistingReadPace(t *testing.T) {
	database, recorder := publicSocketStore(t)
	notices := newNoticeHub(database)
	clock := clocktest.New(time.Now())
	first := clock.Now().Add(time.Second)
	rig := newLiveSocketRig(t, testServerOptions{store: database, notices: notices.hub, documentSocket: true, clock: clock, credentialCheck: time.Second}, nil)
	delivered := make(chan struct{}, 1)
	notices.hub.Handle(store.AccessChangedChannel, func(string) { delivered <- struct{}{} })
	notices.run(t)
	issue := createPlainIssue(t, rig.handler, "OPEN")
	document := createIssueDocument(t, rig.handler, issue, "notes", "# Notes\n")
	server := httptest.NewServer(rig.handler)
	testcleanup.Add(t, server.Close)
	before := len(recorder.Statements())
	peer := openRigRoom(t, server, document.ID, asUser("bob@example.com"), "the public room reader")
	notifyChannel(t, database, store.AccessChangedChannel, "")
	testwait.Receive(t, "the public room access notice", delivered)
	checkedThrough(t, rig.served, clock, first, 2, time.Second, 1)
	requireRoomOpen(t, "the public room after an access notice and two heartbeats", peer)
	if err := peer.AskForDocument(); err != nil {
		t.Fatalf("request the public document after an access notice: %v", err)
	}
	testwait.Receive(t, "the public room to answer a document request after the access notice", peer.Answers)
	if n := countSocketStatements(recorder.Statements()[before:], "coalesce(a.project_key, ''), coalesce(p.visibility"); n != 1 {
		t.Errorf("the public socket read the room's project %d times, want just the existing upgrade guard", n)
	}
}

func publicAgentViewDoesNotReadSession(t *testing.T) {
	database, recorder := publicSocketStore(t)
	source := agentstream.NewMemory()
	const replay = `{"v":1,"kind":"replay","from":"the session's history"}`
	const live = `{"v":1,"kind":"turn","from":"the session's next batch"}`
	source.SetReplay(plannerSessionID, agentstream.Frame(replay))
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, agentStream: source, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	client := rig.dialBuild(t, "dev", asUser("bob@example.com"))
	before := len(recorder.Statements())
	client.subscribeAgent(t, "agent", plannerSessionID)
	if got := client.agentFrame(t, "agent", "responder"); got != `{"v":1,"responding":true}` {
		t.Errorf("responder = %s, want responding", got)
	}
	if got := client.agentFrame(t, "agent", "replay"); got != replay {
		t.Errorf("replay = %s, want %s", got, replay)
	}
	source.Publish(plannerSessionID, agentstream.Frame(live))
	if got := client.agentFrame(t, "agent", "frame"); got != live {
		t.Errorf("frame = %s, want %s", got, live)
	}
	statements := recorder.Statements()[before:]
	if n := countSocketStatements(statements, "session_owners") + countSocketStatements(statements, "agent_sessions") +
		countSocketStatements(statements, "session_content_visible"); n != 0 {
		t.Errorf("one public agent view made %d session reads, want none", n)
	}
}

func publicDeliveryUsesOneView(t *testing.T) {
	database, _ := publicSocketStore(t)
	rig := newLiveSocketRig(t, testServerOptions{store: database}, nil)
	issue := createPlainIssue(t, rig.handler, "OPEN")
	seedHubSettings(t, database)
	now := time.Now().UTC()
	pr := hubPR(1, now.Add(-3*time.Hour))
	pr.IssueKey = &issue
	upsertPR(t, database, pr)
	view := timelineRange(now.Add(-48*time.Hour), now.Add(time.Hour), "")
	alice := rig.dialBuild(t, "dev", asUser("alice@example.com"))
	bob := rig.dialBuild(t, "dev", asUser("bob@example.com"))
	alice.send(t, deliverySubscribe("timeline", view))
	bob.send(t, deliverySubscribe("timeline", view))
	first, second := alice.snapshot(t, "timeline"), bob.snapshot(t, "timeline")
	for _, snapshot := range []DeliveryLiveSnapshot{first, second} {
		if _, ok := snapshot.Revs.Items["prs"]["acme/widgets#1"]; !ok {
			t.Fatalf("snapshot revisions %v omit the seeded pull request", snapshot.Revs.Items)
		}
	}
	hub := rig.served.deliveryHub
	hub.mu.Lock()
	count := len(hub.generation.views)
	hub.mu.Unlock()
	if count != 1 {
		t.Errorf("two public subscribers to one timeline created %d delivery views, want one", count)
	}
	requireSameBody(t, "two public subscribers to one timeline", first.Body, second.Body)
	requireSameBody(t, "the shared timeline snapshot", second.Body, freshViewBody(t, rig.handler, rig.database, deliveryLiveTimeline, second.Body, ""))
}

func TestAnAccessChangeLosesNoPublicFrame(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPeople(t, database, "bob@example.com")
	gate := storetest.NewStatementGate()
	database = tracePublicSocketStore(t, database, gate)
	notices := newNoticeHub(database)
	held := &heldWrites{}
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, notices: notices.hub, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, held.listen)
	delivered := make(chan struct{}, 1)
	notices.hub.Handle(store.AccessChangedChannel, func(string) { signalOnce(delivered) })
	notices.run(t)
	issue := createPlainIssue(t, rig.handler, "OPEN")
	client := rig.dialBuild(t, "dev", asUser("bob@example.com"))
	subscribeEvents(t, client, "events", nil)
	socket := rig.sockets(t, 1)[0]
	held.hold(t)
	last := seedEvents(t, database, issue, 4, 0)
	waitUntil(t, "three event frames queued behind one write", func() bool {
		return held.waiting.Load() > 0 && len(socket.stream) == 3
	})
	reread := make(chan model.Actor, 1)
	gate.Arm(func(query pgx.TraceQueryStartData) bool {
		if !strings.HasPrefix(query.SQL, liveEventSelect) || len(query.Args) != 4 ||
			!strings.Contains(query.SQL, "c.id = $2") || !strings.Contains(query.SQL, "e.id = any($4)") {
			return false
		}
		after, afterOK := query.Args[0].(int64)
		through, throughOK := query.Args[1].(int64)
		return afterOK && throughOK && after == last-3 && through >= last
	}, func(ctx context.Context, _ *pgx.Conn) {
		reader, _ := model.SocketReader(ctx)
		reread <- reader
	})
	accessWrite(t, database, "list a reader on a project that stays public", func(tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(t.Context(), tx, rig.served.deps.Events, "OPEN", access.PrincipalPerson, "bob@example.com", model.Actor{Kind: "user", ID: "alice@example.com"})
		return err
	})
	testwait.Receive(t, "the public list change to reach the server", delivered)
	end := eventHead(t, database)
	if end != last+1 {
		t.Fatalf("access write ended at event %d, want %d after the four seeded events", end, last+1)
	}
	held.release()
	end = seedEvents(t, database, issue, 1, 0)
	for id := last - 3; id <= end; id++ {
		if got := nextEventID(t, client, "events"); got != id {
			t.Fatalf("public feed across the change: got event %d, want %d", got, id)
		}
	}
	select {
	case reader := <-reread:
		t.Log("access-change barrier intercepted the queued frame reread")
		if reader.ID != "bob@example.com" || reader.Viewer == nil || reader.Viewer.Person != reader.ID {
			t.Errorf("the reread used %q without Bob's viewer, want the socket's authenticated reader", reader.ID)
		}
	default:
		t.Error("the writer sent the queued frames without reading them again from the last written event")
	}
}

func TestPublicAccessChangeRepairsAnAlreadyBoundedReplay(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	notices := newNoticeHub(database)
	held := &heldWrites{}
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, notices: notices.hub, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, held.listen)
	delivered := make(chan struct{}, 1)
	notices.hub.Handle(store.AccessChangedChannel, func(string) { signalOnce(delivered) })
	notices.run(t)
	issue := createPlainIssue(t, rig.handler, "OPEN")
	since := eventHead(t, database)
	seedEvents(t, database, issue, maxLiveReplay, 0)
	client := rig.dialBuild(t, "dev", asUser("bob"))
	socket := rig.sockets(t, 1)[0]
	held.hold(t)
	sendEventsSubscribe(t, client, "events", &since)
	held.waitHeld(t, socket)
	tail := seedEvents(t, database, issue, 2, 0)
	relay := rig.served.eventRelay
	waitUntil(t, "the two live events after the full replay to reach the relay", func() bool {
		relay.mu.Lock()
		defer relay.mu.Unlock()
		return relay.generation != nil && relay.generation.cursor >= tail
	})
	notifyChannel(t, database, store.AccessChangedChannel, "")
	testwait.Receive(t, "the access notice while the full replay is held", delivered)
	held.release()

	if start := eventsStart(t, client, "events"); !start.ReplayComplete {
		t.Fatalf("replay of exactly %d events is incomplete", maxLiveReplay)
	}
	for id := since + 1; id <= tail; id++ {
		if got := nextEventID(t, client, "events"); got != id {
			t.Fatalf("public event after the access notice = %d, want %d", got, id)
		}
	}
}

// A reset after the cursor check must end the subscription as behind, not
// replay rows whose IDs happen to overlap the old log.
func TestSocketReplayRefusesResetBetweenChecks(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	gate := &socketReplayResetGate{at: make(chan string, 1), resume: make(chan struct{})}
	release := sync.OnceFunc(func() { close(gate.resume) })
	defer release()
	rig := newLiveSocketRig(t, testServerOptions{
		store: tracePublicSocketStore(t, database, gate), liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	issue := createPlainIssue(t, rig.handler, "OPEN")
	const head = 100
	if got := seedEvents(t, database, issue, head-int(eventHead(t, database)), 0); got != head {
		t.Fatalf("initial event log head = %d, want %d", got, head)
	}
	relay := rig.served.eventRelay
	relay.aroundRead = func() func() {
		<-t.Context().Done()
		return nil
	}
	_, _, published := subscribeRelay(t, relay)
	if published != head {
		t.Fatalf("relay cursor = %d, want %d", published, head)
	}
	client := rig.dialBuild(t, "dev", asUser("bob"))
	rig.sockets(t, 1)
	rig.served.socketAccess.Invalidate()
	gate.armed.Store(true)
	since := int64(90)
	sendEventsSubscribe(t, client, "events", &since)
	point := testwait.Receive(t, "the replay to pass its cursor check and reach the reset gate", gate.at)
	if point != "replay query" {
		t.Fatalf("reset barrier intercepted %s, want the replay query", point)
	}
	t.Log("reset barrier intercepted the live replay query")

	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin reset: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(t.Context(), `truncate events restart identity cascade`); err != nil {
		t.Fatalf("reset event log: %v", err)
	}
	if _, err := tx.Exec(t.Context(), `
		insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select $1, value, 'replacement', '{"kind":"session","id":"seed"}'::jsonb, '{}'::jsonb, false, now() - interval '1 hour'
		from generate_series(1, 95) as value
	`, issue); err != nil {
		t.Fatalf("refill event log: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit reset and refill: %v", err)
	}
	release()
	switch frame := eventFeedFrame(t, client, "the replay decision after the event log reset").(type) {
	case LiveEnded:
		if frame.Sub != "events" || frame.Reason != liveEndedBehind {
			t.Fatalf("reset at %s ended with %+v, want events behind", point, frame)
		}
	case LiveEventsStart:
		var ids []int64
		for range 5 {
			ids = append(ids, nextEventID(t, client, "events"))
		}
		t.Fatalf("reset at %s replayed replacement log IDs %v (replay_complete=%v), want behind", point, ids, frame.ReplayComplete)
	default:
		t.Fatalf("reset at %s sent %+v, want events behind", point, frame)
	}
}

type socketReplayResetGate struct {
	armed, checkedCursor, used atomic.Bool
	at                         chan string
	resume                     chan struct{}
}

func (gate *socketReplayResetGate) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !gate.armed.Load() {
		return ctx
	}
	if strings.Contains(data.SQL, "case when $2::bigint is null") {
		gate.checkedCursor.Store(true)
	}
	if !gate.checkedCursor.Load() {
		return ctx
	}
	var point string
	switch {
	case data.SQL == access.VisibleProjectsSQL:
		point = "viewer resolution"
	case strings.HasPrefix(data.SQL, liveEventSelect) && strings.Contains(data.SQL, "order by e.id asc limit $4"):
		point = "replay query"
	}
	if point != "" && gate.used.CompareAndSwap(false, true) {
		gate.at <- point
		select {
		case <-gate.resume:
		case <-ctx.Done():
		}
	}
	return ctx
}

func (*socketReplayResetGate) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestQueuedChildEventsAreRereadAfterAccessRevocation(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPeople(t, database, "alice@example.com", "bob@example.com")
	gate := storetest.NewStatementGate()
	database = tracePublicSocketStore(t, database, gate)
	notices := newNoticeHub(database)
	held := &heldWrites{}
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, notices: notices.hub, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, held.listen)
	revoked := make(chan struct{}, 1)
	notices.hub.Handle(store.AccessChangedChannel, func(string) { signalOnce(revoked) })
	notices.run(t)
	parent := createPlainIssue(t, rig.handler, "OPEN")
	child := createPlainIssue(t, rig.handler, "CLOSE")
	client := rig.dialBuild(t, "dev", asUser("bob@example.com"))
	subscribeEvents(t, client, "events", nil)
	socket := rig.sockets(t, 1)[0]
	held.hold(t)
	first := seedEvents(t, database, parent, 1, 0)
	waitUntil(t, "the public marker held in the writer", func() bool { return held.waiting.Load() > 0 })
	rows, err := database.Pool.Query(t.Context(), `
		with advanced as (
			update issues set last_seq = last_seq + 3 where key = $1 returning last_seq
		)
		insert into events (issue_key, seq, type, actor, payload, notify)
		select $1, advanced.last_seq - 3 + item.n, item.kind,
			'{"kind":"user","id":"alice@example.com"}'::jsonb,
			jsonb_build_object('child_key', $2::text), false
		from advanced, (values (1, 'child.added'), (2, 'child.status'), (3, 'child.removed')) as item(n, kind)
		order by item.n returning id
	`, parent, child)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil || !reflect.DeepEqual(ids, []int64{first + 1, first + 2, first + 3}) {
		t.Fatalf("queued child event IDs after marker %d: %v (error %v)", first, ids, err)
	}
	waitUntil(t, "all three child event frames queued before the access change", func() bool { return len(socket.stream) == len(ids) })
	intercepted := make(chan model.Actor, 1)
	gate.Arm(func(query pgx.TraceQueryStartData) bool {
		if !strings.HasPrefix(query.SQL, liveEventSelect) || len(query.Args) != 4 ||
			!strings.Contains(query.SQL, "c.id = $2") || !strings.Contains(query.SQL, "e.id = any($4)") {
			return false
		}
		after, afterOK := query.Args[0].(int64)
		queued, queuedOK := query.Args[3].([]int64)
		return afterOK && queuedOK && after == first && reflect.DeepEqual(queued, ids)
	}, func(ctx context.Context, _ *pgx.Conn) {
		reader, _ := model.SocketReader(ctx)
		intercepted <- reader
	})
	accessWrite(t, database, "make only the child's project private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, rig.served.deps.Events, "CLOSE", "private", model.Actor{Kind: "user", ID: "alice@example.com"})
		return err
	})
	testwait.Receive(t, "the listener's access-revocation notice", revoked)
	last := seedEvents(t, database, parent, 1, 0)
	held.release()
	if got := nextEventID(t, client, "events"); got != first {
		t.Fatalf("first public marker = %d, want %d", got, first)
	}
	for {
		frame, event := nextEvent(t, client, "events")
		if event.ID >= last {
			if event.ID != last || event.Type != "seeded" {
				t.Fatalf("last public marker = %s, want seeded event %d", frame.Event, last)
			}
			break
		}
		if event.ID >= ids[0] && event.ID <= ids[len(ids)-1] {
			t.Errorf("queued socket delivered %s event %d after revocation: %s", event.Type, event.ID, frame.Event)
		}
	}
	reader := testwait.Receive(t, "the queued child IDs intercepted in the live event reread", intercepted)
	if reader.ID != "bob@example.com" || reader.Viewer == nil || reader.Viewer.Person != reader.ID {
		t.Fatalf("queued reread used %q without the signed socket's viewer", reader.ID)
	}
	t.Log("access revocation barrier intercepted the three queued child IDs")
}
