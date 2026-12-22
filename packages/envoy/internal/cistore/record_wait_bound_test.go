package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The read and request sites below besides update, and the three writes Dispatch's verify loop
// makes holding its ci-verify lease (DoneReading, DoneVerifying, and casHead's, which MarkHeld and
// RetireVerify share), arm RecordWait on the store's clock. Each call
// stays pending a nanosecond before four seconds and takes its timeout path at four seconds.
// The proxy holds the site's request in flight. Bus-owned request limits use a separate fake
// which never advances, ReadRequests reports the test's deadline to its legacy watch, and the
// store's jetstream requests whose context reports no deadline wait a default no test reaches
// (newBoundRig), so those subordinate limits cannot end the held call before its store-clock
// bound is inspected.
// A missing bound or a real-clock bound at the site arms nothing on the store fake; a different
// duration arms a different deadline. These fail the armed-duration assertion while the request
// is held. That assertion sees only the timer the site arms: where the site passes its bound to a
// callee and the callee drops it, nothing ends the held call, and the row catches that only at its
// completion wait.
func TestEachReadAndRequestTheCIStoreBoundsByRecordWaitEndsAtItOnTheStoresClock(t *testing.T) {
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

	t.Run("ClaimStillHeld", func(t *testing.T) {
		r := newBoundRig(t)
		now := r.fake.Now().UnixMilli()
		_, first := r.put(h, nil)
		stream, err := streamIdentity(testnats.Context(t), r.listener.watcher.KV())
		if err != nil {
			t.Fatalf("read the bucket's stream: %v", err)
		}
		claimed := func(st *State) {
			st.Claim = &SettlementClaim{Hash: st.Hash(), Generation: st.Generation, ClaimedAt: now, Verify: true}
			st.VerifiedRev, st.VerifiedStream = first, stream
		}
		st, _ := r.put(h, claimed)
		// The record authorizes its claim when the stream read answers, so the row's held read is
		// the one ClaimStillHeld makes last.
		if _, authorized, err := r.store().ClaimStillHeld(h.key(), st.Claim.Generation, st.Claim.Hash, st.Claim.ID, st.Claim.ClaimedAt, first, now, time.Second); err != nil || !authorized {
			t.Fatalf("the claimed record authorizes %t (%v) with nothing held, want its claim", authorized, err)
		}
		held := r.withhold(streamInfo, "")
		r.bound("ClaimStillHeld", held, func() error {
			_, _, err := r.store().ClaimStillHeld(h.key(), st.Claim.Generation, st.Claim.Hash, st.Claim.ID, st.Claim.ClaimedAt, first, now, time.Second)
			return err
		})
	})

	t.Run("ReadRequests", func(t *testing.T) {
		r := newBoundRig(t)
		// The listing's request is a watch's create, whose subject names a consumer nats.go names
		// at random, so the proxy holds every byte instead: nothing but the listing crosses the
		// writer's connection, which no watcher of the store's own shares.
		sent := r.conn.Stats().OutMsgs
		r.proxy.Freeze()
		t.Cleanup(r.proxy.Restore)
		r.bound("ReadRequests", func() {
			testwait.Until(t, "the read requests' listing to send its watch's create", func() (uint64, bool) {
				out := r.conn.Stats().OutMsgs
				return out, out > sent
			})
		}, func() error {
			_, err := r.writer.ReadRequests(testnats.Context(t))
			return err
		})
	})

	t.Run("askOwedReads", func(t *testing.T) {
		r := newBoundRig(t)
		now := r.fake.Now().UnixMilli()
		z := newSummarizer(r.store(), heldDebounce)
		// What oweReadLocked leaves for the pass to write: the first ask of the record's snapshot.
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

	t.Run("dropRequest", func(t *testing.T) {
		r := newBoundRig(t)
		held := r.withhold(kvSubject(verifyKey(h.owner, h.repo, h.number, h.sha)), "")
		r.bound("dropRequest", held, func() error {
			r.store().dropRequest(t.Context(), h.key(), 1)
			return loggedError(r.logs, "checks verify request not deleted")
		})
	})

	t.Run("VerifyRequests", func(t *testing.T) {
		r := newBoundRig(t)
		// The writer's first listing makes its watch of the verify requests, whose first read is
		// of the bucket's stream (kvwatch): the listing waits for that watch to follow.
		held := r.withhold(streamInfo, "")
		r.bound("VerifyRequests", held, func() error {
			_, err := r.writer.VerifyRequests(context.Background())
			return err
		})
	})

	t.Run("MarkVerified", func(t *testing.T) {
		r := newBoundRig(t)
		held := r.withhold(streamInfo, "")
		r.bound("MarkVerified", held, func() error {
			_, err := r.writer.MarkVerified(context.Background(), ciHead, 1, 1)
			return err
		})
	})

	t.Run("MarkHeld", func(t *testing.T) {
		r := newBoundRig(t)
		held := r.withhold(streamInfo, "")
		r.bound("MarkHeld", held, func() error {
			_, err := r.writer.MarkHeld(context.Background(), ciHead, 1, 1)
			return err
		})
	})

	t.Run("ask", func(t *testing.T) {
		r := newBoundRig(t)
		now := r.fake.Now().UnixMilli()
		z := newSummarizer(r.store(), 0)
		wait := verifyWait{generation: 1, hash: "claimed", since: now}
		held := r.withhold(kvSubject(verifyKey(h.owner, h.repo, h.number, h.sha)), "")
		logs := &logtest.Buffer{}
		r.bound("ask", held, func() error {
			z.ask(t.Context(), logging.NewWithWriter("test", logs), h.key(), ciHead, now, wait)
			return loggedError(logs, "checks verify request not written")
		})
		if kept := z.verifying[h.key()]; kept != (verifyWait{generation: 1, hash: "claimed", since: now, askedAt: now}) {
			t.Fatalf("the verify request not written leaves the wait %+v, want it kept with no request written, asked at %d", kept, now)
		}
	})

	t.Run("askEpisodeRequest", func(t *testing.T) {
		r := newBoundRig(t)
		now := r.fake.Now().UnixMilli()
		z := newSummarizer(r.store(), 0)
		wait := verifyWait{generation: 1, hash: "claimed", since: now}
		// ask reads the head's request before it writes one (episodeRequest), as the stream's
		// leader holds it (bus.KeyValue.GetFromLeader): the stream message get of the newest
		// message on the request's subject, within ask's own bound.
		held := r.withhold("$JS.API.STREAM.MSG.GET.KV_"+bus.CIStateBucket, kvSubject(verifyKey(h.owner, h.repo, h.number, h.sha)))
		logs := &logtest.Buffer{}
		r.bound("askEpisodeRequest", held, func() error {
			z.ask(t.Context(), logging.NewWithWriter("test", logs), h.key(), ciHead, now, wait)
			return loggedError(logs, "checks verify request not read")
		})
		if kept := z.verifying[h.key()]; kept != (verifyWait{generation: 1, hash: "claimed", since: now, askedAt: now}) {
			t.Fatalf("the verify request not read leaves the wait %+v, want it kept with no request, asked at %d", kept, now)
		}
	})

	t.Run("askStream", func(t *testing.T) {
		r := newBoundRig(t)
		now := r.fake.Now().UnixMilli()
		z := newSummarizer(r.store(), 0)
		wait := verifyWait{generation: 1, hash: "claimed", since: now}
		// ask reads the stream the bucket is held in before it reads or writes the request, within
		// a RecordWait of its own; a stream it cannot read still leaves the wait with its request,
		// and with no stream, so the wait counts no hold.
		held := r.withhold(streamInfo, "")
		logs := &logtest.Buffer{}
		r.bound("askStream", held, func() error {
			z.ask(t.Context(), logging.NewWithWriter("test", logs), h.key(), ciHead, now, wait)
			return loggedError(logs, "checks verify stream not read")
		})
		kept := z.verifying[h.key()]
		if kept.requested == 0 || kept.stream != 0 {
			t.Fatalf("the stream not read leaves the wait %+v, want it kept with its request and no stream", kept)
		}
		if kept.requested = 0; kept != (verifyWait{generation: 1, hash: "claimed", since: now, askedAt: now}) {
			t.Fatalf("the stream not read leaves the wait %+v (its request aside), want it as asked at %d", kept, now)
		}
	})

	t.Run("requestHeld", func(t *testing.T) {
		r := newBoundRig(t)
		// The read is the stream message get of the newest message on the request's subject, which
		// the stream's leader answers (bus.KeyValue.GetFromLeader).
		held := r.withhold("$JS.API.STREAM.MSG.GET.KV_"+bus.CIStateBucket, kvSubject(verifyKey(h.owner, h.repo, h.number, h.sha)))
		r.bound("requestHeld", held, func() error {
			_, err := r.store().requestHeld(h.key())
			return err
		})
	})

	t.Run("ReadHeadFromLeader", func(t *testing.T) {
		r := newBoundRig(t)
		// The read is the stream message get of the newest message on the record's subject, which
		// the stream's leader answers (bus.KeyValue.GetFromLeader), not the direct get a copy of the
		// bucket answers (bus.KeyValue.Get).
		held := r.withhold("$JS.API.STREAM.MSG.GET.KV_"+bus.CIStateBucket, kvSubject(h.key()))
		r.bound("ReadHeadFromLeader", held, func() error {
			_, err := r.writer.ReadHeadFromLeader(h.owner, h.repo, h.number, h.sha)
			return err
		})
	})

	t.Run("DoneReading", func(t *testing.T) {
		r := newBoundRig(t)
		held := r.withhold(kvSubject(readKey(h.owner, h.repo, h.number, h.sha)), "")
		r.bound("DoneReading", held, func() error {
			return r.writer.DoneReading(context.Background(), ciHead, 1)
		})
	})

	t.Run("DoneVerifying", func(t *testing.T) {
		r := newBoundRig(t)
		held := r.withhold(kvSubject(verifyKey(h.owner, h.repo, h.number, h.sha)), "")
		r.bound("DoneVerifying", held, func() error {
			return r.writer.DoneVerifying(context.Background(), ciHead, 1)
		})
	})

	t.Run("casHead", func(t *testing.T) {
		r := newBoundRig(t)
		r.put(h, nil)
		stream, err := streamIdentity(testnats.Context(t), r.listener.watcher.KV())
		if err != nil {
			t.Fatalf("read the bucket's stream: %v", err)
		}
		// MarkHeld reads the stream and the record, unheld, and its compare-and-swap of the
		// record is the request held: the write casHead sends, which RetireVerify's stop sends too.
		held := r.withhold(kvSubject(h.key()), "")
		r.bound("casHead", held, func() error {
			_, err := r.writer.MarkHeld(context.Background(), ciHead, 1, stream)
			return err
		})
	})
}

// boundRig's writer reaches NATS through proxy on conn. Its store runs on fake, which stands at
// start until the subtest moves it, and logs to logs. listener made the bucket on a fixture's
// connection of its own (bustest.Connect), through which the subtest writes what its held call
// reads.
type boundRig struct {
	t        *testing.T
	fake     *clocktest.Fake
	start    time.Time
	proxy    *testnats.Proxy
	conn     *natsgo.Conn
	writer   *Writer
	logs     *logtest.Buffer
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
	// The owning client's bucket-read limits and life checks stay on this separate, unmoved
	// fake. Park subject refreshes too, so they cannot supply the listing's in-flight witness.
	busClock := clocktest.New(start)
	client, err := bus.Connect([]string{proxy.URL()}, bus.WithName(t.Name()), bus.WithClock(busClock),
		bus.WithStreamSubjectsRefresh(time.Duration(1<<63-1)))
	if err != nil {
		t.Fatalf("connect the writer's bus client: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	fake := clocktest.New(start)
	logs := &logtest.Buffer{}
	writer, err := OpenWriter(conn, js, logging.NewWithWriter("writer", logs), newVerifyWatch(t), WithWriterClock(fake))
	if err != nil {
		t.Fatalf("open the writer: %v", err)
	}
	// A fake's deadline context reports no deadline, and neither does a context stripped of its
	// bound, so the jetstream package bounds a request under either by its default timeout, five
	// seconds on the wall clock. That timeout would end a held call whose callee dropped its bound
	// with context.DeadlineExceeded, as the site's bound does. So the store's handle is the one
	// OpenWriter opens, with its jetstream context made again with a default no test reaches.
	streams, err := jetstream.New(conn, jetstream.WithDefaultTimeout(time.Duration(1<<63-1)))
	if err != nil {
		t.Fatalf("jetstream with a parked default timeout: %v", err)
	}
	watch, err := streams.KeyValue(testnats.Context(t), bus.CIStateBucket)
	if err != nil {
		t.Fatalf("open the bucket's jetstream handle: %v", err)
	}
	handle := bus.NewKeyValue(writer.store.kv().Legacy(), watch, streams)
	writer.store.kv = func() bus.KeyValue { return handle }
	// Connect finishes its initial subject read; flush the writer's setup before a subtest
	// freezes the proxy or takes the outbound message count.
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the writer's startup: %v", err)
	}
	return &boundRig{t: t, fake: fake, start: start, proxy: proxy, conn: conn, writer: writer, logs: logs, listener: listener}
}

// store is the writer's store, whose clock is the rig's fake.
func (r *boundRig) store() *Store { return r.writer.store }

// put writes h's record, finished and ready to settle, with edit applied, through the listener's
// connection, and returns the record and the revision it was written at.
func (r *boundRig) put(h head, edit func(st *State)) (State, uint64) {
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

// withhold has the proxy hold back each request the writer sends on subject whose message holds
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

// loggedError is the error of the first line logs holds whose message is msg, and nil where it
// holds none: a call that answers no error logs its failure instead.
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
