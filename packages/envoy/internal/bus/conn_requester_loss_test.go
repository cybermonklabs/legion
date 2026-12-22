package bus

import (
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A read of the selection store (consumernames.KVStore) through ConnRequester, on a connection no
// bus client owns that reconnects, whose stream message get reaches the server while the proxy
// freezes the server's replies, so its answer is withheld, and whose connection the proxy then
// cuts, answers ErrRequestLostWithConnection within 100 ms of nats.go's report of the drop, read
// from a status listener registered before the cut, while the connection is still down. The time
// from the cut is logged for diagnosis alone.
//
// A requester that made its request with nats.go's own RequestMsgWithContext would wait through the
// drop, since nats.go fails no request that waits for its reply when its connection drops: the
// read would wait out its own bound, the shared wait's (testwait.Context), and the row would fail
// at the shared give-up.
//
//nolint:paralleltest // the row bounds the answer to 100 ms after nats.go reports the drop.
func TestASelectionStoreRequestOnAConnectionNoClientOwnsEndsAtTheDrop(t *testing.T) {
	_, uri := testnats.Start(t)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	if _, err := consumernames.CreateSessionBucket(testwait.Context(t), admin, ConnRequester{Conn: admin}, 1,
		consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
		t.Fatalf("create the selection bucket: %v", err)
	}
	// The admin, straight on the server, sees the read's stream message get arrive.
	arrived := make(chan struct{}, 1)
	if _, err := admin.Subscribe(jsAPI("STREAM.MSG.GET", "KV_"+consumernames.SessionBucket), func(*nats.Msg) {
		select {
		case arrived <- struct{}{}:
		default:
		}
	}); err != nil {
		t.Fatalf("watch the selection bucket's reads: %v", err)
	}
	if err := admin.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the watch of the selection bucket's reads: %v", err)
	}

	proxy := testnats.StartProxy(t, uri)
	t.Cleanup(proxy.Restore)
	conn, err := nats.Connect(proxy.URL(), nats.MaxReconnects(-1), nats.Timeout(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	t.Cleanup(conn.Close)
	if clientOwning(conn) != nil {
		t.Fatal("a connection no client made has an owning client")
	}
	store := consumernames.NewKVStore(ConnRequester{Conn: conn})
	report := watchDropReport(t, conn)
	// The read's bound is the shared wait's, not a span of the row's own: the row waits for the
	// read to reach the server before it cuts, which a loaded machine can delay, and a read whose
	// bound ended first would answer that end, not the loss.
	ctx := testwait.Context(t)
	proxy.FreezeServerReplies()
	answered := make(chan jetStreamPlaceAnswer, 1)
	go func() {
		_, _, err := store.Read(ctx, "ses-lost")
		answered <- jetStreamPlaceAnswer{err: err, at: time.Now()}
	}()
	awaitJetStreamPlaceSend(t, answered, arrived, "the read's stream message get to reach the server while its reply is frozen")
	cut := time.Now()
	proxy.Cut()
	got := testwait.Receive(t, "the read's answer after the cut", answered)
	afterReport := report.since(t, got.at)
	t.Logf("answer %s after the cut and %s after nats.go reported the drop: %v", got.at.Sub(cut), afterReport, got.err)
	if !errors.Is(got.err, ErrRequestLostWithConnection) {
		t.Fatalf("the read answered %v, want ErrRequestLostWithConnection", got.err)
	}
	if afterReport > 100*time.Millisecond {
		t.Errorf("the loss answered %s after nats.go reported the drop, want within 100 ms", afterReport)
	}
	if conn.IsConnected() {
		t.Error("the loss answered only after the connection was back, want it still down")
	}
}
