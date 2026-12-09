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
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// staleBound is the kvwatch stale bound the listener's session and interest copies run with: the
// session bucket's MaxAge (session.BucketMaxAge) is more than twice it and the interest bucket has
// none, so the 2-minute default applies.
const staleBound = 2 * time.Minute

// assertListRefilling fails the test unless response is the list routes' refilling answer: 503,
// Retry-After: 5, and the refilling code beside its message.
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
	want := map[string]any{"error": "envoy: the agent list is refilling; try again in a moment", "code": "refilling"}
	if !reflect.DeepEqual(answer, want) {
		t.Fatalf("body %s, want %v", body, want)
	}
}

// listenerClock is a clock a test injects and moves by hand, under a lock because the listener's
// own goroutines read it: the rig's watchers measure a stale episode on it, and the known-session
// store's sweeper reads it (knownSessionRig).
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

// heldScanKV is a bucket's jetstream handle whose watch delivers every record but holds back the
// nil that ends its scan until release is closed, so the read it begins stays under way.
type heldScanKV struct {
	jetstream.KeyValue
	release <-chan struct{}
	t       *testing.T
}

func (kv heldScanKV) Watch(ctx context.Context, keys string, opts ...jetstream.WatchOpt) (jetstream.KeyWatcher, error) {
	ctx, cancel := context.WithCancel(ctx)
	watcher, err := kv.KeyValue.Watch(ctx, keys, opts...)
	if err != nil {
		cancel()
		return nil, err
	}
	held := &heldScanWatcher{KeyWatcher: watcher, updates: make(chan jetstream.KeyValueEntry), done: make(chan struct{}), cancel: cancel, t: kv.t}
	go func() {
		defer close(held.done)
		defer close(held.updates)
		scanning := true
		for {
			var entry jetstream.KeyValueEntry
			select {
			case next, ok := <-watcher.Updates():
				if !ok {
					return
				}
				entry = next
			case <-ctx.Done():
				return
			}
			if entry == nil && scanning {
				scanning = false
				select {
				case <-kv.release:
				case <-ctx.Done():
					return
				}
			}
			select {
			case held.updates <- entry:
			case <-ctx.Done():
				return
			}
		}
	}()
	return held, nil
}

// heldScanWatcher is heldScanKV's watcher, whose updates its goroutine forwards from the real one.
type heldScanWatcher struct {
	jetstream.KeyWatcher
	updates chan jetstream.KeyValueEntry
	done    chan struct{}
	cancel  context.CancelFunc
	t       *testing.T
}

func (w *heldScanWatcher) Updates() <-chan jetstream.KeyValueEntry { return w.updates }

// Stop releases a held scan or send before joining the forwarding goroutine.
func (w *heldScanWatcher) Stop() error {
	w.cancel()
	err := w.KeyWatcher.Stop()
	bound := testwait.UntilGiveUp(w.t)
	if w.t.Failed() {
		bound = testwait.CleanupShare
	}
	if _, ok := testwait.Within(w.done, bound); !ok {
		w.t.Error("the held scan forwarder did not return after cancellation")
		return errors.Join(err, errors.New("the held scan forwarder did not return after cancellation"))
	}
	return err
}

// replaceWatcher ends the cache watcher in owner's field named field (the watcher of a
// *session.SessionRegistry, a *store.Registry or a *session.KnownSessions, or a *store.Registry's
// roleWatcher) and puts in its place a new one named name, watching through the jetstream handle
// wrap makes of the old one's, feeding the same cache, built with options, and started. The
// replacement starts with its own unread watcher state, even if the cache was already warm.
// Callers replace during setup, before starting readers that rely on the replacement.
// The interest, session and known-session stores take no kvwatch.Option for their watchers that a
// test here can pass (only the role claim watcher has one, store.WithRoleClaimWatch; the
// known-session store's withKnownSessionWatch is unexported, for the session package's own tests),
// so this is how a test here gives one of their watchers options.
// The field is read and written under the lock owner's other readers of it hold (watcherGuard),
// and the old watcher is ended outside that lock, as the session package's own swap does (useKV).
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

// watcherGuard is the lock owner's own readers of its watcher fields hold on other goroutines: a
// *session.KnownSessions's openMu, which every read of its watcher takes, and a
// *session.SessionRegistry's mu, under which its consumes' deliveries, its expiry timers and its
// reaper read the watcher (following). A *store.Registry reads its two fields with no lock, since
// production writes them once, at its open, so the swap there takes none.
func watcherGuard(t *testing.T, owner any) sync.Locker {
	t.Helper()
	var lock string
	switch owner.(type) {
	case *session.KnownSessions:
		lock = "openMu"
	case *session.SessionRegistry:
		lock = "mu"
	case *store.Registry:
		return noLock{}
	default:
		t.Fatalf("replaceWatcher does not know which lock guards the watcher of a %T", owner)
	}
	field := reflect.ValueOf(owner).Elem().FieldByName(lock)
	return reflect.NewAt(field.Type(), unsafe.Pointer(field.UnsafeAddr())).Interface().(*sync.RWMutex)
}

// noLock is the sync.Locker of a field no lock guards (watcherGuard).
type noLock struct{}

func (noLock) Lock()   {}
func (noLock) Unlock() {}

// unwrappedKV is the wrap of a replaced watcher that watches through the old one's own jetstream
// handle (replaceWatcher).
func unwrappedKV(kv jetstream.KeyValue) jetstream.KeyValue { return kv }

// listRig is an in-process listener over its own NATS server: the interest and session stores, the
// /v1 routes behind the start gate main opens, the list gauges on /metrics, and the connection
// hooks main registers, with the stores' watchers on clock.
type listRig struct {
	server *testnats.Server
	// relay is what the client reaches the server through when the rig was built with stallRelay,
	// and nil otherwise.
	relay    *subjectStallRelay
	client   *bus.Client
	clock    *listenerClock
	registry *store.Registry
	sessions *session.SessionRegistry
	caches   []listenerCache
	handler  http.Handler
	// disconnected receives once the disconnect hooks main registers have run for a disconnect.
	disconnected chan struct{}
}

// listRigOptions shapes newListRig: release, when not nil, holds each store's first read until it
// is closed (heldScanKV), keyed "interest" and "session"; hookCaches, when not nil, is what the
// connection hooks get in place of the rig's caches; stallRelay connects the client through a
// subjectStallRelay (listRig.relay), which a row stalls so that NATS answers none of its requests
// while the connection stays up.
type listRigOptions struct {
	release    map[string]<-chan struct{}
	hookCaches func([]listenerCache) []listenerCache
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
	// The prompt reconnect redials within milliseconds of the server's return rather than on
	// nats.go's next 1 s ReconnectWait; a row that restarts the server waits for what the reconnect
	// does.
	connectOptions := []bus.ConnectOption{bus.WithReplicas(1), bus.WithPromptReconnect()}
	if options.stallRelay {
		// The keeper ($JS.API.STREAM.INFO every 30 s) and followDeployedSubjects (every 60 s) also
		// read the stream in the background; under the stalled relay hold both off so every request
		// the row sees is one a list read made (TestTheListsMakeNoNATSReadWhileNATSStalls).
		connectOptions = append(connectOptions, bus.WithKeepInterval(backgroundReadsHeld), bus.WithStreamSubjectsRefresh(backgroundReadsHeld))
	}
	client, err := bus.ConnectOwningStream([]string{uri}, heldClient(t, connectOptions...)...)
	if err != nil {
		t.Fatalf("connect bus: %v", err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	openOptions := []store.OpenOption{store.WithReplicas(1)}
	if options.stallRelay {
		// The role claims watcher reads its bucket's stream every 2 s too; under the stalled relay
		// it runs no such read (TestTheListsMakeNoNATSReadWhileNATSStalls).
		openOptions = append(openOptions, store.WithRoleClaimWatch(kvwatch.WithStreamProbeInterval(0)))
	}
	registry, err := store.Open(ctx, client.Conn, openOptions...)
	if err != nil {
		t.Fatalf("open the interest store: %v", err)
	}
	// StopWatch reads the store's current watcher fields, including replaceWatcher's replacements.
	t.Cleanup(registry.StopWatch)
	sessions, err := session.OpenSessionRegistry(ctx, client.Conn, session.WithSessionReplicas(1))
	if err != nil {
		t.Fatalf("open the session store: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	rig := &listRig{
		server: server,
		relay:  relay,
		client: client,
		// The watchers measure a stale episode on this clock alone, from moments it gave them, so
		// where it starts reads nothing of the machine's own.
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
			wrap = func(kv jetstream.KeyValue) jetstream.KeyValue { return heldScanKV{KeyValue: kv, release: release, t: t} }
		}
		watcherName := map[string]string{"interest": "interest registry", "session": "session registry"}[name]
		watcherOptions := []kvwatch.Option{kvwatch.WithNow(rig.clock.Now)}
		if options.stallRelay {
			// No periodic read of the bucket's stream: under the stalled relay, every request the
			// row reads must be one a list read made (TestTheListsMakeNoNATSReadWhileNATSStalls).
			watcherOptions = append(watcherOptions, kvwatch.WithStreamProbeInterval(0))
		}
		replaceWatcher(t, owner, "watcher", watcherName, wrap, watcherOptions...)
	}
	rig.caches = listenerCaches(registry, sessions, nil)
	hookCaches := rig.caches
	if options.hookCaches != nil {
		hookCaches = options.hookCaches(rig.caches)
	}
	hookListenerKVWatchers(client, hookCaches)
	// Disconnect hooks run in the order they were added, so this one runs after main's. A hook runs
	// inside nats.go's callback, so it never blocks there.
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
	deps := &listenerDeps{client: client, registry: registry, sessions: sessions, caches: rig.caches, streamName: bus.Stream}
	// The moment the listener began listening only stamps the open's log line, which the rig
	// discards.
	openV1Routes(gate, deps, &served, "test-machine", logger, time.Now())
	mux := http.NewServeMux()
	mux.Handle("/metrics", met.Handler())
	mux.Handle("/v1/", gate)
	rig.handler = mux
	return rig
}

// get answers a GET of path from the rig's routes.
func (rig *listRig) get(path string) *http.Response {
	recorder := httptest.NewRecorder()
	rig.handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil))
	return recorder.Result()
}

// sessionIDs is the session ids a 200 GET /v1/sessions lists, failing the test on any other answer.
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

// interestIDs is the session ids a 200 GET /v1/interests/ lists, failing the test on any other
// answer.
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

// sample is gauge's sample on the rig's /metrics, and whether the scrape has one (gaugeSample).
func (rig *listRig) sample(t *testing.T, gauge string) (int64, bool) {
	t.Helper()
	return gaugeSample(t, rig.handler, gauge)
}

// gaugeSample is gauge's sample on the /metrics that handler serves, and whether the scrape has
// one. The scrape always carries the gauge's TYPE line, which the test checks too.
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

// assertNoSample fails the test when /metrics has a sample of gauge.
func (rig *listRig) assertNoSample(t *testing.T, gauge string) {
	t.Helper()
	if value, ok := rig.sample(t, gauge); ok {
		t.Fatalf("/metrics has %s %d while its list answers refilling, want no sample", gauge, value)
	}
}

// assertSample fails the test unless /metrics has gauge's sample want.
func (rig *listRig) assertSample(t *testing.T, gauge string, want int) {
	t.Helper()
	if value, ok := rig.sample(t, gauge); !ok || value != int64(want) {
		t.Fatalf("/metrics %s = %d (sample present: %v), want %d", gauge, value, ok, want)
	}
}

// assertBothListsRefilling fails the test unless both list routes answer refilling and neither
// list gauge has a sample.
func (rig *listRig) assertBothListsRefilling(t *testing.T) {
	t.Helper()
	assertListRefilling(t, rig.get("/v1/sessions"))
	assertListRefilling(t, rig.get("/v1/interests/"))
	rig.assertNoSample(t, "envoy_active_sessions")
	rig.assertNoSample(t, "envoy_active_interests")
	rig.assertNoSample(t, "envoy_stopped_interests")
}

// assertLists fails the test unless both lists answer 200 listing exactly ids, the active gauges
// count them, and the stopped gauge counts zero.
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

// awaitServed waits until both lists answer 200.
func (rig *listRig) awaitServed(t *testing.T, what string) {
	t.Helper()
	testwait.Until(t, what, rig.listStatuses)
}

// listStatuses reads both lists' status codes, and whether both are 200.
func (rig *listRig) listStatuses() (string, bool) {
	sessions, interests := rig.get("/v1/sessions").StatusCode, rig.get("/v1/interests/").StatusCode
	return fmt.Sprintf("GET /v1/sessions %d, GET /v1/interests/ %d", sessions, interests), sessions == http.StatusOK && interests == http.StatusOK
}

// register stores each session id's session and interest through the rig's stores.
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

// seed registers each session id (register) and waits until both lists hold exactly them.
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

// awaitDisconnect waits until the disconnect hooks have run for the disconnect the test caused.
func (rig *listRig) awaitDisconnect(t *testing.T) {
	t.Helper()
	testwait.Receive(t, "the bus to run its disconnect hooks", rig.disconnected)
}

// newRelease returns a channel heldScanKV holds a scan's nil on, and the func that releases it,
// which the test's end calls too.
func newRelease(t *testing.T) (<-chan struct{}, func()) {
	t.Helper()
	ch := make(chan struct{})
	var once sync.Once
	release := func() { once.Do(func() { close(ch) }) }
	t.Cleanup(release)
	return ch, release
}

// Until a copy has completed its first read of its bucket, a list built from it could be missing
// any live agent, so both list routes answer the refilling 503 with Retry-After and neither gauge
// has a sample, though the copies already hold every record the reads delivered. The interest
// copy's read completing serves its own list, while the session list, whose rows join both copies,
// waits for the session copy's too; once both reads complete, both lists answer 200 with every
// record and the gauges count them.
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

// A copy that stopped following its bucket is served for the stale bound, and past it the lists
// built from it answer refilling with no gauge sample. A stale session copy refuses the session
// list alone; a stale interest copy refuses both, since every session row joins it. A read that
// completes serves both lists again.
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

// rawInterestBucket opens the bucket for tests that seed a stopped row directly, without a
// registration or a reaper pass.
func rawInterestBucket(t testing.TB, client *bus.Client) natsgo.KeyValue {
	t.Helper()
	kv, err := client.JS().KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatalf("open the interest bucket: %v", err)
	}
	return kv
}

// TestTheInterestGaugesCountLiveAndStoppedRowsApart seeds one live row and one stopped row.
// Each gauge must count one row, even though neither row has a live session entry.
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
	// The watcher sees the second write only after processing the first.
	testwait.Until(t, "the live gauge fixture to reach the copy", func() (string, bool) {
		if _, ok := rig.registry.Cached("ses_gauge_live"); ok {
			return "cached", true
		}
		return "not cached", false
	})
	rig.assertSample(t, "envoy_active_interests", 1)
	rig.assertSample(t, "envoy_stopped_interests", 1)
}

// A complete read of an empty bucket is a complete empty list: 200 [] from both routes, and gauges
// that read 0, the one case a 0 means no sessions.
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

// A list read answers from the copies alone: with NATS answering no request (the connection stays
// up, its core PINGs are answered, and every request waits out its deadline), GET /v1/sessions
// answers, a session the interest copy holds nothing for included, where a read-through of that
// session's interest would send a request NATS never answers and wait out its 10 s deadline.
// GET /v1/interests/ and the gauges read no bucket either.
//
// The rig's client reaches NATS through a relay that, once stalled, drops every request and records
// each one it drops, in the order the client sent them. Once the reads and the scrape have
// answered, the client publishes a marker, which reaches the relay after every request the reads
// sent, so the requests the relay dropped before the marker are every one the reads made. The
// rig's watchers run no periodic read of their buckets' streams (kvwatch.WithStreamProbeInterval),
// and the stall delivers them no record, so every request the relay drops before the marker is a
// list's, and the row allows none.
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
	// Every request reaches NATS again before the cleanups end the watchers.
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

// unreadRewatch is a cache whose Rewatch fails, signalling failed, as a reconnect hook's Rewatch
// fails when NATS refuses it, while the cache's own watcher keeps running.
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

// nats.go keeps a KV watcher's subscription open through an outage, so a NATS server that goes
// away ends no watcher, and only the bus's disconnect hook says the copies stopped following their
// buckets. Within the stale bound the lists still answer from the copies; past it, both answer
// refilling with Retry-After and no gauge sample. When the server returns, the reconnect hook reads
// every bucket again and the lists answer 200 with every session. A reconnect whose Rewatch failed
// leaves the copies needing a read, which the self-health monitor's next connected tick makes.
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
			probeErr = checkSelfHealth(rig.caches, nil, nil)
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
			func() error { return checkSelfHealth(rig.caches, nil, nil) },
			func(err error) bool { return isUnrecoverableSelfHealthFailure(err, rig.client, rig.caches) },
			rig.client.Connected,
			func() error {
				return rebuildListenerDependencies(testwait.Context(t), rig.client, rig.caches, nil, "", nil, nil)
			},
		)
		rig.awaitServed(t, "both lists once the monitor read the buckets again")
		rig.assertLists(t, ids)
	})
}
