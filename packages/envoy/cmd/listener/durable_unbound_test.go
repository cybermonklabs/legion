package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// /healthz on the pod receiving the durable answers 503 unhealthy once the durable has been
// recreated server-side, because a recreated durable delivers to a fresh inbox while this pod's
// subscription still holds the old one: the pod receives nothing at all. Without this the durable
// still exists, every health surface answers 200 healthy, and delivery to every session stops
// with no signal anywhere that the listener has gone deaf.
func TestHealthzReportsARecreatedDurableUnhealthy(t *testing.T) {
	// Not parallel: its test lease lapses if one renewal is 300 ms late.
	rig, get := setupUnboundDurableFixture(t, "unbound-health", func(_ context.Context, msg *natsgo.Msg) { _ = msg.Ack() })
	if code, body := get(); code != http.StatusOK || body["status"] != "healthy" || body["role"] != "active" {
		t.Fatalf("before the durable is recreated: /healthz = %d %v, want 200 healthy, role active", code, body)
	}

	recreateListenerDurable(t, rig.client, rig.consumer)

	code, body := get()
	want := "durable consumer unavailable: not bound to this listener's subscription"
	if code != http.StatusServiceUnavailable || body["status"] != "unhealthy" || fmt.Sprint(body["error"]) != want {
		t.Fatalf("with the durable recreated: /healthz = %d %v, want 503 unhealthy with error %q", code, body, want)
	}
}

// setupUnboundDurableFixture is the pod a recreated durable or a stalled rewatch is tested
// against: machineID's lease holder receiving the durable into handle, and a get() that serves
// one /healthz request over it (healthzFor), which is every piece the tests in this file share.
// The options are the pod's bus client's, so a test that needs a clock for the bus's reconnect
// reporting (bus.WithReconnectErrClock) hands it in here.
func setupUnboundDurableFixture(t *testing.T, machineID string, handle durableHandler, options ...bus.ConnectOption) (*receiverRig, func() (int, map[string]any)) {
	t.Helper()
	rig := startReceiverRig(t, testnats.URL(t), machineID, "pod-a", handle, testReceiveTiming(), testLeaseTiming(), options...)
	rig.awaitState(t, receiveActive, 10*time.Second)
	return rig, healthzFor(t, rig.client, rig.receiver)
}

// healthzFor opens the listenerDeps /healthz reads over client and receiver (openHealthzDeps),
// subscribes client's role lane and makes it the deps' role lane, and returns a get() that serves
// one /healthz request over them (healthzOver), as main's listenerDeps would.
func healthzFor(t *testing.T, client *bus.Client, receiver *durableReceiver) func() (int, map[string]any) {
	t.Helper()
	deps := openHealthzDeps(t, client, receiver)
	subscribeRoleLane(t, client)
	deps.roleLane = client
	return healthzOver(deps)
}

// openHealthzDeps is the listenerDeps /healthz reads, built on client and receiver: both
// registries open with their caches ready. The client's connection is marked as a fixture's
// (bustest.Fixture), so the registries create their buckets. The deps are returned for a caller
// to add what its test reads, such as a role lane.
func openHealthzDeps(t *testing.T, client *bus.Client, receiver *durableReceiver) *listenerDeps {
	t.Helper()
	ctx := testwait.Context(t)
	registry, err := store.Open(ctx, bustest.Fixture(client.Conn), store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open interest registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	if err := registry.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("wait for interest cache: %v", err)
	}
	sessions, err := session.OpenSessionRegistry(ctx, client.Conn, session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	if err := sessions.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("wait for session cache: %v", err)
	}
	return &listenerDeps{client: client, registry: registry, sessions: sessions, caches: listenerCaches(registry, sessions, nil, nil), receiver: receiver}
}

// healthzOver returns a get() that serves one /healthz request over deps (serveHealthz).
func healthzOver(deps *listenerDeps) func() (int, map[string]any) {
	state := &atomic.Pointer[listenerDeps]{}
	state.Store(deps)
	return func() (int, map[string]any) { return serveHealthz(state) }
}

// unboundMonitorInterval is the tick of the self-health monitor startUnboundDurableMonitor runs:
// the test's own, as main passes the monitor its own. Each tick is one probe, and every row here
// waits for the probes or the repair it reads, so the tick only paces them.
const unboundMonitorInterval = 10 * time.Millisecond

// unboundMonitor is a self-health monitor startUnboundDurableMonitor started: terminated is the
// flag its terminate callback sets, probes counts the durable probes it has made, and stop ends it
// and waits for it.
type unboundMonitor struct {
	terminated *atomic.Bool
	probes     *atomic.Int64
	stop       func()
}

// startUnboundDurableMonitor runs the self-health monitor over the rig's durable the way the
// listener does, with the probe and the rebuild both the receive loop's, every
// unboundMonitorInterval. Each test keeps only its own logger, handler and assertions.
func startUnboundDurableMonitor(t *testing.T, rig *receiverRig, logger *logging.Logger) unboundMonitor {
	t.Helper()
	caches := []listenerCache{}
	ctx, cancel := context.WithCancel(context.Background())
	monitor := unboundMonitor{terminated: &atomic.Bool{}, probes: &atomic.Int64{}}
	probe := func() error {
		defer monitor.probes.Add(1)
		return rig.receiver.probe(ctx)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		runSelfHealthMonitor(
			ctx,
			clock.Real(),
			logger,
			func() error { return checkSelfHealth(caches, nil, probe) },
			func(err error) bool { return isUnrecoverableSelfHealthFailure(err, rig.client, caches) },
			rig.client.Connected,
			func() error {
				return rebuildListenerDependencies(ctx, rig.client, caches, probe, rig.receiver.resubscribe)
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

// The self-health monitor repairs a durable recreated under the holder: without the resubscribe,
// the subscription stays on the deleted consumer's inbox and every message published after the
// recreation is lost while the listener reports itself healthy.
func TestTheSelfHealthMonitorResubscribesARecreatedDurable(t *testing.T) {
	// Not parallel: its test lease lapses if one renewal is 300 ms late.
	handle, received := recordingHandler()
	rig, _ := setupUnboundDurableFixture(t, "unbound-resubscribe", handle)

	recreateListenerDurable(t, rig.client, rig.consumer)
	publishDurable(t, rig.client, "after the recreation")

	monitor := startUnboundDurableMonitor(t, rig, logging.New("test"))

	// The repair is a probe that reads the durable unbound twice, its confirming read
	// durableProbeConfirm after the first, then the rebuild's resubscribe.
	if message := awaitReceived(t, received, listenerWaitBound(t), "the message published after the recreation"); message.data != "after the recreation" {
		t.Fatalf("delivered %q", message.data)
	}
	if monitor.terminated.Load() {
		t.Fatal("the monitor terminated the listener instead of resubscribing its durable")
	}
	ctx, cancel := clock.WithShownDeadline(testwait.Context(t))
	defer cancel()
	info, err := rig.client.JS().ConsumerInfo(bus.Stream, rig.consumer, natsgo.Context(ctx))
	if err != nil {
		t.Fatalf("consumer info after the resubscribe: %v", err)
	}
	if report := rig.receiver.report(); !report.SubscriptionValid || info.Config.DeliverSubject != report.Subject {
		t.Fatalf("after the resubscribe the durable delivers to %q, want this listener's subscription subject %q (valid %v)", info.Config.DeliverSubject, report.Subject, report.SubscriptionValid)
	}

	monitor.stop()
}

// boundProbes is how many probes TestABoundDurableNeverFailsItsProbe reads the monitor's log over.
const boundProbes = 15

// A durable that is received never fails its own probe: the check compares the consumer's deliver
// subject against the live subscription's, so a mistake there would make every healthy holder
// resubscribe every interval and eventually terminate. The row waits for the monitor's
// boundProbes probes, reading /healthz healthy on every pass of the wait, then stops the monitor,
// whose every probe has logged what it found by then, and reads its log.
func TestABoundDurableNeverFailsItsProbe(t *testing.T) {
	// Not parallel: its test lease lapses if one renewal is 300 ms late.
	rig, get := setupUnboundDurableFixture(t, "unbound-control", func(_ context.Context, msg *natsgo.Msg) { _ = msg.Ack() })

	// The monitor logs from its own goroutine, so the buffer the test reads back is guarded.
	logs := &lockedBuffer{}
	monitor := startUnboundDurableMonitor(t, rig, logging.NewWithWriter("test", logs))

	testwait.Until(t, fmt.Sprintf("the monitor to probe the bound durable %d times", boundProbes), func() (int64, bool) {
		if code, body := get(); code != http.StatusOK || body["status"] != "healthy" {
			t.Fatalf("with nothing wrong: /healthz = %d %v, want 200 healthy", code, body)
		}
		n := monitor.probes.Load()
		return n, n >= boundProbes
	})
	monitor.stop()

	captured := logs.String()
	if strings.Contains(captured, "self-health probe failed") {
		t.Fatalf("a received durable failed its probe; the monitor logged: %s", captured)
	}
	if monitor.terminated.Load() {
		t.Fatal("the monitor terminated a listener whose durable was received throughout")
	}
}
