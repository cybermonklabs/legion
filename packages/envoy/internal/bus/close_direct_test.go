package bus

import (
	"errors"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// What these rows decide is how a call the bus makes directly on a running client's connection,
// outside a request that watches it, answers nats.go's close of that connection: the loss of the
// connection (ErrRequestLostWithConnection), which Reconnected matches once the client has
// recovered its connection, and never nats.go's raw close error, which its callers read as lasting.
// A hold that is cut refuses every dial (testnats.ReplyHold.Cut), so a client whose connection the
// row closes stays on that closed connection, its recovery dialling in vain, until the row restores
// the hold: the call the row makes then is made on the client's closed connection, whatever the
// box's speed.

// closeHeld cuts the hold and closes c's connection, so c is a running client whose connection is
// closed and stays so until the hold is restored: every dial its recovery makes is refused.
func closeHeld(t *testing.T, c *Client, hold *testnats.ReplyHold) {
	t.Helper()
	conn := c.Connection()
	hold.Cut()
	t.Cleanup(hold.Restore)
	conn.Close()
	if c.stopped() {
		t.Fatal("closing the client's connection stopped the client")
	}
}

// requireLost requires err to be the loss of the running client c's connection, unsent when unsent
// says so, that names cause, nats.go's own answer, in its text and matches no close error of
// nats.go's.
func requireLost(t *testing.T, what string, err error, c *Client, unsent bool, cause error) {
	t.Helper()
	var lost *connectionLost
	if !errors.Is(err, ErrRequestLostWithConnection) || !errors.As(err, &lost) {
		t.Fatalf("%s, on a running client, answered %v, want ErrRequestLostWithConnection", what, err)
	}
	if lost.client != c || lost.unsent != unsent {
		t.Fatalf("%s answered %#v, want the client's connectionLost with unsent %v", what, lost, unsent)
	}
	if errors.Is(err, nats.ErrConnectionClosed) || errors.Is(err, nats.ErrNoServers) {
		t.Fatalf("%s answered %v, which still matches nats.go's close error its callers read as lasting", what, err)
	}
	if !strings.Contains(err.Error(), cause.Error()) {
		t.Fatalf("%s answered %q, want nats.go's own answer %q kept in its text", what, err, cause)
	}
}

// requireReconnected restores the hold and requires Reconnected to match err: the client recovers
// its connection within the shared wait (testwait.Context).
func requireReconnected(t *testing.T, what string, hold *testnats.ReplyHold, err error) {
	t.Helper()
	hold.Restore()
	if !Reconnected(testwait.Context(t), err) {
		t.Fatalf("Reconnected did not match %s's %v once the hold was restored", what, err)
	}
}

// A call whose wait for a connection dials one to replace the running client's closed connection,
// and finds no server to connect to, answers the loss of that connection, unsent, rather than
// nats.go's ErrNoServers: the client's recovery goes on dialling. Reconnected matches it once a
// server answers again, and the call made then succeeds. The gate's address has nothing listening
// while it is closed, so every dial is refused (testnats.Gate), which nats.go answers only once its
// ten attempts have run out (connectWithContext), about ten seconds on the wall clock.
//
// The control is ensureConnWithContext answering its dial's error as it is: the subscribe answers
// nats.ErrNoServers.
func TestADialThatFindsNoServerToReplaceAClosedConnectionIsLost(t *testing.T) {
	t.Parallel()
	srv, _ := testnats.Start(t)
	gate := testnats.StartGate(t, srv)
	client, err := Connect([]string{gate.URL()}, answered(t)...)
	if err != nil {
		t.Fatalf("connect through the gate: %v", err)
	}
	t.Cleanup(client.Close)
	gate.Close()
	client.Connection().Close()
	const subject = "envoy.closelost.dial"
	_, err = client.SubscribeCore(subject, func(*nats.Msg) {})
	requireLost(t, "a subscribe whose dial found no server", err, client, true, nats.ErrNoServers)
	gate.Open()
	if !Reconnected(testwait.Context(t), err) {
		t.Fatalf("Reconnected did not match %v once the gate was open", err)
	}
	if _, err := client.SubscribeCore(subject, func(*nats.Msg) {}); err != nil {
		t.Fatalf("the subscribe made on the recovered connection answered %v", err)
	}
}

// A JetStream subscribe made on a running client's closed connection answers the loss of that
// connection, rather than the nats.ErrConnectionClosed nats.go refuses it with, and Reconnected
// matches it once the hold is restored. The registration the failed bind left stays, so the
// client's recovery binds it on the connection that replaces the closed one (SubOK).
//
// The control is registerSubscription answering the bind's error as it is: the subscribe answers
// nats.ErrConnectionClosed.
func TestASubscribeOnARunningClientsClosedConnectionIsLost(t *testing.T) {
	t.Parallel()
	client, hold := heldClient(t)
	closeHeld(t, client, hold)
	_, err := client.Subscribe(contracts.AgentSubject(contracts.NoProject, "ses_close_lost_subscribe"), func(*nats.Msg) {})
	requireLost(t, "a JetStream subscribe on the closed connection", err, client, false, nats.ErrConnectionClosed)
	requireReconnected(t, "the JetStream subscribe", hold, err)
	testwait.Eventually(t, "the recovery to bind the subscription's registration on the recovered connection", client.SubOK)
}

// A DrainSubscription whose unsubscribe or drain nats.go refuses for the close of the running
// client's connection, a close that lands once the handle has read valid, answers the loss of that
// connection, unsent, rather than nats.ErrConnectionClosed, and Reconnected matches it once the
// hold is restored. nats.go's own close marks every subscription invalid under its lock, so only a
// close between DrainSubscription's read of the handle and its end meets that refusal: the row lands
// it there through the client's seam (WithBeforeSubscriptionEnd), with the hold cut so the client
// stays on the closed connection. On a connected connection DrainSubscription drains the handle,
// and on one nats.go is reconnecting it unsubscribes it.
//
// The control is DrainSubscription answering nats.go's error as it is: each row answers
// nats.ErrConnectionClosed.
func TestADrainSubscriptionACloseCutOffIsLost(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name         string
		reconnecting bool
	}{
		{"drain", false},
		{"unsubscribe", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hold := testnats.StartReplyHold(t, testnats.URL(t))
			var end func()
			client, err := ConnectOwningStream([]string{hold.URL()}, append(answered(t), WithReplicas(1), WithBeforeSubscriptionEnd(func() { end() }))...)
			if err != nil {
				t.Fatalf("connect through the hold: %v", err)
			}
			t.Cleanup(client.Close)
			sub, err := client.Subscribe(contracts.AgentSubject(contracts.NoProject, "ses_close_lost_drain_"+row.name), func(*nats.Msg) {})
			if err != nil {
				t.Fatalf("subscribe: %v", err)
			}
			conn := client.Connection()
			t.Cleanup(hold.Restore)
			if row.reconnecting {
				hold.Cut()
				testwait.Until(t, "nats.go to reconnect the client's connection once the hold was cut", func() (nats.Status, bool) {
					status := conn.Status()
					return status, status == nats.RECONNECTING
				})
			}
			end = func() {
				hold.Cut()
				conn.Close()
			}
			drained, err := client.DrainSubscription(sub)
			requireLost(t, "a DrainSubscription whose "+row.name+" the connection's close cut off", err, client, true, nats.ErrConnectionClosed)
			if drained != nil {
				t.Fatalf("a DrainSubscription whose %s the connection's close cut off handed back %p, want none", row.name, drained)
			}
			requireReconnected(t, "the DrainSubscription", hold, err)
		})
	}
}

// heldSessionConsumers is the stream's owner and session consumers of their own, both through one
// hold (testnats.ReplyHold), the consumers' ack wait past the test binary's deadline
// (pastTheDeadline), and sessionID's consumer made on them.
func heldSessionConsumers(t *testing.T, sessionID string) (*Client, *SessionConsumers, *testnats.ReplyHold) {
	t.Helper()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	owner, err := ConnectOwningStream([]string{hold.URL()}, append(answered(t), WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(owner.Close)
	consumers, err := ConnectSessionConsumers([]string{hold.URL()}, 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect the session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	consumers.ackWait = pastTheDeadline(t)
	ctx := testwait.Context(t)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, sessionID, []string{contracts.AgentSubject(contracts.NoProject, sessionID)}, 0)
		return err
	}); err != nil {
		t.Fatalf("create the session's consumer: %v", err)
	}
	return owner, consumers, hold
}

// A KV watch created on a handle of a running client's connection once that connection is closed
// answers the loss of that connection (ErrRequestLostWithConnection), rather than the
// nats.ErrConnectionClosed nats.go refuses it with, and Reconnected matches it once the hold is
// restored. The handle was opened on the closed connection, which the client has then replaced, so
// a watch made on it again answers nats.ErrConnectionClosed, which no retry answers, and not the
// loss, which its caller would retry for ever; a handle opened on the client's connection watches
// the bucket, and once the client is stopped the same handle's watch answers nats.go's own error.
//
// The control is WatchKeys answering its create's error as it is, with no lostIfClosed: the first
// watch answers nats.ErrConnectionClosed.
func TestAWatchOnARunningClientsClosedConnectionIsLost(t *testing.T) {
	t.Parallel()
	client, hold := heldClient(t)
	kv := lostReplyBucket(t, client)
	ctx := testwait.Context(t)
	closeHeld(t, client, hold)
	_, err := kv.WatchKeys(ctx, jetstream.AllKeys)
	requireLost(t, "a KV watch on the closed connection", err, client, false, nats.ErrConnectionClosed)
	requireReconnected(t, "the KV watch", hold, err)
	if _, err := kv.WatchKeys(ctx, jetstream.AllKeys); !closedNotLost(err) {
		t.Fatalf("a watch on the handle of the replaced connection answered %v, want nats.ErrConnectionClosed and not the loss", err)
	}
	fresh := lostReplyBucket(t, client)
	watcher, err := fresh.WatchKeys(ctx, jetstream.AllKeys)
	if err != nil {
		t.Fatalf("a watch on a handle of the client's connection answered %v", err)
	}
	if err := watcher.Stop(); err != nil {
		t.Fatalf("stop the watch: %v", err)
	}
	DrainWatcher(watcher)
	client.Close()
	if _, err := fresh.WatchKeys(ctx, jetstream.AllKeys); !closedNotLost(err) {
		t.Fatalf("a watch on a stopped client answered %v, want nats.ErrConnectionClosed and not the loss", err)
	}
}

// An acknowledgement of a pulled message, and the pull's detach, made once the running client's
// connection the message arrived on is closed, answer the loss of that connection, unsent, rather
// than the nats.ErrConnectionClosed nats.go refuses each of them with before writing anything, and
// Reconnected matches the acknowledgement's once the hold is restored. The message's connection is
// then one the client has replaced, so its acknowledgement made again answers
// nats.ErrConnectionClosed, which no retry answers.
//
// The control is sessionAck and Detach answering nats.go's error as it is: the acknowledgement
// answers nats.ErrConnectionClosed.
func TestAnAckOnARunningClientsClosedConnectionIsLost(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_close_lost_ack"
	owner, consumers, hold := heldSessionConsumers(t, sessionID)
	publishStored(t, owner, contracts.AgentSubject(contracts.NoProject, sessionID), "held")
	pull := pullSession(t, consumers, sessionID)
	msg := next(t, pull)
	closeHeld(t, consumers.client, hold)
	ackErr := msg.Ack()
	requireLost(t, "an acknowledgement on the closed connection", ackErr, consumers.client, true, nats.ErrConnectionClosed)
	if err := pull.Detach(testwait.Context(t)); !errors.Is(err, ErrRequestLostWithConnection) || errors.Is(err, nats.ErrConnectionClosed) {
		t.Fatalf("the pull's detach on the running client's closed connection answered %v, want ErrRequestLostWithConnection", err)
	}
	requireReconnected(t, "the acknowledgement", hold, ackErr)
	if err := msg.Ack(); !closedNotLost(err) {
		t.Fatalf("an acknowledgement on the connection the client replaced answered %v, want nats.ErrConnectionClosed and not ErrRequestLostWithConnection", err)
	}
}

// A pull's own request made once the running client's connection the pull is on has closed
// answers the loss of that connection, unsent, rather than the nats.ErrConnectionClosed nats.go
// refuses it with before writing anything (nats.go v1.55.0 nats.go:4740): the order a close gives a
// pull whose next round starts at the close, since the pull sends its request without reading its
// watch (SessionPull.pull). Reconnected matches its answer once the hold is restored.
//
// The control is pull answering nats.go's error as it is: the request answers
// nats.ErrConnectionClosed.
func TestAPullRequestOnARunningClientsClosedConnectionIsLost(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_close_lost_pull"
	_, consumers, hold := heldSessionConsumers(t, sessionID)
	pull := pullSession(t, consumers, sessionID)
	closeHeld(t, consumers.client, hold)
	err := pull.pull(testwait.Context(t))
	requireLost(t, "a pull's request on the closed connection", err, consumers.client, true, nats.ErrConnectionClosed)
	requireReconnected(t, "the pull's request", hold, err)
}
