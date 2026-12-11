package bus

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsversion"
)

// A connection that is reconnecting reports no server version ((*nats.Conn).ConnectedServerVersion
// answers "" outside CONNECTED). A bus connection buffers nothing while it reconnects, so the race
// the version read closes is narrow: an ensure that read "" and then met a reconnect before its
// first request wrote the stream on the server it reached with an older server's answer, and a
// deployed stream with no consumer cap, which nats-server 2.15 caps at a default of 1000, was left
// as it is. This connection keeps nats.go's default reconnect buffer, which holds the ensure's
// requests until the reconnect, to make that window exact. The reconnect hook's ensure
// (ensureStreamOn) decides only on a version the connection reports, and it looks once rather than
// wait out an outage that would keep the next reconnect's run behind it (rewatch), so on a
// reconnecting connection it answers an error and writes nothing; the next run (onReconnect,
// recover) runs it again once the connection is back, and on the in-process v2.15.1 that run
// raises the stream to streamMaxConsumers. The control is the empty reading itself:
// serverDefaultsAnUnsetCap of what the reconnecting connection reports is false, the older
// server's answer, on a server that caps such a stream.
//
// The window is an order, not a span: the ensure reads the version through a read of the client's
// own (connectedVersion), which reads as the client does (natsversion.ConnectedVersion) and tells
// the test once it has read, and the server starts again only after that. The read also tells the
// test, as it is called, whether the ensure asked it to look once (a context that has already
// ended, lookOnce): an ensure that waited for a version would otherwise wait out
// natsversion.VersionWait with the server still down, and answer the same error.
func TestAnEnsureHookAcrossAReconnectDecidesNothingOnTheEmptyVersion(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	conn, err := nats.Connect(uri, nats.Name(t.Name()), nats.MaxReconnects(-1), nats.ReconnectWait(50*time.Millisecond), nats.Timeout(UntilGiveUp(t)))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(conn.Close)
	// No span of its own: an answer can come late on a loaded machine with nothing wrong.
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	cfg := *streamCfg
	cfg.Replicas = 1
	deployed := cfg
	deployed.MaxConsumers = -1
	deployed.Metadata = nil
	if _, err := js.AddStream(&deployed); err != nil {
		t.Fatalf("add a stream with no consumer cap: %v", err)
	}
	if version := conn.ConnectedServerVersion(); !serverDefaultsAnUnsetCap(version) {
		t.Fatalf("the test server reports %q, which leaves a stream with no cap unlimited: this test needs a server that caps it", version)
	}

	server.Stop(t)
	waitNotConnected(t, conn)
	if version := conn.ConnectedServerVersion(); version != "" || serverDefaultsAnUnsetCap(version) {
		t.Fatalf("a reconnecting connection reports %q (caps an unset stream: %t), want \"\" read as an older server: this test needs the reading a reconnect leaves", version, serverDefaultsAnUnsetCap(version))
	}

	looksOnce := make(chan bool, 1)
	read := make(chan struct{})
	var reads atomic.Int32
	// The client is a struct of the row's own, not a constructor's, so its JetStream requests take
	// the wait answered gives a constructor's options (parseConnectOptions): the ensure once the
	// connection is back needs each of its requests answered, and the bus's own RequestTimeout,
	// which a client that sets no wait takes (jetStreamWait), is a margin a loaded runner can pass.
	client := &Client{streamConfig: &cfg, stopCh: make(chan struct{}), requestWait: parseConnectOptions(answered(t)).requestWait, connectedVersion: func(ctx context.Context, conn *nats.Conn) (string, error) {
		if reads.Add(1) == 1 {
			looksOnce <- ctx.Err() != nil
			defer close(read)
		}
		return natsversion.ConnectedVersion(ctx, conn)
	}}
	ensured := make(chan error, 1)
	go func() { ensured <- client.ensureStreamOn(context.Background(), conn) }()
	if !testwait.Receive(t, "the ensure hook to read the reconnecting connection's version", looksOnce) {
		t.Fatal("the ensure hook read the reconnecting connection's version under a context that had not ended: it waits for a version the connection has not reported, where it must look once")
	}
	testwait.Receive(t, "the ensure hook's read of the reconnecting connection's version to return", read)
	server.Start(t)
	if err := testwait.Receive(t, "the ensure hook across a reconnect to return", ensured); err == nil || !strings.Contains(err.Error(), "not connected") {
		t.Fatalf("the ensure hook on a reconnecting connection answered %v, want an error that the connection is not connected: it decided on, or waited for, a version the connection had not reported", err)
	}
	waitConnected(t, conn)
	info, err := js.StreamInfo(Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	if info.Config.MaxConsumers != -1 {
		t.Fatalf("the refused ensure hook wrote the stream's consumer cap to %d, want it untouched at -1", info.Config.MaxConsumers)
	}

	if err := client.ensureStreamOn(context.Background(), conn); err != nil {
		t.Fatalf("the ensure hook once the connection is back: %v", err)
	}
	if info, err = js.StreamInfo(Stream); err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	if info.Config.MaxConsumers != streamMaxConsumers {
		t.Fatalf("the ensure hook on the reconnected v2.15.1 left the stream's consumer cap at %d, want %d", info.Config.MaxConsumers, streamMaxConsumers)
	}
}

// Every disconnect callback runs on nats.go's one callback goroutine, the KV caches' and the
// client's own among them (AddDisconnectHook), and so does the reconnect callback that starts a run
// of the reconnect hooks. A connection that drops again between its reconnect and the stream
// ensure's read of the server version is a flap: an ensure that waited for a version on that
// goroutine held the second disconnect's callback through the whole second outage. The run of the
// hooks is off that goroutine (onReconnect), so the second disconnect hook runs at once.
//
// The proof is by order, through the client's version read (withConnectedVersion): its first call
// after the reconnect stops the server, waits until the connection is down, tells the test, and
// then holds until the test releases it. Each disconnect hook records whether that read was under
// way as the hook ran, and the test releases the read only once it has received the second
// disconnect hook's record. A run of the hooks on nats.go's callback goroutine holds that goroutine
// inside the read, so the second disconnect's callback runs only once the read has returned: the
// test either gives up waiting for the second disconnect hook or, once the read's own wait for its
// release has given up and returned, reads that the hook ran after the read, and fails naming the
// defect: the ensure hook held nats.go's callback goroutine. A cleanup releases the read too, so a
// row that failed ends. The keeper's period runs on a clock nobody moves (keptOnFake), so no keeper
// pass reads the version in the ensure's place, and the client redials every few milliseconds
// (WithReconnectWait), which no verdict reads.
func TestAFlapRunsTheSecondDisconnectHookAtOnce(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	helper := t.Name() + "'s version read"
	var armed, reading atomic.Bool
	secondOutage := make(chan struct{}, 1)
	held := make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	read := func(ctx context.Context, conn *nats.Conn) (string, error) {
		if armed.CompareAndSwap(true, false) {
			reading.Store(true)
			defer reading.Store(false)
			server.Stop(t)
			if err := testwait.InHelper(helper, "the connection to report not connected once the server stopped", func() bool { return !conn.IsConnected() }); err != nil {
				return "", err
			}
			secondOutage <- struct{}{}
			if _, err := testwait.ReceiveInHelper(helper, "the test to release the read once the second disconnect hook ran", held); err != nil {
				return "", err
			}
		}
		return natsversion.ConnectedVersion(ctx, conn)
	}
	client, err := ConnectOwningStream([]string{uri}, answered(t, WithName(t.Name()), WithReconnectWait(5*time.Millisecond), keptOnFake(), withConnectedVersion(read))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	t.Cleanup(release)
	// Each disconnect hook says whether the reconnect's version read was under way as it ran.
	disconnects := make(chan bool, 8)
	client.AddDisconnectHook(func() { disconnects <- reading.Load() })

	server.Stop(t)
	testwait.Receive(t, "the first disconnect hook to run once the server stopped", disconnects)
	armed.Store(true)
	server.Start(t)
	testwait.Receive(t, "the reconnect's ensure to read the server version, with the connection down again under that read", secondOutage)
	if !testwait.Receive(t, "the second disconnect hook to run while the reconnect's version read is held: a run of the reconnect hooks on nats.go's callback goroutine holds that goroutine, and the second disconnect's callback queued behind it, inside the read", disconnects) {
		t.Fatal("the second disconnect hook ran only once the reconnect's version read had returned: the ensure hook held nats.go's callback goroutine, and the second disconnect's callback queued behind it, inside the read")
	}
	release()
	server.Start(t)
}

func waitNotConnected(t *testing.T, conn *nats.Conn) {
	t.Helper()
	testwait.Until(t, "the connection to report not connected after its server stopped", func() (bool, bool) {
		connected := conn.IsConnected()
		return connected, !connected
	})
}

func waitConnected(t *testing.T, conn *nats.Conn) {
	t.Helper()
	testwait.Until(t, "the connection to report connected after its server started", func() (nats.Status, bool) {
		status := conn.Status()
		return status, status == nats.CONNECTED
	})
}
