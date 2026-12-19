// The policy for a message on the agent subject of a session this listener finds no record of:
// the one wait before the message is decided, the set that caps how many first deliveries of such
// messages wait at once and expires a slot whose message never comes back, the decision itself
// (a stopped Legion agent's daemon is offered the message, and any other session's wake is
// reported), and a read of the session record that did not answer (unreadAgentDelivery).

package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/logging"
)

// unplaceableDeferralCap bounds how many agent messages this listener holds back at one time,
// across every handler it builds (unplaceableDeferrals): the first deliveries of messages to
// sessions with no record, which wait the agent wait, and the copies it holds back for a
// session's own consumer to take (consumer_hold.go), which wait consumerCopyHold. A message that
// waits is NAKed rather than ACKed, so it keeps one of the durable's MaxAckPending slots
// (consumerMaxAckPending, durable.go: 256) for the whole wait instead of giving it back at
// once: without a bound, enough such messages would hold every slot this
// machine's durable has and stall it for every topic. A quarter of the budget leaves three
// quarters for that traffic. A first delivery that arrives while the cap is reached reports its
// wake at once, whichever of the two holds it asked for. A message sent back after a report the
// stream did not store, or after a read of
// the record that did not answer, takes a free slot when there is one and is sent back whether or
// not it got one (reportNoRecordWake, unreadAgentDelivery), so the cap bounds the first
// deliveries' waits alone. TestUnplaceableRetryWindowFitsTheBoundsItDependsOn pins the relation.
const unplaceableDeferralCap = consumerMaxAckPending / 4

// defaultUnplaceableRetryWindow is the agent wait main.go uses when ENVOY_UNPLACEABLE_RETRY_WINDOW
// is unset or unreadable: a minute, long enough for a session whose process is restarting to
// register again, so its consumer delivers the message and no wake is reported.
const defaultUnplaceableRetryWindow = 60 * time.Second

// unplaceableDeferralExpiry is how long a slot in unplaceableDeferrals lasts after the delivery
// that took it, for a set whose wait is window: the longest a message that waits can stay pending
// before a delivery of it reaches this listener's handler again and gives the slot back. That is
// the window and the slack after it:
//   - the window (none when it is at or below zero), the NAK delay the wait asks for: the stream
//     redelivers no sooner;
//   - unplaceableDeferralSlack, for the waits that follow the window whatever it is: the durable's
//     AckWait (listenerConsumerAckWait, durable.go; consumerAckWait, 6 s, in every build but a test
//     build that sets consumerAckWaitBuild) when retryAfter's fire-and-forget NAK is lost on the
//     wire, counted from the delivery that took the slot; and this pod's: the redelivery waits in
//     the receive loop's local queue (receive.go), kept alive by InProgress so the durable never
//     redelivers it meanwhile, behind the handling of the message in hand, up to
//     deliveryHandlingLimit (30 s), or behind a settle hold after a take-over (either of the
//     receive config's caps), before the handler runs it and releases its slot.
//
// The slack is a figure of its own, not a sum of listenerConsumerAckWait, since the ack wait
// bounds nothing a message waits in the local queue: those waits come to under a minute, and
// 120 s leaves more than as much again for messages queued ahead of the redelivery. A test build
// whose ack wait is longer than half the slack (consumerAckWaitBuild) takes twice that ack wait
// instead. A slot older than the expiry belongs to a message that is not coming back here - the
// stream dropped or purged it, or its redelivery reached another subscriber - and take reclaims
// it. TestUnplaceableRetryWindowFitsTheBoundsItDependsOn pins that it exceeds the window, the
// AckWait and those waits at every window it tries, so a message that is still pending never has
// its slot reclaimed early. A copy held for a session's consumer waits consumerCopyHold, which is
// below the window every deployment runs (consumer_hold.go), so the same expiry bounds it with
// room to spare, and the same test pins that it bounds the hold and those waits at a zero window
// too; it also bounds how long the set remembers that it held such a copy (release).
func unplaceableDeferralExpiry(window time.Duration) time.Duration {
	return max(window, 0) + max(unplaceableDeferralSlack, 2*listenerConsumerAckWait())
}

// unplaceableDeferralSlack is how long past its window a waiting message can stay pending before
// its redelivery reaches the handler (unplaceableDeferralExpiry).
const unplaceableDeferralSlack = 120 * time.Second

// unplaceableDeferrals is the set of agent messages this listener holds back for the agent wait
// right now, keyed on each message's stream sequence (nats.MsgMetadata.Sequence.Stream), and the
// budget unplaceableDeferralCap bounds. It is keyed rather than counted so that only a slot this
// listener took ever comes back: a redelivery is no evidence that this listener held the message
// back - an expired AckWait redelivers too - so a count released on every redelivery could read
// zero while the cap's worth of messages were still held.
//
// What the set guarantees: it never holds more than unplaceableDeferralCap live slots, and a slot
// is added only by a wait this listener started. A slot leaves by one of two routes: that same
// message's next delivery releases it, or it expires unplaceableDeferralExpiry after the delivery
// that took it, and the next take or size sweeps it out. So at any moment the first deliveries
// this process holds back, within that bound, number at most the cap. A message the not-stored
// and unread paths send back is sent back whether or not it got a slot, so the cap does not bound
// those messages. What it cannot know, since it is this process's memory and not the stream's:
//   - a listener restart forgets it. The previous process's waiting messages stay pending in the
//     durable until each one's NAK delay ends and it is redelivered; until then the durable can
//     hold the old process's cap beside the new one's, which
//     TestUnplaceableRetryWindowFitsTheBoundsItDependsOn keeps under consumerMaxAckPending (twice
//     the cap is below it).
//   - a message held back and never delivered here again - one the stream drops or purges first,
//     or whose redelivery reaches some other subscriber - keeps its slot until it expires. Such a
//     slot holds no slot of the durable's; until it expires it holds one of the set's, so a cap's
//     worth of them has each new message report its wake at once, for at most
//     unplaceableDeferralExpiry.
//   - a message still pending past unplaceableDeferralExpiry - a handler further behind its
//     redeliveries than the expiry's margin allows - loses its slot while the durable still holds
//     it, and the set undercounts by one such message until its delivery arrives.
//
// unread is the second record the set keeps, on the same keys and the same expiry: the messages
// for which this listener has logged that a read of the session record did not answer, so it logs
// that once per message however many deliveries the failing read spans (firstUnread).
//
// consumerHeld is the third, on the same keys and the same expiry: the copies this listener held
// back for a session's own consumer to take (consumer_hold.go). It outlives the slot, which the
// copy's next delivery gives back, because it is what tells that delivery which decision the
// copy is owed: a copy this listener held is decided on whether the consumer took it, and one it
// did not hold takes the path its session's record names. It is read, never cleared: a decided
// copy is acknowledged, so no delivery of it reads the mark again, and a report the stream did
// not store sends the copy back with the mark standing, so its next delivery decides it again.
// The expiry sweeps it out.
type unplaceableDeferrals struct {
	mu sync.Mutex
	// expiry is how long a slot, an unread mark or a consumer-hold mark lasts after the delivery
	// that took it (unplaceableDeferralExpiry).
	expiry time.Duration
	// held maps each held message's stream sequence to the time its slot expires.
	held map[uint64]time.Time
	// unread maps the stream sequence of each message whose unanswered read was logged to the
	// time that mark expires.
	unread map[uint64]time.Time
	// consumerHeld maps the stream sequence of each copy this listener held back for a session's
	// consumer to the time that mark expires.
	consumerHeld map[uint64]time.Time
	// now is the clock the expiries are read against: time.Now, which a test replaces to step
	// past an expiry without waiting it out.
	now func() time.Time
}

// newUnplaceableDeferrals is the set for a listener whose agent wait is window.
func newUnplaceableDeferrals(window time.Duration) *unplaceableDeferrals {
	return &unplaceableDeferrals{
		expiry:       unplaceableDeferralExpiry(window),
		held:         make(map[uint64]time.Time, unplaceableDeferralCap),
		unread:       make(map[uint64]time.Time),
		consumerHeld: make(map[uint64]time.Time),
		now:          time.Now,
	}
}

// take records the message at stream sequence seq as held back and reports whether it fits inside
// unplaceableDeferralCap. It first sweeps out every slot and mark whose expiry has come, so
// neither the cap check nor the held check below counts a message that is not coming back; an
// expired entry for seq itself is swept like any other, and seq is taken afresh. Past the cap it
// records nothing and reports false. A sequence already held reports true without a second slot:
// one message holds one slot however many deliveries of it race, and its expiry is counted again
// from this delivery, whose NAK restarts the wait the expiry bounds. The sweep, the check and the
// insert are one critical section, so two deliveries racing for the last slot cannot both take it.
func (d *unplaceableDeferrals) take(seq uint64) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.takeLocked(seq)
}

// holdForConsumer is take for a copy held back for a session's own consumer to take
// (consumer_hold.go): it takes the slot and, when it got one, marks the copy as one this listener
// held for that consumer, so the copy's next delivery is decided on whether the consumer took it
// (release). A copy the cap refuses is neither held nor marked, and its caller decides it at once.
func (d *unplaceableDeferrals) holdForConsumer(seq uint64) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.takeLocked(seq) {
		return false
	}
	d.consumerHeld[seq] = d.now().Add(d.expiry)
	return true
}

// takeLocked is take with d.mu held.
func (d *unplaceableDeferrals) takeLocked(seq uint64) bool {
	now := d.now()
	d.sweepLocked(now)
	if _, ok := d.held[seq]; !ok && len(d.held) >= unplaceableDeferralCap {
		return false
	}
	d.held[seq] = now.Add(d.expiry)
	return true
}

// release gives back the slot the message at stream sequence seq holds, and nothing when it holds
// none: a delivery this listener never held back has no slot to return. It reports whether the
// message carries a consumer-hold mark, which its delivery reads to know that it owes the
// consumer's decision (deliveryMessage.heldForConsumer): the mark outlives the slot, and one whose
// expiry has come counts as none. A slot without a mark says nothing a delivery acts on: a message
// held for the agent wait decides by its delivery count whether the wait is spent
// (noRecordAgentDelivery). It sweeps nothing: every delivery of the durable calls it, and the
// takes and marks that add entries sweep the set already, so a sweep here would walk every mark at
// every delivery for no entry the next take would not remove.
func (d *unplaceableDeferrals) release(seq uint64) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	delete(d.held, seq)
	expiry, marked := d.consumerHeld[seq]
	return marked && d.now().Before(expiry)
}

// consumerHoldsWaiting reports the stream sequences of the copies this listener holds back for
// their sessions' consumers (holdForConsumer) that it took at or after since and whose hold, hold
// from the take, has not run out by now, and whose next delivery has not reached this listener
// (release gives the slot back). Each such copy is still outstanding in the durable: its NAK asked
// the server to send it again only once its hold has run out, and a NAK that a dropped connection
// lost is one taken before since, when the caller passes the connection's last reconnect. A settle
// hold counts them as in hand (receiveTerm.settle): the durable path delivers such a copy to
// nobody when it comes back (decideConsumerCopy), so where it falls among newer messages orders no
// session's events. It sweeps nothing, as release does not.
func (d *unplaceableDeferrals) consumerHoldsWaiting(since time.Time, hold time.Duration) []uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	var waiting []uint64
	for seq, slotExpiry := range d.held {
		markExpiry, marked := d.consumerHeld[seq]
		if !marked || !now.Before(markExpiry) {
			continue
		}
		taken := slotExpiry.Add(-d.expiry)
		if !taken.Before(since) && now.Before(taken.Add(hold)) {
			waiting = append(waiting, seq)
		}
	}
	return waiting
}

// firstUnread marks the message at stream sequence seq as one whose unanswered read this listener
// logged, and reports whether it was not marked yet, which is when the caller logs it. A mark
// already there is kept, its expiry counted again from this delivery, so a read that keeps failing
// is logged once for as long as the message keeps coming back.
func (d *unplaceableDeferrals) firstUnread(seq uint64) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := d.now()
	d.sweepLocked(now)
	_, marked := d.unread[seq]
	d.unread[seq] = now.Add(d.expiry)
	return !marked
}

// size reports how many live slots are held, for a test to read the budget back. It sweeps the
// expired ones out first, as take does, so it reports the count take's cap check would see.
func (d *unplaceableDeferrals) size() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.sweepLocked(d.now())
	return len(d.held)
}

// sweepLocked deletes every slot and mark whose expiry is at or before now. The caller holds d.mu.
func (d *unplaceableDeferrals) sweepLocked(now time.Time) {
	for _, entries := range []map[uint64]time.Time{d.held, d.unread, d.consumerHeld} {
		for seq, expiry := range entries {
			if !now.Before(expiry) {
				delete(entries, seq)
			}
		}
	}
}

// agentWait is the one wait of a message on the agent subject of a session with no record
// (unplaceableRetryWindow), and zero for a window at or below zero, which is no wait.
func (cfg listenerDeliveryHandlerConfig) agentWait() time.Duration {
	return max(cfg.unplaceableRetryWindow, 0)
}

// noRecordAgentDelivery decides a message on the agent subject of a session with no record, or
// with a record past the gone horizon (session.AgentNoRecord). Its first delivery waits once: it
// takes a slot in the set and is sent back for the agent wait, with no line logged, so that a
// session that is only restarting registers again and its consumer delivers the message with no
// wake. Its next delivery reads the record again (agentSubjectDelivery), and when there is still
// none it decides the message (decideNoRecordAgentMessage): a stopped Legion agent's daemon is
// offered it, and any other session's wake is reported. A message that has no wait to take is
// decided at once: under a window at or below zero; on a core delivery, or a durable one whose
// metadata does not parse, since nothing bounds its wait; and on a first delivery that finds
// unplaceableDeferralCap messages already waiting. Every later delivery is decided at once too:
// the one wait is spent, whether it was this path's or the one an unanswered read took
// (unreadAgentDelivery). The first delivery is the stream's count (NumDelivered): a delivery a
// stopping pod handed back before its handler ran counts too, so the message its successor
// receives has spent its one wait.
//
// attempt is the delivery-ledger attempt decideAgentMessage took for the pair, which the wait
// gives up and the decision settles (decideNoRecordAgentMessage).
func noRecordAgentDelivery(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, attempt dedupe.Attempt) {
	if metadata := message.metadata; metadata != nil && metadata.NumDelivered == 1 && cfg.agentWait() > 0 &&
		cfg.deferredUnplaceable.take(metadata.Sequence.Stream) {
		sendAgentMessageBack(cfg, message, item, sessionID, attempt)
		return
	}
	decideNoRecordAgentMessage(cfg, message, item, sessionID, attempt)
}

// decideNoRecordAgentMessage decides a message on the agent subject of a session with no record
// whose one wait is spent, or that has none to take. The stopped Legion agent's daemon is offered
// the message first (offerAgentDeliveryToLegion): when the Legion agent registry names the session
// and its project answers, the daemon answers the message from the agent's own conversation and
// decides whether the agent wakes, so the hand-off is the message's whole outcome and no wake is
// reported beside it, which would resume a released agent before its daemon decided. A hand-off
// whose publish failed is NAKed and reports no wake either: below the stream's last delivery it is
// decided again at its next one, and at the last delivery, or on a core delivery, it ends with its
// ERROR line alone (offerAgentDeliveryToLegion). Each listener that decides the message - the one
// the session's interest row names, or every listener when no row does - hands it off under the
// one MsgId, so the stream stores it once. Only a message no daemon took has the session's wake
// reported (reportNoRecordWake), whose project is that of the registry entry the offer read.
//
// Before any of that, a stored copy is checked against the session's consumer
// (consumerTookCopy): a session whose consumer took the copy before the session went owes no
// hand-off and no wake for it, so the copy is acknowledged as a skip, as one a live consumer
// took is (acknowledgeConsumerCopy), and its ledger attempt given up. That is the order a copy
// reaches here in when the session's process read it and the session's stop then landed before
// this listener's durable delivered it. A read of the consumer that did not answer is no evidence
// that it took the copy, and is logged and decided on as one it did not take. A core delivery, or
// a durable one whose metadata will not parse, has no sequence to read the consumer against, and
// a listener that may not read session consumers (readsSessionConsumers) makes no read: an edge
// listener decides nothing a read could change (reportNoRecordWake), and the listener beside
// envoy-dispatch, whose NATS user holds none of the session consumers' calls
// (natsgrant.Dispatch), decides the copy as it did before this read. That listener decides every
// message whose row names no listener, as every shared listener does, so for a session that read
// its message before its stop the listeners that hold the calls report no wake and it still
// reports one under the message's key: the dedupe holds on those listeners alone, and the role is
// resumed for that message, as it was before the read. Leaving the message to those listeners
// instead would lose its wake wherever none decides it.
//
// attempt is the delivery-ledger attempt decideAgentMessage took for the pair, which the
// acknowledgement gives up and the hand-off or the wake report settles.
func decideNoRecordAgentMessage(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, attempt dedupe.Attempt) {
	if metadata := message.metadata; metadata != nil && readsSessionConsumers(cfg) {
		took, err := consumerTookCopy(cfg, sessionID, metadata.Sequence.Stream)
		if err != nil {
			cfg.logger.DeliveryLog(slog.LevelWarn, "listener could not read how far the session's consumer has read, so it decides the message as one the consumer did not take",
				sessionID, item.Topic, item.EventID, "consumer_unread", slog.String("error", err.Error()))
		}
		if took {
			acknowledgeConsumerCopy(cfg, message, item, sessionID, nil, attempt)
			return
		}
	}
	offered, read := offerAgentDeliveryToLegion(cfg, message, item, sessionID, attempt)
	if offered {
		return
	}
	reportNoRecordWake(cfg, message, item, sessionID, read, attempt)
}

// reportNoRecordWake reports the wake of sessionID for a message nothing read: a session with no
// record whose message no Legion daemon took (decideNoRecordAgentMessage), or a copy this
// listener held for the session's own consumer that the consumer did not take, or could not hold
// (decideConsumerCopy), which makes no hand-off and passes no entry read. It makes one attempt the
// stream must store on the
// shared wake subject and, where the session's registry entry names a project, on that project's
// (storeAgentWake), and settles the message on its answer. The project is the one the entry read
// names (read, the hand-off's read of it), or, where the hand-off made no read, the one a read
// made here names, bounded by legionRegistryReadBound on cfg's clock, which can add that bound to
// one delivery of a message no session and no daemon answers (agentWakeProject); a wake of no
// known project is counted (wakesWithoutProjectMetric). The report is keyed on item's dedupe key,
// the stored message's (agentWakeID), as the send route's report of the same message is
// (reportAgentWake), and so is the report of the copy Dispatch queues for a send that route
// answered 404, so the stream keeps one report of the message on each subject whichever listeners
// decide it, and a copy it already held under that key counts as stored. A stored report is
// logged and counted delivery_status="wake_reported", the pair is recorded delivered in the
// delivery ledger (settleRecord), and the message is acknowledged: a redelivery an
// acknowledgement lost on the wire brings, on this pod or on the one that takes delivery over, is
// a dedupe skip and reports no second wake. A report the stream did not store both copies of
// sends the message back for the agent wait, its ledger attempt given up, so its next delivery
// reads the record again and tries the report again (a held copy's next delivery, whose mark
// stands, reads its session's consumer again, decideConsumerCopy); it takes a free slot when there
// is one, and is sent back whether or not it got one. At the stream's last delivery
// (consumerMaxDeliver), or with nothing that redelivers or bounds the message - a core delivery,
// or metadata that does not parse - a report not stored is logged, its attempt kept
// (dedupe.Ledger.Keep), and the message is acknowledged, since the stream sends it no more.
//
// attempt is the pair's delivery-ledger attempt that the report settles: the one decideAgentMessage
// took for a session with no record, or the one decideConsumerCopy takes before it reports the
// wake of a copy it held or could not hold (reportConsumerCopyWake). At the stream's last delivery
// it is the zero attempt where the ledger could not be read or held another pod's attempt
// (reportLedgerAttempt), and settles nothing.
//
// An edge listener reports no wake (cfg.edge): its grant may not publish the wake topic
// (natsgrant.Edge), so the stream would never store the report and the message would be sent
// back at every delivery. It acknowledges the message with no publish, logged and counted
// delivery_status="wake_left_to_shared", and records the pair. The shared listeners read the same
// message from their own durables and report the wake when no listener holds the session's
// interest row. A session whose row the edge holds gets no wake from any listener.
func reportNoRecordWake(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, read legionEntryRead, attempt dedupe.Attempt) {
	if cfg.edge != nil {
		applyDeliveryOutcome(cfg, item, deliveryOutcome{
			sessionID:    sessionID,
			attempt:      attempt,
			metricStatus: "wake_left_to_shared",
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelInfo, "edge listener left the agent wake to the shared listeners", sessionID, item.Topic, item.EventID, "wake_left_to_shared")
			},
			settle: settleRecord,
		})
		message.finalize(false)
		return
	}
	project := agentWakeProject(context.Background(), cfg.clk(), cfg.handoff, sessionID, read)
	project.count(cfg.wakesWithoutProject, wakeKindAgent)
	err := storeAgentWake(cfg.clk(), cfg.client, cfg.logger, sessionID, item.DedupeKey, project)
	if err == nil {
		applyDeliveryOutcome(cfg, item, deliveryOutcome{
			sessionID:    sessionID,
			attempt:      attempt,
			metricStatus: "wake_reported",
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelInfo, "listener agent wake reported", sessionID, item.Topic, item.EventID, "wake_reported")
			},
			settle: settleRecord,
		})
		message.finalize(false)
		return
	}
	if metadata := message.metadata; metadata != nil && metadata.NumDelivered < consumerMaxDeliver {
		cfg.deferredUnplaceable.take(metadata.Sequence.Stream)
		sendAgentMessageBack(cfg, message, item, sessionID, attempt)
		return
	}
	cfg.logger.DeliveryLog(slog.LevelWarn, "listener agent wake not stored", sessionID, item.Topic, item.EventID, "wake_not_stored",
		slog.String("error", err.Error()))
	cfg.ledger.Keep(attempt)
	message.finalize(false)
}

// unreadAgentDelivery decides a message whose session record could not be read: the read erred or
// timed out (session.AgentRecordUnread), so this listener cannot tell a live session from a gone
// one. It logs first and then decides. The first such answer for a message logs one WARN with the
// read's error, and no later one does (unplaceableDeferrals.firstUnread), at the last delivery
// too. A core delivery, or a durable one whose metadata does not parse, has no stream sequence to
// mark, so it logs the WARN at once. Below the stream's last delivery (consumerMaxDeliver) the
// message takes a free slot when there is one, is sent back for the agent wait whether or not it
// got one, its ledger attempt given up, and is decided again at its next delivery. At the last
// delivery the message is decided as one with no record (decideNoRecordAgentMessage); so is a core
// delivery, or a durable one whose metadata does not parse, which has no next delivery to decide
// it. The hand-off that decision offers reads the session from the bucket's leader itself, and
// hands nothing off for a session that read does not find gone. The hand-off or the wake comes
// only from a last delivery this process settles: JetStream stops at max_deliver with no word, so
// a 20th delivery the server counted but this process never settled (a crash, a kill, the bounded
// shutdown while it runs) ends the message with no hand-off, no wake and no line.
func unreadAgentDelivery(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, readErr error, attempt dedupe.Attempt) {
	metadata := message.metadata
	if metadata == nil || cfg.deferredUnplaceable.firstUnread(metadata.Sequence.Stream) {
		cfg.logger.DeliveryLog(slog.LevelWarn, "listener agent record unread", sessionID, item.Topic, item.EventID, "record_unread",
			slog.String("error", readErr.Error()))
	}
	if metadata == nil || metadata.NumDelivered >= consumerMaxDeliver {
		decideNoRecordAgentMessage(cfg, message, item, sessionID, attempt)
		return
	}
	cfg.deferredUnplaceable.take(metadata.Sequence.Stream)
	sendAgentMessageBack(cfg, message, item, sessionID, attempt)
}

// sendAgentMessageBack asks the stream to deliver an agent message again after the agent wait. The
// pair's ledger attempt goes first (clearLedgerAttempt), or the redelivery would
// be skipped as one already on its way (dedupe.InFlight), and the message is counted NAKed. A
// message whose handling the receiver cancelled on a shutdown comes back at once, or with a
// graceful stop's hand-back delay (retryAfter), so the pod that takes the lease next decides it
// first.
func sendAgentMessageBack(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, attempt dedupe.Attempt) {
	clearLedgerAttempt(cfg, item, attempt)
	cfg.messagesNAKed.Inc()
	message.retryAfter(cfg.agentWait())
}
