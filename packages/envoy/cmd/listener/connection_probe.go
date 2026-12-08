// The listener's check of whether a session's plugin still holds a NATS connection: the three
// words a send's answer gives for a session, and the one core request the send route makes for
// it, on the session's own relay subject.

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
	"github.com/sjawhar/envoy/internal/session"
)

// The three words the send route's state gives for a session; GET
// /v1/registry/<session_id>?include=…,stopped gives the second. Connected is a session whose relay
// subject a subscriber holds - its probe was answered or met silence - one whose entry records no
// consumer delivery, and one this listener could not ask about; stopped is a session Envoy knows
// whose relay subject nobody holds, or one it knows only by its known-session record. no_receiver
// is a session whose probe passed but whose entry advertises no delivery mode, as a Claude Code
// terminal does while no mod is connected to it: the session runs, but nothing writes a message
// into its conversation now. None of the three is a session.State: StateOf, the reapers, role
// resolution and the session list never see them, and a session neither store knows is the 404
// both routes answer.
const (
	sessionStateConnected  = "connected"
	sessionStateStopped    = "stopped"
	sessionStateNoReceiver = "no_receiver"
)

// connectionProbeTimeout bounds the one core request the send route makes on a target's relay
// subject. A second is the whole wait: a plugin holding the subscription answers from memory in
// well under it, and silence through it reads connected, so the wait decides nothing that a
// no-responders answer does not decide at once.
//
// The probe and the sender stamp share one second of sendRequestBudget: the probe runs on a
// goroutine of its own while the route reads the stamp, each bounded at a second
// (senderStampReadTimeout), so a send that both stamps and probes spends one second on the pair
// rather than two. The budget is therefore 1 s for the target's read (sendSessionReadTimeout), 1 s
// for the stamp and the probe together, and 1.5 s for the publish.
const connectionProbeTimeout = 1 * time.Second

// probeSessionConnection asks whether anything subscribes sessionID's relay subject, the subject
// both plugins subscribe before they register and on which the session's owning listener relays
// its consumer's messages, and reports whether the session is connected. The relay subject and the
// reply subject are spelled from entry, the session's record (deliverySubjectOf, replySubjectOf):
// an edge-bound session's are its agent token's, which its edge connection holds. The request is
// one core NATS request bounded by connectionProbeTimeout on c within ctx
// (bus.Client.RequestCore), carrying bus.ConnectionProbeHeader and no body, on a reply subject of
// its own that names the session (under a new inbox of the client's connection), so its answer
// never reaches the relay's reply handler, and a session on its own grant (natsgrant.Session),
// which publishes bus.SessionReplies, its replies under its own id alone, in place of every
// _INBOX. subject, answers it. An edge-bound session's probe is answered by nobody: the edge's
// relay socket drops every probe (relaySocket.forward), and the subscription of the session's edge
// connection, which holds the relay subject, is what reads as connected (a second of silence,
// below).
//
// Only NATS's no-responders status (nats.ErrNoResponders) is stopped: no subscription on this
// server's cluster holds the subject, which is what a plugin whose connection closed leaves. A
// reply is connected - a plugin answers done, and so does each stand-in for a session in the
// tests, the load test and the end-to-end scripts - and so is a second of silence, which a
// subscriber that holds the subject and is no session leaves: an operator's natstail on
// notifications.>, say, passes the probe over unanswered and uncounted. Every other error is
// connected too, and logged: a publish this listener's own grant denies (bus.ErrPublishDenied) and
// a connection that is reconnecting say something about this listener, not about the session, and
// a listener that cannot ask must not call every session of the deployment stopped.
//
// The send route passes the listener's clock (listenerDeps.clk), so a test that hands the
// listener a clocktest.Fake moves the probe's bound past its second rather than waiting it out.
// A fake's context reports its parent's deadline and none of its own, and RequestCore bounds a
// ctx that reports none by a wait of its own on the wall clock (storedMessageWait), which this
// probe reads as connected too; such a test gives ctx a parent that reports a deadline.
//
// A session whose record names an edge binding its subjects cannot be spelled with
// (deliverySubjectOf) is probed on no subject and counts as connected, as every other error does,
// and is logged: the record says nothing about whether the session still reads.
func probeSessionConnection(ctx context.Context, c clock.Clock, client *bus.Client, sessionID string, entry session.SessionEntry, logger *logging.Logger) bool {
	probeCtx, cancel := c.WithTimeout(ctx, sendRequestBound(connectionProbeTimeout))
	defer cancel()
	subject, err := deliverySubjectOf(sessionID, entry)
	if err != nil {
		logger.Warn("listener connection probe has no relay subject to ask on; the session counts as connected",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
		return true
	}
	reply, err := replySubjectOf(client.Connection().NewInbox(), sessionID, entry)
	if err != nil {
		logger.Warn("listener connection probe has no reply subject to ask on; the session counts as connected",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
		return true
	}
	_, err = client.RequestCore(probeCtx, subject, reply, nats.Header{bus.ConnectionProbeHeader: []string{"1"}})
	switch {
	case err == nil, errors.Is(err, context.DeadlineExceeded):
		return true
	case errors.Is(err, nats.ErrNoResponders):
		return false
	default:
		logger.Warn("listener connection probe did not complete; the session counts as connected",
			slog.String("session_id", sessionID), slog.String("error", err.Error()))
		return true
	}
}
