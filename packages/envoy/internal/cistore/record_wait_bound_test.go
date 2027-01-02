package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestEachReadAndRequestTheCIStoreBoundsByRecordWaitEndsAtItOnTheStoresClock(t *testing.T) {
	t.Parallel()
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	ciHead := contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
	streamInfo := "$JS.API.STREAM.INFO.KV_" + bus.CIStateBucket
	kvSubject := func(key string) string { return "$KV." + bus.CIStateBucket + "." + key }

	t.Run("storedAt", func(t *testing.T) {
		r := newBoundRig(t)
		_, revision := r.put(h, nil)
		held := r.withhold("$JS.API.STREAM.MSG.GET.KV_"+bus.CIStateBucket, `"seq":`)
		r.bound("storedAt", held, func() error {
			_, err := r.store().storedAt(h.key(), revision)
			return err
		})
	})

	t.Run("headKeys", func(t *testing.T) {
		r := newBoundRig(t)
		held := r.withhold(streamInfo, `"subjects_filter":"$KV.`+bus.CIStateBucket+`.*.*.pr`)
		r.bound("headKeys", held, func() error {
			_, err := headKeys(context.Background(), r.fake, r.store().kv(), h.number, h.sha, h.key())
			return err
		})
	})

	t.Run("askOwedReads", func(t *testing.T) {
		r := newBoundRig(t)
		now := r.fake.Now().UnixMilli()
		z := newSummarizer(r.store(), heldDebounce)
		z.reads[h.key()] = readAsk{asks: 1, nextAt: now + readAskAfter(1).Milliseconds()}
		z.owedReads = []owedRead{{key: h.key(), head: ciHead, asks: 1}}
		held := r.withhold(kvSubject(readKey(h.owner, h.repo, h.number, h.sha)), "")
		logs := &logtest.Buffer{}
		r.bound("askOwedReads", held, func() error {
			z.askOwedReads(t.Context(), logging.NewWithWriter("test", logs), now)
			return loggedError(logs, "checks read request not written")
		})
		if ask := z.reads[h.key()]; ask.asks != 0 || ask.nextAt != now+readAskRetry.Milliseconds() {
			t.Fatalf("the read request not written leaves the ask %+v, want it owed again %s on", ask, readAskRetry)
		}
	})

	t.Run("dropReadRequest", func(t *testing.T) {
		r := newBoundRig(t)
		held := r.withhold(kvSubject(readKey(h.owner, h.repo, h.number, h.sha)), "")
		r.bound("dropReadRequest", held, func() error {
			r.store().dropReadRequest(t.Context(), h.key(), 1)
			return loggedError(r.logs, "checks read request not deleted")
		})
	})
}

type boundRig struct {
	t         *testing.T
	fake      *clocktest.Fake
	start     time.Time
	proxy     *testnats.Proxy
	unwatched *Store
	logs      *logtest.Buffer
	listener  *Store
}

func newBoundRig(t *testing.T) *boundRig {
	t.Helper()
	url := testnats.URL(t)
	direct := bustest.Connect(t, url)
	t.Cleanup(direct.Close)
	listener := openStore(t, direct)
	proxy := testnats.StartProxy(t, url)
	start := time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)
	busClock := clocktest.New(start)
	client, err := bus.Connect([]string{proxy.URL()}, bus.WithName(t.Name()), bus.WithClock(busClock),
		bus.WithStreamSubjectsRefresh(time.Duration(1<<63-1)))
	if err != nil {
		t.Fatalf("connect the writer's bus client: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	fake := clocktest.New(start)
	logs := &logtest.Buffer{}
	unwatched := unwatchedStore(t, conn, fake)
	unwatched.logger = logging.NewWithWriter("writer", logs)
	streams, err := jetstream.New(conn, jetstream.WithDefaultTimeout(time.Duration(1<<63-1)))
	if err != nil {
		t.Fatalf("jetstream with a parked default timeout: %v", err)
	}
	watch, err := streams.KeyValue(testnats.Context(t), bus.CIStateBucket)
	if err != nil {
		t.Fatalf("open the bucket's jetstream handle: %v", err)
	}
	handle := bus.NewKeyValue(unwatched.kv().Legacy(), watch, streams)
	unwatched.kv = func() bus.KeyValue { return handle }
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the writer's startup: %v", err)
	}
	return &boundRig{t: t, fake: fake, start: start, proxy: proxy, unwatched: unwatched, logs: logs, listener: listener}
}

func (r *boundRig) store() *Store { return r.unwatched }

func (r *boundRig) put(h head, edit func(st *State)) (State, uint64) {
	r.t.Helper()
	st := State{
		Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha, RunsWhole: true,
		Checks: map[string]Check{
			"build": {Name: "build", CheckRunID: 801, URL: "https://example-host/runs/801", Status: "completed", Conclusion: "success", ObservedAt: "2026-11-22T01:00:00Z"},
		},
		Suites: map[string]Suite{
			"100": {ID: "100", AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: "success", ObservedAt: "2026-11-22T01:00:00Z", LatestRuns: countedNoRuns},
		},
		Generation: 1,
		Schema:     recordSchema,
	}
	if edit != nil {
		edit(&st)
	}
	raw, err := json.Marshal(st)
	if err != nil {
		r.t.Fatalf("encode the record: %v", err)
	}
	revision, err := r.listener.watcher.KV().WatchHandle().Put(testnats.Context(r.t), h.key(), raw)
	if err != nil {
		r.t.Fatalf("store the record: %v", err)
	}
	return st, revision
}

func (r *boundRig) withhold(subject, contains string) func() {
	r.t.Helper()
	held := r.proxy.Withhold(subject, contains)
	r.t.Cleanup(held.Release)
	return func() {
		r.t.Helper()
		testwait.Receive(r.t, "a request on "+subject+" to be held in flight", held.Held())
	}
}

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

func (r *boundRig) armed() []time.Duration {
	deadlines := r.fake.Armed()
	armed := make([]time.Duration, len(deadlines))
	for i, at := range deadlines {
		armed[i] = at.Sub(r.start)
	}
	return armed
}

func loggedError(logs *logtest.Buffer, msg string) error {
	for line := range strings.Lines(logs.String()) {
		var entry struct {
			Msg   string `json:"msg"`
			Error string `json:"error"`
		}
		if json.Unmarshal([]byte(line), &entry) == nil && entry.Msg == msg {
			return errors.New(entry.Error)
		}
	}
	return nil
}
