package api

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire/live"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type heldFirstPage struct {
	client  *socketClient
	before  model.Event
	start   live.LiveEventsStart
	release func(after model.Event)
}

func TestAFirstPageTimesOnlyTheEventCommittedSinceItsSubscription(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		hold func(t *testing.T, rig *timedSocketRig, gate *storetest.StatementGate) heldFirstPage
	}{
		{"resumed while its viewer was read", holdFirstPageForItsViewer},
		{"with no since on a relay still on a replaced log", holdFirstPageForTheNewLog},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			gate := storetest.NewStatementGate()
			rig := &timedSocketRig{clock: clocktest.New(time.Now().UTC().Truncate(time.Microsecond)), registry: metrics.New()}
			rig.liveSocketRig = newLiveSocketRig(t, testServerOptions{
				clock: rig.clock, liveSocketPingClock: clocktest.Held(), liveSocketClock: clocktest.Held(), tracer: gate,
			}, nil)
			rig.delivery = events.NewLiveDelivery(rig.registry, rig.clock)
			rig.served.deps.Events.TimeDeliveries(rig.delivery)
			rig.key = createPlainIssue(t, rig.handler, "LIVE")

			page := test.hold(t, rig, gate)
			rig.clock.Advance(time.Second)
			after := rig.write(t)
			rig.clock.Advance(7 * time.Second)
			page.release(after)
			if start := eventsStart(t, page.client, "feed"); start != page.start {
				t.Fatalf("events_start = %+v, want %+v", start, page.start)
			}
			rig.receive(t, page.client, page.before.ID)
			rig.receive(t, page.client, after.ID)

			untimed := func(reason events.UntimedReason) int {
				return rig.sample(t, events.LiveDeliveryUntimedMetric+`{path="socket",reason="`+string(reason)+`"}`)
			}
			testwait.Until(t, "each frame observed or counted as untimed", func() (int, bool) {
				got := rig.within(t, "+Inf") + untimed(events.UntimedReplay) + untimed(events.UntimedBeforeCommit)
				return got, got == 2
			})
			observed, seconds, replays := rig.within(t, "+Inf"), rig.sample(t, events.LiveDeliveryMetric+`_sum{path="socket"}`), untimed(events.UntimedReplay)
			if observed != 1 || seconds != 7 || replays != 1 {
				t.Errorf("%d frames of %d s in all are observed and %d are untimed replays, want the later event's one of 7 s and the earlier event's one",
					observed, seconds, replays)
			}
		})
	}
}

func holdFirstPageForItsViewer(t *testing.T, rig *timedSocketRig, gate *storetest.StatementGate) heldFirstPage {
	t.Helper()
	relay := rig.served.eventRelay
	subscribeRelay(t, relay)
	since := eventHead(t, rig.database)
	before := rig.write(t)
	rig.clock.Advance(time.Second)

	client := rig.dialBuild(t, "dev", asUser("alice"))
	reading, resume := make(chan struct{}), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(resume) })
	testcleanup.Add(t, letGo)
	rig.served.socketAccess.Invalidate()
	gate.Arm(func(query pgx.TraceQueryStartData) bool {
		return query.SQL == access.VisibleProjectsSQL
	}, func(ctx context.Context, _ *pgx.Conn) {
		close(reading)
		select {
		case <-resume:
		case <-ctx.Done():
		}
	})
	sendEventsSubscribe(t, client, "feed", &since)
	testwait.Receive(t, "the subscription to read its viewer", reading)
	return heldFirstPage{client: client, before: before, start: liveEventsStart("feed", since, true), release: func(after model.Event) {
		t.Helper()
		horizontest.PollInProcess(t, "the relay to publish the event committed since the page subscribed", rig.database, func() bool {
			return relayPublished(relay) >= after.ID
		})
		letGo()
	}}
}

func holdFirstPageForTheNewLog(t *testing.T, rig *timedSocketRig, _ *storetest.StatementGate) heldFirstPage {
	t.Helper()
	relay := rig.served.eventRelay
	reads := holdRelayReads(t, relay)
	subscribeRelay(t, relay)
	reads.hold(t)
	if _, err := rig.database.Pool.Exec(t.Context(), `truncate events restart identity cascade`); err != nil {
		t.Fatalf("reset the event log: %v", err)
	}
	unbroken := rig.write(t)
	if _, err := rig.database.Pool.Exec(t.Context(), `select nextval('events_id_seq')`); err != nil {
		t.Fatalf("draw an event id: %v", err)
	}
	before := rig.write(t)
	rig.clock.Advance(time.Second)

	client := rig.dialBuild(t, "dev", asUser("alice"))
	sendEventsSubscribe(t, client, "feed", nil)
	testwait.Until(t, "the subscription to join the relay still on the replaced log", func() (int, bool) {
		subscribers := relaySubscribers(relay)
		return subscribers, subscribers == 2
	})
	return heldFirstPage{client: client, before: before, start: liveEventsStart("feed", unbroken.ID, false), release: func(model.Event) {
		reads.release()
	}}
}
