package bus

import (
	"context"
	"errors"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testwait"
)

func (c *Client) bindRequest(ctx context.Context) (context.Context, func(error) error) {
	watch := c.watchConnection()
	bound, stop := watch.bound(ctx)
	return bound, func(err error) error {
		stop()
		named, _ := watch.lossOf(ctx, bound, err)
		return named
	}
}

// A raw call BoundedOn waits for, whose request a ForceReconnect clears, answers the loss,
// unanswered, when nats.go answers it before the drain has ended the connection's life and the
// goroutine beside the call takes its watch only once nats.go has reconnected. nats.go answers
// each pending request nats.ErrDisconnected before it reports the connection reconnecting
// (nats.go v1.55.0 :2664-2678), and a watch taken after the reconnect reads the new reconnect count
// and settles on the life of the connection that came back, so the connection it reads is
// connected and has not reconnected since. The life the caller took before the call is the one the
// drop ends: the close answer waits for the watch or that life's end, and the watch taken on the
// same connection follows that life (boundedBeside, connWatch.takenOver). The row holds the drain at
// the drop's report until the call has answered (lateDropReport), and the goroutine beside the call
// until nats.go has reconnected (jetStreamWatchTaken).
//
// The control is boundedBeside's reading of a close answer without that life: the wait for the
// watch ends at the watch alone, which the wait reads as taken, and the call answers
// nats.ErrDisconnected, answered.
func TestACallBoundedOnThatAForceReconnectClearsBeforeItsWatchIsTakenIsLost(t *testing.T) {
	t.Parallel()
	hold := newWatchHold()
	const subject = "test.bounded_beside.force_reconnect"
	answers := make(chan boundedOnAnswer, 1)
	callAnswered := make(chan error, 1)
	_, old, letGo := lateDropReport(t, func(client *Client) {
		kv, err := EnsureKeyValue(testwait.Context(t), client.Connection(), client.JS(), &nats.KeyValueConfig{Bucket: "envoy_bounded_beside_force", Storage: nats.MemoryStorage})
		if err != nil {
			t.Fatalf("open the bucket: %v", err)
		}
		arrived := jetStreamPlaceArrivals(t, subject)
		conn := client.Connection()
		ctx := testwait.Context(t)
		hold.armed.Store(true)
		go func() {
			_, answered, err := BoundedOn(ctx, kv, func() (*nats.Msg, error) {
				msg, err := conn.RequestWithContext(ctx, subject, nil)
				callAnswered <- err
				return msg, err
			})
			answers <- boundedOnAnswer{answered, err}
		}()
		testwait.Receive(t, "the call's request to reach the server", arrived)
		testwait.Receive(t, "the goroutine beside the call to reach its hold", hold.reached)
	}, hold.option())
	t.Cleanup(hold.letGo)
	if err := testwait.Receive(t, "nats.go's answer for the call the reconnect cleared", callAnswered); !errors.Is(err, nats.ErrDisconnected) {
		t.Fatalf("control: the call the reconnect cleared answered %v, want nats.ErrDisconnected", err)
	}
	if !lifeCurrent(old) {
		t.Fatal("control: the drop's report ended the life while the drain held it")
	}
	hold.letGo()
	letGo()
	got := testwait.Receive(t, "the wait's answer", answers)
	if got.answered || !errors.Is(got.err, ErrRequestLostWithConnection) {
		t.Fatalf("the call a ForceReconnect cleared answered %v, answered %t, want ErrRequestLostWithConnection, unanswered", got.err, got.answered)
	}
}

// If this test fails because it is brittle, delete it.
func TestAReadARunningClientsConnectionCloseCutOffIsLost(t *testing.T) {
	t.Parallel()
	client, relay := heldClient(t)
	kv := lostReplyBucket(t, client)
	held := relay.Hold("$JS.API.DIRECT.GET.KV_envoy_lost_reply")
	answered := make(chan error, 1)
	go func() {
		_, _, err := BoundedOn(t.Context(), kv, func() (nats.KeyValueEntry, error) { return kv.Get("key") })
		answered <- err
	}()
	testwait.Receive(t, "the hold to withhold a reply", held.Withheld())
	client.Connection().Close()
	err := testwait.Receive(t, "an answer of the read the connection's close cut off", answered)
	if !errors.Is(err, ErrRequestLostWithConnection) {
		t.Fatalf("the read a running client's connection close cut off answered %v, want ErrRequestLostWithConnection", err)
	}
	relay.Drop()
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	if !Reconnected(ctx, err) {
		t.Fatalf("the client did not recover its connection within the row's wait: %v", err)
	}
}
