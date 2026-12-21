package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A cache none of whose reads could complete - each one's read of the newest record of its keys
// from the bucket stream's leader fails - for longer than the copy's stale bound is degraded on
// /healthz: 200, naming that cache's KV read and the error. Within the bound the listener is still
// healthy, since its copy is still served (kvwatch.Watcher.Servable) and a blip of the bucket
// repairs itself. Degraded and not unhealthy: a read that completes repairs the copy, so a 503
// would take a serving listener out of service for a state that repairs itself.
func TestHealthzIsDegradedOnceACachesReadsCannotCompleteForTheBound(t *testing.T) {
	t.Parallel()
	const consumer = "listener-healthz-incomplete-read"
	client := setupTestNATS(t)
	bindBoundDurable(t, client, consumer, func(msg *natsgo.Msg) { _ = msg.Ack() })
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open interest registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	sessions, err := session.OpenSessionRegistry(t.Context(), client.Conn, session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	readyCtx := testwait.Context(t)
	if err := registry.WaitForCacheReady(readyCtx); err != nil {
		t.Fatalf("wait for the registry's caches: %v", err)
	}
	if err := sessions.WaitForCacheReady(readyCtx); err != nil {
		t.Fatalf("wait for the session cache: %v", err)
	}

	// The session cache's reads cannot complete: a watcher whose reads of the newest record of
	// their keys from the stream's leader fail, on a clock the test moves.
	clock := &listenerClock{now: time.Now()}
	waits := &heldRereads{}
	incomplete := incompleteReadWatcher(t, client, clock.Now, waits)
	caches := listenerCaches(registry, sessions, nil, nil)
	for i := range caches {
		if caches[i].name == "session" {
			caches[i].cache = incompleteReads{kvCache: caches[i].cache, watcher: incomplete}
		}
	}
	var state atomic.Pointer[listenerDeps]
	state.Store(&listenerDeps{client: client, registry: registry, sessions: sessions, caches: caches, consumer: consumer})
	get := func(when string) (int, map[string]any) {
		t.Helper()
		recorder := httptest.NewRecorder()
		healthzHandler(&state, nil, nil, nil).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		t.Logf("%s: /healthz answered %d %s", when, recorder.Code, strings.TrimSpace(recorder.Body.String()))
		var body map[string]any
		_ = json.Unmarshal(recorder.Body.Bytes(), &body)
		return recorder.Code, body
	}

	incomplete.Start()
	waitFor(t, "the first read that could not complete", func() bool { return waits.armed() > 0 })
	if code, body := get("after the first failed read"); code != http.StatusOK || body["status"] != "healthy" {
		t.Fatalf("/healthz within the stale bound = %d %v, want 200 healthy", code, body)
	}
	clock.Advance(2*time.Minute - time.Second)
	if code, body := get("a second before the 2m stale bound"); code != http.StatusOK || body["status"] != "healthy" {
		t.Fatalf("/healthz a second before the stale bound = %d %v, want 200 healthy", code, body)
	}
	clock.Advance(2 * time.Second)
	code, body := get("past the stale bound")
	reported, _ := body["error"].(string)
	if code != http.StatusOK || body["status"] != "degraded" ||
		!strings.HasPrefix(reported, "session KV read unavailable: session registry (KV bucket healthz-incomplete-read): "+kvwatch.ErrReadIncomplete.Error()) ||
		!strings.Contains(reported, natsgo.ErrConnectionClosed.Error()) {
		t.Fatalf("/healthz past the stale bound = %d %v, want 200 degraded naming the session KV read and its watcher's bucket, %q and the reads' own %q",
			code, body, kvwatch.ErrReadIncomplete, natsgo.ErrConnectionClosed)
	}
}

// The known-session store is none of the listener's caches, so its reads that cannot complete for
// longer than the store's stale bound are reported apart: 200 "degraded", naming the store's KV
// read, its watcher and its bucket, with the healthy answer's fields kept. The store is on a server
// of its own, whose user may do everything the store does except read a message of the bucket's
// stream ($JS.API.STREAM.MSG.GET), as a grant that leaves that read out refuses it in production.
// The bucket's stream ends past every record it holds, its one record purged, so each read then
// reads the newest record of its keys from the stream's leader, which is refused. The bucket is
// made first with a maximum age of 2 s, which the store keeps, so the stale bound is 1 s and the
// answer comes on the first read that fails.
func TestHealthzIsDegradedOnceTheKnownSessionStoresReadsCannotCompleteForTheBound(t *testing.T) {
	t.Parallel()
	const consumer = "listener-healthz-known-read"
	client := setupTestNATS(t)
	bindBoundDurable(t, client, consumer, func(msg *natsgo.Msg) { _ = msg.Ack() })
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open interest registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	sessions, err := session.OpenSessionRegistry(t.Context(), client.Conn, session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	readyCtx := testwait.Context(t)
	if err := registry.WaitForCacheReady(readyCtx); err != nil {
		t.Fatalf("wait for the registry's caches: %v", err)
	}
	if err := sessions.WaitForCacheReady(readyCtx); err != nil {
		t.Fatalf("wait for the session cache: %v", err)
	}

	stream := "KV_" + bus.KnownSessionBucket
	seed, public := testnats.User(t)
	uri := testnats.StartNkeyDenied(t, public, "$JS.API.STREAM.MSG.GET."+stream)
	// The server's admin makes the bucket, on a fixture's connection, since no listener creates
	// a bucket it copies.
	admin := bustest.Fixture(testnats.Connect(t, uri))
	js, err := admin.JetStream()
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	kv, err := bus.EnsureKeyValue(t.Context(), admin, js, &natsgo.KeyValueConfig{Bucket: bus.KnownSessionBucket, TTL: 2 * time.Second, Storage: natsgo.MemoryStorage})
	if err != nil {
		t.Fatalf("make the known-session bucket with a 2 s maximum age: %v", err)
	}
	if _, err := kv.Put("ses_purged", []byte("{}")); err != nil {
		t.Fatalf("put the record the purge removes: %v", err)
	}
	if err := js.PurgeStream(stream); err != nil {
		t.Fatalf("purge the bucket's stream: %v", err)
	}
	storeClient, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1), bus.WithEnvironment(testnats.SeedOnly(seed)))
	if err != nil {
		t.Fatalf("connect as the user who may not read a message of the bucket's stream: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, storeClient) })
	known, err := session.OpenKnownSessions(t.Context(), storeClient.Conn, session.WithKnownSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the known-session store: %v", err)
	}
	t.Cleanup(known.StopWatch)

	var state atomic.Pointer[listenerDeps]
	state.Store(&listenerDeps{client: client, registry: registry, sessions: sessions, known: known,
		caches: listenerCaches(registry, sessions, nil, nil), consumer: consumer})
	var code int
	var body map[string]any
	waitFor(t, "/healthz to report the known-session store's reads", func() bool {
		recorder := httptest.NewRecorder()
		healthzHandler(&state, nil, nil, nil).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		code, body = recorder.Code, nil
		_ = json.Unmarshal(recorder.Body.Bytes(), &body)
		return body["status"] != "healthy"
	})
	reported, _ := body["error"].(string)
	want := "known session KV read unavailable: known session store (KV bucket " + bus.KnownSessionBucket + "): " + kvwatch.ErrReadIncomplete.Error()
	if code != http.StatusOK || body["status"] != "degraded" || !strings.HasPrefix(reported, want) {
		t.Fatalf("/healthz once the known-session store's reads failed past its bound = %d %v, want 200 degraded starting %q", code, body, want)
	}
	if _, kept := body["num_pending"]; !kept {
		t.Fatalf("the degraded answer %v dropped the healthy answer's fields", body)
	}
}

// incompleteReads is the listener's session cache with ReadErr taken from watcher, none of whose
// reads completes; every other method is the session cache's own.
type incompleteReads struct {
	kvCache
	watcher *kvwatch.Watcher
}

func (c incompleteReads) ReadErr() error { return c.watcher.ReadErr() }

// incompleteReadWatcher is a watcher, not yet started, over a bucket of its own on client, whose
// stream ends past every record it holds: its one record is purged. So each read's stream read
// once its scan has ended finds the stream past what the read applied, and the read then reads the
// newest record of its keys from the stream's leader (kvwatch's completeRead) on a closed
// connection (closedLeaderReads), which fails, so no read completes. Its copy keeps nothing. It
// measures on now and arms its waits through waits.
func incompleteReadWatcher(t *testing.T, client *bus.Client, now func() time.Time, waits *heldRereads) *kvwatch.Watcher {
	t.Helper()
	const bucket = "healthz-incomplete-read"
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
	closed := testnats.Connect(t, client.Conn.ConnectedUrl())
	closed.Close()
	handle := bus.NewKeyValue(kv.Legacy(), kv.WatchHandle(), closedLeaderReads{JetStream: kv.Streams(), closed: closed})
	w := kvwatch.New("session registry", handle, discardingCache{}, kvwatch.WithNow(now), kvwatch.WithAfterFunc(waits.after),
		kvwatch.WithStreamProbeInterval(0))
	t.Cleanup(w.Stop)
	return w
}

// closedLeaderReads is a bucket's jetstream context whose connection, the one a read of the newest
// record of its keys from the stream's leader sends on (bus.KeyValue.LastRevisionFromLeader), is
// closed, while its stream reads and watches go through the open one it embeds.
type closedLeaderReads struct {
	jetstream.JetStream
	closed *natsgo.Conn
}

func (s closedLeaderReads) Conn() *natsgo.Conn { return s.closed }

// heldRereads is a kvwatch.AfterFunc that keeps every wait and fires none: the watcher's re-reads
// wait for the test, which reads only how many re-reads of a failed read were armed (the 5 s wait
// the first of a run of failed reads arms).
type heldRereads struct {
	mu      sync.Mutex
	rereads int
}

func (h *heldRereads) after(d time.Duration, _ func()) kvwatch.Timer {
	h.mu.Lock()
	defer h.mu.Unlock()
	if d == 5*time.Second {
		h.rereads++
	}
	return heldReread{}
}

func (h *heldRereads) armed() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.rereads
}

// heldReread is a wait heldRereads keeps, which never fires.
type heldReread struct{}

func (heldReread) Stop() bool { return true }
