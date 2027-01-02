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
	client, err := bus.Connect([]string{hold.URL()}, bus.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)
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
			count := func() error {
				_, _, err := s.casState(h.key(), func(st *State) (bool, error) {
					st.EmittedCount++
					return true, nil
				})
				return err
			}
			requireLost(t, "a compare-and-swap whose read the drop lost", r.lose(t, ciGet(h.key()), count))
			requireLost(t, "a compare-and-swap whose update the drop lost", r.lose(t, ciWrites+h.key(), count))
			if err := count(); err != nil {
				t.Fatalf("the compare-and-swap made again once the connection was back: %v", err)
			}
			if emitted := getState(t, s, h.owner, h.repo, h.number, h.sha).EmittedCount; emitted != 2 {
				t.Fatalf("the record counts %d emissions, want 2: the lost update's, which landed, and the one made again over it", emitted)
			}
		}},
		{"Store.learnMaxAge", func(t *testing.T, r *ciLossRig) {
			w := unwatchedStore(t, r.conn, nil)
			requireLost(t, "a read of the bucket's age whose reply the drop lost", r.lose(t, ciStreamRead, w.learnMaxAge))
			if age := w.maxAge.Load(); age != 0 {
				t.Fatalf("after the lost read the store keeps the age %d ms, want none", age)
			}
			if err := w.learnMaxAge(); err != nil || w.maxAge.Load() != time.Hour.Milliseconds() {
				t.Fatalf("the read made again once the connection was back kept %d ms (%v), want the bucket's hour", w.maxAge.Load(), err)
			}
		}},
		{"Store.requestRead", func(t *testing.T, r *ciLossRig) {
			w := unwatchedStore(t, r.conn, nil)
			requireLost(t, "a read request whose create the drop lost", r.lose(t, ciWrites+readKeyPrefix+".", func() error {
				_, _, err := w.requestRead(r.ctx, State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}.head(), 0)
				return err
			}))
			landed, pending, err := w.requestRead(r.ctx, State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}.head(), 0)
			if !pending || err != nil {
				t.Fatalf("the read request made again once the connection was back found one pending: %v (%v), want the create that landed", pending, err)
			}
			again := func() error {
				_, _, err := w.requestRead(r.ctx, State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}.head(), landed)
				return err
			}
			requireLost(t, "a pending read request whose update the drop lost", r.lose(t, ciWrites+readKeyPrefix+".", again))
			if err := again(); err != nil {
				t.Fatalf("the pending read request written again once the connection was back: %v", err)
			}
			if _, err := w.kv().Get(readKey(h.owner, h.repo, h.number, h.sha)); err != nil {
				t.Fatalf("a read of the read request that landed answered %v, want it", err)
			}
		}},
		{"Store.dropReadRequest", func(t *testing.T, r *ciLossRig) {
			w := unwatchedStore(t, r.conn, nil)
			revision, _, err := w.requestRead(r.ctx, State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}.head(), 0)
			if err != nil {
				t.Fatalf("write the read request: %v", err)
			}
			logs := &logtest.Buffer{}
			w.logger = logging.NewWithWriter("test", logs)
			if err := r.lose(t, ciWrites+readKeyPrefix+".", func() error {
				w.dropReadRequest(r.ctx, h.key(), revision)
				return nil
			}); err != nil {
				t.Fatalf("dropReadRequest answered %v", err)
			}
			if lines := logs.Lines("checks read request not deleted"); !strings.Contains(lines, `"level":"WARN"`) || !strings.Contains(lines, bus.ErrRequestLostWithConnection.Error()) {
				t.Fatalf("a read request delete the drop lost logged %q, want a WARN naming %q", logs.String(), bus.ErrRequestLostWithConnection)
			}
		}}, {"ReadWatch.list's read of the newest revision", func(t *testing.T, r *ciLossRig) {
			w := unwatchedStore(t, r.conn, nil)
			if _, _, err := w.requestRead(r.ctx, State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}.head(), 0); err != nil {
				t.Fatalf("write the read request: %v", err)
			}
			requests := newReadLister(t, r.conn, nil)
			listed := func(what string) {
				t.Helper()
				if read, err := requests.list(r.ctx); err != nil || len(read) != 1 {
					t.Fatalf("%s answered %+v (%v), want the one request the bucket holds", what, read, err)
				}
			}
			listed("the listing that makes the watch")
			requireLost(t, "a listing whose read of the newest revision the drop lost", r.lose(t, ciLeaderRead, func() error {
				_, err := requests.list(r.ctx)
				return err
			}))
			listed("the listing made again once the connection was back")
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
	key := readKey(h.owner, h.repo, h.number, h.sha)
	direct, closeDirect := connectNATS(t)
	t.Cleanup(closeDirect)
	openStore(t, direct)
	lookups := testnats.StartFailedLookups(t, testnats.URL(t), ciWrites+key)
	conn := bustest.Connect(t, lookups.URL())
	t.Cleanup(conn.Close)
	w, ctx := unwatchedStore(t, conn, nil), testwait.Context(t)
	revision, _, err := w.requestRead(ctx, State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}.head(), 0)
	if err != nil {
		t.Fatalf("write the read request: %v", err)
	}
	logs := &logtest.Buffer{}
	w.logger = logging.NewWithWriter("test", logs)

	lookups.Fail()
	w.dropReadRequest(ctx, h.key(), revision)
	lookups.Mend(t)

	if lines := logs.Lines("checks read request not deleted"); !strings.Contains(lines, `"level":"WARN"`) || !strings.Contains(lines, h.key()) || !strings.Contains(lines, testnats.LookupFailed) {
		t.Fatalf("a read request delete whose lookup failed logged %q, want a WARN naming the head and %q", logs.String(), testnats.LookupFailed)
	}
	if entry, err := w.kv().Get(key); err != nil || entry.Revision() != revision {
		t.Fatalf("after the delete whose lookup failed the bucket holds %v (%v), want the request at revision %d", entry, err, revision)
	}
	w.dropReadRequest(ctx, h.key(), revision)
	if _, err := w.kv().Get(key); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("a read of the read request after the delete made again answered %v, want nats.ErrKeyNotFound", err)
	}
}
