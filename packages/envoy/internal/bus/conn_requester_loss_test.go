package bus

import (
	"context"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
	conn, err := nats.Connect(proxy.URL(), nats.MaxReconnects(-1), nats.Timeout(untilGiveUp(t)))
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	t.Cleanup(conn.Close)
	if clientOwning(conn) != nil {
		t.Fatal("a connection no client made has an owning client")
	}
	store := consumernames.NewKVStore(ConnRequester{Conn: conn})
	var callerEnd error
	proxy.FreezeServerReplies()
	answers := testnats.AnswerOn(t, conn, func(ctx context.Context) error {
		_, _, err := store.Read(ctx, "ses-lost")
		callerEnd = ctx.Err()
		return err
	}, nil)
	awaitJetStreamPlaceSend(t, answers, arrived, "the read's stream message get to reach the server while its reply is frozen")
	requireJetStreamPlaceLoss(t, proxy, "the read", answers)
	if callerEnd != nil {
		t.Fatalf("the caller ended before it read the connection loss: %v", callerEnd)
	}
}
