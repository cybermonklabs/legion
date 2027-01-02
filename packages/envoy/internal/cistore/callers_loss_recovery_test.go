package cistore

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type ciLossRig struct {
	hold  *testnats.ReplyHold
	conn  *natsgo.Conn
	ctx   context.Context
	store *Store
}

func newCILossRig(t *testing.T) *ciLossRig {
	t.Helper()
	direct, closeDirect := connectNATS(t)
	t.Cleanup(closeDirect)
	store := openStore(t, direct)
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	t.Cleanup(hold.Restore)
	client := bustest.HeldClient(t, hold.URL(), bus.WithReconnectWait(10*time.Millisecond))
	return &ciLossRig{hold: hold, conn: client.Connection(), ctx: testwait.Context(t), store: store}
}

func (r *ciLossRig) lose(t *testing.T, prefix string, call func() error) error {
	t.Helper()
	held := r.hold.Hold(prefix)
	answered := make(chan error, 1)
	go func() { answered <- call() }()
	select {
	case <-held.Withheld():
	case err := <-answered:
		t.Fatalf("the call answered %v before the hold withheld a reply on %s", err, prefix)
	case <-r.ctx.Done():
		t.Fatalf("wait for a withheld reply on %s: %v", prefix, r.ctx.Err())
	}
	r.hold.Cut()
	err := testwait.Receive(t, "the answer of the call whose reply on "+prefix+" the drop lost", answered)
	reconnected := r.conn.StatusChanged(natsgo.CONNECTED)
	defer r.conn.RemoveStatusListener(reconnected)
	r.hold.Restore()
	if status := testwait.Receive(t, "the client to reconnect once the hold was restored", reconnected); status != natsgo.CONNECTED || !r.conn.IsConnected() {
		t.Fatalf("the client reported %s after restore, current status %s; want connected", status, r.conn.Status())
	}
	return err
}

func requireLost(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, bus.ErrRequestLostWithConnection) {
		t.Fatalf("%s answered %v, want bus.ErrRequestLostWithConnection", what, err)
	}
}

const (
	ciWrites     = "$KV." + bus.CIStateBucket + "."
	ciStreamRead = "$JS.API.STREAM.INFO.KV_" + bus.CIStateBucket
	ciLeaderRead = "$JS.API.STREAM.MSG.GET.KV_" + bus.CIStateBucket
)

func ciGet(key string) string {
	return "$JS.API.DIRECT.GET.KV_" + bus.CIStateBucket + "." + ciWrites + key
}

// If this test fails because it is brittle, delete it.
func TestEveryCIBucketCallLostWithItsConnectionAnswersTheLoss(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example-repo", "44", "9999999999999999999999999999999999999999"}
	recorded := func(t *testing.T, s *Store) {
		t.Helper()
		if _, err := s.Record(context.Background(), h.check("check-0", 901, "completed", "success", "2026-09-24T01:00:00Z")); err != nil {
			t.Fatalf("record the head: %v", err)
		}
	}
	for _, row := range []struct {
		name string
		run  func(t *testing.T, r *ciLossRig)
	}{
		{"Store.casState's read and update", func(t *testing.T, r *ciLossRig) {
			s := openStore(t, r.conn)
			recorded(t, s)
			stop := func() error {
				_, _, err := s.casState(h.key(), func(st *State) (bool, error) {
					st.VerifyStops++
					return true, nil
				})
				return err
			}
			requireLost(t, "a compare-and-swap whose read the drop lost", r.lose(t, ciGet(h.key()), stop))
			requireLost(t, "a compare-and-swap whose update the drop lost", r.lose(t, ciWrites+h.key(), stop))
			if err := stop(); err != nil {
				t.Fatalf("the compare-and-swap made again once the connection was back: %v", err)
			}
			if stops := getState(t, s, h.owner, h.repo, h.number, h.sha).VerifyStops; stops != 2 {
				t.Fatalf("the record holds %d stops, want 2: the lost update's, which landed, and the one made again over it", stops)
			}
		}},
		{"Store.learnMaxAge", func(t *testing.T, r *ciLossRig) {
			w := dispatchWriter(t, r.conn)
			requireLost(t, "a read of the bucket's age whose reply the drop lost", r.lose(t, ciStreamRead, w.store.learnMaxAge))
			if age := w.store.maxAge.Load(); age != 0 {
				t.Fatalf("after the lost read the store keeps the age %d ms, want none", age)
			}
			if err := w.store.learnMaxAge(); err != nil || w.store.maxAge.Load() != time.Hour.Milliseconds() {
				t.Fatalf("the read made again once the connection was back kept %d ms (%v), want the bucket's hour", w.store.maxAge.Load(), err)
			}
		}},
		{"Reader.bucketMaxAge under a settler's Reader.Head", func(t *testing.T, r *ciLossRig) {
			recorded(t, r.store)
			js, err := r.conn.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("jetstream: %v", err)
			}
			reader, err := OpenReader(r.ctx, r.conn, js, WithSettlerLookup())
			if err != nil {
				t.Fatalf("open a settler's reader: %v", err)
			}
			read := func() error {
				_, _, err := reader.Head(r.ctx, h.owner, h.repo, h.number, h.sha)
				return err
			}
			requireLost(t, "a settler's read whose read of the bucket's age the drop lost", r.lose(t, ciStreamRead, read))
			if !reader.maxAgeAt.IsZero() {
				t.Fatalf("after the lost read the reader keeps the age %s, want none", reader.maxAge)
			}
			if _, found, err := reader.Head(r.ctx, h.owner, h.repo, h.number, h.sha); err != nil || !found || reader.maxAge != time.Hour {
				t.Fatalf("the read made again once the connection was back answered found %v and kept the age %s (%v), want the record and the bucket's hour",
					found, reader.maxAge, err)
			}
		}},
		{"Store.requestRead", func(t *testing.T, r *ciLossRig) {
			w := dispatchWriter(t, r.conn)
			requireLost(t, "a read request whose create the drop lost", r.lose(t, ciWrites+readKeyPrefix+".", func() error {
				_, err := w.store.requestRead(r.ctx, State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}.head())
				return err
			}))
			if wrote, err := w.store.requestRead(r.ctx, State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}.head()); wrote || err != nil {
				t.Fatalf("the read request made again once the connection was back wrote %v (%v), want the conflict of the create that landed", wrote, err)
			}
			if requests, err := w.ReadRequests(r.ctx); err != nil || len(requests) != 1 {
				t.Fatalf("the bucket lists the read requests %+v (%v), want the one that landed", requests, err)
			}
		}},
		{"Store.requestVerify", func(t *testing.T, r *ciLossRig) {
			w := dispatchWriter(t, r.conn)
			ask := func() error {
				_, err := w.store.requestVerify(r.ctx, State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}.head(), 1, "")
				return err
			}
			requireLost(t, "a verify request whose put the drop lost", r.lose(t, ciWrites+verifyKeyPrefix+".", ask))
			if err := ask(); err != nil {
				t.Fatalf("the verify request written again once the connection was back: %v", err)
			}
		}},
		{"Store.dropRequest", func(t *testing.T, r *ciLossRig) {
			w := dispatchWriter(t, r.conn)
			revision, err := w.store.requestVerify(r.ctx, State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}.head(), 1, "")
			if err != nil {
				t.Fatalf("write the verify request: %v", err)
			}
			logs := &logtest.Buffer{}
			w.store.logger = logging.NewWithWriter("test", logs)
			if err := r.lose(t, ciWrites+verifyKeyPrefix+".", func() error {
				w.store.dropRequest(r.ctx, h.key(), revision)
				return nil
			}); err != nil {
				t.Fatalf("dropRequest answered %v", err)
			}
			if lines := logs.Lines("checks verify request not deleted"); !strings.Contains(lines, `"level":"WARN"`) || !strings.Contains(lines, bus.ErrRequestLostWithConnection.Error()) {
				t.Fatalf("a verify request delete the drop lost logged %q, want a WARN naming %q", logs.String(), bus.ErrRequestLostWithConnection)
			}
			w.store.dropRequest(r.ctx, h.key(), revision)
			if n := strings.Count(logs.String(), "checks verify request not deleted"); n != 1 {
				t.Fatalf("the delete made again once the connection was back logged %d WARNs in all, want only the lost one's:\n%s", n, logs)
			}
			if _, err := w.store.kv().Get(verifyKey(h.owner, h.repo, h.number, h.sha)); !errors.Is(err, natsgo.ErrKeyNotFound) {
				t.Fatalf("a read of the verify request after its deletes answered %v, want nats.ErrKeyNotFound", err)
			}
		}},
		{"Writer.CarriesHead", func(t *testing.T, r *ciLossRig) {
			recorded(t, r.store)
			w := dispatchWriter(t, r.conn)
			requireLost(t, "a record read from the stream's leader whose reply the drop lost", r.lose(t, ciLeaderRead, func() error {
				_, err := w.CarriesHead(h.owner, h.repo, h.number, h.sha)
				return err
			}))
			if carriage, err := w.CarriesHead(h.owner, h.repo, h.number, h.sha); err != nil || !carriage.Carried {
				t.Fatalf("the record read made again once the connection was back answered %+v (%v), want the head carried", carriage, err)
			}
		}},
		{"Writer.ReadHead's record read", func(t *testing.T, r *ciLossRig) {
			recorded(t, r.store)
			w := dispatchWriter(t, r.conn)
			requireLost(t, "a record read whose reply the drop lost", r.lose(t, ciGet(h.key()), func() error {
				_, err := w.ReadHead(h.owner, h.repo, h.number, h.sha)
				return err
			}))
			if record, err := w.ReadHead(h.owner, h.repo, h.number, h.sha); err != nil || !record.Found {
				t.Fatalf("the read made again once the connection was back answered found %v (%v), want the record found", record.Found, err)
			}
		}},
		{"Writer.DoneReading", func(t *testing.T, r *ciLossRig) {
			w := dispatchWriter(t, r.conn)
			head := State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}.head()
			if _, err := w.store.requestRead(r.ctx, head); err != nil {
				t.Fatalf("write the read request: %v", err)
			}
			requests, err := w.ReadRequests(r.ctx)
			if err != nil || len(requests) != 1 {
				t.Fatalf("list the read requests: %+v (%v)", requests, err)
			}
			done := func() error { return w.DoneReading(r.ctx, requests[0]) }
			requireLost(t, "a read request delete whose reply the drop lost", r.lose(t, ciWrites+readKeyPrefix+".", done))
			if err := done(); err != nil {
				t.Fatalf("the delete made again once the connection was back: %v", err)
			}
			if left, err := w.ReadRequests(r.ctx); err != nil || len(left) != 0 {
				t.Fatalf("after the deletes the bucket lists the read requests %+v (%v), want none", left, err)
			}
		}},
		{"Writer.DoneVerifying", func(t *testing.T, r *ciLossRig) {
			w := dispatchWriter(t, r.conn)
			head := State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}.head()
			revision, err := w.store.requestVerify(r.ctx, head, 1, "")
			if err != nil {
				t.Fatalf("write the verify request: %v", err)
			}
			request := listedRequest(t, w, revision)
			done := func() error { return w.DoneVerifying(r.ctx, request) }
			requireLost(t, "a verify request delete whose reply the drop lost", r.lose(t, ciWrites+verifyKeyPrefix+".", done))
			if err := done(); err != nil {
				t.Fatalf("the delete made again once the connection was back: %v", err)
			}
		}},
		{"Writer.ReadMarks", func(t *testing.T, r *ciLossRig) {
			w := dispatchWriter(t, r.conn)
			now := time.Now()
			read := func() error {
				_, err := w.ReadMarks(r.ctx, now, now.Add(-time.Hour), MarksCursor{})
				return err
			}
			requireLost(t, "a marks read whose stream read the drop lost", r.lose(t, ciStreamRead, read))
			if err := read(); err != nil {
				t.Fatalf("the marks read made again once the connection was back: %v", err)
			}
		}},
		{"Writer.checkStream under Writer.MarkVerified", func(t *testing.T, r *ciLossRig) {
			recorded(t, r.store)
			w := dispatchWriter(t, r.conn)
			stream, err := streamIdentity(r.ctx, w.store.kv())
			if err != nil {
				t.Fatalf("read the bucket's stream: %v", err)
			}
			head := State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}.head()
			requireLost(t, "a verify answer whose stream check the drop lost", r.lose(t, ciStreamRead, func() error {
				_, err := w.MarkVerified(r.ctx, head, 1, stream)
				return err
			}))
			if marked, err := w.MarkVerified(r.ctx, head, 1, stream); err != nil || !marked {
				t.Fatalf("the verify answer made again once the connection was back marked %v (%v), want the record marked", marked, err)
			}
		}},
		{"streamIdentity under Writer.ReadHead of a stopped record", func(t *testing.T, r *ciLossRig) {
			putRecord(t, r.store, h, func(st *State) { st.VerifyStopped, st.VerifyStops = "caller loss", 1 })
			w := dispatchWriter(t, r.conn)
			requireLost(t, "a stopped record's read whose stream read the drop lost", r.lose(t, ciStreamRead, func() error {
				_, err := w.ReadHead(h.owner, h.repo, h.number, h.sha)
				return err
			}))
			if record, err := w.ReadHead(h.owner, h.repo, h.number, h.sha); err != nil || !record.Carriage.Stopped {
				t.Fatalf("the read made again once the connection was back answered %+v (%v), want the stop", record.Carriage, err)
			}
		}},
		{"Writer.RetireVerify's compare-and-swap", func(t *testing.T, r *ciLossRig) {
			putRecord(t, r.store, h, func(st *State) {
				st.Claim = &SettlementClaim{ID: "claim-loss", Hash: "claimed", Generation: 1, ClaimedAt: time.Now().UnixMilli(), Verify: true}
			})
			w := dispatchWriter(t, r.conn)
			stream, err := streamIdentity(r.ctx, w.store.kv())
			if err != nil {
				t.Fatalf("read the bucket's stream: %v", err)
			}
			request := contracts.CIVerifyRequest{Head: State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}.head(), Revision: 1, Episode: 1, Stream: stream, ClaimID: "claim-loss"}
			requireLost(t, "a retirement whose stop the drop lost", r.lose(t, ciWrites+h.key(), func() error {
				_, _, err := w.RetireVerify(r.ctx, request)
				return err
			}))
			if outcome, _, err := w.RetireVerify(r.ctx, request); err != nil || outcome != RetirementEnded {
				t.Fatalf("the retirement made again once the connection was back answered %v (%v), want the episode the lost stop ended", outcome, err)
			}
		}},
		{"Writer.ClearVerifyStop's write", func(t *testing.T, r *ciLossRig) {
			putRecord(t, r.store, h, func(st *State) { st.VerifyStopped, st.VerifyStops = "caller loss", 1 })
			w := dispatchWriter(t, r.conn)
			read, err := w.ReadHead(h.owner, h.repo, h.number, h.sha)
			if err != nil || !read.Carriage.Stopped {
				t.Fatalf("read the stopped record: %+v (%v)", read.Carriage, err)
			}
			head := State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}.head()
			clearStop := func() error {
				_, err := w.ClearVerifyStop(r.ctx, head, read.Carriage.Stop, read.Carriage.Stream)
				return err
			}
			requireLost(t, "a clear whose write the drop lost", r.lose(t, ciWrites+h.key(), clearStop))
			if record, err := w.ReadHead(h.owner, h.repo, h.number, h.sha); err != nil || record.Carriage.Stopped {
				t.Fatalf("the record once the connection was back reads %+v (%v), want the stop the lost clear landed gone", record.Carriage, err)
			}
			if cleared, err := w.ClearVerifyStop(r.ctx, head, read.Carriage.Stop, read.Carriage.Stream); cleared || err != nil {
				t.Fatalf("the clear made again once the connection was back answered %v (%v), want refused over the landed clear", cleared, err)
			}
		}},
		{"Writer.ReadRequests' read of the newest revision", func(t *testing.T, r *ciLossRig) {
			w := dispatchWriter(t, r.conn)
			if _, err := w.store.requestRead(r.ctx, State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}.head()); err != nil {
				t.Fatalf("write the read request: %v", err)
			}
			listed := func(what string) {
				t.Helper()
				if requests, err := w.ReadRequests(r.ctx); err != nil || len(requests) != 1 {
					t.Fatalf("%s answered %+v (%v), want the one request the bucket holds", what, requests, err)
				}
			}
			listed("the listing that makes the watch")
			requireLost(t, "a listing whose read of the newest revision the drop lost", r.lose(t, ciLeaderRead, func() error {
				_, err := w.ReadRequests(r.ctx)
				return err
			}))
			listed("the listing made again once the connection was back")
		}},
		{"headKeys' watch stop under Writer.HasRecord", func(t *testing.T, r *ciLossRig) {
			recorded(t, r.store)
			w := dispatchWriter(t, r.conn)
			var exists bool
			if err := r.lose(t, "$JS.API.CONSUMER.DELETE.KV_"+bus.CIStateBucket+".", func() error {
				var err error
				exists, _, err = w.HasRecord(r.ctx, h.owner, h.repo, h.number, h.sha)
				return err
			}); err != nil || !exists {
				t.Fatalf("a record lookup whose watch's stop the drop lost answered %v (%v), want the head's key it read", exists, err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t, newCILossRig(t))
		})
	}
}

func TestACIWriteWhoseLookupFailedSaysSoAndALaterCallDoesIt(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example-repo", "45", "8888888888888888888888888888888888888888"}
	ciHead := State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}.head()
	failing := func(t *testing.T, subject string) (*Store, *Writer, *testnats.FailedLookups) {
		t.Helper()
		direct, closeDirect := connectNATS(t)
		t.Cleanup(closeDirect)
		store := openStore(t, direct)
		lookups := testnats.StartFailedLookups(t, testnats.URL(t), subject)
		conn := bustest.Connect(t, lookups.URL())
		t.Cleanup(conn.Close)
		return store, dispatchWriter(t, conn), lookups
	}
	t.Run("the listener's delete of its verify request, which Dispatch then deletes", func(t *testing.T) {
		t.Parallel()
		key := verifyKey(h.owner, h.repo, h.number, h.sha)
		_, w, lookups := failing(t, ciWrites+key)
		ctx := testwait.Context(t)
		revision, err := w.store.requestVerify(ctx, ciHead, 1, "")
		if err != nil {
			t.Fatalf("write the verify request: %v", err)
		}
		request := listedRequest(t, w, revision)
		logs := &logtest.Buffer{}
		w.store.logger = logging.NewWithWriter("test", logs)

		lookups.Fail()
		w.store.dropRequest(ctx, h.key(), revision)
		lookups.Mend(t)

		if lines := logs.Lines("checks verify request not deleted"); !strings.Contains(lines, `"level":"WARN"`) || !strings.Contains(lines, h.key()) || !strings.Contains(lines, testnats.LookupFailed) {
			t.Fatalf("a verify request delete whose lookup failed logged %q, want a WARN naming the head and %q", logs.String(), testnats.LookupFailed)
		}
		if entry, err := w.store.kv().Get(key); err != nil || entry.Revision() != revision {
			t.Fatalf("after the delete whose lookup failed the bucket holds %v (%v), want the request at revision %d", entry, err, revision)
		}
		if err := w.DoneVerifying(ctx, request); err != nil {
			t.Fatalf("Dispatch's delete of the request the listener left: %v", err)
		}
		if _, err := w.store.kv().Get(key); !errors.Is(err, natsgo.ErrKeyNotFound) {
			t.Fatalf("a read of the verify request after Dispatch's delete answered %v, want nats.ErrKeyNotFound", err)
		}
	})
	t.Run("Dispatch's clear of a verify stop", func(t *testing.T) {
		t.Parallel()
		store, w, lookups := failing(t, ciWrites+h.key())
		ctx := testwait.Context(t)
		putRecord(t, store, h, func(st *State) { st.VerifyStopped, st.VerifyStops = "a failed lookup", 1 })
		read, err := w.ReadHead(h.owner, h.repo, h.number, h.sha)
		if err != nil || !read.Carriage.Stopped {
			t.Fatalf("read the stopped record: %+v (%v)", read.Carriage, err)
		}

		lookups.Fail()
		cleared, err := w.ClearVerifyStop(ctx, ciHead, read.Carriage.Stop, read.Carriage.Stream)
		lookups.Mend(t)

		if cleared || err == nil || !strings.Contains(err.Error(), testnats.LookupFailed) {
			t.Fatalf("a clear whose lookup failed answered %v (%v), want an error naming %q", cleared, err, testnats.LookupFailed)
		}
		if record, err := w.ReadHead(h.owner, h.repo, h.number, h.sha); err != nil || !record.Carriage.Stopped {
			t.Fatalf("the record after the clear whose lookup failed reads %+v (%v), want its stop kept", record.Carriage, err)
		}
		if cleared, err := w.ClearVerifyStop(ctx, ciHead, read.Carriage.Stop, read.Carriage.Stream); err != nil || !cleared {
			t.Fatalf("the clear made again answered %v (%v), want the stop cleared", cleared, err)
		}
	})
}
