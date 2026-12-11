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

var productionCounterNames = map[string]string{
	"InterestReaperStopped":       "envoy_interest_reaper_stopped_total",
	"InterestReaperDeleted":       "envoy_interest_reaper_deleted_total",
	"InterestChunksCollected":     "envoy_interest_chunks_collected_total",
	"KnownSessionRefreshes":       "envoy_known_session_refreshes_total",
	"KnownSessionChunksCollected": "envoy_known_session_chunks_collected_total",
}

var heartbeatCounterNames = map[string]string{
	"Registrations":                 "envoy_listener_registrations_total",
	"FullRegistrationWrites":        "envoy_listener_full_registration_writes_total",
	"RecordWrites":                  "envoy_listener_record_writes_total",
	"EdgeSessionWrites":             "envoy_edge_session_writes_total",
	"KnownSessionReapWrites":        "envoy_known_session_reap_writes_total",
	"SessionConsumerRepairRewrites": "envoy_session_consumer_repair_rewrites_total",
}

type bucketWriteAttempt struct {
	write   observedBucketWrite
	outcome string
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
	// answer changes only the answer of a write the bucket already stored. beforeSend can
	// fail an attempt without storing it; neither fault is mistaken for another send.
	beforeSend func(kind, key string) error
	answer     func(observedBucketWrite) error
	read       func(key string) error
	mu         sync.Mutex
	attempts   []bucketWriteAttempt
}

func (p *bucketWriteProbe) write(kind, key string, value []byte, call func() (uint64, error)) (uint64, error) {
	if kind == "Update" && p.beforeUpdate != nil {
		p.beforeUpdate(key)
	}
	var revision uint64
	var err error
	if p.beforeSend != nil {
		err = p.beforeSend(kind, key)
	}
	outcome := "failed"
	if err == nil {
		revision, err = call()
		outcome = "answered"
		if err != nil {
			outcome = "refused"
		}
	}
	if errors.Is(err, nats.ErrInvalidKey) {
		return revision, err
	}
	p.writes.Add(1)
	if bus.IsCASConflict(err) {
		p.conflicts.Add(1)
	}
	write := observedBucketWrite{kind, key, slices.Clone(value), revision}
	if err == nil && p.answer != nil {
		if err = p.answer(write); err != nil {
			outcome = "lost"
		}
	}
	p.mu.Lock()
	p.attempts = append(p.attempts, bucketWriteAttempt{write, outcome})
	p.mu.Unlock()
	if (outcome == "answered" || outcome == "lost") && p.after != nil {
		p.after(write)
	}
	return revision, err
}

func (p *bucketWriteProbe) Get(key string) (nats.KeyValueEntry, error) {
	if p.read != nil {
		if err := p.read(key); err != nil {
			return nil, err
		}
	}
	return p.KeyValue.Get(key)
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
func (p *bucketWriteProbe) wrap(kv nats.KeyValue) nats.KeyValue { p.KeyValue = kv; return p }

// A probe's callbacks (beforeUpdate, beforeSend, answer, after and read) run inside the bucket
// call they wrap, which bus.BoundedOn makes on a goroutine of its own and waits on for its answer,
// and a seam hook of the session delivery runs wherever the code under test runs it, a clean
// stop's delete off the handler's goroutine among them. A Fatal there ends that goroutine with no
// answer sent, and a caller on a held fake clock then waits for good. So each such callback reports
// a failure with t.Errorf, or as the error it answers where it answers one, and returns.

// putStoredAgain writes key's stored value again through kv, a raw handle, so the key's revision
// moves under a writer whose compare-and-swap was built on the revision before.
func putStoredAgain(kv nats.KeyValue, key string) error {
	entry, err := kv.Get(key)
	if err != nil {
		return fmt.Errorf("read %s: %w", key, err)
	}
	if _, err := kv.Put(key, entry.Value()); err != nil {
		return fmt.Errorf("write %s again: %w", key, err)
	}
	return nil
}

// errCallbackStepFailed is what callbackStep answers for a step that failed.
var errCallbackStepFailed = errors.New("a step a callback ran failed")

// callbackTB is the testing.TB callbackStep hands its step: Fatal, Fatalf and FailNow report the
// failure on the test and end the step alone, never the goroutine the callback runs on.
type callbackTB struct{ testing.TB }

func (t callbackTB) Fatal(args ...any)                 { t.Error(args...); t.FailNow() }
func (t callbackTB) Fatalf(format string, args ...any) { t.Errorf(format, args...); t.FailNow() }
func (t callbackTB) FailNow()                          { t.Fail(); panic(errCallbackStepFailed) }

// callbackStep runs step, a helper that takes a testing.TB, from a callback that may run off the
// test goroutine, and answers errCallbackStepFailed where the step failed.
func callbackStep(t testing.TB, step func(testing.TB)) (err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			if recovered != errCallbackStepFailed {
				panic(recovered)
			}
			err = errCallbackStepFailed
		}
	}()
	step(callbackTB{t})
	return nil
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
	counterType := reflect.TypeFor[productionCheckCounters]()
	for field := range counterType.NumField() {
		name := counterType.Field(field).Name
		_, old := productionCounterNames[name]
		_, added := heartbeatCounterNames[name]
		if !old && !added {
			t.Errorf("production counter field %s has no inventory row", counterType.Field(field).Name)
		}
	}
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
			r := newProductionCounterRig(t, nil)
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
		r := newProductionCounterRig(t, nil)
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
	// Each counter heartbeatCounterNames lists is covered only by the row group named for it here,
	// whose rows drive that counter's path and assert its count.
	for _, group := range []struct {
		name   string
		run    func(*testing.T)
		fields []string
	}{
		{name: "registration write terms", run: runRegistrationCounterRows, fields: []string{"Registrations", "FullRegistrationWrites"}},
		{name: "record write terms", run: runRecordCounterRows, fields: []string{"RecordWrites"}},
		{name: "consumer repair rewrites", run: runRepairCounterRows, fields: []string{"SessionConsumerRepairRewrites"}},
		{name: "reap known writes", run: runReapCounterRows, fields: []string{"KnownSessionReapWrites"}},
		{name: "edge session writes", run: runEdgeCounterRows, fields: []string{"EdgeSessionWrites"}},
	} {
		for _, field := range group.fields {
			if _, listed := heartbeatCounterNames[field]; !listed {
				t.Errorf("row group %q names counter %s, which heartbeatCounterNames does not list", group.name, field)
				continue
			}
			covered[field] = true
		}
		t.Run(group.name, group.run)
	}
	t.Run("separate write terms", runCounterZeroRow)
	for _, names := range []map[string]string{productionCounterNames, heartbeatCounterNames} {
		for field := range names {
			if !covered[field] {
				t.Errorf("production counter %s has no exercised path", field)
			}
		}
	}
}

func TestAWriteAbandonedAfterItsCommitIsCounted(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"InterestReaperStopped", "InterestReaperDeleted", "InterestChunksCollected", "KnownSessionRefreshes", "KnownSessionChunksCollected"} {
		t.Run(path, func(t *testing.T) {
			r := newProductionCounterRig(t, nil)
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

// A counter window counts distinct attempts through the bucket wrappers and checks their
// outcomes against the streams separately. In particular, a committed write with a lost answer
// is one attempt, not a stored message plus a second count for the lost answer.
type counterWindow struct {
	r         *termWeightRig
	counts    map[string]int64
	sequences [3]uint64
	outside   [3]int64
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

func heartbeatCounterSamples(t *testing.T, met *metrics.Registry) map[string]int64 {
	t.Helper()
	values, err := readHeartbeatCounterSamples(met)
	if err != nil {
		t.Fatal(err)
	}
	return values
}

func readHeartbeatCounterSamples(met *metrics.Registry) (map[string]int64, error) {
	recorder := httptest.NewRecorder()
	met.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if recorder.Code != http.StatusOK {
		return nil, fmt.Errorf("GET /metrics answered %d: %s", recorder.Code, recorder.Body.String())
	}
	text := recorder.Body.String()
	values := map[string]int64{}
	for field, name := range heartbeatCounterNames {
		labels := []string{""}
		switch field {
		case "Registrations":
			labels = []string{`{path="full"}`, `{path="unchanged"}`}
		case "FullRegistrationWrites":
			labels = []string{`{bucket="sessions"}`, `{bucket="interests"}`, `{bucket="known_sessions"}`}
		case "RecordWrites":
			labels = []string{`{term="clean_stop"}`, `{term="unsubscribe"}`, `{term="interest_admin_delete"}`, `{term="role_claim"}`, `{term="edge_prune"}`}
		case "EdgeSessionWrites":
			labels = []string{`{kind="renewal"}`, `{kind="gap_mark_set"}`, `{kind="gap_mark_clear"}`}
		}
		for _, label := range labels {
			value, err := readTermCounter(text, name, label)
			if err != nil {
				return nil, err
			}
			values[field+label] = value
		}
	}
	return values, nil
}

func counterSequences(t *testing.T, r *productionCounterRig) [3]uint64 {
	t.Helper()
	sequences, err := readCounterSequences(r)
	if err != nil {
		t.Fatal(err)
	}
	return sequences
}

// readCounterSequences is the last sequence of the session, interest and known-session streams,
// in that order, or the stream read that failed.
func readCounterSequences(r *productionCounterRig) ([3]uint64, error) {
	var sequences [3]uint64
	for index, bucket := range []string{bus.SessionBucket, bus.InterestBucket, bus.KnownSessionBucket} {
		info, err := r.client.JS().StreamInfo("KV_" + bucket)
		if err != nil {
			return sequences, fmt.Errorf("read the stream of %s: %w", bucket, err)
		}
		sequences[index] = info.State.LastSeq
	}
	return sequences, nil
}

func startCounterWindow(t *testing.T, r *termWeightRig) *counterWindow {
	t.Helper()
	r.resetWrites()
	return &counterWindow{r: r, counts: heartbeatCounterSamples(t, r.met), sequences: counterSequences(t, r.productionCounterRig)}
}

// startCounterWindowInHook is startCounterWindow for a seam hook, which may run off the test
// goroutine: a stream it cannot read is reported, and the window starts from what it read, so the
// hook returns and the delete it runs inside goes on.
func startCounterWindowInHook(t *testing.T, r *termWeightRig) *counterWindow {
	r.resetWrites()
	sequences, err := readCounterSequences(r.productionCounterRig)
	if err != nil {
		t.Errorf("start the counter window in a hook: %v", err)
	}
	counts, err := readHeartbeatCounterSamples(r.met)
	if err != nil {
		t.Errorf("read counters in a hook: %v", err)
	}
	return &counterWindow{r: r, counts: counts, sequences: sequences}
}

func (w *counterWindow) probes() [3]*bucketWriteProbe {
	return [3]*bucketWriteProbe{w.r.sessionWrites, w.r.interestWrites, w.r.knownWrites}
}

func (w *counterWindow) sent(buckets ...int) int64 {
	var sent int64
	probes := w.probes()
	for _, bucket := range buckets {
		sent += probes[bucket].writes.Load()
	}
	return sent
}

func (w *counterWindow) outcomes(t *testing.T) [3]map[string]int64 {
	t.Helper()
	sequences := counterSequences(t, w.r.productionCounterRig)
	var outcomes [3]map[string]int64
	for index, probe := range w.probes() {
		outcomes[index] = map[string]int64{}
		probe.mu.Lock()
		for _, attempt := range probe.attempts {
			outcomes[index][attempt.outcome]++
		}
		probe.mu.Unlock()
		answered, lost := outcomes[index]["answered"], outcomes[index]["lost"]
		refused, failed := outcomes[index]["refused"], outcomes[index]["failed"]
		if sent := probe.writes.Load(); sent != answered+lost+refused+failed {
			t.Errorf("bucket %d seam recorded %d sends but outcomes sum to %d", index, sent, answered+lost+refused+failed)
		}
		if stored := int64(sequences[index]-w.sequences[index]) - w.outside[index]; stored != answered+lost {
			t.Errorf("bucket %d stored %d messages, want %d answered plus %d committed with lost answers; %d refused and %d failed attempts store nothing",
				index, stored, answered, lost, refused, failed)
		}
		t.Logf("bucket %d: distinct sends=%d answered=%d lost=%d refused=%d failed=%d outside=%d", index, probe.writes.Load(), answered, lost, refused, failed, w.outside[index])
	}
	return outcomes
}

func (w *counterWindow) require(t *testing.T, want map[string]int64) {
	t.Helper()
	after := heartbeatCounterSamples(t, w.r.met)
	for series, before := range w.counts {
		if got := after[series] - before; got != want[series] {
			t.Errorf("%s moved by %d, want %d distinct attempts of its own term", series, got, want[series])
		}
	}
	w.outcomes(t)
}

func fullCounterWants(w *counterWindow, full, unchanged int64) map[string]int64 {
	return map[string]int64{
		`Registrations{path="full"}`:                      full,
		`Registrations{path="unchanged"}`:                 unchanged,
		`FullRegistrationWrites{bucket="sessions"}`:       w.sent(0) - unchanged,
		`FullRegistrationWrites{bucket="interests"}`:      w.sent(1),
		`FullRegistrationWrites{bucket="known_sessions"}`: w.sent(2),
	}
}

// growCounterRecords grows both records by the union of several registrations, not by sending
// a request larger than the route accepts. The wildcard keeps the consumer's filter small.
func growCounterRecords(t *testing.T, r *termWeightRig, id string) []string {
	t.Helper()
	topics := kvchunktest.Topics("merged_counter", 300)
	for start := 1; start < len(topics); start += 100 {
		batch := append([]string{topics[0]}, topics[start:min(start+100, len(topics))]...)
		body := consumerRegistration(id, "counter", batch...)
		if len(body) >= apiBodyLimit {
			t.Fatalf("growth request is %d bytes, want below the route's %d-byte limit", len(body), apiBodyLimit)
		}
		r.request(t, http.MethodPost, "/v1/interests/subscribe", body)
	}
	for _, kv := range []nats.KeyValue{r.interests, r.knownRows} {
		kvchunktest.HeadLayout(t, kv, id)
	}
	return topics
}

func counterRegister(t *testing.T, r *termWeightRig, id string, topics []string) *httptest.ResponseRecorder {
	t.Helper()
	answer := httptest.NewRecorder()
	r.routes.ServeHTTP(answer, httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", strings.NewReader(consumerRegistration(id, "counter", topics...))))
	return answer
}

func counterOtherPrincipal(t *testing.T, r *termWeightRig, id string) {
	t.Helper()
	record, found := r.known.Get(id)
	if !found {
		t.Fatal("the known store's copy has no full record before the principal change")
	}
	record.Principal = "earlier@example.com"
	admission, err := r.known.AdmitRegistration(testwait.Context(t), id, record.Principal, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.known.RecordRegistrationWithin(testwait.Context(t), admission, record, nil); err != nil {
		t.Fatal(err)
	}
}

func runRegistrationCounterRows(t *testing.T) {
	for _, path := range []string{"first full", "unchanged", "merged topics", "admission clears", "clear refused after chunks", "clear answer lost", "unchanged compare-and-swap loses", "unchanged fence fails last"} {
		t.Run(path, func(t *testing.T) {
			r := newCounterTermRig(t, true)
			const id = "ses_counter"
			topics := []string{"notifications.team.counter"}
			if path == "merged topics" || path == "clear refused after chunks" {
				topics = growCounterRecords(t, r, id)
			} else if path != "first full" {
				r.request(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(id, "counter", topics...))
			}
			clear := path == "merged topics" || path == "admission clears" || path == "clear refused after chunks" || path == "clear answer lost"
			if clear {
				counterOtherPrincipal(t, r, id)
			}
			if path == "merged topics" {
				r.stamp.Advance(store.InterestRefreshAge + time.Millisecond)
			}
			w := startCounterWindow(t, r)
			if path == "clear refused after chunks" {
				var once sync.Once
				r.knownWrites.beforeUpdate = func(key string) {
					if key == id {
						once.Do(func() {
							if err := putStoredAgain(r.knownRows, id); err != nil {
								t.Errorf("move the known record under the clear: %v", err)
								return
							}
							w.outside[2]++
						})
					}
				}
			}
			if path == "clear answer lost" {
				r.knownWrites.answer = func(write observedBucketWrite) error {
					if write.key == id {
						return nats.ErrTimeout
					}
					return nil
				}
			}
			if path == "unchanged compare-and-swap loses" {
				var once sync.Once
				r.sessionWrites.beforeUpdate = func(key string) {
					if key == id {
						once.Do(func() {
							if err := putStoredAgain(r.sessions, id); err != nil {
								t.Errorf("move the entry under the unchanged compare-and-swap: %v", err)
								return
							}
							w.outside[0]++
						})
					}
				}
			}
			if path == "unchanged fence fails last" {
				var once sync.Once
				r.sessionWrites.after = func(write observedBucketWrite) {
					if write.key == id {
						once.Do(func() {
							if err := putStoredAgain(r.knownRows, id); err != nil {
								t.Errorf("move the known record after the entry write: %v", err)
								return
							}
							w.outside[2]++
						})
					}
				}
			}
			answer := counterRegister(t, r, id, topics)
			wantStatus := http.StatusOK
			if path == "clear refused after chunks" || path == "clear answer lost" || path == "unchanged fence fails last" {
				wantStatus = http.StatusServiceUnavailable
			}
			if answer.Code != wantStatus {
				t.Errorf("registration = %d %.400s, want %d", answer.Code, answer.Body.String(), wantStatus)
			}
			full, unchanged := int64(1), int64(0)
			if path == "unchanged" {
				full, unchanged = 0, 1
			}
			if strings.HasPrefix(path, "unchanged ") {
				unchanged = 1
			}
			w.require(t, fullCounterWants(w, full, unchanged))
			outcomes := w.outcomes(t)
			if path == "clear refused after chunks" {
				if outcomes[2]["refused"] != 1 || w.sent(2) <= 1 {
					t.Errorf("clear outcomes = %v, sends %d; want chunks, a refused head and chunk cleanup", outcomes[2], w.sent(2))
				}
				if w.sent(0, 1) != 0 {
					t.Errorf("refused admission sent %d session/interest writes before the decision, want 0", w.sent(0, 1))
				}
			}
			if path == "clear answer lost" && outcomes[2]["lost"] != 1 {
				t.Errorf("clear lost outcomes = %v, want exactly one committed clear with its answer lost", outcomes[2])
			}
			if path == "unchanged compare-and-swap loses" && outcomes[0]["refused"] != 1 {
				t.Errorf("entry outcomes = %v, want one refused unchanged compare-and-swap", outcomes[0])
			}
			if path == "merged topics" {
				if w.sent(1) <= 1 || w.sent(2) <= 1 || w.sent(1) == w.sent(2) {
					t.Errorf("merged writes interests=%d known=%d; want distinct multi-message totals so swapping the bucket labels fails", w.sent(1), w.sent(2))
				}
			}
		})
	}
}

func counterRecordWants(term string, w *counterWindow) map[string]int64 {
	return map[string]int64{`RecordWrites{term="` + term + `"}`: w.sent(1, 2)}
}

func counterClaim(t *testing.T, r *termWeightRig, id, role string) {
	t.Helper()
	r.request(t, http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, id, role))
}

func counterPrune(t *testing.T, r *termWeightRig, id string) {
	t.Helper()
	r.deps.consumers.admissions.admit(id, []string{"COUNTER"})
	r.deps.repositories = &edgeRepositories{
		now: r.stamp.Now, logger: logging.NewWithWriter("test", io.Discard),
		answers:   map[string]repositoryAnswer{"COUNTER": {readAt: r.stamp.Now()}},
		unremoved: map[string]bool{},
	}
	pruneEdgeInterests(testwait.Context(t), r.deps, "test-machine")
}

func runRecordCounterRows(t *testing.T) {
	for _, row := range []struct {
		name, term    string
		lost, refused bool
	}{
		{name: "clean stop chunked", term: "clean_stop", lost: true},
		{name: "unsubscribe chunked", term: "unsubscribe", refused: true},
		{name: "admin delete chunked", term: "interest_admin_delete"},
		{name: "role claim chunked", term: "role_claim"},
		{name: "role takeover chunked", term: "role_claim"},
		{name: "edge prune chunked", term: "edge_prune"},
		{name: "GET interests", term: "interest_admin_delete"},
		{name: "unsubscribe all chunked", term: "unsubscribe"},
		{name: "unsubscribe empties chunked row", term: "unsubscribe"},
		{name: "edge prune empties chunked row", term: "edge_prune"},
		{name: "takeover empties former row", term: "role_claim"},
		{name: "rollback empties claimant row", term: "role_claim"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newCounterTermRig(t, false)
			const id, role = "ses_counter", "legion-counter-controller"
			topics := growCounterRecords(t, r, id)
			if strings.HasPrefix(row.name, "edge prune") {
				// A fresh repository answer names none of acme/left. All of these interests
				// leave in the empty-row case, including the wildcard that kept its filter small.
				github := make([]string, len(topics))
				for index, topic := range topics {
					github[index] = strings.Replace(topic, "notifications.team.merged_counter", "notifications.github.acme.left", 1)
				}
				if _, err := r.harness.registry.Remove(testwait.Context(t), id, nil, store.RoleReleaseAuthority{}, nil); err != nil {
					t.Fatal(err)
				}
				for start := 1; start < len(github); start += 100 {
					batch := append([]string{github[0]}, github[start:min(start+100, len(github))]...)
					r.request(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(id, "counter", batch...))
				}
				if row.name == "edge prune empties chunked row" {
					current, _, err := r.harness.registry.RefreshAt(testwait.Context(t), id)
					if err != nil {
						t.Fatal(err)
					}
					var keep []string
					for _, topic := range current.Topics {
						if !strings.HasPrefix(topic, "notifications.github.") {
							keep = append(keep, topic)
						}
					}
					if _, err := r.harness.registry.Remove(testwait.Context(t), id, keep, store.RoleReleaseAuthority{}, nil); err != nil {
						t.Fatal(err)
					}
				}
				recordFollowedTopics(testwait.Context(t), r.deps, id, nil, logging.NewWithWriter("test", io.Discard))
				kvchunktest.HeadLayout(t, r.interests, id)
			}
			if row.name == "role takeover chunked" || row.name == "takeover empties former row" {
				growCounterRecords(t, r, "ses_counter_former")
				counterClaim(t, r, "ses_counter_former", role)
				if row.name == "takeover empties former row" {
					current, _, err := r.harness.registry.RefreshAt(testwait.Context(t), "ses_counter_former")
					if err != nil {
						t.Fatal(err)
					}
					var remove []string
					for _, topic := range current.Topics {
						if topic != "notifications.role."+role {
							remove = append(remove, topic)
						}
					}
					if _, err := r.harness.registry.Remove(testwait.Context(t), "ses_counter_former", remove, store.RoleReleaseAuthority{}, nil); err != nil {
						t.Fatal(err)
					}
				}
			}
			if row.name == "rollback empties claimant row" {
				if _, err := r.harness.registry.Remove(testwait.Context(t), id, nil, store.RoleReleaseAuthority{}, nil); err != nil {
					t.Fatal(err)
				}
				info, err := r.client.JS().StreamInfo("KV_" + bus.RoleClaimBucket)
				if err != nil {
					t.Fatal(err)
				}
				info.Config.MaxMsgSize = 1
				if _, err := r.client.JS().UpdateStream(&info.Config); err != nil {
					t.Fatal(err)
				}
			}
			w := startCounterWindow(t, r)
			if row.lost {
				var once sync.Once
				r.knownWrites.answer = func(write observedBucketWrite) (err error) {
					if write.key == id {
						once.Do(func() { err = nats.ErrTimeout })
					}
					return err
				}
			}
			if row.refused {
				var once sync.Once
				r.interestWrites.beforeUpdate = func(key string) {
					if key == id {
						once.Do(func() {
							if err := putStoredAgain(r.interests, id); err != nil {
								t.Errorf("move the interest row under the unsubscribe: %v", err)
								return
							}
							w.outside[1]++
						})
					}
				}
			}
			switch row.name {
			case "clean stop chunked":
				r.stamp.Advance(time.Minute)
				r.request(t, http.MethodDelete, "/v1/sessions/"+id, "")
				r.deps.consumers.awaitDeletes(testwait.Context(t))
				if _, err := r.sessions.Get(id); !errors.Is(err, nats.ErrKeyNotFound) {
					t.Errorf("clean stop left an entry: %v", err)
				}
			case "GET interests":
				r.request(t, http.MethodGet, "/v1/interests/", "")
			case "admin delete chunked":
				counterAdminDelete(t, r, id)
			case "unsubscribe all chunked":
				r.request(t, http.MethodPost, "/v1/interests/unsubscribe", `{"session_id":"ses_counter"}`)
			case "unsubscribe empties chunked row":
				current, _, err := r.harness.registry.RefreshAt(testwait.Context(t), id)
				if err != nil {
					t.Fatal(err)
				}
				body, err := json.Marshal(map[string]any{"session_id": id, "topics": current.Topics})
				if err != nil {
					t.Fatal(err)
				}
				r.request(t, http.MethodPost, "/v1/interests/unsubscribe", string(body))
			case "unsubscribe chunked":
				body, err := json.Marshal(map[string]any{"session_id": id, "topics": []string{topics[1]}})
				if err != nil {
					t.Fatal(err)
				}
				r.request(t, http.MethodPost, "/v1/interests/unsubscribe", string(body))
				current, _, err := r.harness.registry.RefreshAt(testwait.Context(t), id)
				if err != nil || slices.Contains(current.Topics, topics[1]) {
					t.Errorf("unsubscribe did not remove its topic: %v", err)
				}
			case "edge prune chunked", "edge prune empties chunked row":
				counterPrune(t, r, id)
			case "rollback empties claimant row":
				answer := httptest.NewRecorder()
				r.routes.ServeHTTP(answer, httptest.NewRequest(http.MethodPost, "/v1/roles/set", strings.NewReader(fmt.Sprintf(`{"session_id":%q,"role":%q}`, id, role))))
				if answer.Code == http.StatusOK {
					t.Error("role claim succeeded despite the server's one-byte record bound")
				}
			default:
				counterClaim(t, r, id, role)
				holder, err := r.harness.registry.RoleHolder(role)
				if err != nil || holder != id {
					t.Errorf("role holder = %q, %v; want %s", holder, err, id)
				}
			}
			if row.name != "GET interests" && w.sent(1, 2) == 0 {
				t.Error("the record-writing path sent no record write")
			}
			if row.name == "GET interests" && w.sent(0, 1, 2) != 0 {
				t.Errorf("GET sent %d bucket writes, want 0", w.sent(0, 1, 2))
			}
			w.require(t, counterRecordWants(row.term, w))
			outcomes := w.outcomes(t)
			if row.lost && outcomes[2]["lost"] != 1 {
				t.Errorf("lost known outcomes = %v; want one lost head answer", outcomes[2])
			}
			if row.refused && outcomes[1]["refused"] != 1 {
				t.Errorf("interest outcomes = %v; want one refused compare-and-swap", outcomes[1])
			}
			if strings.Contains(row.name, "empties") || row.name == "admin delete chunked" || row.name == "unsubscribe all chunked" {
				emptyID := id
				if row.name == "takeover empties former row" {
					emptyID = "ses_counter_former"
				}
				if _, err := r.interests.Get(emptyID); !errors.Is(err, nats.ErrKeyNotFound) {
					t.Errorf("empty interest row %s read = %v; want its delete", emptyID, err)
				}
			}
		})
	}
	runAbsentRecordCounterRows(t)
}

func runAbsentRecordCounterRows(t *testing.T) {
	for _, term := range []string{"interest_admin_delete", "unsubscribe"} {
		for _, state := range []string{"absent", "marker"} {
			for _, old := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s %s old=%t", term, state, old), func(t *testing.T) {
					r := newCounterTermRig(t, false)
					const id = "ses_counter"
					r.request(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(id, "counter"))
					if _, err := r.harness.registry.Remove(testwait.Context(t), id, nil, store.RoleReleaseAuthority{}, nil); err != nil {
						t.Fatal(err)
					}
					// The absent interest follows no topics. Make the known record agree, so a
					// fresh record skips its write and only the old-record rows refresh it.
					recordFollowedTopics(testwait.Context(t), r.deps, id, nil, logging.NewWithWriter("test", io.Discard))
					if state == "absent" {
						if err := r.interests.Purge(id); err != nil {
							t.Fatal(err)
						}
						// A purge is itself a marker. Delete the subject's messages at the stream
						// so the leader genuinely finds no message for this key.
						if err := r.client.JS().PurgeStream("KV_"+bus.InterestBucket, &nats.StreamPurgeRequest{Subject: "$KV." + bus.InterestBucket + "." + id}); err != nil {
							t.Fatal(err)
						}
					}
					if old {
						r.stamp.Advance(session.KnownSessionRefreshAge + time.Millisecond)
					}
					w := startCounterWindow(t, r)
					if term == "unsubscribe" {
						r.request(t, http.MethodPost, "/v1/interests/unsubscribe", `{"session_id":"ses_counter"}`)
					} else {
						counterAdminDelete(t, r, id)
					}
					if got := w.sent(1); got != 0 {
						t.Errorf("%s interest sends = %d, want 0", state, got)
					}
					if old && w.sent(2) == 0 {
						t.Error("an old known record was not refreshed")
					}
					if !old && w.sent(2) != 0 {
						t.Errorf("a fresh matching known record sent %d writes, want 0", w.sent(2))
					}
					w.require(t, counterRecordWants(term, w))
				})
			}
		}
	}
	t.Run("administrative delete retries a server-written replacement", func(t *testing.T) {
		r := newCounterTermRig(t, false)
		const id = "ses_counter"
		r.request(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(id, "counter", "notifications.team.counter"))
		if _, err := r.interests.Put("ses_counter_source", []byte(`{"session_id":"ses_counter_source","machine_id":"test-machine","topics":[]}`)); err != nil {
			t.Fatal(err)
		}
		entry, err := r.harness.sessions.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if err := r.known.RecordWithin(testwait.Context(t), session.KnownSession{SessionID: id, Title: entry.Title, Capabilities: entry.Capabilities}, nil); err != nil {
			t.Fatal(err)
		}
		w := startCounterWindow(t, r)
		var once sync.Once
		r.interestWrites.beforeSend = func(kind, key string) (err error) {
			if kind == "Delete" && key == id {
				once.Do(func() {
					err = callbackStep(t, func(t testing.TB) {
						testnats.ServerCopiesKey(t, r.client.Conn, bus.InterestBucket, id, bus.InterestBucket, "ses_counter_source")
					})
					if err == nil {
						w.outside[1]++
					}
				})
			}
			return err
		}
		counterAdminDelete(t, r, id)
		if got := w.sent(1); got != 2 {
			t.Errorf("fenced delete and fallback sent %d interest deletes, want 2", got)
		}
		if got := w.sent(2); got != 0 {
			t.Errorf("fresh matching known record sent %d writes beside the two deletes, want 0", got)
		}
		w.require(t, counterRecordWants("interest_admin_delete", w))
	})
}

func runEdgeCounterRows(t *testing.T) {
	for _, kind := range []string{"renewal", "gap_mark_set", "gap_mark_clear", "gap_mark_set loses first compare-and-swap"} {
		t.Run(kind, func(t *testing.T) {
			r := newCounterTermRig(t, false)
			const id = "ses_counter"
			if err := r.harness.sessions.Put(id, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true, Projects: []string{"COUNTER"}}); err != nil {
				t.Fatal(err)
			}
			logger := logging.NewWithWriter("test", io.Discard)
			hold := &edgeTopicHold{sessionID: id, projects: []string{"COUNTER"}, logger: logger, checkCounters: r.counters}
			relays := &sessionRelays{sessions: r.harness.sessions, logger: logger, clock: clocktest.New(r.start), checkCounters: r.counters}
			mark := ""
			if kind == "gap_mark_clear" {
				var err error
				mark, err = relays.noteRepositoryGap(testwait.Context(t), id)
				if err != nil {
					t.Fatal(err)
				}
			}
			w := startCounterWindow(t, r)
			if strings.Contains(kind, "loses") {
				var once sync.Once
				r.sessionWrites.beforeUpdate = func(key string) {
					if key == id {
						once.Do(func() {
							if err := putStoredAgain(r.sessions, id); err != nil {
								t.Errorf("move the entry under the edge write: %v", err)
								return
							}
							w.outside[0]++
						})
					}
				}
			}
			r.stamp.Advance(time.Minute)
			switch kind {
			case "renewal":
				hold.renewThroughOutage(testwait.Context(t), r.harness.sessions, "test-machine")
			case "gap_mark_clear":
				relays.repositoryGapSent(testwait.Context(t), id, mark)
			default:
				var err error
				mark, err = relays.noteRepositoryGap(testwait.Context(t), id)
				if err != nil {
					t.Fatal(err)
				}
			}
			label := strings.Split(kind, " ")[0]
			w.require(t, map[string]int64{`EdgeSessionWrites{kind="` + label + `"}`: w.sent(0)})
			want := int64(1)
			if strings.Contains(kind, "loses") {
				want = 2
			}
			if got := w.sent(0); got != want {
				t.Errorf("%s sends = %d, want %d", kind, got, want)
			}
			if outcomes := w.outcomes(t); outcomes[0]["answered"] != 1 || outcomes[0]["refused"] != want-1 {
				t.Errorf("edge entry outcomes = %v, want one stored write and %d refused sends", outcomes[0], want-1)
			}
			entry, err := r.harness.sessions.Refresh(testwait.Context(t), id)
			if err != nil {
				t.Fatal(err)
			}
			if label == "renewal" && entry.UpdatedAt != r.stamp.Now().UnixMilli() {
				t.Errorf("renewed heartbeat = %d, want %d", entry.UpdatedAt, r.stamp.Now().UnixMilli())
			}
			if label == "gap_mark_set" && entry.RepositoryGap != mark {
				t.Errorf("stored gap mark = %q, want %q", entry.RepositoryGap, mark)
			}
			if label == "gap_mark_clear" && entry.RepositoryGap != "" {
				t.Errorf("cleared gap mark = %q, want empty", entry.RepositoryGap)
			}
		})
	}
}

func runReapCounterRows(t *testing.T) {
	for _, row := range []struct {
		name                       string
		chunked, lost, deleteLoses bool
	}{
		{name: "one message"}, {name: "record stored in chunks", chunked: true},
		{name: "answer lost after commit", lost: true}, {name: "entry delete loses", deleteLoses: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newCounterTermRig(t, false)
			const id = "ses_counter"
			if row.chunked {
				growCounterRecords(t, r, id)
			} else {
				r.request(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(id, "counter", "notifications.team.counter"))
			}
			r.stamp.Advance(time.Minute)
			if err := r.harness.sessions.Put(id, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
				t.Fatal(err)
			}
			heartbeat := r.stamp.Now().UnixMilli()
			_, gone := r.harness.sessions.Windows()
			r.stamp.Advance(gone + time.Millisecond)
			w := startCounterWindow(t, r)
			if row.lost {
				var once sync.Once
				r.knownWrites.answer = func(write observedBucketWrite) (err error) {
					if write.key == id {
						once.Do(func() { err = nats.ErrTimeout })
					}
					return err
				}
			}
			if row.deleteLoses {
				var once sync.Once
				r.sessionWrites.beforeSend = func(kind, key string) (err error) {
					if kind == "Delete" && key == id {
						once.Do(func() {
							if err = putStoredAgain(r.sessions, id); err != nil {
								t.Errorf("move the entry under the reap's delete: %v", err)
								return
							}
							w.outside[0]++
						})
					}
					return err
				}
			}
			reaped := r.harness.sessions.ReapSessions(testwait.Context(t), session.SessionReaper{Known: r.known, KnownWrites: r.counters.KnownSessionReapWrites})
			w.require(t, map[string]int64{"KnownSessionReapWrites": w.sent(2)})
			if w.sent(2) == 0 {
				t.Error("the reap sent no known-record write")
			}
			if row.chunked && w.sent(2) <= 1 {
				t.Errorf("chunked reap sends = %d, want chunks, head and replaced-chunk deletes", w.sent(2))
			}
			if row.deleteLoses && reaped != 0 {
				t.Errorf("reaped %d entries after a refused delete, want 0", reaped)
			}
			if !row.lost && !row.deleteLoses && reaped != 1 {
				t.Errorf("reaped %d entries, want 1", reaped)
			}
			record, found, err := r.known.Read(testwait.Context(t), id)
			if err != nil || !found || record.LastSeen != heartbeat {
				t.Errorf("known last_seen = %d, found %t, %v; want %d", record.LastSeen, found, err, heartbeat)
			}
			if row.lost && w.outcomes(t)[2]["lost"] != 1 {
				t.Error("the reap did not exercise exactly one committed write with its answer lost")
			}
		})
	}
}

func finishCounterRewrites(t *testing.T, r *termWeightRig) {
	t.Helper()
	r.deps.consumers.rewrites.stopping()
	r.deps.consumers.rewrites.await(testwait.Context(t))
}

func runRepairCounterRows(t *testing.T) {
	for _, site := range []string{
		"session reap", "clean stop", "consumer sweep",
		"session reap already created", "clean stop already created", "consumer sweep already created",
		"delete target read fails", "delete target finds no record",
		"delete Ensure refused", "delete Ensure unanswered",
		"delete rewrite compare-and-swap refused", "delete rewrite answer lost", "delete rewrite send fails then retries",
		"filter fence read fails", "filter fence out of passes", "filter corrective step fails",
		"filter lock budget ends", "filter update unanswered", "filter step finds no consumer",
		"registration repair writes nothing",
	} {
		t.Run(site, func(t *testing.T) { runRepairCounterSite(t, site) })
	}
}

func runRepairCounterSite(t *testing.T, site string) {
	t.Helper()
	r := newCounterTermRig(t, false)
	const id = "ses_counter"
	ctx := testwait.Context(t)
	r.request(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(id, "counter", "notifications.team.counter"))
	entry, err := r.sessions.Get(id)
	if err != nil {
		t.Fatal(err)
	}
	m := r.deps.consumers
	m.rewrites.stopping()
	var w *counterWindow
	prepare := func() {
		if _, err := r.sessions.Put(id, entry.Value()); err != nil {
			t.Errorf("write the registration the delete races: %v", err)
			return
		}
		w = startCounterWindowInHook(t, r)
		switch site {
		case "delete target read fails", "delete target finds no record":
			var once atomic.Bool
			r.sessionWrites.read = func(key string) error {
				if key == id && once.CompareAndSwap(false, true) {
					if site == "delete target finds no record" {
						return nats.ErrKeyNotFound
					}
					return errors.New("the repair target's entry read failed")
				}
				return nil
			}
		case "delete rewrite compare-and-swap refused":
			var once sync.Once
			r.sessionWrites.beforeUpdate = func(key string) {
				if key == id {
					once.Do(func() {
						if _, err := r.sessions.Put(id, entry.Value()); err != nil {
							t.Errorf("move the entry under the rewrite: %v", err)
							return
						}
						w.outside[0]++
					})
				}
			}
		case "delete rewrite answer lost":
			var once sync.Once
			r.sessionWrites.answer = func(write observedBucketWrite) (err error) {
				if write.key == id {
					once.Do(func() { err = nats.ErrTimeout })
				}
				return err
			}
		case "delete rewrite send fails then retries":
			var once sync.Once
			r.sessionWrites.beforeSend = func(kind, key string) (err error) {
				if kind == "Update" && key == id {
					once.Do(func() { err = errors.New("the first rewrite send did not reach the server") })
				}
				return err
			}
		}
	}
	if strings.HasPrefix(site, "filter ") || site == "registration repair writes nothing" {
		w = startCounterWindow(t, r)
	} else {
		m.beforeConsumerDelete = func(string) { prepare() }
		m.beforeDeleteRepair = func(string) {
			if strings.Contains(site, "already created") {
				want, finding := m.registeredTarget(ctx, r.deps, id, 0)
				if finding != registeredTargetBuilt {
					t.Errorf("target before the competing create = %v", finding)
					return
				}
				if _, err := m.consumers.Ensure(ctx, id, want.filter, want.start); err != nil {
					t.Errorf("create the consumer before the repair: %v", err)
					return
				}
			}
			if site == "delete Ensure refused" || site == "delete Ensure unanswered" {
				m.consumers.SetCreateFault(func(string) error {
					if site == "delete Ensure refused" {
						return bus.ErrConsumerLimitReached
					}
					return nats.ErrTimeout
				})
			}
		}
	}
	switch {
	case site == "session reap":
		_, gone := r.harness.sessions.Windows()
		r.stamp.Advance(gone + time.Millisecond)
		if got := r.harness.sessions.ReapSessions(ctx, session.SessionReaper{DeleteConsumer: func(call context.Context, sessionID string) { m.deleteConsumer(call, r.deps, sessionID, nil) }}); got != 1 {
			t.Errorf("reaped %d sessions, want 1", got)
		}
	case site == "session reap already created":
		_, gone := r.harness.sessions.Windows()
		r.stamp.Advance(gone + time.Millisecond)
		r.harness.sessions.ReapSessions(ctx, session.SessionReaper{DeleteConsumer: func(call context.Context, sessionID string) { m.deleteConsumer(call, r.deps, sessionID, nil) }})
	case strings.HasPrefix(site, "clean stop"):
		r.request(t, http.MethodDelete, "/v1/sessions/"+id, "")
		m.awaitDeletes(ctx)
	case strings.HasPrefix(site, "consumer sweep"):
		if err := r.harness.sessions.Delete(ctx, id); err != nil {
			t.Fatal(err)
		}
		relays := &sessionRelays{}
		relays.owned.Store(true)
		sweep := &sessionConsumerSweep{delivery: m, sessions: r.harness.sessions, deps: r.deps, relays: relays, logger: logging.NewWithWriter("test", io.Discard)}
		sweep.pass(ctx)
	case strings.HasPrefix(site, "delete "):
		if err := r.harness.sessions.Delete(ctx, id); err != nil {
			t.Fatal(err)
		}
		if !m.deleteConsumer(ctx, r.deps, id, nil) {
			t.Error("the delete did not reach its repair")
		}
	case site == "registration repair writes nothing":
		m.repairRegistered(ctx, r.deps, id, 0, repairAfterRegistration)
	default:
		counterFilterCause(t, r, site, w)
	}
	if w == nil {
		t.Fatal("the consumer-deleting path did not reach the registration race before its repair")
	}
	finishCounterRewrites(t, r)
	wantSends := int64(1)
	if strings.Contains(site, "already created") || site == "registration repair writes nothing" {
		wantSends = 0
	}
	if site == "delete rewrite compare-and-swap refused" || site == "delete rewrite answer lost" || site == "delete rewrite send fails then retries" {
		wantSends = 2
	}
	if got := w.sent(0); got != wantSends {
		t.Errorf("%s sent %d repair rewrites, want %d", site, got, wantSends)
	}
	w.require(t, map[string]int64{"SessionConsumerRepairRewrites": w.sent(0)})
	stored, err := r.sessions.Get(id)
	if err != nil || !slices.Equal(stored.Value(), entry.Value()) {
		t.Errorf("repair changed the entry bytes or heartbeat: %v", err)
	}
	outcomes := w.outcomes(t)[0]
	if site == "delete rewrite compare-and-swap refused" && outcomes["refused"] != 1 {
		t.Errorf("rewrite outcomes = %v, want one refused compare-and-swap", outcomes)
	}
	if site == "delete rewrite answer lost" && outcomes["lost"] != 1 {
		t.Errorf("rewrite outcomes = %v, want one committed rewrite whose answer was lost", outcomes)
	}
	if site == "delete rewrite send fails then retries" && outcomes["failed"] != 1 {
		t.Errorf("rewrite outcomes = %v, want one failed send and its retry", outcomes)
	}
}

func counterFilterCause(t *testing.T, r *termWeightRig, site string, w *counterWindow) {
	t.Helper()
	const id = "ses_counter"
	m := r.deps.consumers
	ctx := testwait.Context(t)
	switch site {
	case "filter step finds no consumer":
		name, _ := bus.SessionConsumerName(id)
		if err := r.client.JS().DeleteConsumer(bus.Stream, name); err != nil {
			t.Fatal(err)
		}
	case "filter fence read fails":
		var armed atomic.Bool
		m.afterFilterUpdate = func() { armed.Store(true) }
		r.interestWrites.read = func(key string) error {
			if key == id && armed.CompareAndSwap(true, false) {
				return errors.New("the fence's read after the filter write failed")
			}
			return nil
		}
	case "filter fence out of passes", "filter corrective step fails":
		var reads atomic.Int64
		m.afterFilterUpdate = func() {
			if err := putStoredAgain(r.interests, id); err != nil {
				t.Errorf("move the interest row under the filter write: %v", err)
				return
			}
			w.outside[1]++
			if site == "filter corrective step fails" {
				r.interestWrites.read = func(key string) error {
					if key == id && reads.Add(1) == 2 {
						return errors.New("the corrective step's interest read failed")
					}
					return nil
				}
			}
		}
	case "filter update unanswered":
		m.consumers.SetInfoFault(func(string) error { return bus.ErrReconnecting })
	case "filter lock budget ends":
		fake := clocktest.New(r.start)
		m.clock = fake
		unlock := m.locks.lock(id)
		done := make(chan error, 1)
		go func() { done <- m.storedFilterWrite(ctx, r.harness.registry, id, filterAfterUnsubscribe) }()
		until := fake.Now().Add(sendRequestBound(sessionConsumerCallTimeout))
		fake.AwaitArmedAt(t, "the filter's wait for the session lock", until)
		fake.Set(until)
		if err := testwait.Receive(t, "the filter's lock wait to end", done); err == nil {
			t.Error("the held session lock did not refuse the filter write")
		}
		unlock()
		return
	}
	err := m.storedFilterWrite(ctx, r.harness.registry, id, filterAfterUnsubscribe)
	if site == "filter fence read fails" && !errors.Is(err, errFilterUnjudged) {
		t.Errorf("filter fence = %v, want an unjudged write", err)
	}
	if (site == "filter fence out of passes" || site == "filter corrective step fails") && !errors.Is(err, errFilterOlderRow) {
		t.Errorf("filter fence = %v, want an older-row end", err)
	}
	if site == "filter update unanswered" && !errors.Is(err, bus.ErrReconnecting) {
		t.Errorf("unanswered filter = %v, want reconnecting", err)
	}
}

func runCounterZeroRow(t *testing.T) {
	for _, path := range []string{"unchanged heartbeat", "role claim", "clean stop", "edge renewal", "session reap", "consumer repair", "full registration"} {
		t.Run(path, func(t *testing.T) {
			r := newCounterTermRig(t, path == "unchanged heartbeat")
			const id = "ses_counter"
			if path != "full registration" {
				r.request(t, http.MethodPost, "/v1/interests/subscribe", consumerRegistration(id, "counter", "notifications.team.counter"))
			}
			w := startCounterWindow(t, r)
			switch path {
			case "unchanged heartbeat", "full registration":
				counterRegister(t, r, id, []string{"notifications.team.counter"})
			case "role claim":
				counterClaim(t, r, id, "counter-role")
			case "clean stop":
				r.stamp.Advance(time.Minute)
				r.request(t, http.MethodDelete, "/v1/sessions/"+id, "")
				r.deps.consumers.awaitDeletes(testwait.Context(t))
			case "edge renewal":
				hold := &edgeTopicHold{sessionID: id, logger: logging.NewWithWriter("test", io.Discard), checkCounters: r.counters}
				hold.renewThroughOutage(testwait.Context(t), r.harness.sessions, "test-machine")
			case "session reap":
				r.stamp.Advance(time.Minute)
				if err := r.harness.sessions.Put(id, session.SessionEntry{MachineID: "test-machine"}); err != nil {
					t.Fatal(err)
				}
				_, gone := r.harness.sessions.Windows()
				r.stamp.Advance(gone + time.Millisecond)
				// The setup heartbeat has its own term, outside this measurement.
				w = startCounterWindow(t, r)
				r.harness.sessions.ReapSessions(testwait.Context(t), session.SessionReaper{Known: r.known, KnownWrites: r.counters.KnownSessionReapWrites})
			case "consumer repair":
				entry, err := r.sessions.Get(id)
				if err != nil {
					t.Fatal(err)
				}
				if err := r.harness.sessions.Delete(testwait.Context(t), id); err != nil {
					t.Fatal(err)
				}
				r.deps.consumers.beforeConsumerDelete = func(string) {
					if _, err := r.sessions.Put(id, entry.Value()); err != nil {
						t.Errorf("write the registration the delete races: %v", err)
						return
					}
					w = startCounterWindowInHook(t, r)
				}
				r.deps.consumers.deleteConsumer(testwait.Context(t), r.deps, id, nil)
				finishCounterRewrites(t, r)
			}
			after := heartbeatCounterSamples(t, r.met)
			for series, before := range w.counts {
				if strings.HasPrefix(series, "FullRegistrationWrites") && path != "full registration" || strings.HasPrefix(series, "RecordWrites") && path != "role claim" && path != "clean stop" {
					if got := after[series] - before; got != 0 {
						t.Errorf("%s moved %s by %d, want this other term's writes excluded", path, series, got)
					}
				}
			}
			own := map[string]string{
				"unchanged heartbeat": `Registrations{path="unchanged"}`, "role claim": `RecordWrites{term="role_claim"}`,
				"clean stop": `RecordWrites{term="clean_stop"}`, "edge renewal": `EdgeSessionWrites{kind="renewal"}`,
				"session reap": "KnownSessionReapWrites", "consumer repair": "SessionConsumerRepairRewrites",
				"full registration": `FullRegistrationWrites{bucket="sessions"}`,
			}[path]
			if got := after[own] - w.counts[own]; got == 0 {
				t.Errorf("%s did not move its own series %s", path, own)
			}
			w.outcomes(t)
		})
	}
}

func counterAdminDelete(t *testing.T, r *termWeightRig, id string) {
	t.Helper()
	answer := httptest.NewRecorder()
	r.routes.ServeHTTP(answer, httptest.NewRequest(http.MethodDelete, "/v1/interests/"+id, nil))
	if answer.Code != http.StatusNoContent {
		t.Fatalf("administrative interest delete = %d %s, want 204", answer.Code, answer.Body.String())
	}
}
