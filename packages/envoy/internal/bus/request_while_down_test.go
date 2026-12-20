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

// A request made while its client's connection is down is not sent: on a client whose callers
// hold a lock across their requests (withLossAtOnce), RequestOnConnection answers
// ErrRequestLostWithConnection at once, without calling send, where nats.go would refuse the
// publish with the reconnect buffer off. Its retry rule holds: Reconnected waits for the
// connection, and the request made again once it is back is sent and answered.
//
// The negative control is the same request before the cut, which is sent and answered.
func TestARequestWhileTheConnectionIsDownIsNotSentAndIsSentOnceItIsBack(t *testing.T) {
	t.Parallel()
	proxy := testnats.StartProxy(t, testnats.URL(t))
	client, err := ConnectOwningStream([]string{proxy.URL()}, startDeadline(t), WithReplicas(1), withLossAtOnce())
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

	// The restore is armed to land once Reconnected has begun, so the call is likely to wait for the
	// connection; the delay decides no outcome, since Reconnected reports the connection back
	// whether the restore lands before or after its call, and the row bounds that wait by ctx alone.
	time.AfterFunc(200*time.Millisecond, proxy.Restore)
	if !Reconnected(ctx, err) {
		t.Fatal("Reconnected did not report the connection back once the proxy was restored")
	}
	// nats.go's own status, which Reconnected waits for: so the read-again below cannot stand in for
	// a Reconnected that reported the connection back too early.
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
