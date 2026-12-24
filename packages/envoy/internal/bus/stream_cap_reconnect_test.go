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

// If this test fails because it is brittle, delete it.
func TestAnEnsureHookAcrossAReconnectDecidesNothingOnTheEmptyVersion(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	conn, err := nats.Connect(uri, nats.Name(t.Name()), nats.MaxReconnects(-1), nats.ReconnectWait(50*time.Millisecond), nats.Timeout(testwait.UntilGiveUp(t)))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(conn.Close)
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

	versions := make(chan string, 1)
	client := &Client{streamConfig: &cfg, stopCh: make(chan struct{}), connectedVersion: func(ctx context.Context, conn *nats.Conn) (string, error) {
		version, err := natsversion.ConnectedVersion(ctx, conn)
		select {
		case versions <- version:
		default:
		}
		return version, err
	}}
	ensured := make(chan error, 1)
	go func() { ensured <- client.ensureStreamOn(context.Background(), conn) }()
	if version := testwait.UntilBeforeAnswer(t, "the ensure hook to read the server version while the server is down", "the ensure hook", ensured, func() (string, bool) {
		select {
		case version := <-versions:
			return version, true
		default:
			return "", false
		}
	}); version != "" {
		t.Fatalf("the ensure hook read the server version %q while the server was down, want \"\"", version)
	}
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

// If this test fails because it is brittle, delete it.
func TestAFlapRunsTheSecondDisconnectHookAtOnce(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	var armed atomic.Bool
	secondOutage, release := make(chan struct{}), make(chan struct{})
	giveUp := testwait.Context(t)
	read := func(ctx context.Context, conn *nats.Conn) (string, error) {
		if armed.CompareAndSwap(true, false) {
			server.Stop(t)
			for conn.IsConnected() {
				time.Sleep(5 * time.Millisecond)
			}
			close(secondOutage)
			select {
			case <-release:
			case <-giveUp.Done():
			}
		}
		return natsversion.ConnectedVersion(ctx, conn)
	}
	client, err := ConnectOwningStream([]string{uri}, answered(t, WithName(t.Name()), withConnectedVersion(read))...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	let := sync.OnceFunc(func() { close(release) })
	t.Cleanup(let)
	disconnects := make(chan struct{}, 8)
	client.AddDisconnectHook(func() { disconnects <- struct{}{} })

	server.Stop(t)
	testwait.Receive(t, "the first disconnect hook to run once the server stopped", disconnects)
	armed.Store(true)
	server.Start(t)
	testwait.Receive(t, "the reconnect's ensure to read the server version", secondOutage)
	testwait.Receive(t, "the second disconnect hook to run while the reconnect's ensure is held in its version read", disconnects)
	let()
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
