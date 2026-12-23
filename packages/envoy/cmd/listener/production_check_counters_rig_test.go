package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func metricsScrape(t *testing.T, handler http.Handler) string {
	t.Helper()
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET /metrics answered %d: %s", recorder.Code, recorder.Body.String())
	}
	return recorder.Body.String()
}

var productionCounterNames = map[string]string{
	"InterestReaperStopped":       "envoy_interest_reaper_stopped_total",
	"InterestReaperDeleted":       "envoy_interest_reaper_deleted_total",
	"InterestChunksCollected":     "envoy_interest_chunks_collected_total",
	"KnownSessionRefreshes":       "envoy_known_session_refreshes_total",
	"KnownSessionChunksCollected": "envoy_known_session_chunks_collected_total",
}

// stopReportingClock makes the hourly ticker's deferred Stop observable, so a
// stopped known store proves its held pass returned without releasing the answer.
type stopReportingClock struct {
	clock.Clock
	stopped chan time.Duration
}
type stopReportingTimer struct {
	clock.Timer
	period  time.Duration
	stopped chan<- time.Duration
}

func (c *stopReportingClock) NewTimer(d time.Duration) clock.Timer {
	return &stopReportingTimer{c.Clock.NewTimer(d), d, c.stopped}
}
func (t *stopReportingTimer) Stop() bool {
	stopped := t.Timer.Stop()
	t.stopped <- t.period
	return stopped
}

type productionCounterRig struct {
	start                                      time.Time
	client                                     *bus.Client
	harness                                    listenerDeliveryHarness
	known                                      *session.KnownSessions
	met                                        *metrics.Registry
	counters                                   productionCheckCounters
	stamp, interestTimers, knownTimers         *clocktest.Fake
	knownClock                                 *stopReportingClock
	interestWrites, knownWrites, sessionWrites *bucketWriteProbe
	interests, knownRows, sessions             nats.KeyValue
}

// newProductionCounterRig opens the counter rig on client, or on a client of its own where client
// is nil.
func newProductionCounterRig(t *testing.T, client *bus.Client) *productionCounterRig {
	t.Helper()
	start := time.Now().Truncate(time.Millisecond)
	r := &productionCounterRig{start: start, met: metrics.New(), stamp: clocktest.New(start), interestTimers: clocktest.New(start), knownTimers: clocktest.New(start), interestWrites: &bucketWriteProbe{}, knownWrites: &bucketWriteProbe{}, sessionWrites: &bucketWriteProbe{}}
	r.counters = newProductionCheckCounters(r.met)
	r.client = client
	if r.client == nil {
		r.client = setupPublishTestClient(t)
	}
	r.harness = newListenerDeliveryHarnessAt(t, r.client, r.stamp.Now, []store.OpenOption{
		store.WithTimerClock(r.interestTimers),
		store.WithReaperCounters(r.counters.reaper()),
		store.WithBucketWrap(r.interestWrites.wrap),
	}, session.WithSessionBucketWrap(r.sessionWrites.wrap))
	r.knownClock = &stopReportingClock{Clock: r.knownTimers, stopped: make(chan time.Duration, 32)}
	r.known = openKnownSessionsOn(t, r.client.Conn, r.stamp.Now,
		session.WithKnownSessionTimers(r.knownClock),
		session.WithKnownSessionCounters(r.counters.knownSessions()),
		session.WithKnownSessionBucketWrap(r.knownWrites.wrap),
		session.WithKnownSessionTouches(session.KnownSessionTouches{Sessions: func() []session.ListedSession {
			return []session.ListedSession{{SessionID: "ses_counter", UpdatedAt: r.stamp.Now().UnixMilli()}}
		}, Ready: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }}))
	var err error
	r.interests, err = r.client.JS().KeyValue(bus.InterestBucket)
	if err != nil {
		t.Fatal(err)
	}
	r.knownRows, err = r.client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	r.sessions, err = r.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	r.knownTimers.AwaitArmedAt(t, "the known store's hourly ticker", start.Add(time.Hour))
	return r
}

func (r *productionCounterRig) registrationDeps(t *testing.T) *listenerDeps {
	t.Helper()
	delivery, err := connectSessionDelivery([]string{r.client.Conn.ConnectedUrl()}, bus.SessionConsumerInactiveThreshold, r.client, logging.NewWithWriter("test", io.Discard), heldClient(t)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(delivery.close)
	awaitConsumerDeletesAtEnd(t, delivery)
	delivery.relay = &recordingRelay{}
	d := onStillClock(&listenerDeps{client: r.client, registry: r.harness.registry, sessions: r.harness.sessions, known: r.known, consumers: delivery, delivery: &r.harness.config, checkCounters: r.counters}, clocktest.New(r.start))
	d.consumers.checkCounters = r.counters
	return d
}

func productionCounterSamples(t *testing.T, met *metrics.Registry, atStart bool) map[string]int64 {
	t.Helper()
	text := metricsScrape(t, met.Handler())
	values := make(map[string]int64, len(productionCounterNames))
	for field, name := range productionCounterNames {
		if !strings.Contains(text, "# TYPE "+name+" counter\n") {
			t.Errorf("/metrics has no TYPE line for %s: %s", name, text)
		}
		for _, line := range strings.Split(text, "\n") {
			if strings.HasPrefix(line, name+"{") {
				t.Errorf("%s has labels: %s", name, line)
			}
			sample, value, found := strings.Cut(line, " ")
			if !found || sample != name && !strings.HasPrefix(sample, name+"{") {
				continue
			}
			if atStart {
				t.Errorf("%s has a sample at registration, want TYPE and no sample: %s", name, line)
			}
			n, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			values[field+strings.TrimPrefix(sample, name)] = n
		}
	}
	return values
}

func (r *productionCounterRig) resetWrites() {
	for _, probe := range []*bucketWriteProbe{r.interestWrites, r.knownWrites, r.sessionWrites} {
		probe.writes.Store(0)
		probe.conflicts.Store(0)
		probe.mu.Lock()
		probe.attempts = nil
		probe.mu.Unlock()
	}
}

func (r *productionCounterRig) requireCounts(t *testing.T, before map[string]int64, path string, sent int64) {
	t.Helper()
	if path != "" && sent <= 0 {
		t.Errorf("%s sent %d observed bucket writes; want at least one write through its bucket wrapper", path, sent)
	}
	after := productionCounterSamples(t, r.met, false)
	for field := range productionCounterNames {
		want := int64(0)
		if field == path {
			want = sent
		}
		if got := after[field] - before[field]; got != want {
			t.Errorf("%s moved by %d; want %d writes sent by %s", field, got, want, path)
		}
	}
}

func counterFixtureURL(t *testing.T, chunked bool) string {
	t.Helper()
	if chunked {
		return kvchunktest.SmallPayloadURL(t)
	}
	return testnats.URL(t)
}

func counterTopics(chunked bool) []string {
	if chunked {
		// The small-payload server needs only 240 topics to lay the record out
		// in two chunks, without comparing thousands of topics.
		return kvchunktest.Topics("counter", 240)
	}
	return []string{"notifications.team.counter"}
}

func requireCounterLayout(t *testing.T, kv nats.KeyValue, id string, chunked bool) {
	t.Helper()
	entry, err := kv.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	layout, err := kvchunk.ReadLayout(entry.Value())
	if err != nil {
		t.Fatal(err)
	}
	if chunked && layout.Chunks != 2 {
		t.Fatalf("fixture %s has %d chunks; want 2", id, layout.Chunks)
	}
	if !chunked && layout.Chunked() {
		t.Fatalf("fixture %s is chunked; want a whole record", id)
	}
}

func (r *productionCounterRig) seedInterest(t *testing.T, chunked bool) {
	t.Helper()
	if _, err := r.harness.registry.Upsert(store.Interest{SessionID: "ses_counter", MachineID: "test-machine", Dir: "/work/counter"}, counterTopics(chunked)); err != nil {
		t.Fatal(err)
	}
	requireCounterLayout(t, r.interests, "ses_counter", chunked)
}

func (r *productionCounterRig) seedKnown(t *testing.T, chunked bool) {
	t.Helper()
	record := session.KnownSession{SessionID: "ses_counter", Title: "known counter", Topics: counterTopics(chunked), Principal: "counter@example.com"}
	admission, err := r.known.AdmitRegistration(testwait.Context(t), record.SessionID, record.Principal, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.known.RecordRegistrationWithin(testwait.Context(t), admission, record, nil); err != nil {
		t.Fatal(err)
	}
	requireCounterLayout(t, r.knownRows, record.SessionID, chunked)
}

func (r *productionCounterRig) reap(t *testing.T) {
	t.Helper()
	if _, err := r.harness.registry.Reap(testwait.Context(t), func(string) (bool, error) { return false, nil }, interestLastWrite(r.harness.registry), store.InterestReapGrace); err != nil {
		t.Fatal(err)
	}
}

func (r *productionCounterRig) knownPass(t *testing.T) {
	t.Helper()
	next := r.knownTimers.Now().Add(time.Hour)
	r.knownTimers.AwaitArmedAt(t, "the next known pass", next)
	r.knownTimers.Set(next)
	r.knownTimers.AwaitArmedAt(t, "the known pass to finish", next.Add(time.Hour))
}

func (r *productionCounterRig) seedOrphan(t *testing.T, known bool) string {
	t.Helper()
	const key = "=chunk.BBBBBBBBBBBBBBBBBBBBBBBBBB.0"
	kv := r.interests
	if known {
		kv = r.knownRows
	}
	if _, err := kv.Put(key, []byte("a chunk whose writer never sent its manifest")); err != nil {
		t.Fatal(err)
	}
	// Watch delivery is ordered: the later sentinel proves the chunk was delivered too.
	const id = "ses_collection_sentinel"
	var value []byte
	var err error
	if known {
		value, err = json.Marshal(session.KnownSession{SessionID: id, LastSeen: r.stamp.Now().UnixMilli()})
	} else {
		value, err = json.Marshal(store.Interest{SessionID: id, MachineID: "test-machine", Topics: []string{"notifications.team.sentinel"}, UpdatedAt: r.stamp.Now().UnixMilli()})
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := kv.Put(id, value); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the collection sentinel to follow its orphan chunk into the copy", func() bool {
		if known {
			_, ok := r.known.Get(id)
			return ok
		}
		_, ok := r.harness.registry.Cached(id)
		return ok
	})
	r.stamp.Advance(kvchunk.Grace + time.Millisecond)
	return key
}

func (r *productionCounterRig) interestLoop(t *testing.T) (context.CancelFunc, <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	done := r.harness.registry.StartReaper(ctx, func(string) (bool, error) { return true, nil }, interestLastWrite(r.harness.registry), time.Hour, store.InterestReapGrace)
	t.Cleanup(func() { cancel(); testwait.Receive(t, "the interest collection loop to end", done) })
	next := r.interestTimers.Now().Add(time.Hour)
	r.interestTimers.AwaitArmedAt(t, "the interest collection tick", next)
	r.interestTimers.Set(next)
	return cancel, done
}

// newCounterTermRig is the term rig on a NATS server of its own whose max payload is 64 KiB
// (recordSizeBus), so a grown record is stored in chunks, its relays started and given the
// machine's durable binding where owns is true.
func newCounterTermRig(t *testing.T, owns bool) *termWeightRig {
	t.Helper()
	client, _ := recordSizeBus(t, 0)
	r := &termWeightRig{productionCounterRig: newProductionCounterRig(t, client)}
	r.deps = r.registrationDeps(t)
	r.deps.consumers.rewrites = newSessionRewrites(r.harness.sessions, clocktest.New(r.start), r.counters.SessionConsumerRepairRewrites, logging.NewWithWriter("test", io.Discard))
	t.Cleanup(func() {
		r.deps.consumers.rewrites.stopping()
		r.deps.consumers.rewrites.close()
		r.deps.consumers.rewrites.await(testwait.Context(t))
	})
	r.routes = http.NewServeMux()
	registerV1Routes(r.routes, r.deps, "test-machine", logging.NewWithWriter("test", io.Discard))
	if owns {
		ownTermWeightRig(t, r)
	}
	return r
}

// ownTermWeightRig gives an existing rig its machine's durable binding without changing the
// server its bucket observers read.
func ownTermWeightRig(t *testing.T, r *termWeightRig) {
	t.Helper()
	relays, err := startSessionRelays(r.deps.consumers, r.harness.config)
	if err != nil {
		t.Fatal(err)
	}
	relays.clock = clocktest.New(r.start)
	t.Cleanup(func() {
		testwait.Returns(t, "the counter rig's session relays to stop", func() { relays.stop(testwait.Context(t)) })
	})
	relays.setOwned(true)
}
