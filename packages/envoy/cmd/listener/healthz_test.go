package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func healthzOf(deps *listenerDeps, missing *missingBuckets) http.HandlerFunc {
	var served atomic.Pointer[listenerDeps]
	served.Store(deps)
	return healthzHandler(&served, missing, nil)
}

func askHealthz(t *testing.T, handler http.HandlerFunc) (int, listenerwire.Health) {
	t.Helper()
	return readHealth(t, testwait.Receive(t, "/healthz to answer", routeAnswer(t, handler, httptest.NewRequest(http.MethodGet, "/healthz", nil))))
}

func readHealth(t *testing.T, recorder *httptest.ResponseRecorder) (int, listenerwire.Health) {
	t.Helper()
	if got := recorder.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("/healthz Content-Type = %q, want application/json", got)
	}
	var health listenerwire.Health
	if err := json.Unmarshal(recorder.Body.Bytes(), &health); err != nil {
		t.Fatalf("read /healthz %q: %v", recorder.Body.String(), err)
	}
	return recorder.Code, health
}

func wantHealthy(t *testing.T, handler http.HandlerFunc, when string) {
	t.Helper()
	if code, health := askHealthz(t, handler); code != http.StatusOK || health.Status != listenerwire.HealthHealthy {
		t.Fatalf("/healthz %s = %d %+v, want 200 healthy", when, code, health)
	}
}

func openReadyCIStore(t *testing.T, client *bus.Client) *cistore.Store {
	t.Helper()
	ci := listenertest.OpenCIStore(t, client.Conn, cistore.WithReplicas(1))
	if err := ci.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the CI store's cache: %v", err)
	}
	return ci
}

func TestHealthzAnswersStartingUntilTheListenerIsReady(t *testing.T) {
	t.Parallel()
	missing := &missingBuckets{}
	starting := healthzOf(nil, missing)
	if code, health := askHealthz(t, starting); code != http.StatusServiceUnavailable || health.Status != listenerwire.HealthStarting {
		t.Fatalf("/healthz of a start that waits for no bucket = %d %+v, want 503 starting", code, health)
	}
	missing.observe(bucketReads{missing: []string{bus.CIStateBucket}})
	if code, health := askHealthz(t, starting); code != http.StatusServiceUnavailable || health.Status != listenerwire.HealthWaiting ||
		!slices.Equal(health.MissingBuckets, []string{bus.CIStateBucket}) {
		t.Fatalf("/healthz of a start that waits for %s = %d %+v, want 503 waiting naming it", bus.CIStateBucket, code, health)
	}
	missing.observe(bucketReads{present: []string{bus.CIStateBucket}})
	if code, health := askHealthz(t, starting); code != http.StatusServiceUnavailable || health.Status != listenerwire.HealthStarting {
		t.Fatalf("/healthz of a start whose bucket was made = %d %+v, want 503 starting", code, health)
	}
}

type hangingCache struct {
	kvCache
	released <-chan struct{}
}

func (c hangingCache) WatchErr() error {
	<-c.released
	return nil
}

func TestHealthzAnswers503WhenADependencyHangsPastTheDeadline(t *testing.T) {
	// Not parallel: /healthz must answer within 1 s of its 5 s healthzDeadline.
	released, _ := parttest.NewRelease(t)
	handler := healthzOf(&listenerDeps{client: parttest.Client(t), caches: []listenerCache{{name: "hanging", cache: hangingCache{released: released}}}}, nil)
	started := time.Now()
	code, health := askHealthz(t, handler)
	elapsed := time.Since(started)
	if code != http.StatusServiceUnavailable || health.Status != listenerwire.HealthUnhealthy || !strings.Contains(health.Error, "within "+healthzDeadline.String()) {
		t.Fatalf("/healthz over a hanging dependency = %d %+v, want 503 unhealthy naming the %s deadline", code, health, healthzDeadline)
	}
	if elapsed < healthzDeadline-100*time.Millisecond || elapsed > healthzDeadline+time.Second {
		t.Fatalf("/healthz over a hanging dependency answered after %s, want about %s", elapsed, healthzDeadline)
	}
}

func TestHealthzAnswersUnhealthyWhileTheCIWatcherIsDead(t *testing.T) {
	t.Parallel()
	client := parttest.OwningClient(t)
	ci, storeConn := openCIStoreOnItsOwnConnection(t, client.Conn.ConnectedUrl())
	handler := healthzOf(&listenerDeps{client: client, ciStore: ci, caches: listenerCaches(ci, nil)}, nil)
	wantHealthy(t, handler, "before the watcher ends")

	storeConn.Close()
	testwait.Eventually(t, "the CI watcher to end once its connection closed", func() bool { return ci.WatchErr() != nil })
	if code, health := askHealthz(t, handler); code != http.StatusServiceUnavailable || health.Status != listenerwire.HealthUnhealthy || !strings.HasPrefix(health.Error, "CI KV watcher unavailable: ") {
		t.Fatalf("/healthz with the CI watcher dead = %d %+v, want 503 unhealthy naming the CI KV watcher", code, health)
	}
}

type discardingCache struct{}

func (discardingCache) Apply(kvwatch.Entry, kvwatch.Read) {}

func (discardingCache) BeginRead(kvwatch.Read)    {}
func (discardingCache) CompleteRead(kvwatch.Read) {}

type checkedBucket struct {
	kvCache
	watcher *kvwatch.Watcher
}

func (c checkedBucket) WatchErr() error { return nil }

func (c checkedBucket) Ping() error    { return c.watcher.Check() }
func (c checkedBucket) ReadErr() error { return nil }

func TestAKVPingARunningClientsCloseCutOffIsUnhealthy(t *testing.T) {
	t.Parallel()
	const bucket = "healthz_close_ping"
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	client, err := bus.ConnectOwningStream([]string{hold.URL()}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener's bus through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	kv, err := bus.EnsureKeyValue(testwait.Context(t), client.Connection(), client.JS(), &natsgo.KeyValueConfig{Bucket: bucket, Storage: natsgo.MemoryStorage})
	if err != nil {
		t.Fatalf("open the pinged bucket: %v", err)
	}
	pinged := checkedBucket{watcher: kvwatch.New("pinged", kv, discardingCache{})}
	handler := healthzOf(&listenerDeps{client: client, caches: []listenerCache{{name: "pinged", cache: pinged}}}, nil)
	wantHealthy(t, handler, "before the hold")

	held := hold.Hold("$JS.API.STREAM.INFO.KV_" + bucket)
	answered := routeAnswer(t, handler, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	testwait.Receive(t, "the hold to withhold the ping's STREAM.INFO reply", held.Withheld())
	client.Connection().Close()
	code, health := readHealth(t, testwait.Receive(t, "/healthz with its ping cut off by the connection's close", answered))
	hold.Release()
	if code != http.StatusServiceUnavailable || health.Status != listenerwire.HealthUnhealthy ||
		!strings.HasPrefix(health.Error, "pinged KV unavailable: ") || !strings.Contains(health.Error, bus.ErrRequestLostWithConnection.Error()) {
		t.Fatalf("/healthz with its ping cut off by the close of a running client's connection = %d %+v, want 503 unhealthy naming the pinged KV and %q",
			code, health, bus.ErrRequestLostWithConnection)
	}
}

func TestHealthzAnswersAHookStallPastTheRepairGrace(t *testing.T) {
	t.Parallel()
	now := clocktest.New(time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC))
	client, err := bus.ConnectOwningStream([]string{testnats.URL(t)}, bus.WithReplicas(1), bus.WithReconnectErrClock(now.Now))
	if err != nil {
		t.Fatalf("connect the listener's bus: %v", err)
	}
	t.Cleanup(client.Close)
	handler := healthzOf(&listenerDeps{client: client}, nil)
	now.Advance(bus.RepairGrace)
	wantHealthy(t, handler, "a whole bus.RepairGrace after the first connection")

	refused := errors.New("rewatch CI cache: context deadline exceeded")
	client.AddReconnectHook(func(context.Context, *natsgo.Conn) error { return refused })
	if err := client.Conn.ForceReconnect(); err != nil {
		t.Fatalf("reconnect in place: %v", err)
	}
	testwait.Until(t, "the failed run of the reconnect hooks to be recorded", func() (string, bool) {
		stall, hookErr := client.HookStall()
		return fmt.Sprintf("HookStall %v, %v", stall, hookErr), hookErr != nil
	})
	wantHealthy(t, handler, "with the rebuild failing under bus.RepairGrace")

	now.Advance(bus.RepairGrace)
	if code, health := askHealthz(t, handler); code != http.StatusOK || health.Status != listenerwire.HealthDegraded ||
		!strings.HasPrefix(health.Error, "KV watch rebuild unavailable: ") || !strings.Contains(health.Error, refused.Error()) {
		t.Fatalf("/healthz a whole bus.RepairGrace into the stall = %d %+v, want 200 degraded naming the KV watch rebuild and %q", code, health, refused)
	}
}

type incompleteReads struct {
	kvCache
	watcher *kvwatch.Watcher
}

func (c incompleteReads) ReadErr() error { return c.watcher.ReadErr() }

func TestHealthzIsDegradedOnceACachesReadsCannotCompleteForTheBound(t *testing.T) {
	t.Parallel()
	const bucket = "healthz-incomplete-read"
	client := parttest.Client(t)
	ci := openReadyCIStore(t, client)
	kv, err := bus.EnsureKeyValue(t.Context(), client.Conn, client.JS(), &natsgo.KeyValueConfig{Bucket: bucket})
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	if _, err := kv.Put("purged", []byte("{}")); err != nil {
		t.Fatalf("put the record the purge removes: %v", err)
	}
	if err := client.JS().PurgeStream("KV_" + bucket); err != nil {
		t.Fatalf("purge the bucket's stream: %v", err)
	}
	now, waits := &parttest.Clock{At: time.Now()}, &kvwatchtest.HeldWaits{}
	incomplete := kvwatch.New("unread", bus.NewKeyValue(kvwatchtest.ClosedLeaderReads(t, kv), kv.WatchHandle(), kv.Streams()), discardingCache{},
		kvwatch.WithNow(now.Now), kvwatch.WithAfterFunc(waits.After), kvwatchtest.WithoutStreamProbe())
	t.Cleanup(incomplete.Stop)
	caches := listenerCaches(ci, nil)
	caches[0].cache = incompleteReads{kvCache: ci, watcher: incomplete}
	handler := healthzOf(&listenerDeps{client: client, ciStore: ci, caches: caches}, nil)

	incomplete.Start()
	testwait.Until(t, "the first read that could not complete", func() (int, bool) {
		rereads := waits.Rereads()
		return rereads, rereads > 0
	})
	now.Advance(staleBound - time.Second)
	wantHealthy(t, handler, "a second before the stale bound")
	now.Advance(2 * time.Second)
	code, health := askHealthz(t, handler)
	if want := "CI KV read unavailable: unread (KV bucket " + bucket + "): " + kvwatch.ErrReadIncomplete.Error(); code != http.StatusOK ||
		health.Status != listenerwire.HealthDegraded || !strings.HasPrefix(health.Error, want) || !strings.Contains(health.Error, natsgo.ErrConnectionClosed.Error()) {
		t.Fatalf("/healthz past the stale bound = %d %+v, want 200 degraded starting %q and naming the reads' own %q", code, health, want, natsgo.ErrConnectionClosed)
	}
}
