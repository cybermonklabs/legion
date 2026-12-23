package cistore

import (
	"context"
	"errors"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// ciLossRig is the CI bucket of a row of TestTheCASAndTheAgeReadLostWithTheirConnectionAnswerTheLoss,
// created by a store on a connection of the row's own, and a client that connects through a hold
// (testnats.ReplyHold), so the row can lose the reply of one call with its connection.
type ciLossRig struct {
	hold *testnats.ReplyHold
	conn *natsgo.Conn
}

func newCILossRig(t *testing.T) *ciLossRig {
	t.Helper()
	direct, closeDirect := connectNATS(t)
	t.Cleanup(closeDirect)
	openStore(t, direct)
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	t.Cleanup(hold.Restore)
	client, err := bus.Connect([]string{hold.URL()}, bus.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	return &ciLossRig{hold: hold, conn: client.Connection()}
}

// lose holds the replies to the requests whose subject starts with prefix, runs call, waits until
// the hold has withheld its reply, cuts the connection, and returns call's answer, which must come
// while the hold still refuses every reconnect: a call that answered only once its connection was
// back never answers, and the row gives up. It then restores the hold and waits for the client to
// reconnect, for the call the row makes again.
func (r *ciLossRig) lose(t *testing.T, prefix string, call func() error) error {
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

// requireLost requires the call what names to have answered err, the loss of its request with its
// connection.
func requireLost(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, bus.ErrRequestLostWithConnection) {
		t.Fatalf("%s answered %v, want bus.ErrRequestLostWithConnection", what, err)
	}
}

const (
	// ciWrites is the subject prefix of a write of a key of the CI bucket.
	ciWrites = "$KV." + bus.CIStateBucket + "."
	// ciStreamRead is the subject of a read of the CI bucket's stream (STREAM.INFO).
	ciStreamRead = "$JS.API.STREAM.INFO.KV_" + bus.CIStateBucket
)

// ciGet is the subject of a direct get of key of the CI bucket.
func ciGet(key string) string {
	return "$JS.API.DIRECT.GET.KV_" + bus.CIStateBucket + "." + ciWrites + key
}

// unwatchedStore is a store for a test's reads that reaches the bucket through kv alone and runs
// on c. It has no watcher, so the only requests it sends on kv's connection are the calls the test
// makes, and none of its own is held or lost beside them.
func unwatchedStore(kv bus.KeyValue, c clock.Clock) *Store {
	return &Store{logger: logging.New("test"), clock: c, kv: func() bus.KeyValue { return kv }}
}

// A bucket call of the CI store's compare-and-swap of a record (Store.casState) and its read of the
// bucket's age (Store.learnMaxAge), whose reply the drop of its connection lost, answers its caller
// while the connection is still down, and the call made again once the connection is back carries
// on from what the lost one left: the record's read and its compare-and-swap answer the loss, and
// the next one reads the update the lost one landed; and the read of the bucket's age answers it
// and keeps no age.
// Each row's hold withholds one reply, then cuts the connection and refuses every reconnect until
// the call has answered, so a call that waited for the reconnect never answers and the row gives
// up.
func TestTheCASAndTheAgeReadLostWithTheirConnectionAnswerTheLoss(t *testing.T) {
	t.Parallel()
	h := head{"example-org", "example-repo", "44", "9999999999999999999999999999999999999999"}
	recorded := func(t *testing.T, s *Store) {
		t.Helper()
		if err := s.Record(context.Background(), h.check("check-0", 901, "completed", "success", "2026-09-24T01:00:00Z")); err != nil {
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
			if counted := getState(t, s, h.owner, h.repo, h.number, h.sha).EmittedCount; counted != 2 {
				t.Fatalf("the record counts %d, want 2: the lost update's count, which landed, and the one made again over it", counted)
			}
		}},
		{"Store.learnMaxAge", func(t *testing.T, r *ciLossRig) {
			js, err := r.conn.JetStream(testnats.MaxWait(t))
			if err != nil {
				t.Fatalf("jetstream: %v", err)
			}
			kv, err := bus.OpenKeyValue(testwait.Context(t), r.conn, js, bus.CIStateBucket)
			if err != nil {
				t.Fatalf("bind the bucket: %v", err)
			}
			s := unwatchedStore(kv, clock.Real())
			requireLost(t, "a read of the bucket's age whose reply the drop lost", r.lose(t, ciStreamRead, s.learnMaxAge))
			if age := s.maxAge.Load(); age != 0 {
				t.Fatalf("after the lost read the store keeps the age %d ms, want none", age)
			}
			if err := s.learnMaxAge(); err != nil || s.maxAge.Load() != time.Hour.Milliseconds() {
				t.Fatalf("the read made again once the connection was back kept %d ms (%v), want the bucket's hour", s.maxAge.Load(), err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t, newCILossRig(t))
		})
	}
}
