package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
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
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestSocketsSendWhatMainSendsWithNoPrivateProject(t *testing.T) {
	t.Parallel()
	states := append(slices.Clone(publicStates[:2]), publicState{
		name: "as released, with rows of the build before",
		enter: func(t testing.TB, database *store.Store) {
			storetest.AsReleased(t, database)
			storetest.LeaveRowKeysEmpty(t, database)
		},
		role: store.OpenRole,
	})
	for _, row := range []struct {
		name  string
		sends func(*testing.T, *store.Store) *server
	}{
		{"L7_all_public_frames_as_on_main_with_no_per_batch_read", publicEventsUseSharedRead},
		{"D7_all_public_stays_open_with_no_room_read", publicRoomKeepsExistingReadPace},
		{"A3_all_public_agent_view_as_on_main", publicAgentViewDoesNotReadSession},
		{"V3_all_public_one_shared_view", publicDeliveryUsesOneView},
		{"P1_all_public_push_as_on_main", publicPushReachesItsReader},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, state := range states {
				t.Run(state.name, func(t *testing.T) {
					database := storetest.Open(t)
					state.enter(t, database)
					storetest.RequireRoleOf(t, storetest.RequestAsReleased(t, database), state.name+", before the frames", state.role)
					served := row.sends(t, database)
					storetest.RequireRoleOf(t, served.deps.Store, state.name+", after the frames", state.role)
				})
			}
		})
	}
}

func openStoreWithEmptyRowKeys(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	storetest.LeaveRowKeysEmpty(t, database)
	return database
}

func publicSocketStore(t *testing.T, database *store.Store) (*store.Store, *storetest.StatementRecorder) {
	t.Helper()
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

func publicEventsUseSharedRead(t *testing.T, database *store.Store) *server {
	seedPeople(t, database, "alice@example.com", "bob@example.com")
	recorder := &publicSocketBatchRecorder{}
	database = tracePublicSocketStore(t, database, recorder)
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, clock: clocktest.New(time.Now()),
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	relay := rig.served.eventRelay
	timers := &publicSocketBatchClock{Fake: clocktest.New(time.Now())}
	relay.clock = timers
	reads := reportRelayReads(relay)
	parent := createPlainIssue(t, rig.handler, "PARENT")
	issue := createPlainIssue(t, rig.handler, "OPEN")
	alice := rig.dialBuild(t, "dev", asUser("alice@example.com"))
	bob := rig.dialBuild(t, "dev", asUser("bob@example.com"))
	start := subscribeEvents(t, alice, "events", nil)
	if got := subscribeEvents(t, bob, "events", nil); got != start {
		t.Fatalf("second start = %d, want %d", got, start)
	}
	waitUntil(t, "the relay to finish LISTEN and wait for notifications", func() bool {
		return timers.listenWaits.Load() == 1
	})
	publicSocketBatchRead(t, relay, timers, reads, start)

	takeBatch := func(head int64) []LiveEventFrame {
		t.Helper()
		var frames []LiveEventFrame
		for id := head - 5; id <= head; id++ {
			a, event := nextEvent(t, alice, "events")
			b := eventFeedEvent(t, bob, "events")
			wantType := "seeded"
			if id == head {
				wantType = "issue.updated"
			}
			if event.ID != id || event.Type != wantType || event.IssueKey == nil || *event.IssueKey != issue {
				t.Fatalf("live event = %+v, want %s event %d of %s", event, wantType, id, issue)
			}
			if id == head && !strings.Contains(string(event.Payload), parent) {
				t.Fatalf("parent-naming batch event %d omitted %s: %s", id, parent, event.Payload)
			}
			if !reflect.DeepEqual(a, b) {
				t.Fatalf("two public subscribers saw different frames: alice = %+v, bob = %+v", a, b)
			}
			frames = append(frames, a)
		}
		return frames
	}
	sendBatch := func() int64 {
		t.Helper()
		before := timers.listenWaits.Load()
		head := seedPublicSocketBatch(t, database, issue, parent)
		waitUntil(t, "the relay listener to handle the committed batch notification", func() bool {
			return timers.listenWaits.Load() == before+1
		})
		publicSocketBatchRead(t, relay, timers, reads, head)
		return head
	}
	warmHead := sendBatch()
	warmFrames := takeBatch(warmHead)

	before := len(recorder.statements())
	head := sendBatch()
	frames := takeBatch(head)
	statements := recorder.statements()[before:]
	counts := map[string]int{}
	seeded, persisted := 0, 0
	persistence := strings.Join(strings.Fields(publicSocketBatchPersistenceSQL), " ")
	for index, statement := range statements {
		shape := strings.Join(strings.Fields(statement.sql), " ")
		switch {
		case statement.seed:
			seeded++
			t.Logf("test-owned statement %d: %s", index+1, statement.sql)
		case shape == persistence:
			persisted++
			t.Logf("horizon persistence statement %d: %s", index+1, statement.sql)
		default:
			counts[shape]++
			t.Logf("production statement %d: %s", index+1, statement.sql)
		}
	}
	checked := len(statements) - seeded - persisted
	t.Logf("batch statements: raw=%d, test-owned=%d, production=%d, compared=%d, horizon-persistence=%d",
		len(statements), seeded, len(statements)-seeded, checked, persisted)
	t.Logf("horizon persistence shape (%d statements): %s", persisted, publicSocketBatchPersistenceSQL)
	var shapes []string
	for shape := range counts {
		shapes = append(shapes, shape)
	}
	slices.Sort(shapes)
	t.Log("observed complete statement multiset:")
	for _, shape := range shapes {
		t.Logf("%q: %d,", shape, counts[shape])
	}
	result, err := json.Marshal(map[string]any{
		"raw": len(statements), "test_owned": seeded, "production": len(statements) - seeded,
		"compared": checked, "counts": counts, "horizon_persistence_count": persisted,
		"horizon_persistence_sql": publicSocketBatchPersistenceSQL,
	})
	if err != nil {
		t.Fatalf("encode the public batch statement counts: %v", err)
	}
	t.Logf("PUBLIC_BATCH_COUNTS %s", result)
	want := map[string]int{
		"begin":  1,
		"commit": 1,
		"select coalesce((select max(id) from events), 0), (select created_at from events where id = $1)":                                                                                                           1,
		"select coalesce(newest.id, 0), newest.created_at, pg_current_xact_id()::text from (select 1) one left join lateral (select id, created_at from public.events order by id desc limit 1) newest on true":     1,
		strings.Join(strings.Fields(eventRestrictedSelect+` where e.id > $1 and e.id <= $2 and ($1 = 0 or exists (select 1 from events c where c.id = $1 and c.created_at = $4)) order by e.id asc limit $3`), " "): 1,
		"set local synchronous_commit = off": 1,
		"with snapshot_bounds as materialized ( select pg_snapshot_xmax(pg_current_snapshot())::text::numeric as nx ), prepared as ( select transaction::text::numeric as x from pg_prepared_xacts where database = current_database() ), holder as ( select min(x + 4294967296 * (floor(nx / 4294967296) + case when x - mod(nx, 4294967296) > 2147483648 then -1 when mod(nx, 4294967296) - x > 2147483648 then 1 else 0 end)) as oldest from ( select backend_xid::text::numeric as x from pg_stat_activity where datid = (select oid from pg_database where datname = current_database()) and pid <> pg_backend_pid() and backend_xid is not null union all select x from prepared ) held, snapshot_bounds ), writer as ( with next as materialized ( select (select nx::text::xid8 from snapshot_bounds)::text::numeric as nx ), locks as materialized ( select l.locktype, l.database, l.relation, l.virtualtransaction, l.pid, l.mode, l.granted, x + 4294967296 * (floor(nx / 4294967296) + case when x - mod(nx, 4294967296) > 2147483648 then -1 when mod(nx, 4294967296) - x > 2147483648 then 1 else 0 end) as xid from ( select *, transactionid::text::numeric as x from pg_locks where (locktype = 'transactionid' and mode = 'ExclusiveLock' and granted) or (locktype = 'relation' and mode = 'RowExclusiveLock' and granted and database = (select oid from pg_database where datname = current_database()) and relation = 'public.events'::regclass) ) l, next ), writers as materialized ( select t.pid, ( select min(x.xid) from locks x where x.virtualtransaction = t.virtualtransaction and x.locktype = 'transactionid' ) as xid from locks t where t.locktype = 'relation' and t.pid is distinct from pg_backend_pid() ) select case when bool_or(xid is null) then 0 else min(xid) end as oldest from writers ) select (case when holder.oldest is null or holder.oldest > coalesce($1::text::numeric, pg_current_xact_id_if_assigned()::text::numeric) then holder.oldest else (select oldest from writer) end)::text from holder": 1,
	}
	if !reflect.DeepEqual(counts, want) {
		t.Errorf("public batch statement multiset = %#v, want %#v. The complete SQL list appears above.", counts, want)
	}
	var logReads int
	for shape, count := range counts {
		if strings.Contains(shape, "select e.id, e.issue_key,") {
			logReads += count
		}
	}
	if logReads != 1 {
		t.Errorf("two subscribers to one batch read the log %d times, want one shared read", logReads)
	}
	if replay := subscribeEventsStart(t, alice, "events", &start); !replay.ReplayComplete {
		t.Fatalf("twelve-event public replay was incomplete: %+v", replay)
	}
	for _, want := range append(warmFrames, frames...) {
		if got := eventFeedEvent(t, alice, "events"); !reflect.DeepEqual(got, want) {
			t.Fatalf("replay = %+v, want the live frame %+v", got, want)
		}
	}
	t.Logf("workload: %d live sockets, six warm-up events, %d measured public events, one replay", len(rig.sockets(t, 2)), len(frames))
	return rig.served
}

type publicSocketBatchSeed struct{}

type publicSocketBatchStatement struct {
	sql  string
	seed bool
}

type publicSocketBatchRecorder struct {
	mu  sync.Mutex
	sql []publicSocketBatchStatement
}

func (r *publicSocketBatchRecorder) record(ctx context.Context, sql string) {
	seed, _ := ctx.Value(publicSocketBatchSeed{}).(bool)
	r.mu.Lock()
	r.sql = append(r.sql, publicSocketBatchStatement{sql: sql, seed: seed})
	r.mu.Unlock()
}

func (r *publicSocketBatchRecorder) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.record(ctx, data.SQL)
	return ctx
}

func (*publicSocketBatchRecorder) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *publicSocketBatchRecorder) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	if data.Batch != nil {
		for _, statement := range data.Batch.QueuedQueries {
			r.record(ctx, statement.SQL)
		}
	}
	return ctx
}

func (*publicSocketBatchRecorder) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {
}

func (*publicSocketBatchRecorder) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (r *publicSocketBatchRecorder) statements() []publicSocketBatchStatement {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.sql)
}

type publicSocketBatchClock struct {
	*clocktest.Fake
	listenWaits atomic.Int64
}

func (c *publicSocketBatchClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	wait, cancel := c.Fake.WithTimeout(ctx, d)
	if d == pglisten.DefaultListenIdle {
		c.listenWaits.Add(1)
	}
	return wait, cancel
}

func publicSocketBatchRead(t *testing.T, relay *eventStreamRelay, timers *publicSocketBatchClock, reads <-chan relayRead, head int64) {
	t.Helper()
	at := timers.Now().Add(relay.window())
	timers.AwaitArmedAt(t, "the relay's batch coalescing window", at)
	timers.Set(at)
	if read := testwait.Receive(t, "the relay to finish reading the committed batch", reads); read.safe != head || read.gap != events.GapNone {
		t.Fatalf("relay read = %+v, want safe=%d with no gap", read, head)
	}
	if wakePending(relay) {
		t.Fatal("the relay has a second batch notification pending")
	}
}

func seedPublicSocketBatch(t *testing.T, database *store.Store, issue, parent string) int64 {
	t.Helper()
	ctx := context.WithValue(t.Context(), publicSocketBatchSeed{}, true)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the public event batch: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `
		insert into events (issue_key, seq, type, actor, payload, notify)
		select $1, issues.last_seq + value,
			case when value = $2::int then 'issue.updated' else 'seeded' end,
			jsonb_build_object('kind', 'session', 'id', 'seed'),
			case when value = $2::int
				then jsonb_build_object('key', $1::text, 'parent', $4::text)
				else jsonb_build_object('seq', value, 'pad', repeat('x', $3::int))
			end,
			false
		from issues, generate_series(1, $2::int) as value
		where issues.key = $1
	`, issue, 6, 0, parent); err != nil {
		t.Fatalf("seed six public events of %s: %v", issue, err)
	}
	if _, err := tx.Exec(ctx, `update issues set last_seq = last_seq + $2::int where key = $1`, issue, 6); err != nil {
		t.Fatalf("advance %s's sequence past the public batch: %v", issue, err)
	}
	var head int64
	if err := tx.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&head); err != nil {
		t.Fatalf("read the public batch's last event ID: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the public event batch: %v", err)
	}
	return head
}

const publicSocketBatchPersistenceSQL = `
	insert into event_horizon (id, safe, safe_at)
	select 1, e.id, e.created_at from public.events e where e.id = $1 and e.created_at = $2
	on conflict (id) do update set safe = excluded.safe, safe_at = excluded.safe_at, updated_at = now()
	where event_horizon.safe < excluded.safe
		or not exists (select 1 from public.events e where e.id = event_horizon.safe and e.created_at = event_horizon.safe_at)
`

func publicRoomKeepsExistingReadPace(t *testing.T, opened *store.Store) *server {
	database, recorder := publicSocketStore(t, opened)
	notices := newNoticeHub(database)
	clock := clocktest.New(time.Now())
	first := clock.Now().Add(time.Second)
	rig := newLiveSocketRig(t, testServerOptions{store: database, notices: notices.hub, documentSocket: true, clock: clock, credentialCheck: time.Second}, nil)
	delivered := make(chan struct{}, 1)
	notices.hub.Handle(store.AccessChangedChannel, func(string) { delivered <- struct{}{} })
	issue := createPlainIssue(t, rig.handler, "OPEN")
	document := createIssueDocument(t, rig.handler, issue, "notes", "# Notes\n")
	notices.run(t)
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
	return rig.served
}

func publicAgentViewDoesNotReadSession(t *testing.T, opened *store.Store) *server {
	database, recorder := publicSocketStore(t, opened)
	source := agentstream.NewMemory()
	const replay = `{"v":1,"kind":"replay","from":"the session's history"}`
	const live = `{"v":1,"kind":"turn","from":"the session's next batch"}`
	const page = `{"v":1,"kind":"history","session_id":"` + plannerSessionID + `","frames":[{"text":"an earlier turn"}]}`
	source.SetReplay(plannerSessionID, agentstream.Frame(replay))
	source.SetHistory(plannerSessionID, "cursor", agentstream.Frame(page))
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, agentStream: source, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	seedRelayedSession(t, rig.handler, database, plannerSessionID, "OPEN")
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
	for _, version := range []string{"v1", "v2"} {
		requireHistoryPage(t, dispatchRequest(t, rig.handler, http.MethodGet, "/api/"+version+agentHistoryPath+"?before=cursor", nil, "bob@example.com"), page)
	}
	return rig.served
}

func publicDeliveryUsesOneView(t *testing.T, opened *store.Store) *server {
	database, _ := publicSocketStore(t, opened)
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
	return rig.served
}

func TestAnAccessChangeLosesNoPublicFrame(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPeople(t, database, "bob@example.com")
	gate := storetest.NewStatementGate()
	database = tracePublicSocketStore(t, database, gate)
	notices := newNoticeHub(database)
	held := &heldWrites{}
	// The clock stands still: a refresh of the access while the writer is held has the subscription wait for that writer.
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, notices: notices.hub, clock: clocktest.New(time.Now()),
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, held.listen)
	delivered := make(chan struct{}, 1)
	notices.hub.Handle(store.AccessChangedChannel, func(string) { signalOnce(delivered) })
	issue := createPlainIssue(t, rig.handler, "OPEN")
	notices.run(t)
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
		if !strings.HasPrefix(query.SQL, eventSelect) || len(query.Args) != 4 || !strings.Contains(query.SQL, "c.id = $2") {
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
	// The clock stands still: a refresh of the access while the writer is held has the subscription wait for that writer.
	rig := newLiveSocketRig(t, testServerOptions{
		store: database, notices: notices.hub, clock: clocktest.New(time.Now()),
		liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, held.listen)
	delivered := make(chan struct{}, 1)
	notices.hub.Handle(store.AccessChangedChannel, func(string) { signalOnce(delivered) })
	issue := createPlainIssue(t, rig.handler, "OPEN")
	notices.run(t)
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
	case strings.HasPrefix(data.SQL, eventColumns):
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
