//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/internal/testkit/cmdtest"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
)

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
	if _, err := consumernames.CreateSessionBucket(testwait.Context(t), conn, bustest.ConnRequester{Conn: conn}, 1, consumernames.StoreState{Boundary: 1}); err != nil {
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
