// The listener's check of whether a session's plugin still holds a NATS connection: the three
// words a send's answer gives for a session, and the one core request the send route and the
// session reads make for it, on the session's own relay subject.

package main

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/logging"
)

// The three words the send route's state gives for a session; GET
// /v1/registry/<session_id>?include=…,stopped gives the second. Connected is a session whose entry
// stands within the gone horizon and whose relay subject a subscriber holds - its probe was
// answered or met silence (probeSessionConnection) - one whose entry records no consumer delivery,
// one this listener could not ask about, and one with no such entry whose plugin answered its
// probe (pluginAnswers). Stopped is a session with no entry within the gone horizon that Envoy
// knows by its known-session record and whose probe met no responders or silence, or failed. A
// session whose entry stands is never stopped: one whose probe met no responders gets no state
// and recipient_state unresponsive, since its entry stands for a session that may only be stalled.
// no_receiver is a session whose probe passed but whose entry advertises no delivery mode, as a
// Claude Code terminal does while no mod is connected to it: the session runs, but nothing writes
// a message into its conversation now. None of the three is a session.State: StateOf, the reapers,
// role resolution and the session list never see them, and a session neither store knows is the
// 404 both routes answer.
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
// The probe and the sender stamp share one second of sendRequestBudget: the probe runs on a
// goroutine of its own while the route reads the stamp, each bounded at a second
// (senderStampReadTimeout), so a send that both stamps and probes spends one second on the pair
// rather than two, a send to a session known by its record alone, which is probed before its
// Legion hand-off is decided, among them. The budget is therefore 1 s for the target's read
// (sendSessionReadTimeout), 1 s for the stamp and the probe together, and 1.5 s for the publish.
const connectionProbeTimeout = 1 * time.Second

// relayProbe is what one probe of a session's relay subject heard (probeRelaySubject).
type relayProbe uint8

const (
	// relayAnswered: a subscriber replied, as a plugin of the session does.
	relayAnswered relayProbe = iota
	// relaySilent: the probe's bound ended with no reply.
	relaySilent
	// relayNoResponders: no subscription on this server's cluster holds the subject.
	relayNoResponders
	// relayFailed: the request failed any other way.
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
// subject, which is what a plugin whose connection closed leaves. The end of the probe's bound or
// of ctx with no reply is relaySilent, which a subscriber that holds the subject and is no session
// leaves: an operator's natstail on notifications.>, say, passes the probe over unanswered and
// uncounted. Every other error is relayFailed: a publish this listener's own grant denies
// (bus.ErrPublishDenied) and a connection that is reconnecting say something about this listener,
// not about the session.
//
// A route passes the listener's clock (listenerDeps.clk), so a test that hands the listener a
// clocktest.Fake moves the probe's bound past its second rather than waiting it out. A fake's
// context reports its parent's deadline and none of its own, and RequestCore bounds a ctx that
// reports none by a wait of its own on the wall clock (storedMessageWait), which this probe reads
// as silence too; such a test gives ctx a parent that reports a deadline.
func probeRelaySubject(ctx context.Context, c clock.Clock, client *bus.Client, sessionID string) (relayProbe, error) {
	probeCtx, cancel := c.WithTimeout(ctx, sendRequestBound(connectionProbeTimeout))
	defer cancel()
	reply := bus.SessionReplySubject(client.Connection().NewInbox(), sessionID)
	_, err := client.RequestCore(probeCtx, bus.DeliverSubject(sessionID), reply, nats.Header{bus.ConnectionProbeHeader: []string{"1"}})
	switch {
	case err == nil:
		return relayAnswered, nil
	case errors.Is(err, context.DeadlineExceeded):
		return relaySilent, nil
	case errors.Is(err, nats.ErrNoResponders):
		return relayNoResponders, nil
	default:
		return relayFailed, err
	}
}

// probeSessionConnection is the probe of a session whose entry stands within the gone horizon and
// records consumer delivery (probeRelaySubject), read as whether the session is connected: only
// no responders is not. Silence is connected, since a subscriber that holds the subject and is no
// session answers nothing while the entry says the session runs, and so is a probe that failed,
// logged at WARN: a listener that cannot ask must not call every session of the deployment
// unresponsive.
func probeSessionConnection(ctx context.Context, c clock.Clock, client *bus.Client, sessionID string, logger *logging.Logger) bool {
	heard, err := probeRelaySubject(ctx, c, client, sessionID)
	if heard == relayFailed {
		logger.Warn("listener connection probe did not complete; the session counts as connected",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
	}
	return heard != relayNoResponders
}

// pluginAnswers is the probe of a session with no entry within the gone horizon
// (probeRelaySubject), read as whether a plugin of it runs: only a reply counts. Silence does not,
// since a subscriber that holds the subject and is no session answers nothing, and that must not
// keep a dead session from its stopped answer, its Legion hand-off and its wake; nor does a probe
// that failed, which leaves the session as this listener would answer it with no probe.
func pluginAnswers(ctx context.Context, c clock.Clock, client *bus.Client, sessionID string) bool {
	heard, _ := probeRelaySubject(ctx, c, client, sessionID)
	return heard == relayAnswered
}
