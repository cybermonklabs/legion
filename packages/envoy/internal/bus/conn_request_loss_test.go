package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A consumer list (ListConsumers) whose page request reaches the server while the proxy freezes
// the server's replies, and whose connection the proxy then cuts, fails at the drop with
// ErrRequestLostWithConnection (requireConnRequestLoss). One row lists on a client's own
// connection (requestConfirmed), the other on a connection no client owns (RequestConfirmedOnConn).
//
// At the base, the page's nats.go request (RequestWithContext) waits through the drop, since
// nats.go fails no request that waits for its reply when its connection drops, and each row waits
// out its own bound, jetStreamPlaceWait, and fails at the loss's assertion.
//
//nolint:paralleltest // each row bounds the bus's answer to 100 ms after nats.go reports the drop.
func TestAConsumerListWhosePageTheDropLostEndsAtTheDrop(t *testing.T) {
	for _, row := range connRequestRows {
		t.Run(row.name, func(t *testing.T) {
			uri, conn, proxy := row.conn(t)
			requireConnRequestLoss(t, uri, jsAPI("CONSUMER.LIST", Stream), conn, proxy, func(ctx context.Context) error {
				_, err := ListConsumers(ctx, conn, Stream)
				return err
			})
		})
	}
}

// A read of a stream's configuration as the server answers it (ServedStreamConfig, which
// `envoy-infra buckets create` judges a bucket by) whose STREAM.INFO reaches the server while the
// proxy freezes the server's replies, and whose connection the proxy then cuts, fails at the drop
// with ErrRequestLostWithConnection (requireConnRequestLoss). One row reads on a client's own
// connection (requestConfirmed), the other on a connection no client owns
// (RequestConfirmedOnConn).
//
// At the base, the read's nats.go request (RequestWithContext) waits through the drop, and each
// row waits out its own bound, jetStreamPlaceWait, and fails at the loss's assertion.
//
//nolint:paralleltest // each row bounds the bus's answer to 100 ms after nats.go reports the drop.
func TestAServedStreamConfigWhoseReplyTheDropLostEndsAtTheDrop(t *testing.T) {
	stream := "KV_" + kvPlaceBucket
	for _, row := range connRequestRows {
		t.Run(row.name, func(t *testing.T) {
			uri, conn, proxy := row.conn(t)
			requireConnRequestLoss(t, uri, jsAPI("STREAM.INFO", stream), conn, proxy, func(ctx context.Context) error {
				_, err := ServedStreamConfig(ctx, conn, stream)
				return err
			})
		})
	}
}

// A copied bucket's STREAM.CREATE (requestStreamCreate, the create of a create-only open through a
// client's own JetStream context) whose request reaches the server while the proxy freezes the
// server's replies, and whose connection the proxy then cuts, fails at the drop with
// ErrRequestLostWithConnection (requireConnRequestLoss). One row sends on a client's own
// connection (requestConfirmed), the other on a connection no client owns
// (RequestConfirmedOnConn). The rows call requestStreamCreate itself: through a client's JetStream
// context its create also runs inside that context's own watch (namedRequests.createStream), which
// would end the owned row at the drop whatever requestStreamCreate's own request did.
//
// At the base, requestStreamCreate's nats.go request (RequestWithContext) waits through the drop,
// and each row waits out its wait, jetStreamPlaceWait, and fails at the loss's assertion.
//
//nolint:paralleltest // each row bounds the bus's answer to 100 ms after nats.go reports the drop.
func TestACopiedBucketsStreamCreateWhoseAnswerTheDropLostEndsAtTheDrop(t *testing.T) {
	config := &nats.StreamConfig{Name: "KV_" + kvPlaceBucket, Subjects: []string{subjectsPrefix(kvPlaceBucket) + ">"}, Storage: nats.MemoryStorage}
	for _, row := range connRequestRows {
		t.Run(row.name, func(t *testing.T) {
			uri, conn, proxy := row.conn(t)
			requireConnRequestLoss(t, uri, jsAPI("STREAM.CREATE", config.Name), conn, proxy, func(context.Context) error {
				_, err := requestStreamCreate(conn, jetStreamPlaceWait, config)
				return err
			})
		})
	}
}

// connRequestRows are the two connections a request site given a *nats.Conn sends on, each
// through a proxy of its own to a server of the row's own: a client's own connection, on which the
// site asks through the client's requestConfirmed, and a connection no client owns, which
// reconnects, on which it asks through RequestConfirmedOnConn. A row returns the server's URL, the
// connection and its proxy.
var connRequestRows = []struct {
	name string
	conn func(t *testing.T) (string, *nats.Conn, *testnats.Proxy)
}{
	{"owned", func(t *testing.T) (string, *nats.Conn, *testnats.Proxy) {
		_, uri := testnats.Start(t)
		proxy := testnats.StartProxy(t, uri)
		client, err := ConnectOwningStream([]string{proxy.URL()}, WithReplicas(1),
			WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(client.Close)
		t.Cleanup(proxy.Restore)
		if clientOwning(client.Connection()) != client {
			t.Fatal("the client's connection names no owning client")
		}
		return uri, client.Connection(), proxy
	}},
	{"unowned", func(t *testing.T) (string, *nats.Conn, *testnats.Proxy) {
		_, uri := testnats.Start(t)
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
		return uri, conn, proxy
	}},
}

// requireConnRequestLoss makes call, a request site's call on conn, waits until its request to
// subject reaches the server at uri while proxy freezes the server's replies, so its answer is
// withheld, and then cuts the connection. The call must answer ErrRequestLostWithConnection
// within 100 ms of nats.go's report of the drop, read from a status listener registered before the
// cut, while the connection is still down. The time from the cut is logged for diagnosis alone.
func requireConnRequestLoss(t *testing.T, uri, subject string, conn *nats.Conn, proxy *testnats.Proxy, call func(context.Context) error) {
	t.Helper()
	arrived := arrivalsAt(t, uri, subject)
	report := watchDropReport(t, conn)
	ctx, cancel := context.WithTimeout(context.Background(), jetStreamPlaceWait)
	defer cancel()
	proxy.FreezeServerReplies()
	answered := make(chan jetStreamPlaceAnswer, 1)
	go func() {
		err := call(ctx)
		answered <- jetStreamPlaceAnswer{err: err, at: time.Now()}
	}()
	awaitJetStreamPlaceSend(t, answered, arrived, "the request to "+subject+" to reach the server while its reply is frozen")
	cut := time.Now()
	proxy.Cut()
	got := testwait.Receive(t, "the answer to "+subject+" after the cut", answered)
	afterReport := report.since(t, got.at)
	t.Logf("answer %s after the cut and %s after nats.go reported the drop: %v", got.at.Sub(cut), afterReport, got.err)
	if !errors.Is(got.err, ErrRequestLostWithConnection) {
		t.Fatalf("the request to %s answered %v, want ErrRequestLostWithConnection", subject, got.err)
	}
	if afterReport > 100*time.Millisecond {
		t.Errorf("the loss answered %s after nats.go reported the drop, want within 100 ms", afterReport)
	}
	if conn.IsConnected() {
		t.Error("the loss answered only after the connection was back, want it still down")
	}
}
