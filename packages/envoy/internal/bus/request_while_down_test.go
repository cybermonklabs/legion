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

func TestARequestWhileTheConnectionIsDownIsNotSentAndIsSentOnceItIsBack(t *testing.T) {
	t.Parallel()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	client, err := ConnectOwningStream([]string{proxy.URL()}, WithReplicas(1), withLossAtOnce())
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	t.Cleanup(client.Close)
	sends := 0
	read := func(ctx context.Context) (*nats.StreamInfo, error) {
		sends++
		return client.js.StreamInfo(Stream, nats.Context(ctx))
	}
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	if _, err := RequestOnConnection(ctx, client, read); err != nil || sends != 1 {
		t.Fatalf("the request on a live connection answered %v after %d sends, want an answer after one", err, sends)
	}

	proxy.Cut()
	testwait.Until(t, "the client to read its connection down once the proxy was cut (the last read is whether it still read connected)", func() (bool, bool) {
		connected := client.Connected()
		return connected, !connected
	})
	_, err = RequestOnConnection(ctx, client, read)
	if !errors.Is(err, ErrRequestLostWithConnection) || sends != 1 {
		t.Fatalf("the request while the connection was down answered %v after %d sends in all, want ErrRequestLostWithConnection and no send", err, sends)
	}
	if Reconnected(ctx, errors.New("some other failure")) {
		t.Fatal("Reconnected reported a retry for an error that is no lost connection")
	}
	ended, end := context.WithCancel(ctx)
	end()
	if Reconnected(ended, err) {
		t.Fatal("Reconnected reported a retry for a caller whose context had ended")
	}

	time.AfterFunc(200*time.Millisecond, proxy.Restore)
	if !Reconnected(ctx, err) {
		t.Fatal("Reconnected did not report the connection back once the proxy was restored")
	}
	if !natsReadsConnected(client) {
		t.Fatal("Reconnected reported the connection back and the client is not connected")
	}
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := RequestOnConnection(ctx, client, read)
		return err
	}); err != nil || sends != 2 {
		t.Fatalf("the request made again once the connection was back answered %v after %d sends in all, want an answer after two", err, sends)
	}
}

func TestASearchThatWaitsForItsConnectionKeepsNoOtherWaiting(t *testing.T) {
	t.Parallel()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	conn, err := nats.Connect(proxy.URL(), nats.MaxReconnects(-1))
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	t.Cleanup(conn.Close)
	// No background task of this client waits for its connection, so reconnectWaits counts the first search alone.
	client := &Client{Conn: conn, keptSearch: make(chan struct{}, 1)}
	proxy.Cut()
	testwait.Until(t, "the connection to read reconnecting once the proxy was cut", func() (bool, bool) {
		down := conn.IsReconnecting()
		return down, down
	})
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	waiting := make(chan error, 1)
	go func() {
		_, err := client.NextStoredMessage(ctx, KeptTopicPrefix+">", 1)
		waiting <- err
	}()
	testwait.Until(t, "the first search to wait for the connection", func() (uint64, bool) {
		select {
		case err := <-waiting:
			t.Fatalf("the first search ended with %v while the connection was down, want it waiting for the connection", err)
		default:
		}
		count := client.reconnectWaits.Load()
		return count, count > 0
	})

	_, err = client.NextStoredMessage(WithLockHeld(ctx), KeptTopicPrefix+">", 1)

	if !errors.Is(err, ErrRequestLostWithConnection) {
		t.Errorf("a search that may not wait for the connection ended with %v beside one that waits for it, want ErrRequestLostWithConnection", err)
	}
	select {
	case err := <-waiting:
		t.Errorf("the first search ended with %v while the connection was down, want it still waiting", err)
	default:
	}
}
