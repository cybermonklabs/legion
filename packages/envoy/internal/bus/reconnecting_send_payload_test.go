package bus

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	reconnectWeighMsgID = "reconnect-weigh-id"
	// The two servers' max payloads, and the size, headers included, of each message a cell sends,
	// between them.
	reconnectWeighSmallLimit = 16 << 10
	reconnectWeighSize       = 32 << 10
	reconnectWeighLargeLimit = 64 << 10
)

// reconnectWeighPath is one send path of
// TestASendWhileReconnectingWeighsTheMessageAgainstTheServerItReconnectsTo.
type reconnectWeighPath struct {
	name, subject string
	// header is the header block the send writes, which counts against the limit with the data.
	header string
	// stored says the send goes through sendStored, which sends again after a lost acknowledgement.
	stored bool
	// waited is what the path's cell fails with when the send is refused as too large before its
	// wait for the reconnect, and resent what a stored path's cell fails with when its send again,
	// refused for size, does not answer that the first send may have stored the message.
	waited, resent string
	send           func(ctx context.Context, c *Client, subject string, item contracts.Envelope, data []byte) error
}

// A send made while the client reconnects is weighed against the max payload of the server it
// reconnects to. nats.go's MaxPayload answers the last server's limit whatever the connection's
// status, so a check made before the send's wait for its connection (connForRequest,
// ensureConnWithContext) would refuse, against that old limit, a message the next server takes. A
// stored send whose first send's acknowledgement the drop lost may be stored on the old server, so
// when its send again after the reconnect is refused for size, it answers ErrTooLarge wrapped in
// ErrUnacknowledged (sendStored); a check made after sendStored would read the new server's limit
// and answer a bare ErrTooLarge, which tells the caller nothing was stored.
//
// Each message's size, its headers included, lies between the two servers' max payloads. B, the
// server the client reconnects to, sits behind a gate (testnats.Gate) that stays closed until the
// cell needs the client there, so nothing listens at its address and each dial of it is refused at
// once.
//
// waits-for-the-reconnect: the client connects to A, of the smaller max payload, while B, of the
// larger, is stopped. A stops, and once the client is reconnecting the cell sends. B starts only
// once the send itself is in its wait for the reconnect (WithReconnectWaitTick, read on the send's
// own goroutine, since any wait of the client's runs the tick), and the gate opens only once B holds
// what the cell reads there: the stream for a stored send, a subscriber for the core publish, which
// would miss a publish made before it subscribed. nats.go waits an hour between its rounds of
// attempts (WithReconnectWait), so the reconnect is the cell's ForceReconnect, made after the gate
// opens. The send's bounds run on a clock that stands still (WithClock,
// WithPublishAcknowledgementClock), so how long B takes to start decides nothing.
//
// sent-again-past-the-new-limit, on the stored paths: the client reaches A, of the larger max
// payload, through a reply hold (testnats.ReplyHold), while B, of the smaller, runs. The hold
// withholds the acknowledgement of the send's first send, which A stores; the gate then opens and
// the hold cuts A off, so the client reconnects to B, where sendStored sends again under the same
// Nats-Msg-Id and nats.go refuses the message for size. The publish's bound stands still
// (WithPublishAcknowledgementClock).
//
// The raw stored write is PublishRetained's, under a Nats-Msg-Id and no precondition: a cursor
// write (PublishCursorAt) is never sent again.
func TestASendWhileReconnectingWeighsTheMessageAgainstTheServerItReconnectsTo(t *testing.T) {
	t.Parallel()
	paths := []reconnectWeighPath{
		{
			name:    "stored-envelope",
			subject: contracts.AgentSubject(contracts.NoProject, "ses_reconnect_weigh_envelope"),
			header:  "NATS/1.0\r\nNats-Msg-Id: " + reconnectWeighMsgID + "\r\n\r\n",
			stored:  true,
			waited:  "a stored envelope publish (PublishStoredAck) sent while the client reconnected was refused against the old server's max payload",
			resent:  "a stored envelope publish (PublishStoredAck) whose acknowledgement the drop lost, sent again and refused for size on the server it reconnected to, did not answer ErrTooLarge wrapped in ErrUnacknowledged",
			send: func(ctx context.Context, c *Client, subject string, item contracts.Envelope, _ []byte) error {
				_, err := c.PublishStoredAck(ctx, subject, item, reconnectWeighMsgID)
				return err
			},
		},
		{
			name:    "raw-write",
			subject: contracts.AgentSubject(contracts.NoProject, "ses_reconnect_weigh_raw"),
			header:  "NATS/1.0\r\nNats-Msg-Id: " + reconnectWeighMsgID + "\r\n\r\n",
			stored:  true,
			waited:  "a raw stored write (PublishRetained) sent while the client reconnected was refused against the old server's max payload",
			resent:  "a raw stored write (PublishRetained) whose acknowledgement the drop lost, sent again and refused for size on the server it reconnected to, did not answer ErrTooLarge wrapped in ErrUnacknowledged",
			send: func(ctx context.Context, c *Client, subject string, _ contracts.Envelope, data []byte) error {
				_, err := c.PublishRetained(ctx, subject, data, reconnectWeighMsgID)
				return err
			},
		},
		{
			name:    "core",
			subject: "reconnect-weigh.core",
			waited:  "a core publish (PublishCoreContext) sent while the client reconnected was refused against the old server's max payload",
			send: func(ctx context.Context, c *Client, subject string, item contracts.Envelope, _ []byte) error {
				return c.PublishCoreContext(ctx, subject, item)
			},
		},
	}
	for _, path := range paths {
		t.Run("waits-for-the-reconnect/"+path.name, func(t *testing.T) {
			t.Parallel()
			checkSendWaitsForTheReconnect(t, path)
		})
		if path.stored {
			t.Run("sent-again-past-the-new-limit/"+path.name, func(t *testing.T) {
				t.Parallel()
				checkSentAgainPastTheNewLimit(t, path)
			})
		}
	}
}

func checkSendWaitsForTheReconnect(t *testing.T, path reconnectWeighPath) {
	ctx := testwait.Context(t)
	a, aURL := testnats.StartConfig(t, fmt.Sprintf("max_payload: %d\n", reconnectWeighSmallLimit), []string{"-js"}, true)
	b, gate := streamServerBehindAClosedGate(t, reconnectWeighLargeLimit)
	b.Stop(t)

	var sender atomic.Uint64
	waiting := make(chan struct{}, 1)
	still := movedAtTheGiveUp(t, clocktest.New(time.Now()))
	client, err := ConnectOwningStream([]string{aURL, gate.URL()}, answered(t, WithReplicas(1),
		WithClock(still), WithPublishAcknowledgementClock(still), WithReconnectWait(time.Hour),
		WithReconnectWaitTick(func() {
			if goroutinetest.ID() == sender.Load() {
				select {
				case waiting <- struct{}{}:
				default:
				}
			}
		}))...)
	if err != nil {
		t.Fatalf("connect with A and B in the pool: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	conn := client.Connection()
	if limit := conn.MaxPayload(); limit != reconnectWeighSmallLimit {
		t.Fatalf("the client connected to %s, whose max payload is %d, want A, whose max payload is %d", conn.ConnectedUrl(), limit, reconnectWeighSmallLimit)
	}
	item, data := reconnectWeighMessage(t, path)

	a.Stop(t)
	testwait.Until(t, "the client to be reconnecting once A stopped", func() (nats.Status, bool) {
		status := conn.Status()
		return status, status == nats.RECONNECTING
	})
	answers := make(chan error, 1)
	go func() {
		sender.Store(goroutinetest.ID())
		// A send that fails from ctx's end at the give-up on answers nothing, so each wait on
		// answers names its own give-up rather than a failure the give-up caused.
		if err := path.send(ctx, client, path.subject, item, data); err == nil || !testwait.PastGiveUp(ctx) {
			answers <- err
		}
	}()
	testwait.Until(t, "the "+path.name+" send to wait for the reconnect", func() (string, bool) {
		select {
		case err := <-answers:
			if errors.Is(err, ErrTooLarge) {
				t.Fatalf("%s: %v; want it to wait for the reconnect and be weighed against the server it reconnects to", path.waited, err)
			}
			t.Fatalf("the %s send answered %v while the client reconnected, before it waited for the reconnect; want it to wait", path.name, err)
		case <-waiting:
			return "in the wait", true
		default:
		}
		return "neither answered nor in the wait", false
	})

	b.Start(t)
	var received *nats.Subscription
	if path.stored {
		if held := b.StoredOn(t, ctx, Stream, path.subject); held != 0 {
			t.Fatalf("B's stream holds %d messages on %s before the send reached B, want none", held, path.subject)
		}
	} else {
		observer := testnats.Connect(t, b.URL())
		t.Cleanup(observer.Close)
		if received, err = observer.SubscribeSync(path.subject); err != nil {
			t.Fatalf("subscribe on B to %s: %v", path.subject, err)
		}
		if err := observer.FlushWithContext(ctx); err != nil {
			t.Fatalf("flush the subscription on B to %s: %v", path.subject, err)
		}
	}
	gate.Open()
	if err := conn.ForceReconnect(); err != nil {
		t.Fatalf("end the client's wait between its rounds of reconnect attempts: %v", err)
	}
	if err := testwait.Receive(t, "the "+path.name+" send to return once the client reconnected", answers); err != nil {
		t.Fatalf("the %s send of %d bytes made while the client reconnected answered %v once it reconnected to B, whose max payload is %d; want it sent", path.name, reconnectWeighSize, err, reconnectWeighLargeLimit)
	}
	if path.stored {
		if held := b.StoredOn(t, ctx, Stream, path.subject); held != 1 {
			t.Fatalf("B's stream holds %d messages on %s after the %s send, want the one it sent", held, path.subject, path.name)
		}
		return
	}
	msg, err := received.NextMsgWithContext(ctx)
	if err != nil {
		t.Fatalf("the subscriber on B to %s read %v, want the %d-byte core publish", path.subject, err, reconnectWeighSize)
	}
	if len(msg.Data) != reconnectWeighSize {
		t.Fatalf("the subscriber on B to %s read %d bytes of data, want the %d-byte core publish", path.subject, len(msg.Data), reconnectWeighSize)
	}
}

func checkSentAgainPastTheNewLimit(t *testing.T, path reconnectWeighPath) {
	ctx := testwait.Context(t)
	a, aURL := testnats.StartConfig(t, fmt.Sprintf("max_payload: %d\n", reconnectWeighLargeLimit), []string{"-js"}, true)
	b, gate := streamServerBehindAClosedGate(t, reconnectWeighSmallLimit)
	hold := testnats.StartReplyHold(t, aURL)
	client, err := ConnectOwningStream([]string{hold.URL(), gate.URL()}, answered(t, WithReplicas(1),
		WithPublishAcknowledgementClock(clocktest.Held()), WithReconnectWait(shortReconnectWait))...)
	if err != nil {
		t.Fatalf("connect with A, through the reply hold, and B in the pool: %v", err)
	}
	t.Cleanup(func() { closeClient(t, client) })
	conn := client.Connection()
	if limit := conn.MaxPayload(); limit != reconnectWeighLargeLimit {
		t.Fatalf("the client connected to %s, whose max payload is %d, want A, whose max payload is %d", conn.ConnectedUrl(), limit, reconnectWeighLargeLimit)
	}
	item, data := reconnectWeighMessage(t, path)

	held := hold.Hold(path.subject)
	answers := make(chan error, 1)
	go func() {
		// A send that fails from ctx's end at the give-up on answers nothing, so the wait on
		// answers names its give-up rather than a failure the give-up caused.
		if err := path.send(ctx, client, path.subject, item, data); err == nil || !testwait.PastGiveUp(ctx) {
			answers <- err
		}
	}()
	testwait.Receive(t, "the hold to withhold the acknowledgement of the "+path.name+" send's first send", held.Withheld())
	gate.Open()
	hold.Cut()
	err = testwait.Receive(t, "the "+path.name+" send to answer once it was sent again on B", answers)
	if !errors.Is(err, ErrUnacknowledged) || !errors.Is(err, ErrTooLarge) {
		t.Fatalf("%s: %v; its first send may have stored it on the server before the reconnect", path.resent, err)
	}
	if stored := a.StoredOn(t, ctx, Stream, path.subject); stored != 1 {
		t.Fatalf("A's stream holds %d messages on %s, want the one the %s send's first send stored", stored, path.subject, path.name)
	}
	if stored := b.StoredOn(t, ctx, Stream, path.subject); stored != 0 {
		t.Fatalf("B's stream holds %d messages on %s, want none: its max payload of %d is below the %d-byte message", stored, path.subject, reconnectWeighSmallLimit, reconnectWeighSize)
	}
}

// reconnectWeighMessage is the envelope a cell of path sends and its encoding, sized so the message
// with path's header is reconnectWeighSize bytes.
func reconnectWeighMessage(t *testing.T, path reconnectWeighPath) (contracts.Envelope, []byte) {
	t.Helper()
	item := contracts.Envelope{EventID: "reconnect-weigh", SourceEventID: reconnectWeighMsgID, Topic: path.subject, IssuedAt: 1}
	return item, sizeEnvelopeJSON(t, &item, reconnectWeighSize-len(path.header))
}

// streamServerBehindAClosedGate starts a server whose max payload is maxPayload, makes the
// notification stream there, and returns the server with a gate to it (testnats.Gate) that is
// closed, so a client that names the gate in its pool reaches the server only once the test opens
// it.
func streamServerBehindAClosedGate(t *testing.T, maxPayload int) (*testnats.Server, *testnats.Gate) {
	t.Helper()
	server, uri := testnats.StartConfig(t, fmt.Sprintf("max_payload: %d\n", maxPayload), []string{"-js"}, true)
	gate := testnats.StartGate(t, server)
	owner, err := ConnectOwningStream([]string{uri}, answered(t, WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect to the server whose max payload is %d to make the stream there: %v", maxPayload, err)
	}
	closeClient(t, owner)
	gate.Close()
	return server, gate
}
