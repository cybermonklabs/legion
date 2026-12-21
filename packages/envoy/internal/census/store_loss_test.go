package census

import (
	"context"
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Every bucket call of the census's store whose reply the drop of its connection lost answers the
// loss (bus.ErrRequestLostWithConnection) while the connection is still down, and the step that
// makes it again once the connection is back recovers (Producer.step): a read of the clock
// (readClock) and of the bucket's state (load) read again; a clock write's update (writeClock's
// UpdateWithin) and its read of the stored time (writeClock's GetRevisionFromLeader) are read back,
// and the clock the next read finds is the one the lost write landed, which the step takes as its
// attempted write landing; and a state write (put), kept unconfirmed, is sent again under the same
// clock and lands. The store's handle is on a client that connects through a hold
// (testnats.ReplyHold); each row withholds one reply, then cuts the connection and refuses every
// reconnect until the call has answered, so a call that waited for the reconnect never answers and
// the row gives up.
func TestEveryCensusStoreCallLostWithItsConnectionAnswersTheLossAndTheNextStepRecovers(t *testing.T) {
	t.Parallel()
	const (
		leaderRead = "$JS.API.STREAM.MSG.GET.KV_" + bus.KnownSessionBucket
		streamRead = "$JS.API.STREAM.INFO.KV_" + bus.KnownSessionBucket
		clockWrite = "$KV." + bus.KnownSessionBucket + "." + clockKey
	)
	stateWrite := "$KV." + bus.KnownSessionBucket + "." + sessionKey("lost")
	for _, row := range []struct {
		name string
		run  func(t *testing.T, r *censusLossRig)
	}{
		{"readClock", func(t *testing.T, r *censusLossRig) {
			requireLost(t, "the clock's read", r.lose(t, leaderRead, func() error {
				_, err := r.store.readClock(r.ctx)
				return err
			}))
			if _, err := r.store.readClock(r.ctx); err != nil {
				t.Fatalf("the clock's read made again once the connection was back: %v", err)
			}
		}},
		{"writeClock's update", func(t *testing.T, r *censusLossRig) {
			next := clockRecord{Version: 1, Owner: token("a")}
			requireLost(t, "the clock write's update", r.lose(t, clockWrite, func() error {
				_, err := r.store.writeClock(r.ctx, 0, next)
				return err
			}))
			r.requireClock(t, next)
		}},
		{"writeClock's read of the stored time", func(t *testing.T, r *censusLossRig) {
			next := clockRecord{Version: 1, Owner: token("a")}
			requireLost(t, "the clock write's read of its stored time", r.lose(t, leaderRead, func() error {
				_, err := r.store.writeClock(r.ctx, 0, next)
				return err
			}))
			r.requireClock(t, next)
		}},
		{"load", func(t *testing.T, r *censusLossRig) {
			requireLost(t, "the read of the bucket's state", r.lose(t, streamRead, func() error {
				_, err := r.store.load(r.ctx)
				return err
			}))
			if _, err := r.store.load(r.ctx); err != nil {
				t.Fatalf("the read of the bucket's state made again once the connection was back: %v", err)
			}
		}},
		{"put", func(t *testing.T, r *censusLossRig) {
			clock, err := r.store.writeClock(r.ctx, 0, clockRecord{Version: 1, Owner: token("a")})
			if err != nil {
				t.Fatalf("write the clock the state write is conditioned on: %v", err)
			}
			_, _, window := clock.totals()
			record := absenceRecord{Window: window, Activity: token("b"), Since: 7, Absent: true}
			requireLost(t, "the state write", r.lose(t, stateWrite, func() error {
				return r.store.put(r.ctx, clock.Revision, sessionKey("lost"), record)
			}))
			if err := r.store.put(r.ctx, clock.Revision, sessionKey("lost"), record); err != nil {
				t.Fatalf("the state write sent again under the same clock once the connection was back: %v", err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t, newCensusLossRig(t))
		})
	}
}

// censusLossRig is the census store of a row of
// TestEveryCensusStoreCallLostWithItsConnectionAnswersTheLossAndTheNextStepRecovers: the
// known-session bucket made on a connection of the test's own, and a store whose handle is on a
// client that connects through a hold, so the row can lose the reply of one call with its
// connection.
type censusLossRig struct {
	hold  *testnats.ReplyHold
	conn  *natsgo.Conn
	ctx   context.Context
	store *knownBucketStore
}

func newCensusLossRig(t *testing.T) *censusLossRig {
	t.Helper()
	knownBucket(t, natsgo.KeyValueConfig{History: 1, TTL: 30 * 24 * time.Hour})
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	t.Cleanup(hold.Restore)
	client, err := bus.Connect([]string{hold.URL()}, bus.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	kv, err := bus.OpenKeyValue(testwait.Context(t), client.Connection(), client.JS(), bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket through the hold: %v", err)
	}
	store := &knownBucketStore{
		bucket: func() (bus.KeyValue, bool) { return kv, true },
		rows:   func(func(string, session.CensusRow)) {},
	}
	return &censusLossRig{hold: hold, conn: client.Connection(), ctx: testwait.Context(t), store: store}
}

// lose holds the replies to the requests whose subject starts with prefix, runs call, waits until
// the hold has withheld its reply, cuts the connection, and returns call's answer, which must come
// while the hold still refuses every reconnect. It then restores the hold and waits for the client
// to reconnect, for the call the row makes again.
func (r *censusLossRig) lose(t *testing.T, prefix string, call func() error) error {
	t.Helper()
	held := r.hold.Hold(prefix)
	answered := make(chan error, 1)
	go func() { answered <- call() }()
	testwait.Until(t, "the hold to withhold the reply of a request on "+prefix, func() (struct{}, bool) {
		select {
		case <-held.Withheld():
			return struct{}{}, true
		case err := <-answered:
			t.Fatalf("the call answered %v before the hold withheld a reply on %s", err, prefix)
		default:
		}
		return struct{}{}, false
	})
	r.hold.Cut()
	err := testwait.Receive(t, "the answer of the call whose reply on "+prefix+" the drop lost", answered)
	r.hold.Restore()
	testwait.Until(t, "the client to reconnect once the hold was restored", func() (string, bool) {
		return r.conn.Status().String(), r.conn.IsConnected()
	})
	return err
}

// requireClock requires the clock the store reads once the connection is back to be want, the
// record a lost write landed: the step that attempted it takes that read as the write landing.
func (r *censusLossRig) requireClock(t *testing.T, want clockRecord) {
	t.Helper()
	current, err := r.store.readClock(r.ctx)
	if err != nil || current.Record != want {
		t.Fatalf("the clock read back once the connection was back: %+v, %v; want the record the lost write landed, %+v", current.Record, err, want)
	}
}

// requireLost requires the call what names to have answered err, the loss of its request with its
// connection.
func requireLost(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, bus.ErrRequestLostWithConnection) {
		t.Fatalf("%s answered %v, want bus.ErrRequestLostWithConnection", what, err)
	}
}
