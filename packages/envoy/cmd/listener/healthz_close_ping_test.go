package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// checkedBucket is a cache whose Ping is its watcher's check of its bucket (kvwatch.Watcher.Check),
// the read of the bucket's stream every cache's Ping makes first, and whose watcher, never
// started, has no end of its own to report (WatchErr): so /healthz's answer for it is the ping's
// answer alone, whatever the close the row makes does to the watchers of the other caches. /healthz
// calls no other method of a cache.
type checkedBucket struct {
	kvCache
	watcher *kvwatch.Watcher
}

func (c checkedBucket) WatchErr() error { return nil }
func (c checkedBucket) Ping() error     { return c.watcher.Check() }

// A KV ping the close of a running client's connection cut off keeps /healthz
// 503 unhealthy. The ping reads its bucket's stream (bus.KeyValue.ReadStreamState), which takes the
// connection's watch, so the close answers bus.ErrRequestLostWithConnection rather than nats.go's
// nats.ErrConnectionClosed, and the ping has answered (healthzPing's answered is true). Without the
// loss among the KV ping's terminal errors, /healthz answers 200 "degraded" for a ping its
// connection's close cut off, as it does for a transient KV failure. The hold withholds the ping's
// STREAM.INFO reply, so the close comes while the ping waits for it.
//
// The control is /healthz on the same rig before the hold: 200 healthy.
func TestAKVPingARunningClientsCloseCutOffIsUnhealthy(t *testing.T) {
	t.Parallel()
	const (
		consumer = "listener-healthz-close-ping"
		bucket   = "healthz_close_ping"
	)
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	client, err := bus.ConnectOwningStream([]string{hold.URL()}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener's bus through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	// The stores below create the buckets they find missing, on a fixture's connection.
	bustest.Fixture(client.Conn)
	receiver := receivingWithoutALease(t, client, consumer, &logtest.Buffer{})
	awaitReceiving(t, receiver, "the receive loop to receive the durable")
	ctx := testwait.Context(t)
	registry, err := store.Open(ctx, client.Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the interest registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	sessions, err := session.OpenSessionRegistry(ctx, client.Conn, session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	if err := registry.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("wait for the interest cache: %v", err)
	}
	if err := sessions.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("wait for the session cache: %v", err)
	}
	kv, err := bus.EnsureKeyValue(ctx, client.Connection(), client.JS(), &natsgo.KeyValueConfig{Bucket: bucket, Storage: natsgo.MemoryStorage})
	if err != nil {
		t.Fatalf("open the pinged bucket: %v", err)
	}
	pinged := checkedBucket{watcher: kvwatch.New("pinged", kv, discardingCache{})}
	var state atomic.Pointer[listenerDeps]
	state.Store(&listenerDeps{client: client, registry: registry, sessions: sessions, caches: []listenerCache{{name: "pinged", cache: pinged}}, receiver: receiver})
	handler := healthzHandler(&state, nil, nil, nil)
	read := func(recorder *httptest.ResponseRecorder) (int, map[string]any) {
		var body map[string]any
		_ = json.Unmarshal(recorder.Body.Bytes(), &body)
		return recorder.Code, body
	}
	if code, body := read(testwait.Receive(t, "/healthz before the hold", routeAnswer(t, handler, httptest.NewRequest(http.MethodGet, "/healthz", nil)))); code != http.StatusOK || body["status"] != "healthy" {
		t.Fatalf("/healthz before the hold = %d %v, want 200 healthy", code, body)
	}

	held := hold.Hold("$JS.API.STREAM.INFO.KV_" + bucket)
	answered := routeAnswer(t, handler, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	testwait.Receive(t, "the hold to withhold the ping's STREAM.INFO reply", held.Withheld())
	client.Connection().Close()
	code, body := read(testwait.Receive(t, "/healthz with its ping cut off by the connection's close", answered))
	hold.Release()
	errText, _ := body["error"].(string)
	if code != http.StatusServiceUnavailable || body["status"] != "unhealthy" ||
		!strings.HasPrefix(errText, "pinged KV unavailable: ") || !strings.Contains(errText, bus.ErrRequestLostWithConnection.Error()) {
		t.Fatalf("/healthz with its ping cut off by the close of a running client's connection = %d %v, want 503 unhealthy naming the pinged KV and %q", code, body, bus.ErrRequestLostWithConnection)
	}
	t.Logf("/healthz with its ping cut off by the close of a running client's connection: %d %v", code, body["error"])
}

// A /healthz whose read of the durable consumer the connection's drop
// cut off answers 503 unhealthy. The read goes through the client's JetStream context
// (bus.Client.JS), which takes the connection's watch, so the drop answers it
// bus.ErrRequestLostWithConnection while its context still runs: the read reached the server, and
// the listener cannot say whether its durable is there. The hold withholds the read's reply, so
// the drop comes while the read waits for it, and the cut refuses every reconnect until the row
// has its answer, so a read that answered only at the reconnect cannot pass. Every wait is bounded
// by the test's deadline alone (testwait's give-up).
//
// The control is the durable read's terminal term without the loss (main.go's listenerHealth):
// /healthz answers 200 "degraded" for a read its connection's drop cut off, as it does for a
// transient failure, and the row fails at its read of the answer.
func TestADurableHealthReadLostWithItsConnectionIsUnhealthy(t *testing.T) {
	t.Parallel()
	const consumer = "listener-healthz-durable-lost"
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	t.Cleanup(hold.Restore)
	client, err := bus.ConnectOwningStream([]string{hold.URL()}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener's bus through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	var state atomic.Pointer[listenerDeps]
	receiver := receivingWithoutALease(t, client, consumer, &logtest.Buffer{})
	awaitReceiving(t, receiver, "the receive loop to receive the durable")
	state.Store(openHealthzDeps(t, client, receiver))
	handler := healthzHandler(&state, nil, nil, nil)
	read := func(recorder *httptest.ResponseRecorder) (int, map[string]any) {
		var body map[string]any
		_ = json.Unmarshal(recorder.Body.Bytes(), &body)
		return recorder.Code, body
	}
	if code, body := read(testwait.Receive(t, "/healthz before the hold", routeAnswer(t, handler, httptest.NewRequest(http.MethodGet, "/healthz", nil)))); code != http.StatusOK || body["status"] != "healthy" {
		t.Fatalf("/healthz before the hold = %d %v, want 200 healthy", code, body)
	}

	held := hold.Hold("$JS.API.CONSUMER.INFO." + bus.Stream + "." + consumer)
	answered := routeAnswer(t, handler, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	testwait.Receive(t, "the hold to withhold the durable read's reply", held.Withheld())
	hold.Cut()
	code, body := read(testwait.Receive(t, "/healthz with its durable read cut off by the drop", answered))
	errText, _ := body["error"].(string)
	if code != http.StatusServiceUnavailable || body["status"] != "unhealthy" ||
		!strings.HasPrefix(errText, "durable consumer unavailable: ") || !strings.Contains(errText, bus.ErrRequestLostWithConnection.Error()) {
		t.Fatalf("/healthz with its durable read cut off by the drop = %d %v, want 503 unhealthy naming the durable consumer and %q", code, body, bus.ErrRequestLostWithConnection)
	}
	t.Logf("/healthz with its durable read cut off by the drop: %d %v", code, body["error"])
}
