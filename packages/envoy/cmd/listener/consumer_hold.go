// The policy for a copy on a session's agent subject that this listener leaves to the session's
// own consumer: the hold it takes in the stream until that consumer takes it, the read of the
// consumer that decides it, and the wake reported for a copy the consumer did not take, so that a
// message to a Legion role whose agent process ended raises a wake.
//
// The window this closes: the Legion daemon ends a role's agent process and then, on a goroutine
// of its own, sends the clean stop of the session's registration (cleanSessionStop,
// packages/daemon/internal/daemon/daemon.go). Until that stop lands, the session's record stands
// and every listener reads the session as live, so a direct send or a role publish in that time
// is left to the session's consumer and acknowledged at once. The process that would read that
// consumer is gone, so nothing read the message and nothing woke the role.
//
// What the listener knows at the first delivery cannot tell that window from a healthy session:
// both have a record, a consumer and a message that consumer has not taken yet. What tells them
// apart is time, and the only place a listener may keep a message while time passes is the
// stream. So the copy is held there - NAKed for consumerCopyHold rather than acknowledged - and
// at the delivery that follows the listener reads how far the session's consumer has
// acknowledged: a consumer that took the copy ends it with no wake, and one that did not has the
// session's wake reported under the copy's own key.

package main

import (
	"context"
	"log/slog"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
)

// consumerCopyHold is how long a copy left to a session's consumer is held in the stream before
// this listener reads whether that consumer took it. It is not the agent wait: that wait is for a
// session's process to come back and register again, where this is for a live consumer's relay to
// hand one frame over and take its receipt.
//
// It is above the relay's own round trip for a session that misses a frame: the relay pauses once
// the oldest unanswered frame has waited relayReceiptWait (3 s), waits relayPauseFirst (2 s), then
// restarts at the ack floor and sends again, and that send has its own receipt wait (3 s). So a
// session that answers at all has acknowledged the copy within about 8 s of its store, and one
// that has not by 9 s is one the relay itself has given up on for now. Beyond that the relay's
// backoff doubles, and a session still silent is the window this holds for. A session that
// answers later still is woken although it reads the copy, which loses nothing: the daemon marks a
// live claim for it, and resumes a claim that is in its release once the release has recorded it
// (listenerWake and listenerWakeInRelease in packages/daemon/internal/workflow).
//
// It also bounds how many such copies this listener holds at once together with the deferral cap
// (unplaceableDeferralCap, 64): a cap's worth of copies each held for this long is about seven
// copies a second of steady agent-subject traffic before a copy finds the cap reached and has its
// wake reported at once instead (decideConsumerCopy). The holds never take more than the cap of
// the durable's MaxAckPending slots (consumerMaxAckPending, 256), which the same cap bounds for
// the agent wait's own holds. It is not the agent wait, 10 s in the Legion daemon's own rig
// (packages/daemon/internal/daemon's idleRigAgentWait), which reads the delay of a listener's NAK
// to tell this hold from that wait. TestUnplaceableRetryWindowFitsTheBoundsItDependsOn pins the
// relations this rests on.
const consumerCopyHold = 9 * time.Second

// copyHold is the hold cfg's copies take for their sessions' consumers: consumerHold where the
// configuration set one, which an in-process test sets to a hold no row waits out, so that it
// asks the server for the copy's next delivery itself once it has read or changed what the hold
// waits on; and consumerCopyHold otherwise, which main.go sets and every listener binary a test
// starts runs with, the server timing the copy's next delivery.
func (cfg listenerDeliveryHandlerConfig) copyHold() time.Duration {
	if cfg.consumerHold > 0 {
		return cfg.consumerHold
	}
	return consumerCopyHold
}

// consumerFloorReadBound bounds the read of a session consumer's position that decides a held
// copy (consumerTookCopy). It is the delivery's own bound on its read of the session record
// (deliverySessionReadBound), for the same reason: no caller waits on it, and the cost of waiting
// is a copy held rather than a request kept open. A read that does not answer inside it is no
// evidence that the consumer took the copy, so the copy's wake is reported.
func consumerFloorReadBound() time.Duration {
	return deliverySessionReadBound()
}

// readsSessionConsumers reports whether cfg's listener reads session consumers, which the hold and
// the gone path's read of a session's consumer need (consumerTookCopy). An edge listener does not:
// it reports no wake either (natsgrant.Edge). Nor does a listener whose NATS user the server is
// known to refuse the session consumers' calls - the shared listener beside envoy-dispatch, which
// connects as natsgrant.Dispatch and reports agent wakes, and every CONSUMER.INFO of which would
// be refused, logged at ERROR by the connection and at WARN by its caller, and read as not taken.
//
// The answer is cfg's consumer-grant answer, as the takeover pass reads it (holdsConsumerGrant,
// passRecords): main.go's asks the server once per refusal episode and answers yes with no read
// while a consumer call succeeded recently, so a delivery pays a read only at an episode's turn. A
// no is taken only where the refusal is known (consumerGrantAnswer.knownRefused). A grant read
// that did not answer, as in a NATS outage, also answers no, and a granted listener that left the
// copy then would lose the wake of every session whose process ended in that time; it reads
// instead, and a consumer read that does not answer either reports the wake (consumerTookCopy).
// The grant read is bounded by consumerFloorReadBound on cfg's clock.
func readsSessionConsumers(cfg listenerDeliveryHandlerConfig) bool {
	if cfg.edge != nil {
		return false
	}
	ctx, cancel := clock.WithShownTimeout(cfg.clk(), context.Background(), consumerFloorReadBound())
	defer cancel()
	return cfg.holdsConsumerGrant(ctx) || !cfg.consumerGrant.knownRefused()
}

// decideConsumerCopy decides a stored copy on the agent subject of a session whose own consumer
// holds it: a message the session's record says its consumer delivers (session.AgentHasRecord,
// SessionEntry.ConsumerHoldsStored), which this listener delivers to nobody.
//
// A copy this listener has not held yet is held: it takes a slot in the capped deferral set and
// is NAKed for the hold (copyHold, consumerCopyHold in every deployed build), counted NAKed, with
// nothing recorded of it and no line written. A copy it held is decided on one read of the
// session's consumer (consumerTookCopy): a consumer that took it is answered with the
// acknowledgement this path always gave, counted as a skip, and no wake; a consumer that did not
// take it has the session's wake reported under the copy's own key (reportNoRecordWake,
// agentWakeID), the key the gone path and the send route report that message under, so the
// stream keeps one report of it whichever path reports it and whichever listener decides it. A
// report the stream did not store sends the copy back for the agent wait with its mark standing,
// so its next delivery decides it again. At the stream's last delivery a report the stream did not
// store is logged (WARN `listener agent wake not stored`) and the copy acknowledged, and that wake
// is lost, as the gone path's is there (reportNoRecordWake): the stream delivers the copy no more.
// A held copy reaches that only after every earlier delivery's report failed or was sent back.
//
// Three cases are decided with no hold, since a hold would lose the wake outright:
//   - the stream's last delivery (consumerMaxDeliver), after which the server sends the copy no
//     more, so a copy sent back there would end in silence. It is decided on the consumer's read
//     as a held copy is, and writes one WARN naming that it could not hold;
//   - the cap is reached, so this listener may hold nothing more. The copy's wake is reported at
//     once, as a message to a session with no record that finds the cap reached reports its own
//     (noRecordAgentDelivery), with one WARN naming the cap. A wake for a copy a live session was
//     about to take costs a mark on a live claim, or the resume of a claim in its release once the
//     release records it (listenerWake, listenerWakeInRelease in
//     packages/daemon/internal/workflow), where a copy acknowledged in silence costs the wake
//     itself, and the load that reaches the cap is the release storm this fix is for;
//   - a core delivery, or a durable one whose metadata will not parse, which has no sequence to
//     hold by and nothing that redelivers it. It is acknowledged as before: nothing redelivers it
//     to decide later, and no consumer read can be made without its sequence.
//
// What a crash leaves: the hold is the stream's, so a listener that stops during a hold loses
// nothing - the copy is redelivered once its NAK delay ends, the restarted listener, which has
// forgotten the mark, holds it once more, and the delivery after that decides it. The decision
// comes only from a delivery this process settles: JetStream stops at max_deliver with no word,
// so a 20th delivery the server counted but this process never settled (a crash, a kill, the
// bounded shutdown while it runs) ends the copy with no wake and no line, as it ends a message
// the gone path decides there (unreadAgentDelivery). A held copy reaches its 20th delivery only
// after nineteen deliveries that each held it, sent it back or failed its report.
//
// A listener that may not read session consumers holds nothing and acknowledges the copy as this
// path did before the hold (readsSessionConsumers). An edge listener's grant may not publish the
// wake topic (natsgrant.Edge), so it could never report what a hold decides. The shared listener
// beside envoy-dispatch (natsgrant.Dispatch) could report but could never read the consumer, so
// every copy it held would read as not taken: a wake for each message a live session reads, with
// a refused read and its ERROR and WARN lines. Leaving the copy is sound there: a record that names
// consumer delivery was written by a listener whose user created that consumer, and the shared
// listeners that hold the calls read the same copy from their own durables and hold it wherever
// the session's row names them or none (agentSubjectNeedsDelivery).
//
// A copy this listener already held is another matter: its mark says this listener owes the
// decision, and no other listener holds it for that session. Where the listener may no longer
// read the consumer - a refusal episode began during the hold - the copy's wake is reported with
// no read, as for a read that did not answer: reporting needs no consumer grant, and leaving the
// copy would end it with no wake and no word. An edge listener never holds, so it never meets a
// mark here.
//
// timer, when not nil, times the acknowledgement this path makes as the delivery it came from
// timed it.
func decideConsumerCopy(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, timer *metrics.Timer) {
	metadata := message.metadata
	if metadata == nil || envoyReceipt(item) {
		acknowledgeConsumerCopy(cfg, message, item, sessionID, timer)
		return
	}
	reads := readsSessionConsumers(cfg)
	if !message.heldForConsumer {
		if !reads {
			acknowledgeConsumerCopy(cfg, message, item, sessionID, timer)
			return
		}
		if metadata.NumDelivered >= consumerMaxDeliver {
			cfg.logger.DeliveryLog(slog.LevelWarn, consumerCopyUnheldLine, sessionID, item.Topic, item.EventID, "last_delivery",
				slog.String("reason", "last_delivery"), slog.Uint64("delivered", metadata.NumDelivered))
		} else if cfg.deferredUnplaceable.holdForConsumer(metadata.Sequence.Stream) {
			// The attempt agentSubjectDelivery recorded goes first, or the copy's next delivery,
			// should it reach that path, would be skipped as one already on its way.
			cfg.attemptCache.Clear(item.DedupeKey, sessionID)
			cfg.messagesNAKed.Inc()
			message.finalizeAfter(cfg.copyHold())
			return
		} else {
			cfg.logger.DeliveryLog(slog.LevelWarn, consumerCopyUnheldLine, sessionID, item.Topic, item.EventID, "deferral_cap",
				slog.String("reason", "deferral_cap"), slog.Int("cap", unplaceableDeferralCap))
			reportNoRecordWake(cfg, message, item, sessionID, legionEntryRead{})
			return
		}
	}
	if !reads {
		cfg.logger.DeliveryLog(slog.LevelWarn, "listener can no longer read the session's consumer, so the copy it holds reports the session's wake",
			sessionID, item.Topic, item.EventID, "consumer_unreadable")
		reportNoRecordWake(cfg, message, item, sessionID, legionEntryRead{})
		return
	}
	took, err := consumerTookCopy(cfg, sessionID, metadata.Sequence.Stream)
	if err != nil {
		cfg.logger.DeliveryLog(slog.LevelWarn, "listener could not read how far the session's consumer has read, so the copy it holds reports the session's wake",
			sessionID, item.Topic, item.EventID, "consumer_unread", slog.String("error", err.Error()))
	}
	if took {
		settleTakenCopy(cfg, message, item, sessionID, timer)
		return
	}
	reportNoRecordWake(cfg, message, item, sessionID, legionEntryRead{})
}

// consumerCopyUnheldLine is the WARN a copy that could not be held writes before it is decided:
// the cap was reached, and its wake is reported at once, or the stream's last delivery leaves
// nothing to hold for, and the consumer's read decides it. Its reason attribute says which. A
// deployment that logs the cap's often is one whose agent-subject traffic is past what the cap
// and the hold bear together.
const consumerCopyUnheldLine = "listener could not hold a copy for its session's consumer"

// acknowledgeConsumerCopy ends a copy the session's consumer has - took it, or is an edge
// listener's to leave to the shared ones - as this path always ended one: counted as a skipped
// delivery, with no dedupe key written and the attempt rolled back, since it handed the message
// to nobody and a record of it would have the next copy of the same event, or a redelivery of
// this one, skipped as already taken or already on its way.
func acknowledgeConsumerCopy(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, timer *metrics.Timer) {
	applyDeliveryOutcome(cfg, item, deliveryOutcome{
		sessionID:    sessionID,
		metricStatus: "skipped",
		duration:     timer,
		clearAttempt: true,
	})
	message.finalize(false)
}

// envoyReceipt reports whether item is Envoy's receipt to the sender of a message a session took
// (keptRoleReceipt): from source envoy, under a receipt's key (receiptKeyPrefix). A receipt wakes
// nobody and is handed off to nobody: it tells its sender that a session took its message, which
// is no reason to start a released sender's pod and a model turn, so on the agent subject of a
// session with no record, or of one whose consumer did not take it, it is acknowledged as a copy
// the session's consumer has (decideConsumerCopy, decideNoRecordAgentMessage). The session's own
// consumer still delivers it to a session that reads its subject.
func envoyReceipt(item contracts.Envelope) bool {
	return item.Source == "envoy" && strings.HasPrefix(item.DedupeKey, receiptKeyPrefix)
}

// settleTakenCopy ends a copy sessionID's consumer took (consumerTookCopy): it sends the receipt
// the frame owes its sender first (sendOwedReceipt), and then acknowledges the copy as one the
// session's consumer has (acknowledgeConsumerCopy), unless that receipt sent the copy back.
func settleTakenCopy(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, timer *metrics.Timer) {
	if sendOwedReceipt(cfg, message, item, sessionID) {
		acknowledgeConsumerCopy(cfg, message, item, sessionID, timer)
	}
}

// sendOwedReceipt sends the receipt a copy sessionID's consumer took owes its sender: the one its
// forward named in its headers (bus.KeepOf, bus.Keep.Receipt; owedReceipt), for a frame the
// publish route or a kept lane's walk forwarded to a role's holder. It reports whether the copy may
// be acknowledged now. A copy that owes none, a core delivery and a durable one whose metadata will
// not parse may be. So may one whose receipt the stream stored (counted stored on
// envoy_role_receipts_total), or refused for good, before the publish (deadLetterRefusal: a sender
// that is not one subject token names another session's subject, or none) or at it
// (forwardRefused), which is logged at ERROR, counted refused and not sent again. A receipt that
// failed for a reason that can pass, below the stream's last delivery (consumerMaxDeliver), holds
// the copy again with its mark standing (holdForConsumer) and NAKs it for the hold, so its next
// delivery reads the consumer again and sends the receipt again under the same id, which the stream
// keeps once; it reports false. At the last delivery such a receipt is logged at WARN and counted
// not_stored, and the copy is acknowledged: the stream delivers it no more.
//
// The publish is bounded by consumerFloorReadBound on cfg's clock, as the consumer read that
// decided the copy is: no caller waits on it, and a publish that did not answer is one more hold.
func sendOwedReceipt(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string) bool {
	if message.msg == nil {
		return true
	}
	owed := bus.KeepOf(message.msg.Header).Receipt
	if owed.ID == "" {
		return true
	}
	receipt, msgID := keptRoleReceipt(owed, item, sessionID, cfg.now())
	attrs := []slog.Attr{slog.String("role", owed.Role), slog.String("event_id", item.EventID),
		slog.String("source_session", item.SourceSession), slog.String("holder", sessionID), slog.String("receipt", owed.ID)}
	err := deadLetterRefusal(item.SourceSession, receipt)
	if err == nil {
		ctx, cancel := clock.WithShownTimeout(cfg.clk(), context.Background(), consumerFloorReadBound())
		err = cfg.publishDeadLetter(ctx, receipt.Topic, receipt, msgID)
		cancel()
		if err == nil {
			cfg.roleReceipts.Inc([2]string{"result", "stored"})
			cfg.logger.Info(roleReceiptStoredLine, attrs...)
			return true
		}
		if !forwardRefused(err) {
			if metadata := message.metadata; metadata != nil && metadata.NumDelivered < consumerMaxDeliver {
				cfg.deferredUnplaceable.holdForConsumer(metadata.Sequence.Stream)
				cfg.attemptCache.Clear(item.DedupeKey, sessionID)
				cfg.messagesNAKed.Inc()
				message.finalizeAfter(cfg.copyHold())
				return false
			}
			cfg.roleReceipts.Inc([2]string{"result", "not_stored"})
			cfg.logger.Warn(roleReceiptNotStoredLine, append(attrs, slog.String("error", err.Error()))...)
			return true
		}
	}
	cfg.roleReceipts.Inc([2]string{"result", "refused"})
	cfg.logger.Error(roleReceiptRefusedLine, append(attrs, slog.String("error", err.Error()))...)
	return true
}

// The lines a receipt's send writes (sendOwedReceipt).
const (
	roleReceiptStoredLine    = "listener sent the receipt of a role message its holder's session took"
	roleReceiptRefusedLine   = "listener refused the receipt of a role message to its sender"
	roleReceiptNotStoredLine = "listener receipt of a role message not stored"
)

// consumerTookCopy reports whether session sessionID's consumer took the stored copy at stream
// sequence seq: the floor bus.Client.SessionReadFloor reads - the session's current consumer's
// ack floor while it exists, else the floor the last delete of its consumer recorded on the
// session's resume lane - is at or past the copy. A session whose stop landed during the hold,
// whose consumer read the copy before it went, took it.
//
// A successor consumer started past the copy - a relaunch's, a relay's restart at the floor, the
// fresh mode's replacement - is read by its own floor, which bus.AckFloor reads no lower than the
// sequence before its start, so it reads as taken. That is what such a start says: every way a
// session consumer is created starts it at a sequence through which the session had everything
// acknowledged, or at or below any message on its own agent subject. A resume record's floor plus
// one, a restart at its own ack floor plus one (RestartAtFloor, which writes no resume record),
// the fresh mode's record start, and the client's own acknowledged floor plus one that a
// registration states are each past only what was acknowledged; a session with none of those
// starts at the first message the stream holds on its own agent subject, in either form, a role
// forward's copy among them, or at the stream's first sequence (bus.SessionConsumers.Ensure). So
// a consumer never starts past a copy its session was not handed. Reading such a successor as not
// taken instead would wake a session that read its message at every relay restart during a hold.
// A successor started at or below the copy will be given it and has not taken it yet, which this
// reports as not taken: the wake that follows costs a mark on a live claim, or the resume of a
// claim in its release, where reading it as taken costs the wake (listenerWake and
// listenerWakeInRelease in packages/daemon/internal/workflow). No consumer and no
// recorded floor is not taken: the copy is in no consumer this listener can find.
//
// The read is bounded by consumerFloorReadBound on cfg's clock. Its error is returned for the
// caller to log, with not taken, so a read that did not answer reports the wake rather than lose
// it.
func consumerTookCopy(cfg listenerDeliveryHandlerConfig, sessionID string, seq uint64) (bool, error) {
	ctx, cancel := clock.WithShownTimeout(cfg.clk(), context.Background(), consumerFloorReadBound())
	defer cancel()
	floor, known, err := cfg.client.SessionReadFloor(ctx, sessionID)
	return err == nil && known && floor >= seq, err
}
