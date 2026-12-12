//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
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

func newProductionCounterRig(t *testing.T) *productionCounterRig {
	t.Helper()
	start := time.Now().Truncate(time.Millisecond)
	r := &productionCounterRig{start: start, met: metrics.New(), stamp: clocktest.New(start), interestTimers: clocktest.New(start), knownTimers: clocktest.New(start), interestWrites: &bucketWriteProbe{}, knownWrites: &bucketWriteProbe{}, sessionWrites: &bucketWriteProbe{}}
	r.counters = newProductionCheckCounters(r.met)
	r.client = setupPublishTestClient(t)
	r.harness = newListenerDeliveryHarnessWith(t, r.client, []store.OpenOption{
		store.WithClock(r.stamp.Now), store.WithTimerClock(r.interestTimers),
		store.WithReaperCounters(r.counters.reaper()),
		store.WithBucketWrap(r.interestWrites.wrap),
	}, session.WithSessionClock(r.stamp.Now), session.WithSessionBucketWrap(r.sessionWrites.wrap))
	r.knownClock = &stopReportingClock{Clock: r.knownTimers, stopped: make(chan time.Duration, 32)}
	r.known = openKnownSessionsOn(t, r.client.Conn, r.stamp.Now,
		session.WithKnownSessionTimers(r.knownClock),
		session.WithKnownSessionCounters(r.counters.knownSessions()),
		session.WithKnownSessionBucketWrap(r.knownWrites.wrap),
		session.WithKnownSessionTouches(session.KnownSessionTouches{Sessions: func() []string { return []string{"ses_counter"} }, Ready: func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }}))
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
	if _, err := r.harness.registry.Reap(func(string) (bool, error) { return false, nil }, interestLastWrite(r.harness.registry), store.InterestReapGrace); err != nil {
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

func TestEachProductionCheckCounterCountsItsPath(t *testing.T) {
	t.Parallel()
	covered := map[string]bool{}
	for _, row := range []struct {
		name, path      string
		chunked, beaten bool
	}{
		{name: "stop whole", path: "InterestReaperStopped"},
		{name: "stop two chunks", path: "InterestReaperStopped", chunked: true},
		{name: "delete whole", path: "InterestReaperDeleted"},
		{name: "delete two chunks", path: "InterestReaperDeleted", chunked: true},
		{name: "touch whole", path: "KnownSessionRefreshes"},
		{name: "touch two chunks", path: "KnownSessionRefreshes", chunked: true},
		{name: "interest chunk collection", path: "InterestChunksCollected"},
		{name: "known chunk collection", path: "KnownSessionChunksCollected"},
		{name: "beaten touch of two chunks", path: "KnownSessionRefreshes", chunked: true, beaten: true},
		{name: "registration"},
		{name: "unsubscribe"},
		{name: "clean stop"},
	} {
		if row.path != "" {
			covered[row.path] = true
		}
		t.Run(row.name, func(t *testing.T) {
			r := newProductionCounterRig(t)
			productionCounterSamples(t, r.met, true)
			var orphan string
			switch row.path {
			case "InterestReaperStopped", "InterestReaperDeleted":
				r.seedInterest(t, row.chunked)
			case "KnownSessionRefreshes":
				r.seedKnown(t, row.chunked)
			case "InterestChunksCollected":
				orphan = r.seedOrphan(t, false)
			case "KnownSessionChunksCollected":
				orphan = r.seedOrphan(t, true)
			}
			var deps *listenerDeps
			if row.path == "" {
				deps = r.registrationDeps(t)
				if row.name != "registration" {
					subscribeWarnings(t, deps, "notifications.team.counter", "notifications.team.kept")
				}
			}
			before := productionCounterSamples(t, r.met, false)
			r.resetWrites()
			var sent int64
			switch row.path {
			case "InterestReaperStopped", "InterestReaperDeleted":
				age := store.InterestReapAllowance(store.InterestReapGrace) + time.Millisecond
				if row.path == "InterestReaperDeleted" {
					age = store.InterestReapAllowance(store.StoppedInterestRetention) + time.Millisecond
				}
				r.stamp.Advance(age)
				r.reap(t)
				if row.path == "InterestReaperStopped" {
					got, _, err := r.harness.registry.RefreshAt(testwait.Context(t), "ses_counter")
					if err != nil || !got.Stopped {
						t.Fatalf("stop = %+v, %v; want a stopped row", got, err)
					}
				} else if _, err := r.interests.Get("ses_counter"); !errors.Is(err, nats.ErrKeyNotFound) {
					t.Fatalf("deleted row read = %v; want no row", err)
				}
				sent = r.interestWrites.writes.Load()
			case "KnownSessionRefreshes":
				r.stamp.Advance(25 * time.Hour)
				if row.beaten {
					replacedChunks := kvchunktest.HeadLayout(t, r.knownRows, "ses_counter").Keys()
					var once sync.Once
					r.knownWrites.beforeUpdate = func(key string) {
						if key != "ses_counter" {
							return
						}
						once.Do(func() {
							value, err := json.Marshal(session.KnownSession{SessionID: key, Title: "winner", LastSeen: r.stamp.Now().UnixMilli(), Principal: "winner@example.com", PrincipalRecorded: true})
							if err != nil {
								panic(err)
							}
							if _, err := r.knownRows.Put(key, value); err != nil {
								panic(err)
							}
							// The other registration owns cleanup of the chunks its head replaced.
							// Leave this pass to count only the losing touch's writes.
							for _, chunk := range replacedChunks {
								if err := r.knownRows.Delete(chunk); err != nil {
									panic(err)
								}
							}
						})
					}
				}
				r.knownPass(t)
				got, found, err := r.known.Read(testwait.Context(t), "ses_counter")
				if err != nil || !found || got.LastSeen != r.stamp.Now().UnixMilli() {
					t.Errorf("touch = %+v, %t, %v; want last_seen at %d", got, found, err, r.stamp.Now().UnixMilli())
				}
				if row.beaten {
					if got.Title != "winner" || got.Principal != "winner@example.com" || r.knownWrites.conflicts.Load() != 1 {
						t.Errorf("beaten touch = %+v, CAS refusals %d; want the winning registration and one refused head", got, r.knownWrites.conflicts.Load())
					}
				}
				sent = r.knownWrites.writes.Load()
			case "InterestChunksCollected":
				r.interestLoop(t)
				r.interestTimers.AwaitArmedAt(t, "interest collection to finish", r.interestTimers.Now().Add(time.Hour))
				if _, err := r.interests.Get(orphan); !errors.Is(err, nats.ErrKeyNotFound) {
					t.Errorf("collected interest chunk read = %v; want no chunk", err)
				}
				sent = r.interestWrites.writes.Load()
			case "KnownSessionChunksCollected":
				r.knownPass(t)
				if _, err := r.knownRows.Get(orphan); !errors.Is(err, nats.ErrKeyNotFound) {
					t.Errorf("collected known chunk read = %v; want no chunk", err)
				}
				sent = r.knownWrites.writes.Load()
			default:
				mux := http.NewServeMux()
				registerV1Routes(mux, deps, "test-machine", logging.New("test"))
				switch row.name {
				case "registration":
					subscribeWarnings(t, deps, "notifications.team.counter")
					if r.sessionWrites.writes.Load() == 0 || r.interestWrites.writes.Load() == 0 || r.knownWrites.writes.Load() == 0 {
						t.Error("registration must send writes to all three wrapped buckets")
					}
					if _, err := r.sessions.Get("ses_subscriber"); err != nil {
						t.Errorf("registration stored no session: %v", err)
					}
					if _, ok := r.known.Get("ses_subscriber"); !ok {
						t.Error("registration stored no known record")
					}
				case "unsubscribe":
					rr := httptest.NewRecorder()
					mux.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/v1/interests/unsubscribe", strings.NewReader(`{"session_id":"ses_subscriber","topics":["notifications.team.counter"]}`)))
					if rr.Code != http.StatusOK {
						t.Fatalf("unsubscribe: %d %s", rr.Code, rr.Body.String())
					}
					if r.interestWrites.writes.Load() == 0 || r.knownWrites.writes.Load() == 0 {
						t.Error("unsubscribe must exercise interest and known writes")
					}
					interest, _, err := r.harness.registry.RefreshAt(testwait.Context(t), "ses_subscriber")
					if err != nil || slices.Contains(interest.Topics, "notifications.team.counter") || !slices.Contains(interest.Topics, "notifications.team.kept") {
						t.Errorf("unsubscribe left the wrong topics: %+v, %v", interest, err)
					}
					record, found, err := r.known.Read(testwait.Context(t), "ses_subscriber")
					if err != nil || !found || !slices.Equal(record.Topics, interest.Topics) {
						t.Errorf("unsubscribe's known record = %+v, %t, %v; want the remaining interest topics", record, found, err)
					}
				case "clean stop":
					r.stamp.Advance(time.Minute)
					rr := httptest.NewRecorder()
					mux.ServeHTTP(rr, httptest.NewRequest(http.MethodDelete, "/v1/sessions/ses_subscriber", nil))
					if rr.Code != http.StatusOK {
						t.Fatalf("clean stop: %d %s", rr.Code, rr.Body.String())
					}
					if r.sessionWrites.writes.Load() == 0 || r.knownWrites.writes.Load() == 0 {
						t.Error("clean stop must exercise session delete and TouchWithin")
					}
					if _, err := r.sessions.Get("ses_subscriber"); !errors.Is(err, nats.ErrKeyNotFound) {
						t.Errorf("clean stop left the session entry: %v", err)
					}
					record, found, err := r.known.Read(testwait.Context(t), "ses_subscriber")
					if err != nil || !found || record.LastSeen != r.stamp.Now().UnixMilli() || !slices.Contains(record.Topics, "notifications.team.counter") {
						t.Errorf("clean stop changed or failed to move the known record: %+v, %t, %v", record, found, err)
					}
				}
			}
			if row.path != "" {
				var want int64
				switch {
				case row.chunked && row.path == "InterestReaperDeleted":
					want = 3 // the head and its two chunks
				case row.chunked:
					want = 5 // two chunks, the head, and two replaced or refused-generation deletes
				default:
					want = 1
				}
				if sent != want {
					t.Errorf("%s sent %d bucket writes; want %d for its layout", row.name, sent, want)
				}
			}
			r.requireCounts(t, before, row.path, sent)
		})
	}
	t.Run("reap two locally refused interest deletes", func(t *testing.T) {
		r := newProductionCounterRig(t)
		productionCounterSamples(t, r.met, true)
		if r.interestWrites.KeyValue == nil {
			t.Fatal("the interest bucket wrapper was not installed, so refused deletes cannot be observed")
		}
		keys := []string{testnats.RawOnlyKey(bus.InterestBucket, "o"), "ses:bad"}
		for _, key := range keys {
			value, err := json.Marshal(store.Interest{
				SessionID: key, MachineID: "earlier",
				Topics: []string{"notifications.team.counter"}, UpdatedAt: r.stamp.Now().UnixMilli(),
			})
			if err != nil {
				t.Fatal(err)
			}
			if key == "ses:bad" {
				// nats.go refuses this key, but NATS accepts its subject, so a direct publish
				// can leave a row that the reaper's wrapped Delete must refuse locally.
				if _, err := r.client.JS().Publish("$KV."+bus.InterestBucket+"."+key, value); err != nil {
					t.Fatalf("publish the interest outside nats.go's key alphabet: %v", err)
				}
			} else if _, err := r.interests.Put(key, value); err != nil {
				t.Fatalf("store the interest past the listener's delete bound on the raw handle: %v", err)
			}
		}
		testwait.Eventually(t, "both locally undeletable interests to reach the reaper's copy", func() bool {
			for _, key := range keys {
				if _, ok := r.harness.registry.Cached(key); !ok {
					return false
				}
			}
			return true
		})
		r.stamp.Advance(store.InterestReapAllowance(store.StoppedInterestRetention) + time.Millisecond)
		before := productionCounterSamples(t, r.met, false)
		r.resetWrites()
		judged := make(map[string]bool, len(keys))
		sweep, err := r.harness.registry.Reap(func(id string) (bool, error) {
			judged[id] = true
			return false, nil
		}, interestLastWrite(r.harness.registry), store.InterestReapGrace)
		if err != nil || sweep != (store.InterestSweep{}) {
			t.Fatalf("reap locally refused deletes = %+v, %v; want both interests skipped", sweep, err)
		}
		for _, key := range keys {
			if !judged[key] {
				t.Errorf("the reaper did not judge the %d-byte interest key; want both refused deletes exercised", len(key))
			}
		}
		remaining, err := r.interests.Keys()
		if err != nil {
			t.Fatalf("list interests after refused deletes: %v", err)
		}
		slices.Sort(remaining)
		slices.Sort(keys)
		if !slices.Equal(remaining, keys) {
			t.Errorf("interests after refused deletes = %v; want both stored keys unchanged", remaining)
		}
		for name, probe := range map[string]*bucketWriteProbe{"interest": r.interestWrites, "known": r.knownWrites, "session": r.sessionWrites} {
			if got := probe.writes.Load(); got != 0 {
				t.Errorf("%s bucket sent %d writes while reaping locally refused deletes; want 0", name, got)
			}
		}
		r.requireCounts(t, before, "", 0)
	})
	for field := range productionCounterNames {
		if !covered[field] {
			t.Errorf("production counter %s has no exercised path", field)
		}
	}
}

func TestAWriteAbandonedAfterItsCommitIsCounted(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"InterestReaperStopped", "InterestReaperDeleted", "InterestChunksCollected", "KnownSessionRefreshes", "KnownSessionChunksCollected"} {
		t.Run(path, func(t *testing.T) {
			r := newProductionCounterRig(t)
			var orphan string
			switch path {
			case "InterestReaperStopped", "InterestReaperDeleted":
				r.seedInterest(t, false)
			case "KnownSessionRefreshes":
				r.seedKnown(t, false)
			case "InterestChunksCollected":
				orphan = r.seedOrphan(t, false)
			case "KnownSessionChunksCollected":
				orphan = r.seedOrphan(t, true)
			}
			probe, kv := r.interestWrites, r.interests
			if strings.HasPrefix(path, "KnownSession") {
				probe, kv = r.knownWrites, r.knownRows
			}
			if probe.KeyValue == nil {
				t.Fatal("the path's bucket wrapper was not installed, so no committed answer can be held")
			}
			release, committed := make(chan struct{}), make(chan observedBucketWrite, 1)
			var once sync.Once
			t.Cleanup(func() { once.Do(func() { close(release) }) })
			var hold sync.Once
			probe.after = func(write observedBucketWrite) { hold.Do(func() { committed <- write; <-release }) }
			before := productionCounterSamples(t, r.met, false)
			r.resetWrites()
			var returned <-chan error
			var cancel context.CancelFunc
			var done <-chan struct{}
			switch path {
			case "InterestReaperStopped", "InterestReaperDeleted":
				age := store.InterestReapAllowance(store.InterestReapGrace) + time.Millisecond
				if path == "InterestReaperDeleted" {
					age = store.InterestReapAllowance(store.StoppedInterestRetention) + time.Millisecond
				}
				r.stamp.Advance(age)
				result := make(chan error, 1)
				returned = result
				go func() {
					_, err := r.harness.registry.Reap(func(string) (bool, error) { return false, nil }, interestLastWrite(r.harness.registry), store.InterestReapGrace)
					result <- err
				}()
			case "InterestChunksCollected":
				cancel, done = r.interestLoop(t)
			case "KnownSessionRefreshes", "KnownSessionChunksCollected":
				if path == "KnownSessionRefreshes" {
					r.stamp.Advance(25 * time.Hour)
				}
				r.knownTimers.Advance(time.Hour)
			}
			write := testwait.Receive(t, path+" to commit a write and hold its answer", committed)
			switch path {
			case "InterestReaperStopped", "InterestReaperDeleted":
				r.client.Conn.Close()
				if err := testwait.Receive(t, path+" to abandon the committed write before its answer", returned); !errors.Is(err, bus.ErrRequestLostWithConnection) {
					t.Errorf("abandoned call = %v; want request lost with its connection", err)
				}
				// The registry's connection is closed, so a connection of its own reads the committed write.
				reader := testnats.Connect(t, testnats.URL(t))
				js, err := reader.JetStream()
				if err != nil {
					t.Fatal(err)
				}
				kv, err = js.KeyValue(bus.InterestBucket)
				if err != nil {
					t.Fatal(err)
				}
			case "InterestChunksCollected":
				cancel()
				testwait.Receive(t, "the interest collection to abandon its held answer and end", done)
			default:
				r.known.StopWatch()
				for testwait.Receive(t, "the known sweep to abandon its held answer and stop its hourly ticker", r.knownClock.stopped) != time.Hour {
				}
			}
			entry, readErr := kv.Get(write.key)
			if write.kind == "Delete" {
				if !errors.Is(readErr, nats.ErrKeyNotFound) {
					t.Fatalf("held delete has not committed: %v", readErr)
				}
				if orphan != "" && write.key != orphan {
					t.Fatalf("held delete = %s; want orphan %s", write.key, orphan)
				}
			} else if readErr != nil || entry.Revision() != write.revision || string(entry.Value()) != string(write.value) {
				t.Fatalf("held write not in bucket: entry %v, error %v; want committed revision %d", entry, readErr, write.revision)
			}
			r.requireCounts(t, before, path, probe.writes.Load())
			once.Do(func() { close(release) })
		})
	}
}

func (p *bucketWriteProbe) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &bucketWriteProbeJS{KeyValue: inner, p: p}
}

// bucketWriteProbeJS is bucketWriteProbe's jetstream twin: each put, create, update and delete is
// counted, held and preceded as the wrapper's are (bucketWriteProbe.write), its answer named as the
// legacy handle names it (bustest.LegacyNamed), so the probe tells a key nats.go refuses before
// sending and a refused compare-and-swap from a sent write through either handle alike.
type bucketWriteProbeJS struct {
	jetstream.KeyValue
	p *bucketWriteProbe
}

func (j *bucketWriteProbeJS) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	return j.p.write("Put", key, value, func() (uint64, error) { return bustest.LegacyNamed(j.KeyValue.Put(ctx, key, value)) })
}

func (j *bucketWriteProbeJS) Create(ctx context.Context, key string, value []byte, opts ...jetstream.KVCreateOpt) (uint64, error) {
	return j.p.write("Create", key, value, func() (uint64, error) { return bustest.LegacyNamed(j.KeyValue.Create(ctx, key, value, opts...)) })
}

func (j *bucketWriteProbeJS) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	return j.p.write("Update", key, value, func() (uint64, error) { return bustest.LegacyNamed(j.KeyValue.Update(ctx, key, value, revision)) })
}

func (j *bucketWriteProbeJS) Delete(ctx context.Context, key string, opts ...jetstream.KVDeleteOpt) error {
	_, err := j.p.write("Delete", key, nil, func() (uint64, error) { return bustest.LegacyNamed(0, j.KeyValue.Delete(ctx, key, opts...)) })
	return err
}
