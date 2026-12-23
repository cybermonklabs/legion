// The listener's check of whether a session's plugin still holds a NATS connection: the three
// words a send's answer gives for a session, and the one core request the routes and the durable
// make for it, on the session's own relay subject. What a route makes of the probe is the rule in
// session_reading.go.

package main

import (
	"context"
	"errors"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
)

// The three words the send route's state gives for a session (sessionVerdict.state); GET
// /v1/registry/<session_id>?include=…,stopped gives the second. None of the three is a
// session.State: StateOf, the reapers, role resolution and every claim never see them, and a
// session neither store knows is the 404 both routes answer.
const (
	sessionStateConnected  = "connected"
	sessionStateStopped    = "stopped"
	sessionStateNoReceiver = "no_receiver"
)

// connectionProbeTimeout bounds the one core request the routes make on a session's relay
// subject. A second is the whole wait: a plugin holding the subscription answers from memory in
// well under it, and silence through it decides nothing that a reply or a no-responders answer
// does not decide at once.
//
// The send route's probe and its sender stamp share one second of sendRequestBudget
// (stampWhileProbing): the probe runs on a goroutine of its own while the route reads the stamp,
// each bounded at a second (senderStampReadTimeout), so a send that both stamps and probes spends
// one second on the pair rather than two, a send to a session known by its record alone, which is
// probed before its Legion hand-off is decided, among them. The budget is therefore 1 s for the
// target's read (sendSessionReadTimeout), 1 s for the stamp and the probe together, and 1.5 s for
// the publish.
const connectionProbeTimeout = 1 * time.Second

// relayProbe is what one probe of a session's relay subject heard (probeRelaySubject), or
// relayUnprobed where none was sent.
type relayProbe uint8

const (
	// relayUnprobed: no probe was sent.
	relayUnprobed relayProbe = iota
	// relayAnswered: a subscriber replied, as a plugin of the session does.
	relayAnswered
	// relaySilent: the probe's own bound ended with no reply.
	relaySilent
	// relayNoResponders: no subscription on this server's cluster holds the subject.
	relayNoResponders
	// relayFailed: the request failed any other way, or its caller's context ended before the
	// probe's own bound did.
	relayFailed
)

// probeRelaySubject asks once whether anything subscribes sessionID's relay subject
// (bus.DeliverSubject), the subject both plugins subscribe before they register and on which the
// session's owning listener relays its consumer's messages, and reports what it heard, with the
// error of a probe that failed. The request is one core NATS request bounded by
// connectionProbeTimeout on c within ctx (bus.Client.RequestCore), carrying
// bus.ConnectionProbeHeader and no body, on a reply subject of its own that names the session
// (bus.SessionReplySubject under a new inbox of the client's connection, which an edge listener
// names under its machine's prefix), so its answer never reaches the relay's reply handler, and a
// session on its own grant (natsgrant.Session), which publishes bus.SessionReplies, its replies
// under its own id alone, in place of every _INBOX. subject, answers it.
//
// A reply is relayAnswered: a plugin answers done, and so does each stand-in for a session in the
// tests, the load test and the end-to-end scripts. NATS's no-responders status
// (nats.ErrNoResponders) is relayNoResponders: no subscription on this server's cluster holds the
// subject, which is what a plugin whose connection closed leaves. The end of the probe's own bound
// with no reply is relaySilent, which a subscriber that holds the subject and is no session
// leaves: an operator's natstail on notifications.>, say, passes the probe over unanswered and
// uncounted. Every other error is relayFailed: a publish this listener's own grant denies
// (bus.ErrPublishDenied) and a connection that is reconnecting say something about this listener,
// not about the session, and so does a ctx that ended before the probe's second did, which heard
// too little to call anything silent. A probe made while the connection reconnects ends at its
// own bound with nothing sent, under an error that names that bound too (bus.ErrReconnecting
// beside context.DeadlineExceeded), so the reconnect is read before silence is.
//
// A route passes the listener's clock (listenerDeps.clk), so a test that hands the listener a
// clocktest.Fake moves the probe's bound past its second rather than waiting it out. A fake's
// context reports its parent's deadline and none of its own, and RequestCore bounds a ctx that
// reports none by a wait of its own on the wall clock (storedMessageWait), which this probe reads
// as silence too; such a test gives ctx a parent that reports a deadline.
//
// request sends the probe, client.RequestCore where it is nil, which it is on every listener.
func probeRelaySubject(ctx context.Context, c clock.Clock, client *bus.Client, request coreRequest, sessionID string) (relayProbe, error) {
	if request == nil {
		request = client.RequestCore
	}
	probeCtx, cancel := c.WithTimeout(ctx, sendRequestBound(connectionProbeTimeout))
	defer cancel()
	reply := bus.SessionReplySubject(client.Connection().NewInbox(), sessionID)
	_, err := request(probeCtx, bus.DeliverSubject(sessionID), reply, nats.Header{bus.ConnectionProbeHeader: []string{"1"}})
	switch {
	case err == nil:
		return relayAnswered, nil
	case errors.Is(err, nats.ErrNoResponders):
		return relayNoResponders, nil
	case errors.Is(err, bus.ErrReconnecting):
		return relayFailed, err
	case errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil:
		return relaySilent, nil
	default:
		return relayFailed, err
	}
}

// coreRequest is the request a connection probe sends, in bus.Client.RequestCore's shape. A test
// hands one to listenerDeps.probeRequest or listenerDeliveryHandlerConfig.probeRequest to fail a
// probe a way a live connection cannot be made to on cue: a reconnect that begins after a route's
// other reads and before its probe.
type coreRequest func(ctx context.Context, subject, reply string, header nats.Header) (*nats.Msg, error)

// stampWhileProbing probes recipient's relay subject (probeRelaySubject) on a goroutine of its own
// while it stamps item with its sender's registration (senderStamp of stampSession), so the pair
// spend the one second they share of the send's budget (connectionProbeTimeout), and reports what
// the probe heard.
func stampWhileProbing(ctx context.Context, d *listenerDeps, recipient, stampSession string, item *contracts.Envelope) (relayProbe, error) {
	type probed struct {
		heard relayProbe
		err   error
	}
	done := make(chan probed, 1)
	go func() {
		heard, err := probeRelaySubject(ctx, d.clk(), d.client, d.probeRequest, recipient)
		done <- probed{heard, err}
	}()
	item.Sender = senderStamp(ctx, d.clk(), d.registry, d.sessions, stampSession)
	result := <-done
	return result.heard, result.err
}
