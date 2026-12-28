//go:build testhooks

package main

import (
	"context"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func newProductionCounterRig(t *testing.T, client *bus.Client) *productionCounterRig {
	t.Helper()
	start := time.Now().Truncate(time.Millisecond)
	r := &productionCounterRig{start: start, met: metrics.New(), stamp: clocktest.New(start), interestTimers: clocktest.New(start), knownTimers: clocktest.New(start), interestWrites: &bucketWriteProbe{}, knownWrites: &bucketWriteProbe{}, sessionWrites: &bucketWriteProbe{}}
	r.counters = newProductionCheckCounters(r.met)
	r.client = client
	if r.client == nil {
		r.client = setupPublishTestClient(t)
	}
	r.harness = newListenerDeliveryHarnessAt(t, r.client, r.stamp.Now, []store.OpenOption{
		store.WithTimerClock(r.interestTimers),
		store.WithReaperCounters(r.counters.reaper()),
		store.WithBucketWrap(r.interestWrites.wrap),
	}, session.WithSessionBucketWrap(r.sessionWrites.wrap))
	r.knownClock = &stopReportingClock{Clock: r.knownTimers, stopped: make(chan time.Duration, 32)}
	r.known = openKnownSessionsOn(t, r.client.Conn, r.stamp.Now,
		session.WithKnownSessionTimers(r.knownClock),
		session.WithKnownSessionCounters(r.counters.knownSessions()),
		session.WithKnownSessionBucketWrap(r.knownWrites.wrap),
		session.WithKnownSessionTouches(session.KnownSessionTouches{Sessions: func() []session.ListedSession {
			return []session.ListedSession{{SessionID: "ses_counter", UpdatedAt: r.stamp.Now().UnixMilli()}}
		}, Ready: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }}))
	var err error
	r.interests, err = r.client.JS().KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatal(err)
	}
	r.knownRows, err = r.client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	r.sessions, err = r.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	r.knownTimers.AwaitArmedAt(t, "the known store's hourly ticker", start.Add(time.Hour))
	return r
}

func (r *productionCounterRig) registrationDeps(t *testing.T) *listenerDeps {
	t.Helper()
	delivery, err := connectSessionDelivery([]string{r.client.Conn.ConnectedUrl()}, bus.SessionConsumerInactiveThreshold, r.client, logging.NewWithWriter("test", io.Discard), heldClient(t)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(delivery.close)
	awaitConsumerDeletesAtEnd(t, delivery)
	delivery.relay = &recordingRelay{}
	d := onStillClock(&listenerDeps{client: r.client, registry: r.harness.registry, sessions: r.harness.sessions, known: r.known, consumers: delivery, delivery: &r.harness.config, checkCounters: r.counters}, clocktest.New(r.start))
	d.consumers.checkCounters = r.counters
	return d
}

func newCounterTermRig(t *testing.T, owns bool) *termWeightRig {
	t.Helper()
	client, _ := recordSizeBus(t, 0)
	r := &termWeightRig{productionCounterRig: newProductionCounterRig(t, client)}
	r.deps = r.registrationDeps(t)
	r.deps.consumers.rewrites = newSessionRewrites(r.harness.sessions, clocktest.New(r.start), r.counters.SessionConsumerRepairRewrites, logging.NewWithWriter("test", io.Discard))
	t.Cleanup(func() {
		r.deps.consumers.rewrites.stopping()
		r.deps.consumers.rewrites.close()
		r.deps.consumers.rewrites.await(testwait.Context(t))
	})
	r.routes = http.NewServeMux()
	registerV1Routes(r.routes, r.deps, "test-machine", logging.NewWithWriter("test", io.Discard))
	if owns {
		ownTermWeightRig(t, r)
	}
	return r
}

func ownTermWeightRig(t *testing.T, r *termWeightRig) {
	t.Helper()
	relays, err := startSessionRelays(r.deps.consumers, r.harness.config, nil)
	if err != nil {
		t.Fatal(err)
	}
	relays.clock = clocktest.New(r.start)
	t.Cleanup(func() {
		testwait.Returns(t, "the counter rig's session relays to stop", func() { relays.stop(testwait.Context(t)) })
	})
	relays.setOwned(true)
}
