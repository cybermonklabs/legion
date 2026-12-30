package api

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type timedSocketRig struct {
	*liveSocketRig
	clock    *clocktest.Fake
	registry *metrics.Registry
	delivery *events.LiveDelivery
	key      string
}

func newTimedSocketRig(t *testing.T) *timedSocketRig {
	t.Helper()
	clock := clocktest.Held()
	rig := &timedSocketRig{clock: clock, registry: metrics.New()}
	rig.liveSocketRig = newLiveSocketRig(t, testServerOptions{
		clock: clock, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(),
	}, nil)
	rig.delivery = events.NewLiveDelivery(rig.registry, clock)
	rig.served.deps.Events.TimeDeliveries(rig.delivery)
	rig.key = createPlainIssue(t, rig.handler, "LIVE")
	return rig
}

func (rig *timedSocketRig) committed(t *testing.T, ids ...int64) {
	t.Helper()
	rows, err := rig.database.Pool.Query(t.Context(), `select id, created_at from events where id = any($1)`, ids)
	if err != nil {
		t.Fatalf("read the events' created_at: %v", err)
	}
	var id int64
	var created time.Time
	if _, err := pgx.ForEachRow(rows, []any{&id, &created}, func() error {
		rig.delivery.Heard(fmt.Sprintf("[[%d,%d,%d]]", rig.clock.Now().UnixMicro(), id, created.UnixMicro()))
		return nil
	}); err != nil {
		t.Fatalf("read the events' created_at: %v", err)
	}
}

func (rig *timedSocketRig) write(t *testing.T) model.Event {
	t.Helper()
	ctx, broker := context.Background(), rig.served.deps.Events
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	event, err := broker.Append(ctx, tx, model.Event{
		IssueKey: new(rig.key), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: uuid.NewString(), IssueKey: new(rig.key), Body: "Timed."},
	})
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	rig.committed(t, event.ID)
	broker.Publish(event)
	return event
}

func (rig *timedSocketRig) sample(t *testing.T, name string) int {
	t.Helper()
	text := string(rig.registry.Text(events.LiveDeliveryMetric, events.LiveDeliveryUntimedMetric))
	for line := range strings.SplitSeq(text, "\n") {
		if value, found := strings.CutPrefix(line, name+" "); found {
			count, err := strconv.Atoi(value)
			if err != nil {
				t.Fatalf("the sample %q: %v", line, err)
			}
			return count
		}
	}
	return 0
}

func (rig *timedSocketRig) within(t *testing.T, le string) int {
	t.Helper()
	return rig.sample(t, events.LiveDeliveryMetric+`_bucket{path="socket",le="`+le+`"}`)
}

func (rig *timedSocketRig) awaitObserved(t *testing.T, what string, want int) {
	t.Helper()
	testwait.Until(t, what, func() (int, bool) { got := rig.within(t, "+Inf"); return got, got >= want })
}

func (rig *timedSocketRig) receive(t *testing.T, client *socketClient, want int64) {
	t.Helper()
	if frame := eventFeedEvent(t, client, "feed"); frame.ID != strconv.FormatInt(want, 10) {
		t.Fatalf("the feed sent event %s, want %d", frame.ID, want)
	}
}

func TestALiveFrameIsTimedFromItsEventsCommit(t *testing.T) {
	t.Parallel()
	rig := newTimedSocketRig(t)
	var holding atomic.Bool
	reading, release := make(chan struct{}, 1), make(chan struct{})
	rig.served.eventRelay.aroundRead = func() func() {
		if holding.Load() {
			select {
			case reading <- struct{}{}:
			default:
			}
			<-release
		}
		return nil
	}
	open := func(since *int64) *socketClient {
		client := rig.openBuild(t, gws.DefaultDialer, "dev", asUser("alice")).read()
		subscribeEvents(t, client, "feed", since)
		return client
	}

	first := open(nil)
	holding.Store(true)
	slow := rig.write(t)
	testwait.Receive(t, "the relay to begin its read of the slow event", reading)
	rig.clock.Advance(7 * time.Second)
	holding.Store(false)
	close(release)
	rig.receive(t, first, slow.ID)
	rig.awaitObserved(t, "the slow frame's observation", 1)
	if all, finite, under := rig.within(t, "+Inf"), rig.within(t, "60"), rig.within(t, "5"); all != 1 || finite != 1 || under != 0 {
		t.Fatalf("the frame held for 7 s: %d observations, %d within 60 s and %d within 5 s, want one above 5 s", all, finite, under)
	}

	second := open(new(slow.ID - 1))
	rig.receive(t, second, slow.ID)
	fast := rig.write(t)
	rig.receive(t, first, fast.ID)
	rig.receive(t, second, fast.ID)
	testwait.Until(t, "the fast frame's observation on each socket", func() (int, bool) { got := rig.within(t, "5"); return got, got >= 2 })
	if all := rig.within(t, "+Inf"); all != 3 {
		t.Errorf("%d observations, want 3: the slow frame, and the fast one on each socket, but not the replayed one", all)
	}
	if got := rig.sample(t, events.LiveDeliveryUntimedMetric+`{path="socket",reason="replay"}`); got != 1 {
		t.Errorf("%d frames are counted as untimed replays, want 1", got)
	}
}

func TestTheFramesOfASlowSocketAreTimedHoweverTheyReachIt(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		behind func(t *testing.T, rig *timedSocketRig, socket *liveSocket) []int64
	}{
		{"queued under an access that a change ended", func(t *testing.T, rig *timedSocketRig, socket *liveSocket) []int64 {
			event := rig.write(t)
			testwait.Until(t, "the frame queued behind the held writer", func() (int, bool) { return len(socket.stream), len(socket.stream) == 1 })
			rig.served.socketAccess.Invalidate()
			return []int64{event.ID}
		}},
		{"read from the event log after a relay drop", func(t *testing.T, rig *timedSocketRig, _ *liveSocket) []int64 {
			before := eventHead(t, rig.database)
			head := seedEvents(t, rig.database, rig.key, liveSocketStream+2*liveEventsBuffer, 0)
			var ids []int64
			for id := before + 1; id <= head; id++ {
				ids = append(ids, id)
			}
			rig.committed(t, ids...)
			horizontest.PollInProcess(t, "the relay drops the subscription that fell behind", rig.database, func() bool {
				return relaySubscribers(rig.served.eventRelay) == 0
			})
			return ids
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := newTimedSocketRig(t)
			writer := newIdleWriterHold(t)
			rig.served.liveWriterBeforePick = writer.beforePick
			client := rig.openBuild(t, gws.DefaultDialer, "dev", asUser("alice")).read()
			subscribeEvents(t, client, "feed", nil)
			socket := rig.sockets(t, 1)[0]
			writer.holdNext()
			fast := rig.write(t)
			rig.receive(t, client, fast.ID)
			writer.waitHeld(t)

			late := test.behind(t, rig, socket)
			rig.clock.Advance(7 * time.Second)
			writer.release()
			for _, id := range late {
				rig.receive(t, client, id)
			}
			rig.awaitObserved(t, "an observation of each frame", len(late)+1)
			if all, slow := rig.within(t, "+Inf"), rig.within(t, "7.5")-rig.within(t, "5"); all != len(late)+1 || slow != len(late) {
				t.Errorf("%d observations, %d of them between 5 and 7.5 s, want %d and %d", all, slow, len(late)+1, len(late))
			}
			if got := rig.sample(t, events.LiveDeliveryUntimedMetric+`{path="socket",reason="replay"}`); got != 0 {
				t.Errorf("%d frames are counted as untimed, want none", got)
			}
		})
	}
}

func TestARecordedResultIsTimedFromItsCommitWhileGitHubIsAsked(t *testing.T) {
	t.Parallel()
	handler, database, served, fake := readThroughGitHub(t, "acme/widgets")
	issue := issueInRepository(t, handler, "RESB", "acme/widgets", "Timed from its commit")
	uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", twoChecks)
	committed := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	clock := clocktest.New(committed)
	delivery := events.NewLiveDelivery(metrics.New(), clock)
	served.deps.Events.TimeDeliveries(delivery)
	fake.answers(func(string, string) string {
		clock.Advance(7 * time.Second)
		return "[]"
	})
	if recorded := recordResult(t, handler, issue.Key, resultBody("k1", "pass", headCommit, nil)); recorded.Code != http.StatusCreated {
		t.Fatalf("record: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	if !clock.Now().After(committed) {
		t.Fatal("GitHub was not asked, so nothing here is tested")
	}
	var id int64
	if err := database.Pool.QueryRow(t.Context(), `select id from events where type = 'result.recorded'`).Scan(&id); err != nil {
		t.Fatalf("read the result's event: %v", err)
	}
	times := storetest.CommitTimes{}
	delivery.SendLast(t.Context(), times)
	if got := times[id]; !got.Equal(committed) {
		t.Errorf("the result's event is timed at %v, want its commit at %v", got, committed)
	}
}

func tickingDelivery() *events.LiveDelivery {
	var second atomic.Int64
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	return events.NewLiveDelivery(metrics.New(), clocktest.WithNow(clocktest.New(start), func() time.Time {
		return start.Add(time.Duration(second.Add(1)) * time.Second)
	}))
}

func TestAPostsEndAndItsCommentShareOneCommitTime(t *testing.T) {
	t.Parallel()
	rig := newPostRig(t)
	post := rig.seed(t, listenerwire.DispatchPostComment)
	rig.endKept(t, post, false)
	delivery := tickingDelivery()
	rig.server.deps.Events.TimeDeliveries(delivery)
	requireRelayed(t, rig.server, post.ID)
	if comments := undeliveredComments(t, rig.database); len(comments) != 1 {
		t.Fatalf("the relay left the undelivered comments %q, want one", comments)
	}
	times := storetest.CommitTimes{}
	delivery.SendLast(t.Context(), times)
	distinct := map[time.Time]bool{}
	for _, at := range times {
		distinct[at] = true
	}
	if len(times) < 2 || len(distinct) != 1 {
		t.Errorf("the attempt's receipt and the comment of one commit are timed %v, want at least two events at one time", times)
	}
}

func TestAnOutageIssueAndItsCommentShareOneCommitTime(t *testing.T) {
	t.Parallel()
	rig := newOutageRig(t)
	delivery := tickingDelivery()
	rig.served.deps.Events.TimeDeliveries(delivery)
	if response := rig.send(t, "one-commit", outageJoin(1, 61, "A/x", "launch refused")); response.Code != http.StatusOK {
		t.Fatalf("open the outage issue: %d %s", response.Code, response.Body.String())
	}
	times := storetest.CommitTimes{}
	delivery.SendLast(t.Context(), times)
	var issue, comment int64
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select (select id from events where type = 'issue.created'), (select id from events where type = 'comment.created')
	`).Scan(&issue, &comment); err != nil {
		t.Fatalf("read the outage issue's events: %v", err)
	}
	if times[issue].IsZero() || !times[issue].Equal(times[comment]) {
		t.Errorf("the issue's event %d and the comment's %d of one commit are timed %v, want one time", issue, comment, times)
	}
}

type commitObservationKey struct{}
type observedCommitKey struct{}

type commitObservationContext struct {
	context.Context
	recorderKey any
	clock       *clocktest.Fake
	delay       time.Duration
	committed   atomic.Bool
	observed    atomic.Bool
}

func (c *commitObservationContext) Value(key any) any {
	if key == (commitObservationKey{}) {
		return c
	}
	if c.recorderKey == nil {
		c.recorderKey = key
	}
	if key == c.recorderKey && c.committed.Load() && c.observed.CompareAndSwap(false, true) {
		c.clock.Advance(c.delay)
	}
	return c.Context.Value(key)
}

type commitObservationTrace struct{}

func (commitObservationTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.EqualFold(strings.TrimSpace(data.SQL), "commit") {
		if observed, _ := ctx.Value(commitObservationKey{}).(*commitObservationContext); observed != nil {
			return context.WithValue(ctx, observedCommitKey{}, observed)
		}
	}
	return ctx
}

func (commitObservationTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if observed, _ := ctx.Value(observedCommitKey{}).(*commitObservationContext); observed != nil && data.Err == nil {
		observed.committed.Store(true)
	}
}

func observeCommittedRequest(t *testing.T, served *server, fake *clocktest.Fake, delay time.Duration, method, pattern string) (http.Handler, *commitObservationContext) {
	t.Helper()
	observed := &commitObservationContext{clock: fake, delay: delay}
	for _, route := range served.routes() {
		if route.Method != method || route.Pattern != pattern {
			continue
		}
		handle := route.Handler
		route.Handler = func(w http.ResponseWriter, r *http.Request) {
			observed.Context = r.Context()
			accesslog.Caller(observed)
			handle(w, r.WithContext(observed))
		}
		mux := http.NewServeMux()
		mux.HandleFunc(method+" "+pattern, served.routeHandler(route))
		return mux, observed
	}
	t.Fatalf("the route table has no %s %s", method, pattern)
	return nil, nil
}

func requireCommitBeforeObservation(t *testing.T, database *store.Store, delivery *events.LiveDelivery, observed *commitObservationContext, committed time.Time, eventTypes ...string) {
	t.Helper()
	if !observed.committed.Load() || !observed.observed.Load() {
		t.Fatal("the request did not reach its observer after a successful commit")
	}
	times := storetest.CommitTimes{}
	delivery.SendLast(t.Context(), times)
	for _, eventType := range eventTypes {
		var id int64
		if err := database.Pool.QueryRow(t.Context(), `select id from events where type = $1 order by id desc limit 1`, eventType).Scan(&id); err != nil {
			t.Fatalf("read the %s event: %v", eventType, err)
		}
		if got := times[id]; !got.Equal(committed) {
			t.Errorf("the %s event is timed at %v, want its commit at %v before the observer ended at %v", eventType, got, committed, observed.clock.Now())
		}
	}
}

func TestAnAcceptanceIsTimedBeforeItsPostCommitObserver(t *testing.T) {
	t.Parallel()
	for _, delay := range []time.Duration{0, 7 * time.Second} {
		t.Run(delay.String(), func(t *testing.T) {
			t.Parallel()
			live := true
			var sent []map[string]any
			listener := sessionListener(t, &live, &sent)
			testcleanup.Add(t, listener.Close)
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{
				envoyURL: listener.URL, relay: true, metrics: metrics.New(), tracer: commitObservationTrace{},
			})
			response := postAgentMessage(t, handler, "s1", map[string]any{"body": "Ready?", "delivery": "aside"}, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("send the message: %d %s", response.Code, response.Body.String())
			}
			message := decodeBody[model.Message](t, response)
			awaitIntentsSettled(t, database, message.ID)
			committed := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
			fake := clocktest.New(committed)
			delivery := events.NewLiveDelivery(metrics.New(), fake)
			served.deps.Events.TimeDeliveries(delivery)
			accept, observed := observeCommittedRequest(t, served, fake, delay, http.MethodPost, "/api/v1/messages/{id}/deliveries/{attempt}/accept")
			accepted := acceptDelivery(t, accept, message.ID, 1, "s1")
			if accepted.Code != http.StatusOK {
				t.Fatalf("accept the message: %d %s", accepted.Code, accepted.Body.String())
			}
			requireCommitBeforeObservation(t, database, delivery, observed, committed, "message.accepted")
			before := len(acceptedEvents(t, database, message.ID))
			refused := acceptDelivery(t, handler, message.ID, 1, "s1")
			if refused.Code != http.StatusConflict || len(acceptedEvents(t, database, message.ID)) != before {
				t.Fatalf("repeat acceptance: %d %s; want a conflict with no new acceptance", refused.Code, refused.Body.String())
			}
		})
	}
}

func TestInboxMarksAreTimedBeforeTheirPostCommitObserver(t *testing.T) {
	t.Parallel()
	for _, form := range []string{"dismiss", "items", "mixed items", "item", "filter dismiss", "filter restore"} {
		t.Run(form, func(t *testing.T) {
			t.Parallel()
			for _, delay := range []time.Duration{0, 7 * time.Second} {
				t.Run(delay.String(), func(t *testing.T) {
					t.Parallel()
					handler, database, _, served := newRegisteredTestServer(t, testServerOptions{tracer: commitObservationTrace{}})
					key := createPlainIssue(t, handler, "MARK")
					thread := seedUnreadThread(t, handler, "/api/v1/issues/"+key+"/comments", "Ready?")
					method, pattern, path := http.MethodPatch, "/api/v2/me/marks", "/api/v2/me/marks"
					version := threadRowWrites(t, database, "alice", thread).version
					item := map[string]any{"kind": "thread", "id": thread, "dismissed": true, "version": version}
					body := map[string]any{"items": []map[string]any{item}}
					eventTypes := []string{"user_thread_state.updated"}
					switch form {
					case "dismiss":
						method, pattern, path = http.MethodPost, "/api/v1/me/inbox/dismiss", "/api/v1/me/inbox/dismiss"
						body = dismissBody(t, database, "alice", []string{inboxDismissReplyPrefix + thread})
					case "mixed items":
						body = map[string]any{"items": []map[string]any{item, {"kind": "issue", "id": key, "pinned": true}}}
						eventTypes = append(eventTypes, "user_state.updated")
					case "item":
						pattern, path = "/api/v2/me/marks/{kind}/{id}", "/api/v2/me/marks/thread/"+thread
						body = map[string]any{"dismissed": true, "version": version}
					case "filter dismiss":
						body = map[string]any{"filter": map[string]any{"project": []string{"MARK"}}, "set": map[string]any{
							"dismissed_through": databaseNow(t, database.Pool).Format(time.RFC3339Nano),
						}}
					case "filter restore":
						dismissRows(t, handler, database, "alice", inboxDismissReplyPrefix+thread)
						body = map[string]any{"filter": map[string]any{"project": []string{"MARK"}}, "set": map[string]any{"dismissed": false}}
					}
					committed := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
					fake := clocktest.New(committed)
					delivery := events.NewLiveDelivery(metrics.New(), fake)
					served.deps.Events.TimeDeliveries(delivery)
					marks, observed := observeCommittedRequest(t, served, fake, delay, method, pattern)
					response := dispatchRequest(t, marks, method, path, body, "alice")
					if response.Code != http.StatusOK {
						t.Fatalf("write %s: %d %s", form, response.Code, response.Body.String())
					}
					dismissed := threadDismissal(t, database, "alice", thread) != nil
					if dismissed != (form != "filter restore") {
						t.Fatalf("the %s write left dismissed=%t", form, dismissed)
					}
					requireCommitBeforeObservation(t, database, delivery, observed, committed, eventTypes...)
				})
			}
		})
	}
}
