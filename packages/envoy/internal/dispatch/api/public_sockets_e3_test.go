package api

import (
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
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
	traced := storetest.Reopened(t, database, func(cfg *pgxpool.Config) { cfg.ConnConfig.Tracer = recorder })
	return traced, recorder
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
	rig := newLiveSocketRig(t, testServerOptions{store: database, agentStream: source, liveSocketPingClock: clocktest.Held()}, nil)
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
	if n := countSocketStatements(statements, "session_owners") + countSocketStatements(statements, "agent_sessions"); n != 0 {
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
	hub := rig.served.deliveryHub
	hub.mu.Lock()
	count := len(hub.generation.views)
	hub.mu.Unlock()
	if count != 1 {
		t.Errorf("two public subscribers to one timeline created %d delivery views, want one", count)
	}
	requireSameBody(t, "two public subscribers to one timeline", first.Body, second.Body)
	requireSameBody(t, "the shared timeline snapshot", second.Body, getBody(t, rig.handler, windowTarget(t, deliveryLiveTimeline, second.Body, "")))
}

func TestAnAccessChangeLosesNoPublicFrame(t *testing.T) {
	t.Parallel()
	database, recorder := publicSocketStore(t)
	notices := newNoticeHub(database)
	held := &heldWrites{}
	rig := newLiveSocketRig(t, testServerOptions{store: database, notices: notices.hub, liveSocketPingClock: clocktest.Held()}, held.listen)
	delivered := make(chan struct{}, 1)
	notices.hub.Handle(store.AccessChangedChannel, func(string) { delivered <- struct{}{} })
	notices.run(t)
	issue := createPlainIssue(t, rig.handler, "OPEN")
	client := rig.dialBuild(t, "dev", asUser("bob@example.com"))
	subscribeEvents(t, client, "events", nil)
	socket := rig.sockets(t, 1)[0]
	held.hold(t)
	before := len(recorder.Statements())
	last := seedEvents(t, database, issue, 4, 0)
	waitUntil(t, "three event frames queued behind one write", func() bool {
		return held.waiting.Load() > 0 && len(socket.stream) == 3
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
	var got []string
	for range 5 {
		got = append(got, eventFeedEvent(t, client, "events").ID)
	}
	want := make([]string, 0, 5)
	for id := last - 3; id <= end; id++ {
		want = append(want, strconv.FormatInt(id, 10))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("public feed across the change = %v, want each event once in order: %v", got, want)
	}
	var replayed bool
	for _, stmt := range recorder.Statements()[before:] {
		if strings.Contains(stmt, "select e.id, e.issue_key,") && !strings.Contains(stmt, "c.created_at = $4") {
			replayed = true
			break
		}
	}
	if !replayed {
		t.Error("the writer sent the queued frames without reading them again after the access notice")
	}
}
