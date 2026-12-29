package api

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

type commitTimesTo struct{ *events.LiveDelivery }

func (to commitTimesTo) Exec(_ context.Context, _ string, args ...any) (pgconn.CommandTag, error) {
	for _, payload := range args[0].([]string) {
		to.Heard(payload)
	}
	return pgconn.CommandTag{}, nil
}

func (rig *timedSocketRig) rename(t *testing.T) int64 {
	t.Helper()
	before := eventHead(t, rig.database)
	renameIssue(t, rig.handler, rig.key, "Timed from its own commit")
	rig.delivery.SendLast(context.Background(), commitTimesTo{rig.delivery})
	after := eventHead(t, rig.database)
	var written int
	if err := rig.database.Pool.QueryRow(context.Background(), `select count(*) from events where id > $1`, before).Scan(&written); err != nil || written != 1 {
		t.Fatalf("the rename wrote %d events, %v, want one", written, err)
	}
	return after
}

func (rig *timedSocketRig) begin(t *testing.T, key string) (event model.Event, commit func()) {
	t.Helper()
	ctx, broker := context.Background(), rig.served.deps.Events
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	event, err = broker.Append(ctx, tx, model.Event{
		IssueKey: new(key), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Message{ID: uuid.NewString(), IssueKey: new(key), Body: "Timed."},
	})
	if err != nil {
		t.Fatalf("append: %v", err)
	}
	return event, func() {
		t.Helper()
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit: %v", err)
		}
		broker.Publish(event)
		rig.delivery.SendLast(ctx, commitTimesTo{rig.delivery})
	}
}

func TestAPageTimesOnlyTheEventsCommittedSinceItSubscribed(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name                           string
		earlierIDLater                 bool
		wantObserved, wantWithin1500ms int
	}{
		{"an event committed before the second page", false, 1, 0},
		{"an earlier id committed after the second page", true, 3, 2},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			rig := newTimedSocketRig(t)
			other := createPlainIssue(t, rig.handler, "LATE")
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
			open := func() *socketClient {
				client := rig.openBuild(t, gws.DefaultDialer, "dev", asUser("alice")).read()
				subscribeEvents(t, client, "feed", nil)
				return client
			}

			first := open()
			holding.Store(true)
			var want []int64
			commitLate := func() {}
			if test.earlierIDLater {
				var late model.Event
				late, commitLate = rig.begin(t, other)
				want = append(want, late.ID)
			}
			want = append(want, rig.rename(t))
			testwait.Receive(t, "the relay to begin its read of the event", reading)
			rig.clock.Advance(time.Second)
			second := open()
			rig.clock.Advance(time.Second)
			commitLate()
			rig.clock.Advance(time.Second)
			holding.Store(false)
			close(release)
			for _, client := range []*socketClient{first, second} {
				for _, id := range want {
					rig.receive(t, client, id)
				}
			}

			replays := func() int {
				return rig.sample(t, events.LiveDeliveryUntimedMetric+`{path="socket",reason="replay"}`)
			}
			testwait.Until(t, "each frame observed or counted as untimed", func() (int, bool) {
				got := rig.within(t, "+Inf") + replays()
				return got, got == 2*len(want)
			})
			if all, fast, replayed := rig.within(t, "+Inf"), rig.within(t, "1.5"), replays(); all != test.wantObserved || fast != test.wantWithin1500ms || replayed != 1 {
				t.Errorf("%d frames are observed, %d of them within 1.5 s, and %d are untimed replays, want %d, %d and the second page's one",
					all, fast, replayed, test.wantObserved, test.wantWithin1500ms)
			}
		})
	}
}
