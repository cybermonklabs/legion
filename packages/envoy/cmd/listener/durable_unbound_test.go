package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// /healthz answers 503 unhealthy once the listener's durable consumer has been recreated
// server-side, because a recreated durable delivers to a fresh inbox while this listener's
// subscription still holds the old one: the listener receives nothing at all. Without this the
// durable still exists, every health surface answers 200 healthy, and delivery to every session
// stops with no signal anywhere that the listener has gone deaf.
func TestHealthzReportsARecreatedDurableUnhealthy(t *testing.T) {
	t.Parallel()
	consumer := "listener-unbound-health"
	client := setupTestNATS(t)
	get := setupUnboundDurableFixture(t, client, consumer, func(msg *natsgo.Msg) { _ = msg.Ack() })
	if code, body := get(); code != http.StatusOK || body["status"] != "healthy" {
		t.Fatalf("before the durable is recreated: /healthz = %d %v, want 200 healthy", code, body)
	}

	recreateListenerDurable(t, client, consumer)

	code, body := get()
	want := "durable consumer unavailable: not bound to this listener's subscription"
	if code != http.StatusServiceUnavailable || body["status"] != "unhealthy" || fmt.Sprint(body["error"]) != want {
		t.Fatalf("with the durable recreated: /healthz = %d %v, want 503 unhealthy with error %q", code, body, want)
	}
}

// bindBoundDurable binds consumer to handler as the listener's start does, then waits until the
// server reports the durable delivering to client's own subscription, the check a rebuild's wait
// makes (awaitDurableBound, durableUnbound). A consumer info read right after the bind can still
// find the durable unbound: a /healthz read did once on CI, failing with "not bound to this
// listener's subscription". Every test that reads /healthz over a freshly bound durable binds it
// here. Each read carries the shared wait's context, so a read the server never answers ends where
// the wait gives up.
func bindBoundDurable(t *testing.T, client *bus.Client, consumer string, handler natsgo.MsgHandler) *natsgo.Subscription {
	t.Helper()
	sub, err := startListenerSubscription(client, consumer, handler)
	if err != nil {
		t.Fatalf("bind the durable: %v", err)
	}
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	ctx, cancel := clock.WithShownDeadline(testwait.Context(t))
	defer cancel()
	testwait.Until(t, "the server to report the durable "+consumer+" bound to this client's subscription", func() (string, bool) {
		info, err := client.JS().ConsumerInfo(bus.Stream, consumer, natsgo.Context(ctx))
		if err != nil {
			return "read the durable: " + err.Error(), false
		}
		if durableUnbound(info, client) {
			return fmt.Sprintf("it delivers to %q (push bound %v), not to this client's %q", info.Config.DeliverSubject, info.PushBound, client.SubSubject()), false
		}
		return "bound", true
	})
	return sub
}

// setupUnboundDurableFixture is the listener a recreated durable or a stalled rewatch is tested
// against, built on client (openHealthzDeps). It returns a get() that serves one /healthz request,
// which is every piece the tests against this listener share.
func setupUnboundDurableFixture(t *testing.T, client *bus.Client, consumer string, handler natsgo.MsgHandler) func() (int, map[string]any) {
	t.Helper()
	return serveHealthz(openHealthzDeps(t, client, consumer, handler))
}

// openHealthzDeps is the listenerDeps /healthz reads, built on client: handler bound to the
// durable, and both registries open with their caches ready. The client is the caller's, so a test
// that needs one of its own, with a clock for the bus's reconnect reporting, connects it and hands
// it over, and the deps are returned for a caller to add what its test reads, such as a role lane.
func openHealthzDeps(t *testing.T, client *bus.Client, consumer string, handler natsgo.MsgHandler) *listenerDeps {
	t.Helper()
	bindBoundDurable(t, client, consumer, handler)
	ctx := testwait.Context(t)
	registry, err := store.Open(ctx, client.Conn, store.WithReplicas(1), store.WithRequestWait(untilGiveUp(t)), store.WithTimerClock(heldToTheGiveUp(t)))
	if err != nil {
		t.Fatalf("open interest registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	if err := registry.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("wait for interest cache: %v", err)
	}
	sessions, err := session.OpenSessionRegistry(ctx, client.Conn, session.WithSessionReplicas(1), session.WithSessionRequestWait(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	if err := sessions.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("wait for session cache: %v", err)
	}
	return holdRouteBounds(&listenerDeps{client: client, registry: registry, sessions: sessions, caches: listenerCaches(registry, sessions, nil), consumer: consumer})
}

// serveHealthz returns a get() that serves one /healthz request over deps, as the listener mounts
// the handler, and answers its status code and decoded body.
func serveHealthz(deps *listenerDeps) func() (int, map[string]any) {
	state := &atomic.Pointer[listenerDeps]{}
	state.Store(deps)
	return func() (int, map[string]any) {
		recorder := httptest.NewRecorder()
		healthzHandler(state, nil).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		var body map[string]any
		_ = json.Unmarshal(recorder.Body.Bytes(), &body)
		return recorder.Code, body
	}
}

// unboundMonitorInterval is the production self-health interval. The test drives each tick
// only after the preceding pass has completed and armed the next one.
const unboundMonitorInterval = 30 * time.Second

// unboundMonitor is a self-health monitor startUnboundDurableMonitor started: terminated is the
// flag its terminate callback sets, probes counts the durable probes it has made, and stop ends it
// and waits for it.
type unboundMonitor struct {
	terminated *atomic.Bool
	probes     *atomic.Int64
	clock      *clocktest.Fake
	stop       func()
}

// startUnboundDurableMonitor runs the self-health monitor over client's durable the way the
// listener does, with the probe and the rebuild both reading consumer, every
// unboundMonitorInterval. Each test keeps only its own logger, handler and assertions.
func startUnboundDurableMonitor(t *testing.T, client *bus.Client, consumer string, logger *logging.Logger, handler natsgo.MsgHandler) unboundMonitor {
	t.Helper()
	caches := []listenerCache{}
	ctx, cancel := context.WithCancel(context.Background())
	monitor := unboundMonitor{terminated: &atomic.Bool{}, probes: &atomic.Int64{}, clock: clocktest.New(time.Unix(0, 0))}
	// The rebind's elapsed-time test stands still, but its retry sleeps still progress.
	bounds := newRelayBounds()
	probe := func() error {
		defer monitor.probes.Add(1)
		return durableProbe(ctx, client, consumer)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		runSelfHealthMonitor(
			ctx,
			monitor.clock,
			logger,
			func() error { return checkSelfHealth(caches, nil, probe) },
			func(err error) bool { return isUnrecoverableSelfHealthFailure(err, client, caches) },
			client.Connected,
			func() error {
				return rebuildListenerDependencies(ctx, bounds, client, caches, probe, consumer, handler, nil)
			},
			func() { monitor.terminated.Store(true) },
			unboundMonitorInterval,
			3,
		)
	}()
	monitor.stop = func() {
		cancel()
		testwait.Receive(t, "the self-health monitor to stop", done)
	}
	t.Cleanup(monitor.stop)
	return monitor
}

// recreateListenerDurable is what `nats consumer rm` then `nats consumer add` does: the same
// durable under the same name and config, delivering to a fresh inbox the listener's live
// subscription knows nothing about.
func recreateListenerDurable(t *testing.T, client *bus.Client, consumer string) {
	t.Helper()
	ctx, cancel := clock.WithShownDeadline(testwait.Context(t))
	defer cancel()
	info, err := client.JS().ConsumerInfo(bus.Stream, consumer, natsgo.Context(ctx))
	if err != nil {
		t.Fatalf("consumer info: %v", err)
	}
	config := info.Config
	if err := client.JS().DeleteConsumer(bus.Stream, consumer, natsgo.Context(ctx)); err != nil {
		t.Fatalf("delete the durable: %v", err)
	}
	config.DeliverSubject = natsgo.NewInbox()
	if _, err := client.JS().AddConsumer(bus.Stream, &config, natsgo.Context(ctx)); err != nil {
		t.Fatalf("recreate the durable: %v", err)
	}
}

// The self-health monitor repairs a durable recreated under the listener: without the rebind, the
// subscription stays attached to the deleted consumer's inbox and every message published after
// the recreation is lost while the listener reports itself healthy.
func TestTheSelfHealthMonitorRebindsARecreatedDurable(t *testing.T) {
	t.Parallel()
	consumer := "listener-unbound-rebind"
	var delivered atomic.Int64
	handler := func(msg *natsgo.Msg) {
		delivered.Add(1)
		_ = msg.Ack()
	}
	client := setupTestNATS(t)
	setupUnboundDurableFixture(t, client, consumer, handler)

	recreateListenerDurable(t, client, consumer)
	if _, err := client.JS().Publish("notifications.github.acme.widgets.push.branch.main", []byte(`{}`)); err != nil {
		t.Fatalf("publish after the recreation: %v", err)
	}

	monitor := startUnboundDurableMonitor(t, client, consumer, logging.New("test"), handler)

	// The repair is a probe that reads the durable unbound twice, its confirming read
	// durableProbeConfirm after the first, then the rebuild's rebind. A monitor that terminated
	// instead makes the delivery impossible, so it ends the wait at once.
	testwait.Until(t, "the message published after the recreation to be delivered", func() (int64, bool) {
		if monitor.terminated.Load() {
			t.Fatal("the monitor terminated the listener instead of rebinding its durable")
		}
		n := delivered.Load()
		if n == 0 {
			if armed := monitor.clock.Armed(); len(armed) > 0 {
				monitor.clock.Set(armed[0])
			}
		}
		return n, n > 0
	})
	if monitor.terminated.Load() {
		t.Fatal("the monitor terminated the listener instead of rebinding its durable")
	}
	ctx, cancel := clock.WithShownDeadline(testwait.Context(t))
	defer cancel()
	info, err := client.JS().ConsumerInfo(bus.Stream, consumer, natsgo.Context(ctx))
	if err != nil {
		t.Fatalf("consumer info after the rebind: %v", err)
	}
	if !info.PushBound || info.Config.DeliverSubject != client.SubSubject() {
		t.Fatalf("after the rebind the durable delivers to %q (push bound %v), want this listener's subscription subject %q", info.Config.DeliverSubject, info.PushBound, client.SubSubject())
	}

	monitor.stop()
}

// boundProbes is how many probes TestABoundDurableNeverFailsItsProbe reads the monitor's log over.
const boundProbes = 15

// A durable that is bound never fails its own probe: the unbound check compares the consumer's
// deliver subject against the live subscription's, so a mistake there would make every healthy
// listener rebuild itself every interval and eventually terminate. The row waits for the monitor's
// boundProbes probes, reading /healthz healthy on every pass of the wait, then stops the monitor,
// whose every probe has logged what it found by then, and reads its log.
func TestABoundDurableNeverFailsItsProbe(t *testing.T) {
	t.Parallel()
	consumer := "listener-unbound-control"
	client := setupTestNATS(t)
	get := setupUnboundDurableFixture(t, client, consumer, func(msg *natsgo.Msg) { _ = msg.Ack() })

	// The monitor logs from its own goroutine, so the buffer the test reads back is guarded.
	logs := &lockedBuffer{}
	monitor := startUnboundDurableMonitor(t, client, consumer, logging.NewWithWriter("test", logs), nil)

	testwait.Until(t, fmt.Sprintf("the monitor to probe the bound durable %d times", boundProbes), func() (int64, bool) {
		if code, body := get(); code != http.StatusOK || body["status"] != "healthy" {
			t.Fatalf("with nothing wrong: /healthz = %d %v, want 200 healthy", code, body)
		}
		n := monitor.probes.Load()
		if n < boundProbes {
			if armed := monitor.clock.Armed(); len(armed) > 0 {
				monitor.clock.Set(armed[0])
			}
		}
		return n, n >= boundProbes
	})
	monitor.stop()

	captured := logs.String()
	if strings.Contains(captured, "self-health probe failed") {
		t.Fatalf("a bound durable failed its probe; the monitor logged: %s", captured)
	}
	if monitor.terminated.Load() {
		t.Fatal("the monitor terminated a listener whose durable was bound throughout")
	}
}
