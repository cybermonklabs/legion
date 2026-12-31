package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

func TestHealthzReportsARecreatedDurableUnhealthy(t *testing.T) {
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

func setupUnboundDurableFixture(t *testing.T, machineID string, handle durableHandler, options ...bus.ConnectOption) (*receiverRig, func() (int, map[string]any)) {
	t.Helper()
	rig := startReceiverRigOnHeldLeaseClock(t, testnats.URL(t), machineID, "pod-a", handle, testReceiveTiming(), productionLeaseConfig(), options...)
	rig.awaitState(t, receiveActive, 10*time.Second)
	return rig, healthzFor(t, rig.client, rig.receiver)
}

func healthzFor(t *testing.T, client *bus.Client, receiver *durableReceiver) func() (int, map[string]any) {
	t.Helper()
	deps := openHealthzDeps(t, client, receiver)
	subscribeRoleLane(t, client)
	deps.roleLane = client
	return healthzOver(deps)
}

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

func healthzOver(deps *listenerDeps) func() (int, map[string]any) {
	state := &atomic.Pointer[listenerDeps]{}
	state.Store(deps)
	return func() (int, map[string]any) { return serveHealthz(state) }
}

const unboundMonitorInterval = 10 * time.Millisecond

type unboundMonitor struct {
	terminated *atomic.Bool
	probes     *atomic.Int64
	stop       func()
}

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
			func() error { return checkSelfHealth(caches, nil, probe, nil) },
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
	handle, received := recordingHandler()
	rig, _ := setupUnboundDurableFixture(t, "unbound-resubscribe", handle)

	recreateListenerDurable(t, rig.client, rig.consumer)
	publishDurable(t, rig.client, "after the recreation")

	monitor := startUnboundDurableMonitor(t, rig, logging.New("test"))

	if message := awaitReceived(t, received, listenerWaitBound(t), "the message published after the recreation"); message.data != "after the recreation" {
		t.Fatalf("delivered %q", message.data)
	}
	if monitor.terminated.Load() {
		t.Fatal("the monitor terminated the listener instead of resubscribing its durable")
	}
	var info *natsgo.ConsumerInfo
	var err error
	var report receiveReport
	if !testwait.Holds(10*time.Second, testwait.Poll, func() bool {
		info, err = rig.client.JS().ConsumerInfo(bus.Stream, rig.consumer)
		report = rig.receiver.report()
		return err == nil && report.SubscriptionValid && info.Config.DeliverSubject == report.Subject
	}) {
		if err != nil {
			t.Fatalf("consumer info after the resubscribe: %v", err)
		}
		t.Fatalf("after the resubscribe the durable delivers to %q, want this listener's subscription subject %q (valid %v)", info.Config.DeliverSubject, report.Subject, report.SubscriptionValid)
	}

	monitor.stop()
}

const boundProbes = 15

func TestABoundDurableNeverFailsItsProbe(t *testing.T) {
	rig, get := setupUnboundDurableFixture(t, "unbound-control", func(_ context.Context, msg *natsgo.Msg) { _ = msg.Ack() })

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
