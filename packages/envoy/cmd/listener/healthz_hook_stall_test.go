package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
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
	if !strings.HasPrefix(reported, "KV watch rebuild unavailable: ") ||
		!strings.Contains(reported, errHookStallRewatch.Error()) || strings.Contains(reported, "cutover marker read") ||
		body["bucket"] != nil || body["key"] != nil {
		t.Fatalf("/healthz a whole bus.RepairGrace into the stall reported %v, want only the KV watch rebuild and %q with no marker bucket or key", body, errHookStallRewatch)
	}
	t.Logf("/healthz a whole bus.RepairGrace into the stall: %d %s", code, reported)
}

func TestHealthzNamesAStalledMarkerReadAsTheStallsCause(t *testing.T) {
	t.Parallel()
	logs := &cmdtest.LockedBuffer{}
	logged := bus.WithLogger(slog.New(slog.NewJSONHandler(logs, nil)))
	rig, clock, _ := hookStallFixture(t, "healthz-marker-stall", logged)
	deps := openHealthzDeps(t, rig.client, rig.receiver)
	client, err := bus.ConnectSessionConsumers([]string{testnats.URL(t)}, 0, nil, logged, bus.WithReconnectErrClock(clock.Now))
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
		_, readErr := client.MarkerStall()
		return readErr != nil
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

	rig.hookBeforeTheReceivers(func(*natsgo.Conn) error { return errHookStallRewatch })
	reconnectAndAwaitStall(t, rig)
	clock.Advance(bus.RepairGrace)
	code, body = get()
	reported = fmt.Sprint(body["error"])
	if code != http.StatusOK || body["status"] != "degraded" || body["role"] != "active" ||
		!strings.HasPrefix(reported, "KV watch rebuild unavailable: "+errHookStallRewatch.Error()) ||
		!strings.Contains(reported, "; cutover marker read unavailable: "+bus.ErrMarkerRead.Error()) ||
		body["bucket"] != consumernames.SessionBucket || body["key"] != consumernames.SentinelKey {
		t.Fatalf("/healthz with both reconnect hooks failing = %d %v, want 200 degraded and active naming both failures with the marker's bucket and key", code, body)
	}
	t.Logf("/healthz with both reconnect hooks failing: %d %v", code, body)
	for _, failure := range []error{errHookStallRewatch, bus.ErrMarkerRead} {
		line := testwait.Next(t, "the reconnect-hooks-stalled alarm's ERROR with "+failure.Error(), logs.Stream(), func(line string) bool {
			return strings.Contains(line, `"level":"ERROR"`) &&
				strings.Contains(line, `"msg":"envoy nats reconnect hooks have not succeeded"`) &&
				strings.Contains(line, failure.Error())
		})
		var alarm struct {
			StallMS int64 `json:"stall_ms"`
		}
		if err := json.Unmarshal([]byte(line), &alarm); err != nil {
			t.Fatalf("decode the reconnect-hooks-stalled alarm's log: %v", err)
		}
		if alarm.StallMS < bus.RepairGrace.Milliseconds() {
			t.Fatalf("the reconnect-hooks-stalled alarm's log = %s, want the failure past the repair grace", line)
		}
		t.Logf("the reconnect-hooks-stalled alarm's log: %s", line)
	}
}

func TestHealthzNamesTheMarkerReadThatACutEndedAsTheStallsCause(t *testing.T) {
	t.Parallel()
	logs := &cmdtest.LockedBuffer{}
	rig, clock, _ := hookStallFixture(t, "healthz-marker-cut")
	deps := openHealthzDeps(t, rig.client, rig.receiver)
	link := testnats.StartProxy(t, testnats.URL(t))
	client, err := bus.ConnectSessionConsumers([]string{link.URL()}, 0, nil, bus.WithLogger(slog.New(slog.NewJSONHandler(logs, nil))), bus.WithReconnectErrClock(clock.Now))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	deps.consumers = &sessionDelivery{consumers: client}
	get := healthzOver(deps)
	client.GateOnMarker(nil)
	if err := client.ReadMarker(testwait.Context(t)); err != nil {
		t.Fatalf("control: the marker read before the stall = %v", err)
	}
	read := link.Withhold("$JS.API.STREAM.MSG.GET.KV_"+consumernames.SessionBucket, "")
	if err := client.ForceReconnect(); err != nil {
		t.Fatalf("reconnect in place: %v", err)
	}
	testwait.Receive(t, "the marker read of the reconnect", read.Held())
	link.Cut()
	testwait.Next(t, "the hooks' run to end with its connection", logs.Stream(), func(line string) bool {
		return strings.Contains(line, "reconnect hooks superseded by a newer connection event")
	})
	clock.Advance(bus.RepairGrace)
	if stall, readErr := client.MarkerStall(); stall != bus.RepairGrace || readErr != nil {
		t.Fatalf("UNKNOWN: the marker's stall is %s with the error %v, want %s with none, since the cut ended the read", stall, readErr, bus.RepairGrace)
	}
	code, body := get()
	if want := "cutover marker read unavailable: no read has succeeded for 1m0s"; code != http.StatusOK || body["status"] != "degraded" || body["error"] != want ||
		body["bucket"] != consumernames.SessionBucket || body["key"] != consumernames.SentinelKey {
		t.Fatalf("/healthz a whole bus.RepairGrace after the cut = %d %v, want 200 degraded with %q, bucket %s and key %s", code, body, want, consumernames.SessionBucket, consumernames.SentinelKey)
	}
}

func hookStallFixture(t *testing.T, machineID string, options ...bus.ConnectOption) (*receiverRig, *clocktest.Fake, func() (int, map[string]any)) {
	t.Helper()
	clock := clocktest.New(time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC))
	options = append([]bus.ConnectOption{bus.WithReconnectErrClock(clock.Now)}, options...)
	rig, get := setupUnboundDurableFixture(t, machineID,
		func(_ context.Context, msg *natsgo.Msg) { _ = msg.Ack() }, options...)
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
