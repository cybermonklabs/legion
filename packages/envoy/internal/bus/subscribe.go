package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
)

// Subscribe creates the client's recoverable JetStream subscription. The client keeps one
// JetStream subscription: a later call on the same subject replaces it, unsubscribing the handle
// an earlier one returned, a call on another subject is refused with ErrSubscriptionHeld, and a
// caller that is done with it ends it with DrainSubscription. On a client that connects in the
// background and has not connected yet, the bind fails (nothing reaches the server before then)
// and the registration stays, so the first connection binds it; a caller that gives up on a
// subscription whose bind failed gives up the registration with ReleaseFailed.
func (c *Client) Subscribe(subject string, handler nats.MsgHandler, opts ...nats.SubOpt) (*nats.Subscription, error) {
	c.mu.Lock()
	conn, js := c.Conn, c.js
	c.mu.Unlock()
	return c.registerSubscription(recoverableSubscription{
		transport: jetStreamSubscription,
		subject:   subject,
		handler:   handler,
		opts:      opts,
	}, conn, js)
}

// SubscribeCore creates a recoverable core NATS subscription. The optional queue
// identifies the stable queue group that shares role-lane delivery between
// overlapping listeners. The client keeps one core subscription: a later call on the same
// subject and queue replaces it, unsubscribing the handle an earlier one returned, and any other
// call is refused with ErrSubscriptionHeld. A client that connects in the background and has not
// connected yet binds it on the connection it has, which nats.go sends once it connects: waiting
// for that connection here would wait out the outage.
func (c *Client) SubscribeCore(subject string, handler nats.MsgHandler, queues ...string) (*nats.Subscription, error) {
	queue := ""
	if len(queues) > 0 {
		queue = queues[0]
	}
	return c.subscribeCore(recoverableSubscription{transport: coreSubscription, subject: subject, queue: queue, handler: handler})
}

// TailEnvelopes hands each core message on subject to each, with its subject, header and data,
// from the moment it returns until ctx ends or the client closes: it subscribes as SubscribeCore
// does, waits for the server to confirm the subscription (Flush), and gives the registration up
// when it ends, so no recovery binds it again. each runs on the subscription's delivery goroutine,
// one message at a time.
func (c *Client) TailEnvelopes(ctx context.Context, subject string, each func(subject string, header map[string][]string, data []byte)) error {
	subscription, err := c.subscribeCore(recoverableSubscription{
		transport: coreSubscription,
		subject:   subject,
		tail:      true,
		handler: func(message *nats.Msg) {
			each(message.Subject, message.Header, message.Data)
		},
	})
	if err != nil {
		return err
	}
	if err := c.Flush(ctx); err != nil {
		c.releaseCore(subscription)
		return err
	}
	context.AfterFunc(ctx, func() { c.releaseCore(subscription) })
	return nil
}

// releaseCore gives up the core registration whose SubscribeCore returned sub, and unsubscribes
// sub and the handle a recovery bound for it since: unsubscribing sub alone would leave the
// registration held, so a recovery would bind it again and a SubscribeCore on another subject
// would be refused (ErrSubscriptionHeld). A registration a later SubscribeCore replaced is not
// sub's, and is left as it is.
func (c *Client) releaseCore(sub *nats.Subscription) {
	c.subscriptionsMu.Lock()
	subscription := &c.subscriptions[coreSubscription]
	c.awaitBindLocked(subscription)
	if c.stopMode == clientRunning {
		c.tailReleases.Add(1)
		defer c.tailReleases.Done()
	}
	if subscription.subscribed != sub {
		c.subscriptionsMu.Unlock()
		_ = sub.Unsubscribe()
		return
	}
	active := subscription.active
	*subscription = recoverableSubscription{transport: coreSubscription}
	c.subscriptionsMu.Unlock()
	_ = sub.Unsubscribe()
	if active != nil && active != sub {
		_ = active.Unsubscribe()
	}
}

// subscribeCore registers next as the client's core subscription (SubscribeCore). A client that
// connects in the background and has not connected yet binds it on the connection it has, which
// nats.go sends once it connects.
func (c *Client) subscribeCore(next recoverableSubscription) (*nats.Subscription, error) {
	if !c.awaitingFirstConnection() {
		if err := c.ensureConn(); err != nil {
			return nil, err
		}
	}
	c.mu.Lock()
	conn, js := c.Conn, c.js
	c.mu.Unlock()
	return c.registerSubscription(next, conn, js)
}

// registerSubscription makes next the transport's subscription and binds it. The registration
// stays when the bind fails, so a later restore binds it. A bind of the transport's subscription
// already in flight, a restore's or another registration's, is waited for first. Once Drain or
// Close has stopped the client it registers nothing, as a restore binds nothing: replacing the
// transport's subscription would unsubscribe one the drain is letting finish. A registration on
// another subject or queue group than the transport's subscription is refused (ErrSubscriptionHeld).
func (c *Client) registerSubscription(next recoverableSubscription, conn *nats.Conn, js nats.JetStreamContext) (*nats.Subscription, error) {
	c.subscriptionsMu.Lock()
	subscription := &c.subscriptions[next.transport]
	c.awaitBindLocked(subscription)
	if c.stopped() {
		c.subscriptionsMu.Unlock()
		return nil, errStopped
	}
	// A registration on another subject, or the same subject in another queue group, would replace
	// a subscription its caller still relies on, and stop it delivering with nothing logged: two of
	// Dispatch's delivery intakes on one client lost a durable that way. It is refused, and the
	// held subscription goes on delivering.
	if subscription.handler != nil && (subscription.subject != next.subject || subscription.queue != next.queue) {
		held := describeSubscription(subscription.subject, subscription.queue)
		c.subscriptionsMu.Unlock()
		return nil, fmt.Errorf("%w: holds %s, asked for %s", ErrSubscriptionHeld, held, describeSubscription(next.subject, next.queue))
	}
	// Registering the held subject again replaces the transport's subscription, so the one it
	// replaces stops delivering: the listener's self-health rebuild re-registers after its durable
	// consumer was lost, and the old handle, bound to that consumer's deliver inbox, would otherwise
	// stay subscribed for good. For a consumer the library created, Unsubscribe also deletes it, as
	// it always does. It runs before the bind, which a durable still bound to the old handle would
	// refuse.
	replaced := subscription.active
	// next is unrefused: the bind below sends its subscription anew, and a refusal of it arrives
	// only after the send.
	*subscription = next
	subscription.sentOn, subscription.sentReconnects = conn, reconnectsOf(conn)
	subscription.binding = make(chan struct{})
	c.subscriptionsMu.Unlock()
	if replaced != nil {
		_ = replaced.Unsubscribe()
	}
	sub, err := bind(next, conn, js)
	if err := c.endBind(subscription, sub, err, true); err != nil {
		return nil, err
	}
	return sub, nil
}

// DrainSubscription ends for good the JetStream registration the Subscribe that returned sub made:
// it gives the registration up, so that no reconnect or recovery binds it again and a later
// Subscribe, on any subject, registers anew, and ends the subscription the client held for it.
// While the client's connection is live it drains that subscription and returns it, for its caller
// to wait until it is no longer valid, which is how nats.go reports the drain's end; the handler is
// handed what the client had buffered meanwhile, and nothing new. That subscription is sub until
// the client replaces its connection, and after that the handle the client bound on the new
// connection: sub went with the old one, and draining it would fail while the rebound handle went
// on delivering. With no valid handle to end (the connection was replaced and the registration not
// bound again yet) it returns nil, having given the registration up all the same. A sub the client
// no longer holds -- one a later Subscribe replaced -- gives up and ends nothing, and returns nil.
// A bind of the registration in flight, a restore's, is waited for first, as registerSubscription
// does, so what it bound is the handle ended.
//
// While the client has no live connection it unsubscribes the handle instead, and so returns nil:
// an unsubscribe leaves the handle invalid at once, and there is nothing left to wait on. The test
// is Connected(), which is false for every status but CONNECTED, so a client whose connection is
// reconnecting, draining or closed takes this branch, not only one whose link has just dropped.
// The two cases differ because of what a drain begun while the link is down leaves behind. In
// nats.go v1.55.0, Conn.unsubscribe in drain mode keeps the subscription in the connection's list,
// starts checkDrained on a goroutine, and writes the UNSUB only when the connection is not
// reconnecting. checkDrained opens with a flush, which does not return until the connection is
// back; meanwhile doReconnect's resendSubscriptions sends a SUB for every subscription the
// connection still holds, the draining one among them. checkDrained then drops it from the client
// without ever writing an UNSUB, so the server goes on reporting the durable push-bound, to a
// client that delivers nothing, for the life of that connection, and no other process can take the
// durable over. An unsubscribe drops the subscription from the connection's list at once, so the
// reconnect's resend does not find it, and the UNSUB it would have written is not needed: the
// server released that interest with the connection that dropped. Dispatch's delivery intake gives
// its subscription up exactly when its link is down, which is why this is the rule rather than a
// caller's choice.
//
// A drain begun on a live link leaves the same thing behind when the link drops before that drain
// has ended, which is a window of its own: checkDrained holds the draining subscription in the
// connection's list for its flush's round trip and then passes of 100 ms, until the handler has
// taken what was buffered. The drop itself releases that flush (processOpError clears the pending
// flush calls), so what holds the window open past it is a handler still inside a delivery, which
// is what a drain is for. So the drain is watched (watchDrain): at the first connection event after
// which the connection no longer reads the session the drain began in, while the handle is still
// valid, the watch unsubscribes it, and the resend finds nothing to send. The watch's first event
// is taken (ConnectionChanged) before the connection's state is read below, which is that method's
// contract, so a drop between the read and the drain wakes the watch rather than being missed by
// it. The returned handle keeps its meaning: a caller waiting for the drain's end waits for the
// handle to turn invalid, which is what an unsubscribe by the watch leaves it. What the handler had
// not yet been handed is dropped with the drain, which is the price of leaving the durable free:
// those deliveries were buffered against a link that is gone, and the server redelivers them to
// whoever binds the durable next.
func (c *Client) DrainSubscription(sub *nats.Subscription) (*nats.Subscription, error) {
	if sub == nil {
		return nil, nil
	}
	c.subscriptionsMu.Lock()
	subscription := &c.subscriptions[jetStreamSubscription]
	c.awaitBindLocked(subscription)
	if subscription.subscribed != sub {
		c.subscriptionsMu.Unlock()
		return nil, nil
	}
	active := subscription.active
	*subscription = recoverableSubscription{transport: jetStreamSubscription}
	c.subscriptionsMu.Unlock()
	if active == nil || !active.IsValid() {
		return nil, nil
	}
	// Taken before the state it guards is read, so that an event between the two still wakes the
	// watch below.
	changed := c.ConnectionChanged()
	conn := c.Connection()
	if conn == nil || conn.Status() != nats.CONNECTED {
		if err := active.Unsubscribe(); err != nil {
			return nil, err
		}
		return nil, nil
	}
	reconnects := reconnectsOf(conn)
	if err := active.Drain(); err != nil {
		return nil, err
	}
	go c.watchDrain(active, conn, reconnects, changed)
	return active, nil
}

// drainWatchStep is how long watchDrain goes without reading the drained handle again. nats.go
// reports a drain's end only by the handle turning invalid, so the watch has nothing to wait on
// and polls; the step costs it one timer wakeup per 10 ms of the drain, which checkDrained itself
// holds to its flush's round trip plus passes of 100 ms.
const drainWatchStep = 10 * time.Millisecond

// watchDrain turns the drain DrainSubscription (or releaseAttempt) began on a live link into an
// unsubscribe once that link has dropped or reconnected, while the handle is still valid: a drain
// still in the connection's subscription list when a reconnect lands is re-sent by
// resendSubscriptions and then dropped by checkDrained with no UNSUB ever written, which is what
// DrainSubscription's doc describes. An unsubscribe takes the subscription out of that list, so the
// resend finds nothing. changed is the channel taken before the caller read conn's state, so a
// drop between that read and the drain wakes the watch too. With one NATS URL there is room for
// it: doReconnect queues the disconnect callback this channel reports and then waits a full
// ReconnectWait (1 s) before the resend.
//
// The session the drain began in is conn read CONNECTED with reconnects as its count, both read
// after changed was taken and before the drain. A wake does not by itself say that session ended:
// nats.go queues a reconnect's callback, which reports the event (queueReconnect), under the
// connection's lock and runs it later on its callback goroutine, so a flush that waited for that
// lock can return, and a drain begin, on the reconnected session before the callback has run. The
// event it then reports is that reconnect, one the drain began after, and an unsubscribe there
// would drop what the session delivered to the drain. So at each wake the watch takes the next
// channel first and then reads conn's status and then its count, in sendCore's order: it
// unsubscribes when conn no longer reads CONNECTED or its count has moved, and goes on watching
// otherwise. nats.go counts a reconnect and re-sends the subscriptions under one hold of the
// connection's lock, so a resend the drain is in shows as a moved count; a connection the client
// replaced is closed, so it no longer reads CONNECTED.
//
// The watch ends with the drain, so it is never a goroutine parked for the life of the process.
// The drain always ends: checkDrained opens with nc.Flush(), which carries the client's flush
// timeout (10 s in nats.go v1.55.0) and so returns whether or not the link came back, and its loop
// then ends at the first pass where the handler has taken what was buffered, or the subscription
// or the connection is closed -- each of which leaves the handle invalid, which the watch reads at
// its next step. An unsubscribe here ends it too: checkDrained's next pass finds the subscription
// closed. For a consumer the library created, that unsubscribe deletes it, as the drain's own end
// would have, and checkDrained's pass then asks for a delete the server answers not found, which
// reaches the async error callback; Dispatch's intakes bind durables they add themselves, which
// nats.go deletes for neither.
func (c *Client) watchDrain(active *nats.Subscription, conn *nats.Conn, reconnects uint64, changed <-chan struct{}) {
	step := time.NewTicker(drainWatchStep)
	defer step.Stop()
	for {
		select {
		case <-changed:
			changed = c.ConnectionChanged()
			if conn.Status() == nats.CONNECTED && reconnectsOf(conn) == reconnects {
				continue
			}
			if active.IsValid() {
				// Its error would be the handle's own end -- the drain ended between the read and
				// here, or the connection closed under it -- which is all this watch waits for.
				_ = active.Unsubscribe()
			}
			return
		case <-step.C:
			if !active.IsValid() {
				return
			}
		}
	}
}

// ReleaseFailed gives up the JetStream registration a Subscribe on subject left behind when its own
// bind failed, so that no reconnect or recovery binds it. A caller that gives up on a subscription
// it could not bind calls it: the client binds the registration on its next connection otherwise,
// and hands the handler deliveries its caller no longer takes. A bind of the registration in flight
// is waited for first, as DrainSubscription does, and a handle a restore bound for it meanwhile is
// unsubscribed. It gives up nothing else: not a registration whose Subscribe's own bind succeeded
// (a later Subscribe's), nor one on another subject, which refused the call (ErrSubscriptionHeld).
func (c *Client) ReleaseFailed(subject string) {
	c.subscriptionsMu.Lock()
	subscription := &c.subscriptions[jetStreamSubscription]
	c.awaitBindLocked(subscription)
	if subscription.handler == nil || subscription.subject != subject || subscription.subscribed != nil {
		c.subscriptionsMu.Unlock()
		return
	}
	rebound := subscription.active
	*subscription = recoverableSubscription{transport: jetStreamSubscription}
	c.subscriptionsMu.Unlock()
	if rebound != nil {
		_ = rebound.Unsubscribe()
	}
}

// awaitBindLocked waits until no bind of the registration s holds is in flight. It is called with
// subscriptionsMu held and returns with it held; the lock is let go while it waits, so a bind that
// ends while it waits may have changed s, and another may have started, which it waits for too.
func (c *Client) awaitBindLocked(s *recoverableSubscription) {
	for s.binding != nil {
		inFlight := s.binding
		c.subscriptionsMu.Unlock()
		<-inFlight
		c.subscriptionsMu.Lock()
	}
}

// describeSubscription names a subscription in ErrSubscriptionHeld's error: its subject, and its
// queue group when it has one.
func describeSubscription(subject, queue string) string {
	if queue == "" {
		return fmt.Sprintf("%q", subject)
	}
	return fmt.Sprintf("%q in queue group %q", subject, queue)
}

// bind subscribes registration's handler, through js for a JetStream subscription and on conn for
// a core one. It is the request to the server, so no lock of the client's is held across it.
func bind(registration recoverableSubscription, conn *nats.Conn, js nats.JetStreamContext) (*nats.Subscription, error) {
	if registration.transport == jetStreamSubscription {
		return js.Subscribe(registration.subject, registration.handler, registration.opts...)
	}
	var sub *nats.Subscription
	var err error
	if registration.queue == "" {
		sub, err = conn.Subscribe(registration.subject, registration.handler)
	} else {
		sub, err = conn.QueueSubscribe(registration.subject, registration.queue, registration.handler)
	}
	if err != nil || registration.pendingMsgs == 0 {
		return sub, err
	}
	if err := sub.SetPendingLimits(registration.pendingMsgs, registration.pendingBytes); err != nil {
		_ = sub.Unsubscribe()
		return nil, err
	}
	return sub, nil
}

// endBind ends the bind in flight of the registration subscription holds. A bind that ends during
// Drain's collection installs for the next pass; after that collection it drains itself. A Close
// never installs a bind that finishes after it stopped the client. returned is set for the bind of
// a Subscribe, whose handle it returns: only that one is installed as the registration's subscribed.
func (c *Client) endBind(subscription *recoverableSubscription, sub *nats.Subscription, err error, returned bool) error {
	c.subscriptionsMu.Lock()
	close(subscription.binding)
	subscription.binding = nil
	mode := c.stopMode
	if err == nil && (mode == clientRunning || mode == clientDraining) {
		subscription.active = sub
		if returned {
			subscription.subscribed = sub
		}
	}
	c.subscriptionsMu.Unlock()

	if err != nil {
		return err
	}
	switch mode {
	case clientDrainCollected:
		_ = sub.Drain()
		return errStopped
	case clientClosed:
		_ = sub.Unsubscribe()
		return errStopped
	}
	return nil
}

// SubOK reports whether the durable listener subscription is active on a live connection.
func (c *Client) SubOK() bool {
	return c.subscriptionOK(jetStreamSubscription)
}

// CoreSubOK reports whether the client's core subscription is active on a live connection and the
// server has not refused it. It reads the subscription the client holds now, not the handle
// SubscribeCore returned: a recovery onto a connection dialed to replace a closed one binds a
// replacement, and the returned handle stays invalid for good. A subscription the server refused
// stays valid in nats.go, which only records the refusal, and one it re-sends on a reconnect in
// place is refused again by a server that took the grant away during the outage, so the refusal
// is read from the server's own report of it (onAsyncError) until the subscription is sent again.
func (c *Client) CoreSubOK() bool {
	return c.subscriptionOK(coreSubscription)
}

// ResendRefusedCore sends the client's core subscription to the server again when the server has
// refused it on the connection the client holds and that connection is connected. Nothing else
// does. A reload of the server's configuration that takes the grant away revokes the subscription
// and keeps the connection, and a later reload that gives the grant back does not restore it: the
// server keeps no record of a subscription it refused, and nats.go sends a subscription again only
// when it reconnects. Without a new send the subscription stays refused for the life of the
// connection, whatever grant the server holds now.
//
// It sends the subscription in each queue group of coreQueues in turn, or in the registration's
// own when the client has none, and waits for the server's answer to each one (sendCore). It
// stops at the first group the server accepts. The new subscription replaces the refused one,
// which it then unsubscribes; the server holds no subscription under that sid, so it ignores the
// UNSUB. Each subscription the server refused is unsubscribed at once. When no group accepts it,
// the refused subscription the client held stays the one it holds, in its own queue group, so a
// reconnect sends that one again, as nats.go sends every subscription the connection holds: a
// refused attempt in another group left in its place would move the lane to that group for good.
// The mark stays set until the server has accepted a send, so CoreSubOK never reads true for a
// subscription the server refuses. A send whose answer does not come back leaves the refused
// subscription in place. So does every attempt that leaves the session of the connection this
// method read at its start, whichever group it was in (sendCore, errSendSuperseded): a verdict
// counts only from an attempt that began and ended inside that session. The reconnect sent the
// refused subscription again, and the new server's answer to it decides.
//
// It sends nothing in four cases. While a bind of the registration is in flight, that bind sends
// the subscription again itself. While the refused subscription still holds messages that the
// server delivered before the revocation, the unsubscribe would drop them, and its handler takes
// them first. On a connection that is not connected, the reconnect sends every subscription again.
// And when the refusal is of an earlier session of the connection (sentOn, sentReconnects):
// nats.go has reconnected and sent the subscription again, and countConnectionEvent has not run
// yet.
func (c *Client) ResendRefusedCore() error {
	c.mu.Lock()
	conn, js := c.Conn, c.js
	// The status is read before the reconnect count: nats.go counts a reconnect before it reads
	// CONNECTED again, so a reconnect between the two reads changes the count and refuses the
	// send, where the other order could pair the new session's status with the old one's count.
	connected := conn != nil && conn.Status() == nats.CONNECTED
	reconnects := reconnectsOf(conn)
	c.subscriptionsMu.Lock()
	subscription := &c.subscriptions[coreSubscription]
	refused := subscription.active
	send := !c.stopped() && connected && subscription.refused &&
		subscription.binding == nil && refused != nil && refused.IsValid() &&
		subscription.sentOn == conn && subscription.sentReconnects == reconnects
	if send {
		pending, _, err := refused.Pending()
		send = err == nil && pending == 0
	}
	if !send {
		c.subscriptionsMu.Unlock()
		c.mu.Unlock()
		return nil
	}
	subscription.binding = make(chan struct{})
	registration := *subscription
	c.subscriptionsMu.Unlock()
	c.mu.Unlock()

	queues := c.coreQueues
	if len(queues) == 0 {
		queues = []string{registration.queue}
	}
	var (
		sub      *nats.Subscription
		queue    string
		accepted bool
		err      error
	)
	for _, queue = range queues {
		if sub != nil {
			// The server refused the subscription in the previous group.
			_ = sub.Unsubscribe()
		}
		attempt := registration
		attempt.queue = queue
		// Every attempt is measured against the session read above, not one of its own: a
		// reconnect between two groups' attempts would otherwise let the machine's group be tried,
		// and kept, on a new server that may accept the shared group the client held.
		if sub, accepted, err = c.sendCore(attempt, conn, js, reconnects); err != nil || accepted {
			break
		}
	}
	if err == nil && !accepted {
		// No group accepted it: the last refused attempt is dropped like the others, and the
		// refused subscription the client held stays in place, still marked.
		_ = sub.Unsubscribe()
		sub, err = nil, errNoQueueAccepted
	}
	if err == nil {
		// The registration takes the accepted subscription's queue group before endBind installs
		// it, so a refusal of it after a reconnect in between names the queue group the
		// registration holds and is marked (onAsyncError). Should endBind then install nothing, the
		// client is stopped, and no refusal is read again.
		c.subscriptionsMu.Lock()
		subscription.queue = queue
		c.subscriptionsMu.Unlock()
	}
	if err := c.endBind(subscription, sub, err, false); err != nil {
		// No group accepted it, or a reconnect overtook the send (errSendSuperseded): the refused
		// subscription the client held stays in place, and so does its mark. After a reconnect,
		// nats.go has sent that subscription again and countConnectionEvent has cleared the mark,
		// so the new server's answer to it decides, as for any reconnect.
		if errors.Is(err, errNoQueueAccepted) || errors.Is(err, errSendSuperseded) {
			return nil
		}
		// A send that failed leaves the refused subscription as the one the client holds, still
		// marked. A bind that ended after Drain or Close stopped the client leaves both to them.
		return err
	}
	c.mu.Lock()
	c.subscriptionsMu.Lock()
	if subscription.active == sub {
		// A reconnect during the send has cleared the mark (countConnectionEvent), and the new
		// server's answer to the subscriptions nats.go sent it again is the one that counts.
		if c.Conn == conn && reconnectsOf(conn) == reconnects {
			subscription.refused = false
		}
	}
	c.subscriptionsMu.Unlock()
	c.mu.Unlock()
	if queue != registration.queue {
		c.log().Warn("envoy nats core subscription sent again in another queue group, since the server refused it in its own",
			slog.String("name", c.name),
			slog.String("subject", registration.subject),
			slog.String("queue", queue),
			slog.String("refused_queue", registration.queue))
	}
	// The new subscription is the one the client holds now. The unsubscribe can only fail on a
	// connection that closed meanwhile, which the recovery replaces with every subscription bound.
	_ = refused.Unsubscribe()
	return nil
}

// coreSendAnswerWait bounds sendCore's wait for the server's answer to a subscription it sends.
const coreSendAnswerWait = 2 * time.Second

// errNoQueueAccepted is how ResendRefusedCore ends a bind no queue group accepted: it installs
// nothing, so the refused subscription the client held stays in place. It never leaves that method.
var errNoQueueAccepted = errors.New("bus: the server accepted the core subscription in no queue group")

// errSendSuperseded is sendCore's error for a send that left the session of the connection it
// was measured against: the connection did not read CONNECTED and that session's reconnect count
// as the send began, or no longer did once the server's answer was read. It never leaves
// ResendRefusedCore.
var errSendSuperseded = errors.New("bus: the connection reconnected during the core subscription's send")

// sendCore binds registration on conn and waits, within coreSendAnswerWait, until the server has
// read the subscription, and reports whether it accepted it. The server answers a flush only after
// every line the client sent before it, and nats.go records a refusal as the connection's last
// error as it reads the -ERR (processTransientError), before the PONG that ends the flush. So the
// server accepted the subscription when that error is still the one the connection held before
// the bind (sameError); any other error, a refusal among them, counts as not accepted. A flush
// that fails leaves the answer unknown: the subscription is released (releaseAttempt) and the
// failure returned.
//
// That comparison holds only within one session of the connection, since nats.go sets the last
// error anew within a reconnect: to nil as the reconnect begins (doReconnect), to nil after each
// failed attempt, and to the handshake's result once an attempt connects. Compared across that, a
// refusal before and nil after counts as refused a subscription the new server accepted, and nil
// before and nil after counts as accepted an answer no server gave in the session the client
// keeps. A flush begun while the connection reconnects waits in the reconnect buffer and succeeds
// on the new server, and a drop after the flush returned clears the error with the count still
// unchanged, so neither the flush nor the count alone catches a reconnect. So the whole send must
// stay inside the session ResendRefusedCore read at its start, reconnects: the connection reads
// CONNECTED and that count both before the bind and after the answer is read. The status is read
// before the count each time. nats.go turns a connection RECONNECTING before it clears the error,
// and counts a reconnect once a dial succeeds, before the connection reads CONNECTED again; so a
// connection that dropped reads RECONNECTING until a dial succeeds, and one that reconnected reads
// a higher count. A send outside the session ends with errSendSuperseded and its subscription
// released, and leaves the subscription the client held, which a reconnect sends again, to the
// new server's answer.
func (c *Client) sendCore(registration recoverableSubscription, conn *nats.Conn, js nats.JetStreamContext, reconnects uint64) (*nats.Subscription, bool, error) {
	if conn.Status() != nats.CONNECTED || reconnectsOf(conn) != reconnects {
		return nil, false, errSendSuperseded
	}
	before := conn.LastError()
	sub, err := bind(registration, conn, js)
	if err != nil {
		return nil, false, err
	}
	if hook := c.beforeCoreSendFlush; hook != nil {
		hook()
	}
	if err := conn.FlushTimeout(coreSendAnswerWait); err != nil {
		c.releaseAttempt(conn, sub)
		return nil, false, err
	}
	if hook := c.afterCoreSendFlush; hook != nil {
		hook()
	}
	after := conn.LastError()
	if conn.Status() != nats.CONNECTED || reconnectsOf(conn) != reconnects {
		c.releaseAttempt(conn, sub)
		return nil, false, errSendSuperseded
	}
	return sub, sameError(after, before), nil
}

// releaseAttempt ends a subscription sendCore made and gives no verdict on, which a server may have
// accepted and delivered to: a reconnect sends it again with every other subscription, and the new
// server may accept it. On a connection that reads CONNECTED it drains it: nats.go sends the UNSUB
// at once and hands the messages the subscription holds to its handler before it removes it, where
// Unsubscribe would drop them. A drain keeps the subscription in nats.go's set until the handler
// has taken what it holds, and a reconnect in that time sends it again, after which checkDrained
// removes it with no UNSUB ever written (resendSubscriptions, checkDrained). That would leave the
// server a member of the queue group that the client no longer reads, taking a share of the
// group's messages. So the drain is watched, as DrainSubscription's is (watchDrain): once the
// connection no longer reads the session the drain began in, while the subscription is still
// valid, the watch unsubscribes it, and the reconnect's resend finds nothing to send. The watch's
// first event is taken (ConnectionChanged) before the status is read, so a drop between the read
// and the drain wakes the watch too; the count is read after the status, and both before the
// drain, as sendCore reads them. On a connection that does not read CONNECTED it unsubscribes it
// at once, for the same reason. Either way, the messages it still holds when it is unsubscribed
// are lost with the session that delivered them.
func (c *Client) releaseAttempt(conn *nats.Conn, sub *nats.Subscription) {
	changed := c.ConnectionChanged()
	if conn.Status() != nats.CONNECTED {
		_ = sub.Unsubscribe()
		return
	}
	reconnects := reconnectsOf(conn)
	if err := sub.Drain(); err != nil {
		_ = sub.Unsubscribe()
		return
	}
	go c.watchDrain(sub, conn, reconnects, changed)
}

// reconnectsOf is conn's reconnect count, 0 for no connection: the session of a subscription's
// send (recoverableSubscription.sentReconnects).
func reconnectsOf(conn *nats.Conn) uint64 {
	if conn == nil {
		return 0
	}
	return conn.Stats().Reconnects
}

func (c *Client) subscriptionOK(transport subscriptionTransport) bool {
	connOK := c.connOpen()
	c.subscriptionsMu.Lock()
	subscription := &c.subscriptions[transport]
	subOK := subscription.active != nil && subscription.active.IsValid() && !subscription.refused
	c.subscriptionsMu.Unlock()
	return connOK && subOK
}

// connOpen reports whether the client holds a connection nats.go has not closed. It reads the
// connection under the client's lock and its status with that lock released: the status read
// waits for nats.go's connection lock, which a reconnect's handshake holds, and no lock of the
// client's is held across it. SubOK and CoreSubOK read it for a /healthz answer, and a recovery
// reads it each pass (subscriptionsHealthy).
func (c *Client) connOpen() bool {
	conn := c.Connection()
	return conn != nil && conn.Status() != nats.CLOSED
}

// subscriptionRefusal reads the server's refusal of a subscription: the subject, the queue group
// when there is one, and the sid when the refusal is a configuration reload's revocation of a
// subscription it had accepted. A refusal of a subscription the client sent reads `Permissions
// Violation for Subscription to "<subject>" using queue "<queue>"` (nats-server v2.15.1
// client.go:5915-5919); a revocation reads `Permissions Violation for Subscription to "<subject>"
// (sid "<sid>")`, with `using queue "<queue>"` before the sid when the subscription has one
// (client.go:6268-6271; nats-server before v2.15.0 named no queue group in a revocation at all).
// The server writes each name with %q, so each is matched as a whole Go-quoted string, escapes
// included, and unquoted before it is compared: a name holding a double quote or a backslash
// reaches the text escaped. nats.go's own reading (permissionsRe and permissionsQueueRe, nats.go
// v1.55.0 nats.go:4162-4182) keeps the escapes, so it compares unequal to such a name.
var subscriptionRefusal = regexp.MustCompile(`Subscription to ("(?:[^"\\]|\\.)*")(?: using queue ("(?:[^"\\]|\\.)*"))?(?: \(sid ("(?:[^"\\]|\\.)*")\))?`)

// onAsyncError is wired as the connection's async error callback, after the error is logged. A
// slow-consumer error is counted (SlowConsumers). A server's refusal of a publish is recorded under
// the subject it refused, for that publish to read (recordPublishDenial); its refusal of the
// client's core subscription marks it refused for CoreSubOK. Any other error, a refusal of another
// subscription among them, changes nothing, and so does one a connection the client has since
// replaced reports late.
//
// The publish case is here because the connection is where the server reports it: a denied publish
// is acknowledged by nothing, and nats.go keeps one last error per connection, so a publish window
// that sent several denied subjects at once leaves only the last of their violations in that slot.
// The record keeps each under its own subject instead, so every denied send of such a window is
// answered its own denial (window.acknowledged).
//
// A refusal of a subscription the client sent names its subject and, when it has one, its queue
// group, and both must be the core registration's. A reload's revocation names the subject, the
// sid, and from v2.15.0 the queue group, so a revocation that names none is identified by its
// subject alone: the client holds one core subscription, and nats.go itself leaves that refusal
// unrecorded on a queue subscription and the subscription valid, though the server has removed it.
//
// The mark cannot outlive the refusal: nats.go queues the reconnect callback, which clears it
// (countConnectionEvent, on the callback goroutine, before the event's own work is queued),
// before any refusal of the subscriptions it re-sent, since it holds the connection's lock from
// the re-send until that callback is queued and reads the server's -ERR only under that lock,
// and both callbacks run in order on one goroutine. c.mu is held across the
// mark so a replacement connection cannot be installed between the check and the mark.
func (c *Client) onAsyncError(nc *nats.Conn, err error) {
	if errors.Is(err, nats.ErrSlowConsumer) {
		c.slowConsumers.Add(1)
		return
	}
	if errors.Is(err, nats.ErrPermissionViolation) && c.recordPublishDenial(nc, err) {
		return
	}
	refusal, ok := readSubscriptionRefusal(err)
	if !ok {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if nc != c.Conn {
		return
	}
	c.subscriptionsMu.Lock()
	defer c.subscriptionsMu.Unlock()
	core := &c.subscriptions[coreSubscription]
	if core.handler != nil && core.subject == refusal.subject && (refusal.revoked || core.queue == refusal.queue) {
		core.refused = true
	}
}

// SlowConsumers is how many slow-consumer errors the client's connections have reported: one each
// time a subscription fell past its pending limits and nats.go began dropping its messages. The
// role lane's limits are set far above any backlog its handler can build (ConnectRoleLane), so it
// reports one only under a flood no measured load comes near.
func (c *Client) SlowConsumers() uint64 {
	return c.slowConsumers.Load()
}

// subscriptionRefusalText is a server's refusal of a subscription, read by readSubscriptionRefusal.
type subscriptionRefusalText struct {
	subject, queue string
	// revoked is set for a configuration reload's revocation, which names no queue group.
	revoked bool
}

// readSubscriptionRefusal reads err as the server's refusal of a subscription
// (subscriptionRefusal), reporting false for any other error.
func readSubscriptionRefusal(err error) (subscriptionRefusalText, bool) {
	if !errors.Is(err, nats.ErrPermissionViolation) {
		return subscriptionRefusalText{}, false
	}
	match := subscriptionRefusal.FindStringSubmatch(err.Error())
	if match == nil {
		return subscriptionRefusalText{}, false
	}
	subject, unquoteErr := strconv.Unquote(match[1])
	if unquoteErr != nil {
		return subscriptionRefusalText{}, false
	}
	queue := ""
	if match[2] != "" {
		if queue, unquoteErr = strconv.Unquote(match[2]); unquoteErr != nil {
			return subscriptionRefusalText{}, false
		}
	}
	return subscriptionRefusalText{subject: subject, queue: queue, revoked: match[2] == "" && match[3] != ""}, true
}

// SubSubject is the subject the subscription this client holds on the JetStream transport actually
// delivers on, which is what the listener compares against its durable consumer's configured
// DeliverSubject. The registration's own subject is useless for that: registerSubscription stores
// subject: "" for a nats.Bind registration (cmd/listener/durable.go binds with an empty subject),
// while the subscription nats.go returns carries the consumer's configured DeliverSubject —
// measured against a real server, sub.Subject equals info.Config.DeliverSubject for a nats.Bind
// push subscription. The empty string is the honest answer while the client is
// replacing the subscription it holds, and the listener reads it as unbound.
func (c *Client) SubSubject() string {
	c.subscriptionsMu.Lock()
	defer c.subscriptionsMu.Unlock()
	active := c.subscriptions[jetStreamSubscription].active
	if active == nil || !active.IsValid() {
		return ""
	}
	return active.Subject
}

// ErrSubscriptionHeld is what Subscribe and SubscribeCore return for a registration on another
// subject, or the same subject in another queue group, than the subscription the client already
// holds on that transport. The held subscription goes on delivering; a caller that needs another
// durable takes another Client.
var ErrSubscriptionHeld = errors.New("bus: client already holds a subscription of this transport")
