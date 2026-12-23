package bus

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A create-only open (CreateMissingCopiedBucket) on a JetStream context that reads no create's
// attribution, JetStreamOn's, sends its STREAM.CREATE as nats.go's AddStream (createStream). The
// server makes the stream and answers, and the hold withholds that answer and then cuts the
// connection, refusing every reconnect until the row restores it. Once the connection is back the
// open sends the create again, so the server receives it twice, and answers a handle on the
// bucket. When the open's context ends while the connection is still down, the open answers the
// loss marked ErrStreamCreateSent, and the stream that mark says may be there is there.
func TestACreateOnlyStreamCreateLostWithItsConnectionIsSentAgain(t *testing.T) {
	t.Parallel()
	stream := "KV_" + SessionBucket
	create := createSubject(SessionBucket)
	type rig struct {
		client *Client
		hold   *testnats.ReplyHold
		logs   *capturedLogs
		open   func(ctx context.Context) (KeyValue, error)
	}
	start := func(t *testing.T) rig {
		t.Helper()
		logs := captureLogs()
		hold := testnats.StartReplyHold(t, testnats.URL(t))
		t.Cleanup(hold.Restore)
		client, err := ConnectOwningStream([]string{hold.URL()}, WithReplicas(1), WithLogger(logs.logger))
		if err != nil {
			t.Fatalf("connect through the hold: %v", err)
		}
		t.Cleanup(client.Close)
		js, err := JetStreamOn(client.Conn, nats.MaxWait(untilGiveUp(t)))
		if err != nil {
			t.Fatalf("open the JetStream context: %v", err)
		}
		if named, ok := js.(namedRequests); !ok || named.bucketCreateWait != 0 {
			t.Fatalf("JetStreamOn's context is %T, want one whose create goes out as nats.go's AddStream", js)
		}
		return rig{client: client, hold: hold, logs: logs, open: func(ctx context.Context) (KeyValue, error) {
			return CreateMissingCopiedBucket(ctx, client.Conn, js, SessionBucket, 1)
		}}
	}
	t.Run("the connection comes back", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		creates := receivedAt(t, create)
		var kv KeyValue
		err := answeredOnceBack(t, r.hold, "a create-only open's create", heldNow(r.hold, create), runHeld(func() error {
			var err error
			kv, err = r.open(testwait.Context(t))
			return err
		}))
		if err != nil {
			t.Fatalf("the create-only open whose create the drop lost = %v, want the bucket open once the connection was back", err)
		}
		received := testwait.Until(t, "the server to receive the create twice", func() (int32, bool) {
			n := creates.Load()
			return n, n >= 2
		})
		if received != 2 {
			t.Fatalf("the server received %d creates, want 2: the one whose answer the drop lost and the one sent again once the connection was back", received)
		}
		if _, err := kv.Put("session-1", []byte("held")); err != nil {
			t.Fatalf("a write through the handle the open answered: %v", err)
		}
	})
	t.Run("the connection stays down", func(t *testing.T) {
		t.Parallel()
		r := start(t)
		ctx, cancel := context.WithCancel(testwait.Context(t))
		defer cancel()
		answers := runHeld(func() error {
			_, err := r.open(ctx)
			return err
		})
		awaitWithheld(t, "a create-only open's create", heldNow(r.hold, create), noFlush, answers)
		r.hold.Cut()
		// The open waits RequestTimeout for the reconnect before it sends again; the cancel stands in
		// for the end of its caller's run, such as an interrupted `envoy-infra buckets create`.
		testwait.Until(t, "the open to log its create unanswered, to be sent again", func() (int, bool) {
			select {
			case err := <-answers:
				t.Fatalf("the create-only open answered %v before it logged its lost create as one it sends again", err)
			default:
			}
			lines := 0
			for _, record := range r.logs.recordsWithMsg(t, "envoy nats stream request unanswered; sending it again") {
				if record["request"] == stream+" create" {
					lines++
				}
			}
			return lines, lines > 0
		})
		cancel()
		err := testwait.Receive(t, "the create-only open's answer once its context ended", answers)
		connected := natsReadsConnected(r.client)
		r.hold.Restore()
		if !errors.Is(err, ErrStreamCreateSent) || !errors.Is(err, ErrRequestLostWithConnection) {
			t.Fatalf("the create-only open whose create the drop lost, ended while the connection was down = %v, want ErrRequestLostWithConnection marked ErrStreamCreateSent", err)
		}
		if connected {
			t.Fatalf("the create-only open answered %v only once the client was connected again", err)
		}
		conn := testnats.Connect(t, testnats.URL(t))
		t.Cleanup(conn.Close)
		direct, err := conn.JetStream(testnats.MaxWait(t))
		if err != nil {
			t.Fatalf("open JetStream on a connection directly to the server: %v", err)
		}
		if _, err := direct.StreamInfo(stream); err != nil {
			t.Fatalf("read %s on the server: %v, want the stream the lost create made", stream, err)
		}
	})
}

// receivedAt counts the requests on subject that reach the test's server from the moment it
// returns, as a second connection directly to the server receives them.
func receivedAt(t *testing.T, subject string) *atomic.Int32 {
	t.Helper()
	observer := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(observer.Close)
	var received atomic.Int32
	if _, err := observer.Subscribe(subject, func(*nats.Msg) { received.Add(1) }); err != nil {
		t.Fatalf("subscribe to %s: %v", subject, err)
	}
	if err := observer.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription to %s: %v", subject, err)
	}
	return &received
}
