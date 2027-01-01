package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type checkedBucket struct {
	kvCache
	watcher *kvwatch.Watcher
}

func (c checkedBucket) WatchErr() error { return nil }
func (c checkedBucket) Ping() error     { return c.watcher.Check() }
func (c checkedBucket) ReadErr() error  { return nil }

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
