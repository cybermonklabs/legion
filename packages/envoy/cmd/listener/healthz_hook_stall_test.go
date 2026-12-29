package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

var errHookStallRewatch = errors.New("rewatch interest cache: watch role claims KV bucket: context deadline exceeded")

func failReconnectHooks(t *testing.T, rig *receiverRig) {
	t.Helper()
	rig.client.AddReconnectHook(func(context.Context, *natsgo.Conn) error { return errHookStallRewatch })
	reconnectAndAwaitStall(t, rig)
}

func reconnectAndAwaitStall(t *testing.T, rig *receiverRig) {
	t.Helper()
	if err := rig.client.Conn.ForceReconnect(); err != nil {
		t.Fatalf("reconnect in place: %v", err)
	}
	testwait.Until(t, "the failed run of the reconnect hooks to be recorded", func() (string, bool) {
		stall, hookErr := rig.client.HookStall()
		return fmt.Sprintf("HookStall %v, %v", stall, hookErr), hookErr != nil
	})
	waitFor(t, "the pod to receive its durable on the client's connection", func() bool {
		report := rig.receiver.report()
		return report.State == receiveActive && report.SubscriptionValid
	})
}

func TestHealthzAnswersAHookStallPastTheRepairGrace(t *testing.T) {
	rig, clock, get := hookStallFixture(t, "hook-stall")
	if code, body := get(); code != http.StatusOK || body["status"] != "healthy" || body["role"] != "active" {
		t.Fatalf("/healthz before any reconnect = %d %v, want 200 healthy, role active", code, body)
	}

	clock.Advance(bus.RepairGrace)
	if stall, hookErr := rig.client.HookStall(); stall != 0 || hookErr != nil {
		t.Fatalf("HookStall a whole bus.RepairGrace after the first connection = %v %v, want 0 and no error", stall, hookErr)
	}
	if code, body := get(); code != http.StatusOK || body["status"] != "healthy" {
		t.Fatalf("/healthz a whole bus.RepairGrace after the first connection = %d %v, want 200 healthy", code, body)
	}

	failReconnectHooks(t, rig)
	if code, body := get(); code != http.StatusOK || body["status"] != "healthy" {
		t.Fatalf("/healthz with the rebuild failing under bus.RepairGrace = %d %v, want 200 healthy", code, body)
	}

	clock.Advance(bus.RepairGrace)
	code, body := get()
	if code != http.StatusOK || body["status"] != "degraded" || body["role"] != "active" {
		t.Fatalf("/healthz a whole bus.RepairGrace into the stall = %d %v, want 200 degraded, role active", code, body)
	}
	reported := fmt.Sprint(body["error"])
	if !strings.Contains(reported, "KV watch rebuild") || !strings.Contains(reported, errHookStallRewatch.Error()) {
		t.Fatalf("/healthz a whole bus.RepairGrace into the stall reported %q, want it to name the KV watch rebuild and %q", reported, errHookStallRewatch)
	}
	t.Logf("/healthz a whole bus.RepairGrace into the stall: %d %s", code, reported)
}

func TestHealthzNamesAStalledMarkerReadAsTheStallsCause(t *testing.T) {
	t.Parallel()
	rig, _ := setupUnboundDurableFixture(t, "listener-healthz-marker-stall", func(_ context.Context, msg *natsgo.Msg) { _ = msg.Ack() })
	deps := openHealthzDeps(t, rig.client, rig.receiver)
	clock := clocktest.New(time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC))
	client, err := bus.ConnectSessionConsumers([]string{testnats.URL(t)}, 0, nil, bus.WithReconnectErrClock(clock.Now))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	deps.consumers = &sessionDelivery{consumers: client}
	get := healthzOver(deps)
	ctx := context.Background()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	if _, err := consumernames.CreateSessionBucket(testwait.Context(t), conn, bus.ConnRequester{Conn: conn}, 1, consumernames.StoreState{Boundary: 1}); err != nil {
		t.Fatal(err)
	}
	client.GateOnMarker(nil)
	if err := client.ReadMarker(ctx); err != nil {
		t.Fatalf("control: the marker read before the stall = %v", err)
	}
	if code, body := get(); code != http.StatusOK || body["status"] != "healthy" || body["role"] != "active" {
		t.Fatalf("control: /healthz with the marker read = %d %v, want 200 healthy and active", code, body)
	}
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	kv, err := js.KeyValue(ctx, consumernames.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kv.Put(ctx, consumernames.SentinelKey, []byte(`{"type":"io.nats.jetstream.api.v1.stream_info_response","total":0}`)); err != nil {
		t.Fatal(err)
	}
	if err := client.ForceReconnect(); err != nil {
		t.Fatalf("reconnect in place: %v", err)
	}
	waitFor(t, "the failed run of the reconnect hooks to be recorded", func() bool {
		_, hookErr := client.HookStall()
		return hookErr != nil
	})
	clock.Advance(bus.RepairGrace)
	code, body := get()
	if code != http.StatusOK || body["status"] != "degraded" {
		t.Fatalf("/healthz a whole bus.RepairGrace into the marker read's stall = %d %v, want 200 degraded", code, body)
	}
	reported := fmt.Sprint(body["error"])
	if !strings.HasPrefix(reported, "cutover marker read") || strings.Contains(reported, "KV watch rebuild") ||
		body["bucket"] != consumernames.SessionBucket || body["key"] != consumernames.SentinelKey {
		t.Fatalf("/healthz a whole bus.RepairGrace into the marker read's stall = %v; want the cutover marker read named as the cause, with bucket %s and key %s, and no KV watch rebuild",
			body, consumernames.SessionBucket, consumernames.SentinelKey)
	}
	t.Logf("/healthz a whole bus.RepairGrace into the marker read's stall: %d %v", code, body)
}

func hookStallFixture(t *testing.T, machineID string) (*receiverRig, *clocktest.Fake, func() (int, map[string]any)) {
	t.Helper()
	clock := clocktest.New(time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC))
	rig, get := setupUnboundDurableFixture(t, machineID,
		func(_ context.Context, msg *natsgo.Msg) { _ = msg.Ack() },
		bus.WithReconnectErrClock(clock.Now))
	return rig, clock, get
}

func TestHealthzReportsARecreatedDurableThroughAHookStall(t *testing.T) {
	rig, clock, get := hookStallFixture(t, "hook-stall-unbound")

	failReconnectHooks(t, rig)
	clock.Advance(bus.RepairGrace)
	if code, body := get(); code != http.StatusOK || body["status"] != "degraded" {
		t.Fatalf("/healthz a whole bus.RepairGrace into the stall, durable still bound = %d %v, want 200 degraded", code, body)
	}

	recreateListenerDurable(t, rig.client, rig.consumer)

	code, body := get()
	want := "durable consumer unavailable: " + errDurableUnbound.Error()
	if code != http.StatusServiceUnavailable || body["status"] != "unhealthy" || fmt.Sprint(body["error"]) != want {
		t.Fatalf("/healthz with the durable recreated a whole bus.RepairGrace into the stall = %d %v, want 503 unhealthy with error %q", code, body, want)
	}
	t.Logf("/healthz with the durable recreated a whole bus.RepairGrace into the stall: %d %s", code, fmt.Sprint(body["error"]))
}
