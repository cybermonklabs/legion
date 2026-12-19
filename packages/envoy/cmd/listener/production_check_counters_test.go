package main

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/kvchunk"
	"github.com/sjawhar/envoy/internal/kvchunk/kvchunktest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

var productionCounterNames = map[string]string{
	"InterestReaperStopped":       "envoy_interest_reaper_stopped_total",
	"InterestReaperDeleted":       "envoy_interest_reaper_deleted_total",
	"InterestChunksCollected":     "envoy_interest_chunks_collected_total",
	"KnownSessionRefreshes":       "envoy_known_session_refreshes_total",
	"KnownSessionChunksCollected": "envoy_known_session_chunks_collected_total",
}

type observedBucketWrite struct {
	kind, key string
	value     []byte
	revision  uint64
}

// bucketWriteProbe counts each call once its inner call returns, except nats.ErrInvalidKey,
// which nats.go answers before sending anything. Sent attempts the bucket refuses still count.
// It can hold an answer only after the real bucket has committed the write.
type bucketWriteProbe struct {
	nats.KeyValue
	writes       atomic.Int64
	conflicts    atomic.Int64
	beforeUpdate func(string)
	after        func(observedBucketWrite)
}

func (p *bucketWriteProbe) write(kind, key string, value []byte, call func() (uint64, error)) (uint64, error) {
	if kind == "Update" && p.beforeUpdate != nil {
		p.beforeUpdate(key)
	}
	revision, err := call()
	if !errors.Is(err, nats.ErrInvalidKey) {
		p.writes.Add(1)
	}
	if bus.IsCASConflict(err) {
		p.conflicts.Add(1)
	}
	if err == nil && p.after != nil {
		p.after(observedBucketWrite{kind, key, slices.Clone(value), revision})
	}
	return revision, err
}

func (p *bucketWriteProbe) Put(key string, value []byte) (uint64, error) {
	return p.write("Put", key, value, func() (uint64, error) { return p.KeyValue.Put(key, value) })
}
func (p *bucketWriteProbe) Create(key string, value []byte) (uint64, error) {
	return p.write("Create", key, value, func() (uint64, error) { return p.KeyValue.Create(key, value) })
}
func (p *bucketWriteProbe) Update(key string, value []byte, revision uint64) (uint64, error) {
	return p.write("Update", key, value, func() (uint64, error) { return p.KeyValue.Update(key, value, revision) })
}
func (p *bucketWriteProbe) Delete(key string, opts ...nats.DeleteOpt) error {
	_, err := p.write("Delete", key, nil, func() (uint64, error) { return 0, p.KeyValue.Delete(key, opts...) })
	return err
}

// wrap installs p over kv: over its legacy handle, and as its jetstream twin (bucketWriteProbeJS)
// over the jetstream handle a write under its caller's context goes through (watchHandleFor), on
// kv's own connection.
func (p *bucketWriteProbe) wrap(kv bus.KeyValue) bus.KeyValue {
	p.KeyValue = kv.Legacy()
	return bus.NewKeyValue(p, watchHandleFor(p, kv.WatchHandle()), kv.Streams())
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

func (r *productionCounterRig) registrationDeps(t *testing.T) *listenerDeps {
	t.Helper()
	return onStillClock(&listenerDeps{client: r.client, registry: r.harness.registry, sessions: r.harness.sessions, known: r.known, consumers: setupSessionConsumers(t, r.client), delivery: &r.harness.config}, clocktest.New(r.start))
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
			if !strings.HasPrefix(line, name+" ") {
				continue
			}
			if atStart {
				t.Errorf("%s has a sample at registration, want TYPE and no sample: %s", name, line)
			}
			n, err := strconv.ParseInt(strings.TrimPrefix(line, name+" "), 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			values[field] = n
		}
	}
	return values
}

func (r *productionCounterRig) resetWrites() {
	for _, probe := range []*bucketWriteProbe{r.interestWrites, r.knownWrites, r.sessionWrites} {
		probe.writes.Store(0)
		probe.conflicts.Store(0)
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

func counterTopics(chunked bool) []string {
	if chunked {
		return kvchunktest.Topics("counter", 4000)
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
	admission, err := r.known.AdmitRegistration(testwait.Context(t), record.SessionID, record.Principal)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.known.RecordRegistrationWithin(testwait.Context(t), admission, record); err != nil {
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
