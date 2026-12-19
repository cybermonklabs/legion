package main

import (
	"errors"
	"log/slog"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
)

// The role lane's stop rule ends what the stop can neither forward nor keep in its budget: the
// stop gives every held message one deadline (roleForwarder.keepBy, roleStopWait less
// roleStopLineReserve, inside stopBudget, main.go), and NATS that does not answer inside it leaves
// a message neither forwarded nor kept. It ends, with no keep, a message a forward of which may be
// stored whose forward once more at the stop settled nothing or a rule refused, too: a keep would
// hand the role's next holder a second copy (roleForwarder.keepHeld, roleForwarder.endForward).
// Each such message ends with one ERROR line, which names its event id, its message id and its
// role, and one count on the delivery outcome counter
// (envoy_messages_delivered_total, under delivery_status); the messages the lane's drain leaves
// untaken in its subscription end with one ERROR line and a count of their own
// (roleLane.drain). The three values of delivery_status the rule counts:
const (
	// roleStopUnstoredStatus: every forward and every keep of the message had an answer that
	// proves the stream stored no copy of it (forwardProvesNoCopy, keepProvesNoCopy), so it is lost,
	// and it publishes delivery_failed through the lane's exception path, which tells its sender.
	roleStopUnstoredStatus = "stop_unstored"
	// roleStopUnknownStatus: an answer to a forward or a keep of the message left a stored copy
	// possible, so its holder, or the role's next one, may still read it: it publishes no
	// exception, since a delivery_failed would tell its sender a message is lost that may not be.
	roleStopUnknownStatus = "stop_unknown"
	// roleStopUntakenStatus: an accepted role message left untaken in the lane's owned receive
	// channel and FIFO at the drain's terminal cut (bus.RoleLaneDrain.Untaken), excluding any
	// worker-owned running callback; nothing names it, so no exception is published.
	roleStopUntakenStatus = "stop_untaken"
)

// forwardProvesNoCopy reports whether err, the answer to a forward of a role message, proves that
// the stream stored no copy of it: the stream refused it with a JetStream answer other than 10158
// (a *nats.APIError: a full stream, a sealed one, any other store failure, an unlisted code), the
// publish left nothing on the wire (bus.ErrNotSent: the window spent before the publish, the
// connection not back in time, the connection lost between the forward's wait for it and its
// publish, the reply inbox not subscribed), or the server answered no
// responders (nats.ErrNoResponders, and nats.go's nats.ErrNoStreamResponse after its retries of
// it). The server writes that 503 only when no subscription took the publish (nats-server v2.15.1,
// server/client.go, processInboundClientMsg, under !didDeliver), so no stream stored it, and
// nats.go's JetStream publish retries that status alone before it answers ErrNoStreamResponse
// (nats.go v1.55.0, js.go, PublishMsg): a clustered stream changing its leader answers it, and the
// message is held for another attempt (roleForwardEnded), not left with a copy possible. No answer
// of these kinds proves it once a send of the forward may have stored it
// (answerLeavesACopyPossible). Every other answer leaves a copy possible: no acknowledgement by
// the deadline, a flush that failed or ran out after the write, bus.ErrPublishUnconfirmed, a reply
// read that failed, and a forward the stop or the stop's deadline cut in flight.
func forwardProvesNoCopy(err error) bool {
	if answerLeavesACopyPossible(err) {
		return false
	}
	var refused *nats.APIError
	return errors.Is(err, bus.ErrNotSent) || errors.As(err, &refused) ||
		errors.Is(err, nats.ErrNoResponders) || errors.Is(err, nats.ErrNoStreamResponse)
}

// keepProvesNoCopy reports whether err, the answer to a keep of a role message on its role's kept
// lane (keepRoleMessageAt), proves that the stream stored no copy of it. A keep's stored publish
// (bus.Client.PublishStoredAck) marks the other side: every send of it that went out under a live
// context and was not answered wraps bus.ErrUnacknowledged (mayHaveStored), and a failure without
// it sent nothing the stream may have stored - a refusal, a publish that sent nothing, the window
// spent before the publish, the connection not back in time, no stream answering it
// (nats.ErrNoStreamResponse, which no stream stored, as forwardProvesNoCopy says). So every keep
// failure proves no copy but one that leaves a copy possible (answerLeavesACopyPossible) and one
// whose publish the stream answered as the duplicate of a copy it holds and whose read of that
// copy failed (errKeptCopyUnread).
func keepProvesNoCopy(err error) bool {
	return !answerLeavesACopyPossible(err) && !errors.Is(err, errKeptCopyUnread)
}

// answerLeavesACopyPossible reports whether err, the answer to a forward or a keep, leaves a stored
// copy of its message possible whatever else it says: a send went out unanswered
// (mayHaveStored, bus.ErrUnacknowledged), or an earlier publish under the same message id was
// still in process (bus.ErrDuplicateInProcess, 10158, or a call that ended after that answer,
// earlierAttemptInProcess), which may yet be stored.
func answerLeavesACopyPossible(err error) bool {
	return mayHaveStored(err) || earlierAttemptInProcess(err) || errors.Is(err, bus.ErrDuplicateInProcess)
}

// endUnderTheStopRule ends item, a message the stop could neither forward nor keep: its keep at the
// stop failed with keepErr (keepHeld), or, for a message a forward of which may be stored, keepErr
// is why its forward once more settled nothing or what refused it, and no keep was made. Its role
// is the one its topic names (roleOfLaneTopic), the rule the relay and a takeover pass read it by.
// Its count is roleStopUnstoredStatus only where the message is pinned to no holder, no earlier
// answer to a forward or a keep of it left a copy possible (roleHeld.mayBeStored), and keepErr
// proves no copy (keepProvesNoCopy); it is roleStopUnknownStatus otherwise. The message's one line
// is roleHeldUnkeptLine at ERROR, with the count as its delivery_status, naming its event id, its
// role and its message id (msg_id, the Nats-Msg-Id its keep would go under, bus.KeptMsgID, which
// every listener keeping it uses), with the pinned holder as session_id and that forward's
// Nats-Msg-Id (forward_msg_id) for a message pinned to one, beside attrs. Only
// roleStopUnstoredStatus publishes delivery_failed, through the lane's exception path
// (applyDeliveryOutcome), the reason the Legion daemon's consumer already reads: the rule adds no
// exception kind.
func (f *roleForwarder) endUnderTheStopRule(item contracts.Envelope, held roleHeld, keepErr error, attrs []slog.Attr) {
	status, exception := roleStopUnknownStatus, ""
	if held.pinned == "" && !held.mayBeStored && keepProvesNoCopy(keepErr) {
		status, exception = roleStopUnstoredStatus, "delivery_failed"
	}
	role, _ := roleOfLaneTopic(item.Topic)
	attrs = append(attrs, slog.String("role", role), slog.String("msg_id", bus.KeptMsgID(item.DedupeKey, role)))
	if held.pinned != "" {
		subject := contracts.LegacyAgentSubject(held.pinned)
		attrs = append(attrs, slog.String("forward_msg_id", held.pinnedForward(item).msgID(subject)))
	}
	applyDeliveryOutcome(f.cfg, item, deliveryOutcome{
		metricStatus: status,
		log: func(logger *logging.Logger) {
			logger.DeliveryLog(slog.LevelError, roleHeldUnkeptLine, held.pinned, item.Topic, item.EventID, status, attrs...)
		},
		exceptionReason: exception,
	})
}
