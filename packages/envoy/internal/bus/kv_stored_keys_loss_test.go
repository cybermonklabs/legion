package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAStoredKeysPageWhoseReplyTheDropLostEndsAtTheDrop(t *testing.T) {
	t.Parallel()
	subject := jsAPI("STREAM.INFO", "KV_"+kvPlaceBucket)
	for _, row := range []struct {
		name   string
		handle func(t *testing.T) (KeyValue, *nats.Conn, *testnats.Proxy)
	}{
		{"owned", func(t *testing.T) (KeyValue, *nats.Conn, *testnats.Proxy) {
			client, proxy, kv := kvPlaceClient(t, nil)
			if kv.owner != client {
				t.Fatal("the bucket's handle names no owning client")
			}
			return kv, client.Connection(), proxy
		}},
		{"unowned", func(t *testing.T) (KeyValue, *nats.Conn, *testnats.Proxy) {
			proxy := testnats.StartProxy(t, testnats.URL(t))
			t.Cleanup(proxy.Restore)
			conn, err := nats.Connect(proxy.URL(), nats.MaxReconnects(-1))
			if err != nil {
				t.Fatalf("connect through the proxy: %v", err)
			}
			t.Cleanup(conn.Close)
			streams, err := jetstream.New(conn)
			if err != nil {
				t.Fatalf("open the jetstream context: %v", err)
			}
			kv := NewKeyValue(namedBucket{name: kvPlaceBucket}, nil, streams)
			if kv.owner != nil {
				t.Fatal("a connection no client made has an owning client")
			}
			return kv, conn, proxy
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			kv, conn, proxy := row.handle(t)
			arrived := jetStreamPlaceArrivals(t, subject)
			report := watchDropReport(t, conn)
			ctx, cancel := context.WithTimeout(context.Background(), jetStreamPlaceWait)
			defer cancel()
			proxy.FreezeServerReplies()
			answered := make(chan jetStreamPlaceAnswer, 1)
			go func() {
				_, err := kv.StoredKeys(ctx, ">", 0)
				answered <- jetStreamPlaceAnswer{err: err, at: time.Now()}
			}()
			awaitJetStreamPlaceSend(t, answered, arrived, "the page's STREAM.INFO to reach the server while its reply is frozen")
			cut := time.Now()
			proxy.Cut()
			got := testwait.Receive(t, "the page's answer after the cut", answered)
			afterReport := report.since(t, got.at)
			t.Logf("answer %s after the cut and %s after nats.go reported the drop: %v", got.at.Sub(cut), afterReport, got.err)
			if !errors.Is(got.err, ErrRequestLostWithConnection) {
				t.Fatalf("the page answered %v, want ErrRequestLostWithConnection", got.err)
			}
			if ctx.Err() != nil {
				t.Fatalf("the caller ended before it read the connection loss: %v", ctx.Err())
			}
			if conn.IsConnected() {
				t.Error("the loss answered only after the connection was back, want it still down")
			}
		})
	}
}
