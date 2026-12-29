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
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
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
	defer tx.Rollback(ctx)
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
