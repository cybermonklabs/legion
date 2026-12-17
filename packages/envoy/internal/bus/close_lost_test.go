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

// withLifeEndGate has the client run gate right before each end of a connection's life
// (endLifeNow), so a row can hold that end.
func withLifeEndGate(gate func()) ConnectOption {
	return clientOption(func(o *connectOpts) { o.lifeEndGate = gate })
}

// bindRequest is a request made now under ctx on c's connection, as each helper makes one: the
// connection's watch (watchConnection), the context the request waits under, which ends at the
// watch's loss (connWatch.bound), and the func that releases that wait and names the request's
// answer as the helper names it (connWatch.lossOf).
func (c *Client) bindRequest(ctx context.Context) (context.Context, func(error) error) {
	watch := c.watchConnection()
	bound, stop := watch.bound(ctx)
	return bound, func(err error) error {
		stop()
		named, _ := watch.lossOf(ctx, bound, err)
		return named
	}
}

// lifeEndHold holds every end of a gated client's connection life until release, and reports when
// the first end was held.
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

// gatedClient is heldClient with every end of its connection's life held by hold until release.
// While the test's give-up is still ahead, its request wait (WithRequestWait) and start hang guard
// are the time left to that give-up (answered).
func gatedClient(t *testing.T, hold *lifeEndHold) (*Client, *testnats.ReplyHold) {
	t.Helper()
	relay := testnats.StartReplyHold(t, testnats.URL(t))
	client, err := ConnectOwningStream([]string{relay.URL()}, answered(t, WithReplicas(1), withLifeEndGate(hold.gate))...)
	if err != nil {
		t.Fatalf("connect through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	t.Cleanup(hold.release)
	return client, relay
}

// connectionCloses is nats.go's answer for a request whose connection closed, is closing or was
// forced to reconnect under it, one row each, and one of them wrapped as a caller wraps it: the
// classes bindRequest names a lost request on a running client (closedUnder). nats.ErrDisconnected
// is nats.go v1.55.0's answer for a request a forced reconnect cut off (newRequest, nats.go
// :4962-4966).
var connectionCloses = []error{
	nats.ErrConnectionClosed,
	nats.ErrConnectionDraining,
	nats.ErrDrainTimeout,
	nats.ErrNoServers,
	nats.ErrDisconnected,
	fmt.Errorf("nats: the reply's channel was closed: %w", nats.ErrConnectionClosed),
}

// A KV read whose connection closed under it, the client still running, answers
// ErrRequestLostWithConnection when nats.go answers it before the client has ended the connection's
// life, which is the order nats.go gives: close sets the status CLOSED (nats.go:6070) and clears
// the pending requests (:6086) before the status report that ends the life (changeConnStatus,
// :6142). The row makes that order certain rather than likely: the client's life cannot end while
// the gate holds it (withLifeEndGate), and the gate is released only once the read has its answer.
// Reconnected matches the answer and the client recovers its connection (onClosed). The read's own
// handle was opened on the closed connection, which the client has replaced, so a read made on it
// again sends nothing and answers the loss, unsent (RequestUnsent, watchedOn), and not
// nats.ErrConnectionClosed, which its caller would read as lasting: Reconnected matches it once
// the client is connected and a run of its reconnect hooks has ended for the replacement
// (awaitHandleMoved), and the caller's retry goes on a handle of the client's connection, which
// reads the bucket.
//
// The row ends its hold with Release, which leaves the client's new connection as it is, and not
// with Drop, which closes every connection the hold relays, the new one too when the client has
// dialled it already. That second loss is real: a read on the old handle made while the client is
// still reconnecting, or after it has reconnected, is lost to it as much as the first read was, so
// the client answers ErrRequestLostWithConnection (closedUnder), correctly, and the row would be
// measuring its own drop, which the scheduler times, rather than the old handle's answer on a
// connection that has not moved since.
//
// The control is this row with closedUnder left out of bindRequest's finish: the read answers
// nats.ErrConnectionClosed, which Reconnected does not match.
func TestAReadAnsweredForItsConnectionsCloseBeforeTheLifeEndsIsLost(t *testing.T) {
	t.Parallel()
	gate := newLifeEndHold()
	client, relay := gatedClient(t, gate)
	kv := lostReplyBucket(t, client)
	held := relay.Hold("$JS.API.DIRECT.GET.KV_envoy_lost_reply")
	answered := make(chan error, 1)
	read := testwait.Context(t)
	go func() {
		_, _, err := BoundedOn(read, kv, func() (nats.KeyValueEntry, error) { return kv.Get("key") })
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
	// No shared wait: the parent of the row's own deadline (ownWait), 5 s before its give-up.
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

// Each class of nats.go's answer for a connection's close, given to a request bound to a running
// client's connection once that connection is closed but before the client has ended its life (the
// gate holds that end), is a lost request (ErrRequestLostWithConnection), which Reconnected
// matches. The same answer to a request bound while its connection is still connected is a
// handle's of a connection the client has replaced, and stays nats.go's: the row before the close
// shows it.
//
// The control is this row with closedUnder left out of bindRequest's finish: every class answers
// nats.go's own error.
func TestEveryCloseOfARunningClientsConnectionIsALostRequest(t *testing.T) {
	t.Parallel()
	gate := newLifeEndHold()
	client, _ := gatedClient(t, gate)
	// No shared wait: the parent of the row's own deadline (ownWait), 5 s before its give-up.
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

// The same KV read without the gate, made fifty times by its -count, answers
// ErrRequestLostWithConnection whichever of nats.go's answer and the end of the connection's life
// comes first, so the close of a running client's connection never reaches a caller as
// nats.ErrConnectionClosed.
func TestAReadARunningClientsConnectionCloseCutOffIsLost(t *testing.T) {
	t.Parallel()
	client, relay := heldClient(t)
	kv := lostReplyBucket(t, client)
	held := relay.Hold("$JS.API.DIRECT.GET.KV_envoy_lost_reply")
	answered := make(chan error, 1)
	read := testwait.Context(t)
	go func() {
		_, _, err := BoundedOn(read, kv, func() (nats.KeyValueEntry, error) { return kv.Get("key") })
		answered <- err
	}()
	testwait.Receive(t, "the hold to withhold a reply", held.Withheld())
	client.Connection().Close()
	err := testwait.Receive(t, "an answer of the read the connection's close cut off", answered)
	if !errors.Is(err, ErrRequestLostWithConnection) {
		t.Fatalf("the read a running client's connection close cut off answered %v, want ErrRequestLostWithConnection", err)
	}
	relay.Drop()
	// No shared wait: the parent of the row's own deadline (ownWait), 5 s before its give-up.
	ctx, cancel := context.WithTimeout(context.Background(), ownWait(t))
	defer cancel()
	if !Reconnected(ctx, err) {
		t.Fatalf("the client did not recover its connection within the row's wait: %v", err)
	}
}
