package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/kvwatch/kvwatchtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const staleBound = 2 * time.Minute

func assertListRefilling(t *testing.T, response *http.Response) {
	t.Helper()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer: %v", err)
	}
	if response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status %d %s, want 503 refilling", response.StatusCode, body)
	}
	if retryAfter := response.Header.Get("Retry-After"); retryAfter != "5" {
		t.Fatalf("Retry-After = %q, want \"5\" (body %s)", retryAfter, body)
	}
	if contentType := response.Header.Get("Content-Type"); contentType != "application/json" {
		t.Fatalf("Content-Type = %q, want application/json", contentType)
	}
	var answer map[string]any
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode the answer %s: %v", body, err)
	}
	want := map[string]any{"error": "envoy: the agent list is refilling; try again in a moment", "code": listenerwire.CodeRefilling}
	if !reflect.DeepEqual(answer, want) {
		t.Fatalf("body %s, want %v", body, want)
	}
}

type listenerClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *listenerClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *listenerClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type heldScanKV struct {
	jetstream.KeyValue
	release <-chan struct{}
}

func (kv heldScanKV) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	watcher, err := kv.KeyValue.Watch(ctx, keys, opts...)
	if err != nil {
		return nil, err
	}
	held := &heldScanWatcher{KeyWatcher: watcher, updates: make(chan jetstream.KeyValueEntry)}
	go func() {
		defer close(held.updates)
		scanning := true
		for entry := range watcher.Updates() {
			if entry == nil && scanning {
				scanning = false
				<-kv.release
			}
			held.updates <- entry
		}
	}()
	return held, nil
}

type heldScanWatcher struct {
	jetstream.KeyWatcher
	updates chan jetstream.KeyValueEntry
}

func (w *heldScanWatcher) Updates() <-chan jetstream.KeyValueEntry { return w.updates }

func replaceWatcher(t *testing.T, owner any, field, name string, wrap func(jetstream.KeyValue) jetstream.KeyValue, options ...kvwatch.Option) {
	t.Helper()
	slotField := reflect.ValueOf(owner).Elem().FieldByName(field)
	slot := reflect.NewAt(slotField.Type(), unsafe.Pointer(slotField.UnsafeAddr())).Elem()
	guard := watcherGuard(t, owner)
	guard.Lock()
	old := slot.Interface().(*kvwatch.Watcher)
	guard.Unlock()
	cacheField := reflect.ValueOf(old).Elem().FieldByName("cache")
	cache := reflect.NewAt(cacheField.Type(), unsafe.Pointer(cacheField.UnsafeAddr())).Elem().Interface().(kvwatch.Cache)
	old.End(testwait.Context(t))
	replacement := kvwatch.New(name, bus.NewKeyValue(old.KV().Legacy(), wrap(old.KV().WatchHandle()), old.KV().Streams()), cache, options...)
	guard.Lock()
	slot.Set(reflect.ValueOf(replacement))
	guard.Unlock()
	replacement.Start()
}

func watcherGuard(t *testing.T, owner any) sync.Locker {
	t.Helper()
	var lock string
	switch owner.(type) {
	case *session.KnownSessions:
		lock = "openMu"
	case *session.SessionRegistry:
		lock = "mu"
	case *store.Registry, *cistore.Store:
		return noLock{}
	default:
		t.Fatalf("replaceWatcher does not know which lock guards the watcher of a %T", owner)
	}
	field := reflect.ValueOf(owner).Elem().FieldByName(lock)
	return reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Interface().(*sync.RWMutex)
}

type noLock struct{}

func (noLock) Lock()   {}
func (noLock) Unlock() {}

func unwrappedKV(kv jetstream.KeyValue) jetstream.KeyValue { return kv }

type listRig struct {
	ctx          context.Context
	server       *testnats.Server
	relay        *subjectStallRelay
	client       *bus.Client
	clock        *listenerClock
	registry     *store.Registry
	sessions     *session.SessionRegistry
	caches       []listenerCache
	handler      http.Handler
	disconnected chan struct{}
}

type listRigOptions struct {
	release    map[string]<-chan struct{}
	hookCaches func([]listenerCache) []listenerCache
	receiving  string
	stallRelay bool
}

func newListRig(t *testing.T, options listRigOptions) *listRig {
	t.Helper()
	server, uri := testnats.Start(t)
	var relay *subjectStallRelay
	if options.stallRelay {
		relay = startSubjectStallRelay(t, uri)
		uri = relay.relayed
	}
	wait := untilGiveUp(t)
	connectOptions := []bus.ConnectOption{bus.WithReplicas(1), bus.WithPromptReconnect(),
		bus.WithRequestWait(wait), bus.WithBucketReadTimeout(wait), startGuardAtGiveUp(t)}
	if options.stallRelay {
		connectOptions = append(connectOptions, bus.WithKeepInterval(backgroundReadsHeld), bus.WithStreamSubjectsRefresh(backgroundReadsHeld))
	}
	openOptions := []store.OpenOption{store.WithReplicas(1), store.WithRequestWait(wait)}
	if options.stallRelay {
		openOptions = append(openOptions, store.WithRoleClaimWatch(kvwatchtest.WithoutStreamProbe(), kvwatch.WithScheduledRead(0)))
	}
	client, err := bus.ConnectOwningStream([]string{uri}, connectOptions...)
	if err != nil {
		t.Fatalf("connect bus: %v", err)
	}
	bustest.Fixture(client.Conn)
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	registry, err := store.Open(ctx, client.Conn, openOptions...)
	if err != nil {
		t.Fatalf("open the interest store: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	sessions, err := session.OpenSessionRegistry(ctx, client.Conn, session.WithSessionReplicas(1), session.WithSessionRequestWait(wait))
	if err != nil {
		t.Fatalf("open the session store: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	rig := &listRig{
		ctx:          ctx,
		server:       server,
		relay:        relay,
		client:       client,
		clock:        &listenerClock{now: time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC)},
		registry:     registry,
		sessions:     sessions,
		disconnected: make(chan struct{}, 8),
	}
	for name, owner := range map[string]interface {
		WaitForCacheReady(context.Context) error
	}{"interest": registry, "session": sessions} {
		if err := owner.WaitForCacheReady(ctx); err != nil {
			t.Fatalf("warm the %s cache: %v", name, err)
		}
		wrap := unwrappedKV
		if release, ok := options.release[name]; ok {
			wrap = func(kv jetstream.KeyValue) jetstream.KeyValue { return heldScanKV{KeyValue: kv, release: release} }
		}
		watcherName := map[string]string{"interest": "interest registry", "session": "session registry"}[name]
		watcherOptions := []kvwatch.Option{kvwatch.WithNow(rig.clock.Now), kvwatch.WithRequestWait(wait)}
		if options.stallRelay {
			watcherOptions = append(watcherOptions, kvwatchtest.WithoutStreamProbe())
		}
		replaceWatcher(t, owner, "watcher", watcherName, wrap, watcherOptions...)
	}
	rig.caches = listenerCaches(registry, sessions, nil, nil)
	hookCaches := rig.caches
	if options.hookCaches != nil {
		hookCaches = options.hookCaches(rig.caches)
	}
	hookListenerKVWatchers(client, hookCaches)
	client.AddDisconnectHook(func() {
		select {
		case rig.disconnected <- struct{}{}:
		default:
		}
	})

	logger := logging.NewWithWriter("test", io.Discard)
	met := metrics.New()
	var served atomic.Pointer[listenerDeps]
	registerListGauges(met, &served)
	gate := newStartingGate("v1", logger)
	deps := holdRouteBounds(&listenerDeps{client: client, registry: registry, sessions: sessions, caches: rig.caches, streamName: bus.Stream})
	if options.receiving != "" {
		receiving := startReceiverRigOnHeldLeaseClock(t, uri, options.receiving, "pod-a", func(_ context.Context, msg *natsgo.Msg) { _ = msg.Ack() }, testReceiveTiming(), productionLeaseConfig())
		receiving.awaitState(t, receiveActive, 10*time.Second)
		deps.receiver = receiving.receiver
	}
	openV1Routes(gate, deps, &served, "test-machine", logger, time.Now())
	mux := http.NewServeMux()
	mux.Handle("/metrics", met.Handler())
	mux.Handle("/v1/", gate)
	if deps.receiver != nil {
		var published atomic.Pointer[listenerDeps]
		published.Store(deps)
		mux.Handle("/healthz", healthzHandler(&published, nil, nil, nil))
	}
	rig.handler = mux
	return rig
}

func (rig *listRig) get(path string) *http.Response {
	recorder := httptest.NewRecorder()
	rig.handler.ServeHTTP(recorder, httptest.NewRequestWithContext(rig.ctx, http.MethodGet, path, nil))
	return recorder.Result()
}

func (rig *listRig) sessionIDs(t *testing.T) []string {
	t.Helper()
	response := rig.get("/v1/sessions")
	var rows []listenerwire.SessionInfo
	if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&rows) != nil {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("GET /v1/sessions: status %d %s, want a 200 list", response.StatusCode, body)
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.SessionID)
	}
	return ids
}

func (rig *listRig) interestIDs(t *testing.T) []string {
	t.Helper()
	response := rig.get("/v1/interests/")
	var rows []store.Interest
	if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&rows) != nil {
		body, _ := io.ReadAll(response.Body)
		t.Fatalf("GET /v1/interests/: status %d %s, want a 200 list", response.StatusCode, body)
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, row.SessionID)
	}
	return ids
}

func (rig *listRig) sample(t *testing.T, gauge string) (int64, bool) {
	t.Helper()
	return gaugeSample(t, rig.handler, gauge)
}

func gaugeSample(t *testing.T, handler http.Handler, gauge string) (int64, bool) {
	t.Helper()
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	body := recorder.Body.String()
	if !strings.Contains(body, "# TYPE "+gauge+" gauge\n") {
		t.Fatalf("/metrics lacks the TYPE line of %s:\n%s", gauge, body)
	}
	for _, line := range strings.Split(body, "\n") {
		if value, ok := strings.CutPrefix(line, gauge+" "); ok {
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatalf("/metrics sample %q: %v", line, err)
			}
			return n, true
		}
	}
	return 0, false
}

func (rig *listRig) assertNoSample(t *testing.T, gauge string) {
	t.Helper()
	if value, ok := rig.sample(t, gauge); ok {
		t.Fatalf("/metrics has %s %d while its list answers refilling, want no sample", gauge, value)
	}
}

func (rig *listRig) assertSample(t *testing.T, gauge string, want int) {
	t.Helper()
	if value, ok := rig.sample(t, gauge); !ok || value != int64(want) {
		t.Fatalf("/metrics %s = %d (sample present: %v), want %d", gauge, value, ok, want)
	}
}

func (rig *listRig) assertBothListsRefilling(t *testing.T) {
	t.Helper()
	assertListRefilling(t, rig.get("/v1/sessions"))
	assertListRefilling(t, rig.get("/v1/interests/"))
	rig.assertNoSample(t, "envoy_active_sessions")
	rig.assertNoSample(t, "envoy_active_interests")
	rig.assertNoSample(t, "envoy_stopped_interests")
}

func (rig *listRig) assertLists(t *testing.T, ids []string) {
	t.Helper()
	if got := rig.sessionIDs(t); !slices.Equal(got, ids) {
		t.Fatalf("GET /v1/sessions lists %v, want %v", got, ids)
	}
	if got := rig.interestIDs(t); !slices.Equal(got, ids) {
		t.Fatalf("GET /v1/interests/ lists %v, want %v", got, ids)
	}
	rig.assertSample(t, "envoy_active_sessions", len(ids))
	rig.assertSample(t, "envoy_active_interests", len(ids))
	rig.assertSample(t, "envoy_stopped_interests", 0)
}

func (rig *listRig) awaitServed(t *testing.T, what string) {
	t.Helper()
	testwait.Until(t, what, rig.listStatuses)
}

func (rig *listRig) listStatuses() (string, bool) {
	sessions, interests := rig.get("/v1/sessions").StatusCode, rig.get("/v1/interests/").StatusCode
	return fmt.Sprintf("GET /v1/sessions %d, GET /v1/interests/ %d", sessions, interests), sessions == http.StatusOK && interests == http.StatusOK
}

func (rig *listRig) register(t *testing.T, ids ...string) {
	t.Helper()
	for _, id := range ids {
		if err := rig.sessions.Put(id, session.SessionEntry{MachineID: "test-machine", Dir: "/test/" + id, SelfSubscribed: true}); err != nil {
			t.Fatalf("register %s's session: %v", id, err)
		}
		if _, err := rig.registry.Upsert(store.Interest{SessionID: id, MachineID: "test-machine", Dir: "/test/" + id}, []string{contracts.LegacyAgentSubject(id)}); err != nil {
			t.Fatalf("register %s's interest: %v", id, err)
		}
	}
}

func (rig *listRig) seed(t *testing.T, ids ...string) {
	t.Helper()
	rig.register(t, ids...)
	testwait.Until(t, fmt.Sprintf("both lists to hold the seeded sessions %v", ids), func() (string, bool) {
		if statuses, served := rig.listStatuses(); !served {
			return statuses, false
		}
		sessions, interests := rig.sessionIDs(t), rig.interestIDs(t)
		return fmt.Sprintf("GET /v1/sessions lists %v, GET /v1/interests/ %v", sessions, interests), slices.Equal(sessions, ids) && slices.Equal(interests, ids)
	})
}

func (rig *listRig) awaitDisconnect(t *testing.T) {
	t.Helper()
	testwait.Receive(t, "the bus to run its disconnect hooks", rig.disconnected)
}

func newRelease(t *testing.T) (<-chan struct{}, func()) {
	t.Helper()
	ch := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(ch) }) }
	t.Cleanup(release)
	return ch, release
}

func TestListsRefuseUntilTheirCopiesCompleteAFirstRead(t *testing.T) {
	t.Parallel()
	interestHeld, releaseInterest := newRelease(t)
	sessionHeld, releaseSession := newRelease(t)
	rig := newListRig(t, listRigOptions{release: map[string]<-chan struct{}{"interest": interestHeld, "session": sessionHeld}})
	ids := []string{"ses_first_a", "ses_first_b"}
	rig.register(t, ids...)

	rig.assertBothListsRefilling(t)

	releaseInterest()
	testwait.Until(t, "the interest list once its copy's read completed", func() (int, bool) {
		status := rig.get("/v1/interests/").StatusCode
		return status, status == http.StatusOK
	})
	if got := rig.interestIDs(t); !slices.Equal(got, ids) {
		t.Fatalf("GET /v1/interests/ lists %v, want %v", got, ids)
	}
	rig.assertSample(t, "envoy_active_interests", len(ids))
	rig.assertSample(t, "envoy_stopped_interests", 0)
	assertListRefilling(t, rig.get("/v1/sessions"))
	rig.assertNoSample(t, "envoy_active_sessions")

	releaseSession()
	rig.awaitServed(t, "the session list once its copy's read completed")
	rig.assertLists(t, ids)
}

func TestListsRefuseAfterTheBoundWithAStaleCopy(t *testing.T) {
	t.Parallel()
	for _, stale := range []string{"session", "interest"} {
		t.Run(stale+" copy", func(t *testing.T) {
			t.Parallel()
			rig := newListRig(t, listRigOptions{})
			ids := []string{"ses_stale_a", "ses_stale_b"}
			rig.seed(t, ids...)
			var cache kvCache = rig.sessions
			if stale == "interest" {
				cache = rig.registry
			}
			cache.Disconnected()

			rig.clock.Advance(staleBound)
			rig.assertLists(t, ids)

			rig.clock.Advance(time.Second)
			assertListRefilling(t, rig.get("/v1/sessions"))
			rig.assertNoSample(t, "envoy_active_sessions")
			if stale == "session" {
				if got := rig.interestIDs(t); !slices.Equal(got, ids) {
					t.Fatalf("GET /v1/interests/ beside a stale session copy lists %v, want %v", got, ids)
				}
				rig.assertSample(t, "envoy_active_interests", len(ids))
				rig.assertSample(t, "envoy_stopped_interests", 0)
			} else {
				assertListRefilling(t, rig.get("/v1/interests/"))
				rig.assertNoSample(t, "envoy_active_interests")
				rig.assertNoSample(t, "envoy_stopped_interests")
			}

			if err := cache.Rewatch(testwait.Context(t), rig.client.Conn); err != nil {
				t.Fatalf("read the %s bucket again: %v", stale, err)
			}
			rig.awaitServed(t, "both lists once the "+stale+" copy read its bucket again")
			rig.assertLists(t, ids)
		})
	}
}

func rawInterestBucket(t testing.TB, client *bus.Client) natsgo.KeyValue {
	t.Helper()
	kv, err := client.JS().KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	return kv
}

func TestTheInterestGaugesCountLiveAndStoppedRowsApart(t *testing.T) {
	t.Parallel()
	rig := newListRig(t, listRigOptions{})
	rig.awaitServed(t, "the lists before storing interests")
	kv := rawInterestBucket(t, rig.client)
	for _, row := range []struct {
		id, machine string
		stopped     bool
	}{
		{"ses_gauge_stopped", "", true},
		{"ses_gauge_live", "test-machine", false},
	} {
		raw := fmt.Appendf(nil, `{"session_id":%q,"machine_id":%q,"stopped":%t,"topics":["notifications.team.gauges"],"updated_at":%d}`, row.id, row.machine, row.stopped, time.Now().UnixMilli())
		if _, err := kv.Put(row.id, raw); err != nil {
			t.Fatalf("store %s: %v", row.id, err)
		}
	}
	testwait.Until(t, "the live gauge fixture to reach the copy", func() (string, bool) {
		if _, ok := rig.registry.Cached("ses_gauge_live"); ok {
			return "cached", true
		}
		return "not cached", false
	})
	rig.assertSample(t, "envoy_active_interests", 1)
	rig.assertSample(t, "envoy_stopped_interests", 1)
}

// If this test fails because it is brittle, delete it.
func TestACompleteEmptyCopyListsNothingAndCountsZero(t *testing.T) {
	t.Parallel()
	rig := newListRig(t, listRigOptions{})
	rig.awaitServed(t, "both lists over empty buckets")
	for _, path := range []string{"/v1/sessions", "/v1/interests/"} {
		if body, _ := io.ReadAll(rig.get(path).Body); string(body) != "[]\n" {
			t.Fatalf("GET %s over an empty bucket answered %q, want []", path, body)
		}
	}
	rig.assertLists(t, []string{})
}

func TestTheListsMakeNoNATSReadWhileNATSStalls(t *testing.T) {
	t.Parallel()
	rig := newListRig(t, listRigOptions{stallRelay: true})
	rig.seed(t, "ses_stall_joined")
	if err := rig.sessions.Put("ses_stall_unsubscribed", session.SessionEntry{MachineID: "test-machine", Dir: "/test/unsubscribed", SelfSubscribed: true}); err != nil {
		t.Fatalf("register a session with no interest: %v", err)
	}
	testwait.Until(t, "the session list to hold the session with no interest", func() ([]string, bool) {
		ids := rig.sessionIDs(t)
		return ids, len(ids) == 2
	})

	rig.relay.stall("")
	defer rig.relay.stall()
	response := rig.get("/v1/sessions")
	var rows []listenerwire.SessionInfo
	if response.StatusCode != http.StatusOK || json.NewDecoder(response.Body).Decode(&rows) != nil {
		t.Fatalf("GET /v1/sessions while NATS stalls: status %d, want a 200 list", response.StatusCode)
	}
	topics := map[string][]string{}
	for _, row := range rows {
		topics[row.SessionID] = row.Topics
	}
	want := map[string][]string{"ses_stall_joined": {contracts.LegacyAgentSubject("ses_stall_joined")}, "ses_stall_unsubscribed": {}}
	if !reflect.DeepEqual(topics, want) {
		t.Fatalf("GET /v1/sessions while NATS stalls listed topics %#v, want %#v", topics, want)
	}
	if got := rig.interestIDs(t); !slices.Equal(got, []string{"ses_stall_joined"}) {
		t.Fatalf("GET /v1/interests/ while NATS stalls lists %v, want [ses_stall_joined]", got)
	}
	rig.assertSample(t, "envoy_active_sessions", 2)
	rig.assertSample(t, "envoy_active_interests", 1)
	rig.assertSample(t, "envoy_stopped_interests", 0)

	const marker = "test.lists.stall.marker"
	if err := rig.client.Connection().Publish(marker, nil); err != nil {
		t.Fatalf("publish the marker after the list reads: %v", err)
	}
	var reads []string
	testwait.Next(t, "the relay to drop the marker published after the list reads", &rig.relay.swallowed, func(subject string) bool {
		if subject == marker {
			return true
		}
		reads = append(reads, subject)
		return false
	})
	if len(reads) > 0 {
		t.Fatalf("the list reads and the scrape while NATS stalls sent %v, which NATS never answers: a list read a bucket", reads)
	}
}

type unreadRewatch struct {
	kvCache
	failed chan<- struct{}
}

func (c unreadRewatch) Rewatch(context.Context, *natsgo.Conn) error {
	select {
	case c.failed <- struct{}{}:
	default:
	}
	return errors.New("the test refused this Rewatch")
}

func TestListsRefuseAfterTheBoundWhileNATSIsDown(t *testing.T) {
	t.Parallel()
	ids := []string{"ses_down_a", "ses_down_b", "ses_down_c"}
	refuseWhileDown := func(t *testing.T, rig *listRig) {
		t.Helper()
		rig.seed(t, ids...)
		rig.server.Stop(t)
		rig.awaitDisconnect(t)
		rig.clock.Advance(staleBound)
		rig.assertLists(t, ids)
		rig.clock.Advance(time.Second)
		rig.assertBothListsRefilling(t)
	}

	t.Run("the reconnect hook reads again", func(t *testing.T) {
		t.Parallel()
		rig := newListRig(t, listRigOptions{})
		refuseWhileDown(t, rig)
		rig.server.Start(t)
		rig.awaitServed(t, "both lists once the reconnect hook read the buckets again")
		rig.assertLists(t, ids)
	})

	t.Run("the monitor reads what the reconnect left unread", func(t *testing.T) {
		t.Parallel()
		failed := make(chan struct{}, 1)
		rig := newListRig(t, listRigOptions{hookCaches: func(caches []listenerCache) []listenerCache {
			unread := make([]listenerCache, len(caches))
			for i, c := range caches {
				unread[i] = listenerCache{name: c.name, cache: unreadRewatch{kvCache: c.cache, failed: failed}}
			}
			return unread
		}})
		refuseWhileDown(t, rig)
		rig.server.Start(t)
		testwait.Receive(t, "the reconnect hook to run its Rewatch", failed)
		var probeErr error
		testwait.Until(t, "the self-health probe to report a copy that needs a read", func() (string, bool) {
			probeErr = checkSelfHealth(rig.caches, nil, nil, nil)
			return fmt.Sprint(probeErr), errors.Is(probeErr, errCacheNeedsRead)
		})
		for _, c := range rig.caches {
			if err := c.cache.WatchErr(); err != nil {
				t.Fatalf("the %s watcher ended (%v): the copy must need a read with its watcher running", c.name, err)
			}
		}
		if !isUnrecoverableSelfHealthFailure(probeErr, rig.client, rig.caches) {
			t.Fatalf("the monitor reads %v as transient, want a rebuild", probeErr)
		}
		rig.assertBothListsRefilling(t)

		monitorUntilRecovered(t, "the copies the reconnect left unread",
			func() error { return checkSelfHealth(rig.caches, nil, nil, nil) },
			func(err error) bool { return isUnrecoverableSelfHealthFailure(err, rig.client, rig.caches) },
			rig.client.Connected,
			func() error {
				return rebuildListenerDependencies(testwait.Context(t), rig.client, rig.caches, nil, nil)
			},
		)
		rig.awaitServed(t, "both lists once the monitor read the buckets again")
		rig.assertLists(t, ids)
	})
}

func closeRecords(t *testing.T, known *session.KnownSessions) (serve func()) {
	t.Helper()
	release := make(chan struct{})
	complete := sync.OnceFunc(func() { close(release) })
	t.Cleanup(complete)
	replaceWatcher(t, known, "watcher", "known session store", func(kv jetstream.KeyValue) jetstream.KeyValue {
		return heldScanKV{KeyValue: kv, release: release}
	})
	if known.Opened() {
		t.Fatal("UNKNOWN: the known-session store serves before its first read has completed")
	}
	return func() {
		t.Helper()
		complete()
		testwait.Eventually(t, "the known-session store to serve again", known.Opened)
	}
}

func copyThatTurns(t *testing.T, known *session.KnownSessions) (turn func(first, then bool)) {
	t.Helper()
	const pastBound = time.Second
	copyClock := &listenerClock{now: time.Now()}
	var servesFirst, servesThen, looked atomic.Bool
	replaceWatcher(t, known, "watcher", "known session store", unwrappedKV, kvwatch.WithRequestWait(untilGiveUp(t)), kvwatchtest.WithoutStreamProbe(), kvwatch.WithNow(func() time.Time {
		now := copyClock.Now()
		serves := &servesFirst
		if looked.Swap(true) {
			serves = &servesThen
		}
		if serves.Load() {
			return now.Add(-pastBound)
		}
		return now
	}))
	testwait.Eventually(t, "the known-session copy's first read", known.Opened)
	known.Disconnected()
	copyClock.Advance(staleBound + pastBound)
	if known.Opened() {
		t.Fatal("control: the known-session copy is served past its stale bound, so nothing refills")
	}
	return func(first, then bool) {
		servesFirst.Store(first)
		servesThen.Store(then)
		looked.Store(false)
	}
}

func recordsWithNoBucket(t *testing.T, url string) *session.KnownSessions {
	t.Helper()
	missing, err := session.OpenKnownSessions(t.Context(), testnats.Connect(t, url), session.WithKnownSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the known-session store: %v", err)
	}
	t.Cleanup(missing.StopWatch)
	if !missing.BucketMissing() {
		t.Fatal("UNKNOWN: the store did not find its bucket missing")
	}
	return missing
}

type clockAtABound struct {
	clock.Clock
	before func()
}

func (c clockAtABound) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	c.before()
	return c.Clock.WithTimeout(ctx, d)
}

func TestAHiddenSessionAnswersAsAnUnknownOneWhileTheCopyOfTheRecordsTurns(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	requireStatus(t, rig.subscribe(t, rig.namedToken(privOwner, "PRIV"), privOwner), http.StatusOK, "PRIV's session's registration")
	rig.makePrivate(t, "PRIV")
	turn := copyThatTurns(t, rig.deps.known)
	token := rig.namedToken(privIntruder, "INFRA")
	for _, copyOf := range []struct {
		name        string
		first, then bool
	}{
		{"serves no more after the first look", true, false},
		{"serves again after the first look", false, true},
	} {
		for what, question := range map[string]struct {
			path   string
			served int
		}{
			"the list":       {"/v1/sessions?include=unresponsive&ids=%s", http.StatusOK},
			"the read":       {"/v1/registry/%s?include=unresponsive", http.StatusNotFound},
			"the interests":  {"/v1/interests/%s", http.StatusNotFound},
			"the successors": {"/v1/sessions/%s/successors", http.StatusOK},
		} {
			want := http.StatusServiceUnavailable
			if copyOf.first {
				want = question.served
			}
			answer := func(sessionID string) (status int, body string) {
				turn(copyOf.first, copyOf.then)
				got := rig.call(t, http.MethodGet, token, fmt.Sprintf(question.path, sessionID), "")
				return got.Code, strings.ReplaceAll(got.Body.String(), sessionID, "<id>")
			}
			hiddenStatus, hidden := answer(privOwner)
			unknownStatus, unknown := answer("ses_no_such_session")
			if hiddenStatus != want || unknownStatus != want || hidden != unknown {
				t.Errorf("%s of a hidden session answers %d %s, and of an unknown one %d %s, where the copy %s: want %d and one answer", what, hiddenStatus, hidden, unknownStatus, unknown, copyOf.name, want)
			}
		}
	}

	js, routes := rig.harness.client.JS(), rig.deps.clock
	config, _ := bus.CopiedBucketConfig(bus.KnownSessionBucket, 1)
	answer := func(sessionID string) (status int, body string) {
		t.Helper()
		if err := js.DeleteKeyValue(bus.KnownSessionBucket); err != nil {
			t.Fatalf("delete the known-session bucket: %v", err)
		}
		known, opened := recordsWithNoBucket(t, rig.url), false
		rig.deps.known, rig.deps.clock = known, clockAtABound{Clock: routes, before: sync.OnceFunc(func() {
			if _, err := js.CreateKeyValue(&config); err != nil {
				t.Fatalf("create the known-session bucket: %v", err)
			}
			known.BucketPresent(t.Context())
			testwait.Eventually(t, "the store to open its bucket under the list", func() bool { return !known.BucketMissing() })
			opened = true
		})}
		got := rig.call(t, http.MethodGet, token, "/v1/sessions?include=unresponsive&ids="+sessionID, "")
		if !opened {
			t.Fatalf("UNKNOWN: the bucket did not open under the list of %s", sessionID)
		}
		return got.Code, got.Body.String()
	}
	hiddenStatus, hidden := answer(privOwner)
	unknownStatus, unknown := answer("ses_no_such_session")
	if hiddenStatus != http.StatusOK || unknownStatus != http.StatusOK || hidden != unknown {
		t.Errorf("the list of a hidden session answers %d %s, and of an unknown one %d %s, where the missing bucket opens under it: want 200 and one answer", hiddenStatus, hidden, unknownStatus, unknown)
	}
}

func TestAListWhileTheRecordsRefillTellsNothingOfAHiddenSession(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	requireStatus(t, rig.subscribe(t, rig.namedToken(privOwner, "PRIV"), privOwner), http.StatusOK, "PRIV's session's registration")
	rig.makePrivate(t, "PRIV")
	serve := closeRecords(t, rig.deps.known)
	token := rig.namedToken(privIntruder, "INFRA")
	const list = "/v1/sessions?include=unresponsive"
	questions := map[string]string{
		"the list with an unknown session":           list + "&ids=ses_no_such_session",
		"the list with a hidden session, registered": list + "&ids=" + privOwner,
		"the whole list":                             list,
	}
	for what, path := range questions {
		answer := rig.call(t, http.MethodGet, token, path, "")
		t.Logf("%s answers %d %s", what, answer.Code, answer.Body.String())
		if answer.Code != http.StatusServiceUnavailable || !strings.Contains(answer.Body.String(), `"code":"`+listenerwire.CodeRefilling+`"`) {
			t.Errorf("%s answers %d %s while the records refill, want 503 refilling as for every other", what, answer.Code, answer.Body.String())
		}
	}
	shown := listed(t, rig.callDispatch(t, http.MethodGet, list+"&ids="+privOwner, ""))
	if _, found := shown[privOwner]; !found {
		t.Errorf("Dispatch's list answers %v while the records refill, want the registered session, which needs none of them", shown)
	}
	serve()
	for what, path := range questions {
		if answer := listed(t, rig.call(t, http.MethodGet, token, path, "")); len(answer) != 0 {
			t.Errorf("%s answers %v once the copy is refilled, want no session", what, answer)
		}
	}
}
