package bus

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A page of a bucket's key list (KeyValue.StoredKeys, through
// subjectsPageAt) whose STREAM.INFO reaches the server while the proxy freezes the server's
// replies, so its answer is withheld, and whose connection the proxy then cuts, answers
// ErrRequestLostWithConnection while nats.go has the connection down (testnats.RequireLostAnswer).
// One row asks through the handle's owning client (requestConfirmed), the other through a handle no
// client owns, on a connection of its own that reconnects (RequestConfirmedOnConn). A row whose page
// answered the loss logs, on one line, that answer's time after the cut and after nats.go's report
// of the drop, read from a status listener registered before the cut, for a reader of how soon the
// loss is answered; nothing in the row decides on those times.
//
// At the base, subjectsPageAt's nats.go request (RequestWithContext) waits through the drop, since
// nats.go fails no request that waits for its reply when its connection drops, and each row waits
// out its own deadline (ownWait) and fails at the loss's assertion.
func TestAStoredKeysPageWhoseReplyTheDropLostEndsAtTheDrop(t *testing.T) {
	t.Parallel()
	subject := jsAPI("STREAM.INFO", "KV_"+kvPlaceBucket)
	for _, row := range []struct {
		name string
		// handle is the row's bucket handle, the connection its page goes out on, the proxy that
		// connection goes through, and the URL of the server behind that proxy.
		handle func(t *testing.T) (KeyValue, *nats.Conn, *testnats.Proxy, string)
	}{
		{"owned", func(t *testing.T) (KeyValue, *nats.Conn, *testnats.Proxy, string) {
			client, proxy, kv := kvPlaceClient(t, nil)
			if kv.owner != client {
				t.Fatal("the bucket's handle names no owning client")
			}
			return kv, client.Connection(), proxy, testnats.URL(t)
		}},
		{"unowned", func(t *testing.T) (KeyValue, *nats.Conn, *testnats.Proxy, string) {
			uri := unauthenticatedServer(t)
			proxy := testnats.StartProxy(t, uri)
			t.Cleanup(proxy.Restore)
			conn, err := nats.Connect(proxy.URL(), nats.MaxReconnects(-1), nats.Timeout(untilGiveUp(t)))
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
			return kv, conn, proxy, uri
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			kv, conn, proxy, uri := row.handle(t)
			arrived := jetStreamPlaceArrivals(t, uri, subject)
			report := watchDropReport(t, conn)
			proxy.FreezeServerReplies()
			var answeredAt time.Time
			answers := answerOnOwnWait(t, conn, func(ctx context.Context) error {
				_, err := kv.StoredKeys(ctx, ">", 0)
				answeredAt = time.Now()
				return err
			})
			awaitJetStreamPlaceSend(t, answers, arrived, "the page's STREAM.INFO to reach the server while its reply is frozen")
			cut := time.Now()
			proxy.Cut()
			answer := testwait.Receive(t, "the page, whose connection was cut under it, to answer while the proxy refuses every reconnect", answers)
			testnats.RequireLostAnswer(t, "the page", answer, ErrRequestLostWithConnection)
			t.Logf("the page's answer at the drop: %s after the cut, %s after nats.go reported the drop: %v", answeredAt.Sub(cut), report.since(t, answeredAt), answer.Err)
		})
	}
}

// unauthenticatedServer is the URL of a NATS server of the test's own that asks no client for a
// credential, for a row whose connection goes through a proxy, relay or hold that may keep its
// handshake from finishing. The shared server (testnats.URL) authenticates every client, and
// nats-server closes a connection that must authenticate when its CONNECT has not come within the
// auth timeout, 2 s (AUTH_TIMEOUT, server/const.go:122 in v2.15.4), armed once it has sent the
// connection its INFO (server.go:4384-4386): that one expiry ends a nats.Connect, which makes one
// pass, whatever the client's own timeout. A server that asks for no credential arms no such timer,
// so such a connect ends only at its own timeout (untilGiveUp).
func unauthenticatedServer(t *testing.T) string {
	t.Helper()
	_, uri := testnats.Start(t)
	return uri
}
