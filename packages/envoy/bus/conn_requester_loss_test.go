package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
)

// ConnRequester is bustest.ConnRequester for the tests of this package, which bustest imports.
type ConnRequester struct{ Conn *nats.Conn }

func (r ConnRequester) Request(ctx context.Context, msg *nats.Msg) (*nats.Msg, error) {
	return RequestConfirmedMsgOnConn(ctx, r.Conn, msg)
}

func TestASelectionStoreRequestOnAConnectionNoClientOwnsEndsAtTheDrop(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	admin := testnats.Connect(t, uri)
	t.Cleanup(admin.Close)
	if _, err := consumernames.CreateSessionBucket(testwait.Context(t), admin, ConnRequester{Conn: admin}, 1,
		consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
		t.Fatalf("create the selection bucket: %v", err)
	}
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
	conn, err := nats.Connect(proxy.URL(), nats.MaxReconnects(-1))
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	t.Cleanup(conn.Close)
	if clientOwning(conn) != nil {
		t.Fatal("a connection no client made has an owning client")
	}
	store := consumernames.NewKVStore(ConnRequester{Conn: conn})
	report := watchDropReport(t, conn)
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
	if ctx.Err() != nil {
		t.Fatalf("the caller ended before it read the connection loss: %v", ctx.Err())
	}
	if conn.IsConnected() {
		t.Error("the loss answered only after the connection was back, want it still down")
	}
}
