package cistore

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The read the CI store bounds by RecordWait besides update, storedAt, arms RecordWait on the
// store's clock. The call stays pending a nanosecond before four seconds and takes its timeout
// path at four seconds. The proxy holds the read's request in flight. Bus-owned request limits use
// a separate fake which never advances, and the store's jetstream requests whose context reports
// no deadline wait a default no test reaches (newBoundRig), so those subordinate limits cannot end
// the held call before its store-clock bound is inspected.
// A missing bound or a real-clock bound at the site arms nothing on the store fake; a different
// duration arms a different deadline. These fail the armed-duration assertion while the request
// is held. That assertion sees only the timer the site arms: where the site passes its bound to a
// callee and the callee drops it, nothing ends the held call, and the row catches that only at its
// completion wait.
func TestTheStoredRecordReadEndsAtRecordWaitOnTheStoresClock(t *testing.T) {
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}

	t.Run("storedAt", func(t *testing.T) {
		r := newBoundRig(t)
		revision := r.put(h)
		held := r.withhold("$JS.API.STREAM.MSG.GET.KV_"+bus.CIStateBucket, `"seq":`)
		r.bound("storedAt", held, func() error {
			_, err := r.store.storedAt(h.key(), revision)
			return err
		})
	})
}

// boundRig's store reaches NATS through proxy alone and runs on fake, which stands at start until
// the subtest moves it. listener made the bucket on a fixture's connection of its own
// (bustest.Connect), through which the subtest writes what its held call reads.
type boundRig struct {
	t        *testing.T
	fake     *clocktest.Fake
	start    time.Time
	proxy    *testnats.Proxy
	store    *Store
	listener *Store
}

func newBoundRig(t *testing.T) *boundRig {
	t.Helper()
	url := testnats.URL(t)
	direct := bustest.Connect(t, url)
	t.Cleanup(direct.Close)
	listener := openStore(t, direct)
	proxy := testnats.StartProxy(t, url)
	start := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	// The owning client's bucket-read limits and life checks stay on this separate, unmoved fake.
	busClock := clocktest.New(start)
	client, err := bus.Connect([]string{proxy.URL()}, bus.WithName(t.Name()), bus.WithClock(busClock))
	if err != nil {
		t.Fatalf("connect the store's bus client: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	bound, err := bus.OpenKeyValue(testnats.Context(t), conn, js, bus.CIStateBucket)
	if err != nil {
		t.Fatalf("bind the bucket: %v", err)
	}
	// A fake's deadline context reports no deadline, and neither does a context stripped of its
	// bound, so the jetstream package bounds a request under either by its default timeout, five
	// seconds on the wall clock. That timeout would end a held call whose callee dropped its bound
	// with context.DeadlineExceeded, as the site's bound does. So the store's handle has its
	// jetstream context made again with a default no test reaches.
	streams, err := jetstream.New(conn, jetstream.WithDefaultTimeout(time.Duration(1<<63-1)))
	if err != nil {
		t.Fatalf("jetstream with a parked default timeout: %v", err)
	}
	watch, err := streams.KeyValue(testnats.Context(t), bus.CIStateBucket)
	if err != nil {
		t.Fatalf("open the bucket's jetstream handle: %v", err)
	}
	fake := clocktest.New(start)
	store := unwatchedStore(bus.NewKeyValue(bound.Legacy(), watch, streams), fake)
	return &boundRig{t: t, fake: fake, start: start, proxy: proxy, store: store, listener: listener}
}

// put writes h's record, finished and ready to settle, through the listener's connection, and
// returns the revision it was written at.
func (r *boundRig) put(h head) uint64 {
	r.t.Helper()
	st := State{
		Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
		Checks: map[string]Check{
			"build": {Name: "build", CheckRunID: 801, URL: "https://example-host/runs/801", Status: "completed", Conclusion: "success", ObservedAt: "2026-11-22T01:00:00Z"},
		},
		Suites: map[string]Suite{
			"100": {ID: "100", AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: "success", ObservedAt: "2026-11-22T01:00:00Z"},
		},
		Generation: 1,
		Schema:     recordSchema,
	}
	raw, err := json.Marshal(st)
	if err != nil {
		r.t.Fatalf("encode the record: %v", err)
	}
	revision, err := r.listener.watcher.KV().WatchHandle().Put(testnats.Context(r.t), h.key(), raw)
	if err != nil {
		r.t.Fatalf("store the record: %v", err)
	}
	return revision
}

// withhold has the proxy hold back each request the store sends on subject whose message holds
// contains, until the subtest ends, and returns the wait for the first of them.
func (r *boundRig) withhold(subject, contains string) func() {
	r.t.Helper()
	held := r.proxy.Withhold(subject, contains)
	r.t.Cleanup(held.Release)
	return func() {
		r.t.Helper()
		testwait.Receive(r.t, "a request on "+subject+" to be held in flight", held.Held())
	}
}

// bound runs call, the site's call, and once inFlight has returned, its request held in flight, reads
// what is armed on the store's clock: the call's bound alone, RecordWait past where the fake
// stands. It moves the fake to a nanosecond short of that bound, where the call must still wait,
// and then onto it, where the call must end with its bound's error.
func (r *boundRig) bound(site string, inFlight func(), call func() error) {
	t := r.t
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- call() }()
	inFlight()
	want := []time.Duration{RecordWait}
	if armed := r.armed(); !slices.Equal(armed, want) {
		t.Fatalf("%s armed %v past its start on its store's clock, want %v, its RecordWait alone", site, armed, want)
	}
	r.fake.Advance(RecordWait - time.Nanosecond)
	select {
	case err := <-done:
		t.Fatalf("%s returned %v %s past its start, before its RecordWait", site, err, RecordWait-time.Nanosecond)
	default:
	}
	if armed := r.armed(); !slices.Equal(armed, want) {
		t.Fatalf("%s's bound is %v past its start a nanosecond before its RecordWait, want it still pending at %v", site, armed, want)
	}
	r.fake.Advance(time.Nanosecond)
	if err := testwait.Receive(t, site+" to end at its RecordWait", done); err == nil || !strings.Contains(err.Error(), context.DeadlineExceeded.Error()) {
		t.Fatalf("%s at its RecordWait answered %v, want its bound's %v", site, err, context.DeadlineExceeded)
	}
}

// armed is each deadline pending on the rig's fake, as how far past the rig's start it falls.
func (r *boundRig) armed() []time.Duration {
	deadlines := r.fake.Armed()
	armed := make([]time.Duration, len(deadlines))
	for i, at := range deadlines {
		armed[i] = at.Sub(r.start)
	}
	return armed
}
