package bus

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func withLifeEndGate(gate func()) ConnectOption {
	return clientOption(func(o *connectOpts) { o.lifeEndGate = gate })
}

func (c *Client) bindRequest(ctx context.Context) (context.Context, func(error) error) {
	watch := c.watchConnection()
	bound, stop := watch.bound(ctx)
	return bound, func(err error) error {
		stop()
		named, _ := watch.lossOf(ctx, bound, err)
		return named
	}
}

type lifeEndHold struct {
	held, released chan struct{}
	once           sync.Once
	releaseOnce    sync.Once
}

func newLifeEndHold() *lifeEndHold {
	return &lifeEndHold{held: make(chan struct{}), released: make(chan struct{})}
}

func (h *lifeEndHold) gate() {
	h.once.Do(func() { close(h.held) })
	<-h.released
}

func (h *lifeEndHold) release() { h.releaseOnce.Do(func() { close(h.released) }) }

func gatedClient(t *testing.T, hold *lifeEndHold) (*Client, *testnats.ReplyHold) {
	t.Helper()
	relay := testnats.StartReplyHold(t, testnats.URL(t))
	client, err := ConnectOwningStream([]string{relay.URL()}, WithReplicas(1), withLifeEndGate(hold.gate))
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	t.Cleanup(hold.release)
	return client, relay
}

var connectionCloses = []error{
	nats.ErrConnectionClosed,
	nats.ErrConnectionDraining,
	nats.ErrDrainTimeout,
	nats.ErrNoServers,
	nats.ErrDisconnected,
	fmt.Errorf("nats: the reply's channel was closed: %w", nats.ErrConnectionClosed),
}

func TestAReadAnsweredForItsConnectionsCloseBeforeTheLifeEndsIsLost(t *testing.T) {
	t.Parallel()
	gate := newLifeEndHold()
	client, relay := gatedClient(t, gate)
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
	gate.release()
	if !errors.Is(err, ErrRequestLostWithConnection) {
		t.Fatalf("the read a running client's connection close cut off answered %v, before its life ended, want ErrRequestLostWithConnection", err)
	}
	relay.Release()
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	if !Reconnected(ctx, err) {
		t.Fatalf("the client did not recover its connection within the row's wait: %v", err)
	}
	_, readAnswered, again := BoundedOn(ctx, kv, func() (nats.KeyValueEntry, error) { return kv.Get("key") })
	if readAnswered || !errors.Is(again, ErrRequestLostWithConnection) || !RequestUnsent(again) || errors.Is(again, nats.ErrConnectionClosed) {
		t.Fatalf("a read on the handle of the replaced connection answered %v (answered %t), want ErrRequestLostWithConnection, unsent and unanswered, and not nats.ErrConnectionClosed", again, readAnswered)
	}
	if !Reconnected(ctx, again) {
		t.Fatalf("Reconnected did not match %v, the read on the handle of the replaced connection, with the client connected", again)
	}
	fresh := lostReplyBucket(t, client)
	if _, _, err := BoundedOn(ctx, fresh, func() (nats.KeyValueEntry, error) { return fresh.Get("key") }); !errors.Is(err, nats.ErrKeyNotFound) {
		t.Fatalf("a read on a handle of the client's connection answered %v, want the bucket's own answer", err)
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
	// Runs before the client's close, so a row that fails while the goroutine is held lets it go.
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

func TestEveryCloseOfARunningClientsConnectionIsALostRequest(t *testing.T) {
	t.Parallel()
	gate := newLifeEndHold()
	client, _ := gatedClient(t, gate)
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	for _, closed := range connectionCloses {
		_, finish := client.bindRequest(ctx)
		if err := finish(closed); !errors.Is(err, closed) || errors.Is(err, ErrRequestLostWithConnection) {
			t.Fatalf("%v answered to a request on a connected connection came back %v, want it as it is", closed, err)
		}
	}
	finishes := make([]func(error) error, len(connectionCloses))
	for i := range connectionCloses {
		_, finishes[i] = client.bindRequest(ctx)
	}
	client.Connection().Close()
	testwait.Receive(t, "an end of the closed connection's life to reach the gate", gate.held)
	for i, closed := range connectionCloses {
		err := finishes[i](closed)
		if !errors.Is(err, ErrRequestLostWithConnection) {
			t.Errorf("%v answered for the closed connection before its life ended came back %v, want ErrRequestLostWithConnection", closed, err)
			continue
		}
		var lost *connectionLost
		if !errors.As(err, &lost) || lost.client != client || lost.unsent {
			t.Errorf("%v came back %#v, want the client's connectionLost, sent", closed, err)
		}
	}
	gate.release()
	for i, closed := range connectionCloses {
		if err := finishes[i](closed); !Reconnected(ctx, err) {
			t.Errorf("Reconnected did not match %v once the client recovered its connection", err)
		}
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
