// The policy for a message on the agent subject of a session this listener finds no record of:
// the one wait before the message is decided, the set that caps how many first deliveries of such
// messages wait at once and expires a slot whose message never comes back, the decision itself
// (a session whose plugin answers the probe of its relay subject keeps the message for its own
// consumer, a stopped Legion agent's daemon is offered it, and any other session's wake is
// reported), and a read of the session record that did not answer (unreadAgentDelivery).

package main

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
)

// unplaceableDeferralCap bounds how many agent messages this listener holds back at one time,
// across every handler it builds (unplaceableDeferrals): the first deliveries of messages to
// sessions with no record, which wait the agent wait, the copies it holds back for a session's
// own consumer to take (consumer_hold.go), which wait consumerCopyHold, and the copies it holds
// for a session with no record whose plugin answers its probe, or whose probe failed (waitsAgain).
// A message that waits is NAKed rather than ACKed, so it keeps one of the durable's MaxAckPending
// slots (consumerMaxAckPending, durable.go: 256) for the whole wait instead of giving it back at
// once: without a bound, enough such messages would hold every slot this machine's durable has
// and stall it for every topic. A quarter of the budget leaves three quarters for that traffic. A
// first delivery that arrives while the cap is reached reports its wake at once, whichever of the
// two holds it asked for; a copy for a running session is acknowledged as a skip, and one whose
// probe failed is decided as a copy for a stopped session. A message sent back after a report the
// stream did not store, or after a read of the record that did not answer, takes a free slot when
// there is one and is sent back whether or not it got one (reportNoRecordWake,
// unreadAgentDelivery), so the cap bounds every wait but those.
// TestUnplaceableRetryWindowFitsTheBoundsItDependsOn pins the relation.
const unplaceableDeferralCap = consumerMaxAckPending / 4

// defaultUnplaceableRetryWindow is the agent wait main.go uses when ENVOY_UNPLACEABLE_RETRY_WINDOW
// is unset or unreadable: a minute, long enough for a session whose process is restarting to
// register again, so its consumer delivers the message and no wake is reported.
const defaultUnplaceableRetryWindow = 60 * time.Second

// unplaceableDeferralExpiry is how long a slot in unplaceableDeferrals lasts after the delivery
// that took it, for a set whose wait is window: the longest a message that waits can stay pending
// before a delivery of it reaches this listener's handler again and gives the slot back. It is the
// sum of three waits:
//   - the window (none when it is at or below zero), the NAK delay the wait asks for: the stream
//     redelivers no sooner;
//   - listenerConsumerAckWait (durable.go; consumerAckWait, 60 s, in every build but a test's that
//     sets consumerAckWaitBuild): finalizeAfter's NAK is fire-and-forget, and one lost on the wire
//     leaves the message pending until the AckWait of the delivery that took the slot runs out,
//     which began before the slot was taken, so it ends inside this term;
//   - a margin of one more listenerConsumerAckWait for the redelivery to wait in this listener's
//     client buffer behind the deliveries ahead of it before its handler runs the release. A
//     handler that is further behind than that has let the stream redeliver the message again in
//     the meantime.
//
// 180 s at the default window and a 60 s ack wait. A slot older than that belongs to a message
// that is not coming back here - the stream dropped or purged it, or its redelivery reached
// another subscriber - and take reclaims it. TestUnplaceableRetryWindowFitsTheBoundsItDependsOn
// pins that it exceeds the first two terms, so a message that is still pending never has its slot
// reclaimed early. A copy held for a session's consumer waits consumerCopyHold, which is below
// the window every deployment runs (consumer_hold.go), so the same expiry bounds it with room to
// spare; it also bounds how long the set remembers that it held such a copy (release).
func unplaceableDeferralExpiry(window time.Duration) time.Duration {
	return max(window, 0) + 2*listenerConsumerAckWait()
}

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
// with a record past the gone horizon (session.AgentNoRecord). Its first delivery waits once for
// the record: it takes a slot in the set and is sent back for the agent wait, with no line logged,
// so that a session that is only restarting registers again and its consumer delivers the message
// with no wake. Its next delivery reads the record again (agentSubjectDelivery), and when there is
// still none it decides the message (decideNoRecordAgentMessage): it probes the session, holds the
// message for another wait where the session runs or the probe failed (waitsAgain), offers a
// stopped Legion agent's daemon the message, and reports any other session's wake. A message that
// has no wait to take is decided at once: under a window at or below zero; on a core delivery, or
// a durable one whose metadata does not parse, since nothing bounds its wait; and on a first
// delivery that finds unplaceableDeferralCap messages already waiting, which first writes one WARN
// naming the cap (agentWaitUnheldLine), as a copy the cap refuses its hold does
// (consumerCopyUnheldLine). Every later delivery is decided at once too: the wait for the record
// is spent, whether it was this path's or the one an unanswered read took (unreadAgentDelivery).
func noRecordAgentDelivery(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string) {
	if metadata := message.metadata; metadata != nil && metadata.NumDelivered == 1 && cfg.agentWait() > 0 {
		if cfg.deferredUnplaceable.take(metadata.Sequence.Stream) {
			sendAgentMessageBack(cfg, message, item, sessionID)
			return
		}
		cfg.logger.DeliveryLog(slog.LevelWarn, agentWaitUnheldLine, sessionID, item.Topic, item.EventID, "deferral_cap",
			slog.String("reason", "deferral_cap"), slog.Int("cap", unplaceableDeferralCap))
	}
	decideNoRecordAgentMessage(cfg, message, item, sessionID)
}

// agentWaitUnheldLine is the WARN a delivery to a session with no record writes when the cap
// leaves it no slot for the agent wait: a first delivery before its wake is decided at once, a
// copy held for a running session before it is acknowledged as a skip, and a copy whose probe
// failed before it is decided as one for a stopped session (waitsAgain). A deployment that logs it
// often is one whose agent-subject traffic is past what the cap bears.
const agentWaitUnheldLine = "listener could not hold a message for the agent wait"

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
// took is (acknowledgeConsumerCopy). That is the order a copy reaches here in when the
// session's process read it and the session's stop then landed before this listener's durable
// delivered it. A read of the consumer that did not answer is no evidence that it took the copy,
// and is logged and decided on as one it did not take. A core delivery, or a durable one whose
// metadata will not parse, has no sequence to read the consumer against, and a listener that may
// not read session consumers (readsSessionConsumers) makes no read: an edge listener decides
// nothing a read could change (reportNoRecordWake), and the listener beside envoy-dispatch, whose
// NATS user holds none of the session consumers' calls (natsgrant.Dispatch), decides the copy as
// it did before this read. That listener decides every message whose row names no listener, as
// every shared listener does, so for a session that read its message before its stop the
// listeners that hold the calls report no wake and it still reports one under the message's key:
// the dedupe holds on those listeners alone, and the role is resumed for that message, as it was
// before the read. Leaving the message to those listeners instead would lose its wake wherever
// none decides it.
//
// After that check, and before the offer, the session is judged as the send route judges it
// (judgeSession): a message is offered or woken for only where the session is stopped, or where
// its probe failed and the message can wait no longer. A session whose plugin answers the probe of
// its relay subject runs, and registers again within one heartbeat, so its copy is the consumer's
// (heldForRunningSession); a probe that failed reads it neither running nor stopped, and is asked
// again after another wait where the message can take one (unprobedAgentDelivery). An edge
// listener makes no probe: it decides nothing a probe could change (reportNoRecordWake).
func decideNoRecordAgentMessage(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string) {
	if envoyReceipt(item) {
		// A receipt wakes nobody and is handed off to nobody (envoyReceipt).
		acknowledgeConsumerCopy(cfg, message, item, sessionID, nil)
		return
	}
	if metadata := message.metadata; metadata != nil && readsSessionConsumers(cfg) {
		took, err := consumerTookCopy(cfg, sessionID, metadata.Sequence.Stream)
		if err != nil {
			cfg.logger.DeliveryLog(slog.LevelWarn, "listener could not read how far the session's consumer has read, so it decides the message as one the consumer did not take",
				sessionID, item.Topic, item.EventID, "consumer_unread", slog.String("error", err.Error()))
		}
		if took {
			acknowledgeConsumerCopy(cfg, message, item, sessionID, nil)
			return
		}
	}
	if cfg.edge == nil {
		heard, err := probeRelaySubject(context.Background(), cfg.clk(), cfg.client, cfg.probeRequest, sessionID)
		switch judgeSession(sessionReading{heard: heard}) {
		case sessionRuns:
			heldForRunningSession(cfg, message, item, sessionID)
			return
		case sessionUnread:
			if unprobedAgentDelivery(cfg, message, item, sessionID, err) {
				return
			}
		}
	}
	offered, read := offerAgentDeliveryToLegion(cfg, message, item, sessionID)
	if offered {
		return
	}
	reportNoRecordWake(cfg, message, item, sessionID, read)
}

// heldForRunningSession keeps a message for a session with no record whose plugin answers the
// probe of its relay subject: the session runs, so the message is neither handed off nor woken
// for, and its consumer, the one its next registration starts among them, delivers it. It waits
// again where it can (waitsAgain), so a session that stops answering meanwhile is decided again at
// its next delivery. Otherwise, since a running session is owed nothing to decide at once, it is
// acknowledged as a skip, as a copy of a session with a record is.
func heldForRunningSession(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string) {
	if waitsAgain(cfg, message, item, sessionID) {
		return
	}
	applyDeliveryOutcome(cfg, item, deliveryOutcome{sessionID: sessionID, metricStatus: "skipped", clearAttempt: true})
	message.finalize(false)
}

// unprobedAgentDelivery is the decision on a message for a session with no record whose probe
// failed (sessionUnread): this listener cannot tell a running session from a stopped one. It logs
// a WARN naming the probe's error and, where the message can wait (waitsAgain), sends it back to
// be asked again at its next delivery, handing nothing off and reporting no wake. It reports
// whether the message waits. One that cannot - past the deferral cap, at the stream's last
// delivery, or with nothing that redelivers it - its caller decides as a message for a stopped
// session, offered to its Legion daemon and else woken for, so a failed probe loses no hand-off
// and no wake.
func unprobedAgentDelivery(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, probeErr error) bool {
	cfg.logger.DeliveryLog(slog.LevelWarn, "listener could not probe the session's relay subject",
		sessionID, item.Topic, item.EventID, "probe_unread", slog.String("error", probeErr.Error()))
	return waitsAgain(cfg, message, item, sessionID)
}

// waitsAgain sends a message for a session with no record back for another agent wait where it
// can: below the stream's last delivery (consumerMaxDeliver), with a wait to take, and with a slot
// of the deferral cap (unplaceableDeferralCap). It reports whether the message waits. One the cap
// leaves no slot writes the cap's WARN (agentWaitUnheldLine) once.
func waitsAgain(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string) bool {
	metadata := message.metadata
	if metadata == nil || metadata.NumDelivered >= consumerMaxDeliver || cfg.agentWait() <= 0 {
		return false
	}
	if cfg.deferredUnplaceable.take(metadata.Sequence.Stream) {
		sendAgentMessageBack(cfg, message, item, sessionID)
		return true
	}
	// A first delivery comes here only after noRecordAgentDelivery found the cap full and wrote
	// its WARN.
	if metadata.NumDelivered > 1 {
		cfg.logger.DeliveryLog(slog.LevelWarn, agentWaitUnheldLine, sessionID, item.Topic, item.EventID, "deferral_cap",
			slog.String("reason", "deferral_cap"), slog.Int("cap", unplaceableDeferralCap))
	}
	return false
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
// decide it, and a copy it already held under that key counts as stored. A stored
// report is logged and counted delivery_status="wake_reported", and the message is acknowledged;
// its attempt entry stays, so a redelivery an acknowledgement lost on the wire brings is an
// attempt-dedupe skip and reports no second wake. A report the stream did not store both copies
// of sends the message back for the agent wait, so its next delivery reads the record again and
// tries the report again; it takes a free slot when there is one, and is sent back whether or not
// it got one. At the stream's last delivery (consumerMaxDeliver), or with nothing that redelivers
// or bounds the message - a core delivery, or metadata that does not parse - a report not stored
// is logged and the message is acknowledged, since the stream sends it no more.
//
// An edge listener reports no wake (cfg.edge): its grant may not publish the wake topic
// (natsgrant.Edge), so the stream would never store the report and the message would be sent
// back at every delivery. It acknowledges the message with no publish, logged and counted
// delivery_status="wake_left_to_shared". The shared listeners read the same message from their own
// durables and report the wake when no listener holds the session's interest row. A session whose
// row the edge holds gets no wake from any listener.
func reportNoRecordWake(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, read legionEntryRead) {
	if cfg.edge != nil {
		applyDeliveryOutcome(cfg, item, deliveryOutcome{
			sessionID:    sessionID,
			metricStatus: "wake_left_to_shared",
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelInfo, "edge listener left the agent wake to the shared listeners", sessionID, item.Topic, item.EventID, "wake_left_to_shared")
			},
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
			metricStatus: "wake_reported",
			log: func(logger *logging.Logger) {
				logger.DeliveryLog(slog.LevelInfo, "listener agent wake reported", sessionID, item.Topic, item.EventID, "wake_reported")
			},
		})
		message.finalize(false)
		return
	}
	if metadata := message.metadata; metadata != nil && metadata.NumDelivered < consumerMaxDeliver {
		cfg.deferredUnplaceable.take(metadata.Sequence.Stream)
		sendAgentMessageBack(cfg, message, item, sessionID)
		return
	}
	cfg.logger.DeliveryLog(slog.LevelWarn, "listener agent wake not stored", sessionID, item.Topic, item.EventID, "wake_not_stored",
		slog.String("error", err.Error()))
	message.finalize(false)
}

// unreadAgentDelivery decides a message whose session record could not be read: the read erred or
// timed out (session.AgentRecordUnread), so this listener cannot tell a live session from a gone
// one. It logs first and then decides. The first such answer for a message logs one WARN with the
// read's error, and no later one does (unplaceableDeferrals.firstUnread), at the last delivery
// too. A core delivery, or a durable one whose metadata does not parse, has no stream sequence to
// mark, so it logs the WARN at once. Below the stream's last delivery (consumerMaxDeliver) the
// message takes a free slot when there is one, is sent back for the agent wait whether or not it
// got one, and is decided again at its next delivery. At the last delivery the message is decided
// as one with no record (decideNoRecordAgentMessage); so is a core delivery, or a durable one whose
// metadata does not parse, which has no next delivery to decide it. The hand-off that decision
// offers reads the session from the bucket's leader itself, and hands nothing off for a session
// that read does not find gone. The hand-off or the wake comes only from a last delivery this
// process settles: JetStream stops at max_deliver with no word, so a 20th delivery the server
// counted but this process never settled (a crash, a kill, the bounded shutdown while it runs)
// ends the message with no hand-off, no wake and no line.
func unreadAgentDelivery(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string, readErr error) {
	metadata := message.metadata
	if metadata == nil || cfg.deferredUnplaceable.firstUnread(metadata.Sequence.Stream) {
		cfg.logger.DeliveryLog(slog.LevelWarn, "listener agent record unread", sessionID, item.Topic, item.EventID, "record_unread",
			slog.String("error", readErr.Error()))
	}
	if metadata == nil || metadata.NumDelivered >= consumerMaxDeliver {
		decideNoRecordAgentMessage(cfg, message, item, sessionID)
		return
	}
	cfg.deferredUnplaceable.take(metadata.Sequence.Stream)
	sendAgentMessageBack(cfg, message, item, sessionID)
}

// sendAgentMessageBack asks the stream to deliver an agent message again after the agent wait. The
// attempt entry agentSubjectDelivery recorded goes first, or the redelivery would be skipped as one
// already on its way, and the message is counted NAKed.
func sendAgentMessageBack(cfg listenerDeliveryHandlerConfig, message deliveryMessage, item contracts.Envelope, sessionID string) {
	cfg.attemptCache.Clear(item.DedupeKey, sessionID)
	cfg.messagesNAKed.Inc()
	message.finalizeAfter(cfg.agentWait())
}
