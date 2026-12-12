// The series of what each delivery to a session came to, from the frame a session relay sends to
// the session's receipt (docs/architecture.md, "Delivery and traffic series"): one counter of the
// outcomes, the refusals and the expiries by their reasons, the receipts after a hand-over, the
// open receipts a relay counts when it ends, the replies by word and the relays' moves by kind
// (relay_moves.go), and the gauges of the receipts open now, the messages framed with no receipt
// yet, the age of the oldest message owed and the owed messages waiting for a presence read.
// Every label takes its values from a fixed list, and metrics.Other for a value outside it, so
// the series a listener serves stay the ones these lists name. The session relay that owns a
// frame counts it once (sessionRelays and its identity records, delivery_identity.go); the
// socket bridge counts nothing a second time.

package main

import (
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
)

// Every series deliveryOutcomes writes.
const (
	deliveryOutcomesMetric  = "envoy_session_delivery_outcomes_total"
	deliveryRefusalsMetric  = "envoy_session_delivery_refusals_total"
	deliveryExpiriesMetric  = "envoy_session_delivery_expiries_total"
	handoverReceiptsMetric  = "envoy_session_delivery_handover_receipts_total"
	openReceiptsTotalMetric = "envoy_session_delivery_open_receipts_total"
	openReceiptsMetric      = "envoy_session_delivery_open_receipts"
	awaitingReceiptMetric   = "envoy_session_delivery_awaiting_receipt"
	owedOldestMetric        = "envoy_session_delivery_owed_oldest_seconds"
	presenceBacklogMetric   = "envoy_session_delivery_presence_backlog"
	relayRepliesMetric      = "envoy_relay_replies_total"
)

// The outcomes envoy_session_delivery_outcomes_total counts, each written at 0 from the start.
const (
	// outcomeSent: a frame a session relay published, once for each copy; a connection probe is no
	// frame of a relay and counts nothing.
	outcomeSent = "sent"
	// outcomeReceived: the relay's first receipt of a message above its stream's boundary H:
	// the delivered count.
	outcomeReceived = "received"
	// outcomeDone: the relay's first completion of a message by the session.
	outcomeDone = "done"
	// outcomeNak: a session's nak of a frame.
	outcomeNak = "nak"
	// outcomeRedelivered: a copy of an identity the relay sent before, with delivery count above 1,
	// or at or below its stream's prior-delivered position; the copy after a session nak is excluded.
	outcomeRedelivered = "redelivered"
	// outcomeRefused: the relay's first refusal of a message, by its reason
	// (envoy_session_delivery_refusals_total).
	outcomeRefused = "refused"
	// outcomeExpired: an owed copy the delivery path dropped, by its reason
	// (envoy_session_delivery_expiries_total).
	outcomeExpired = "expired"
	// outcomeDeadLetter: a kept role copy that ended with a dead letter stored for its sender.
	outcomeDeadLetter = "dead_letter"
	// outcomeGap: a notice to a session that messages may be missing.
	outcomeGap = "gap"
)

// deliveryOutcomeValues is the fixed list of envoy_session_delivery_outcomes_total's outcome label.
var deliveryOutcomeValues = []string{outcomeSent, outcomeReceived, outcomeDone, outcomeNak, outcomeRedelivered, outcomeRefused, outcomeExpired, outcomeDeadLetter, outcomeGap}

// refusalTooLarge is the refusal of a message whose frame NATS refused as past the server's
// maximum payload (sessionRelays.passTooLarge).
const refusalTooLarge = "too_large"

// deliveryRefusalReasons is the fixed list of envoy_session_delivery_refusals_total's reason label:
// a frame too large to relay, and each verdict the edge withholds a frame for (edgeFrameVerdict).
var deliveryRefusalReasons = []string{refusalTooLarge, withheldNotInProject, withheldProjectNotHeld, withheldAmbiguousKey, withheldPrototypeKey, withheldDispatchProjectUnread, withheldAnswerUnknown}

// The reasons envoy_session_delivery_expiries_total counts an expiry by.
const (
	// expiryKeptHour: a kept role copy dropped at the end of its keep window (keptRoleDroppedReport).
	expiryKeptHour = "kept_hour"
	// expiryStreamRemoved: a framed copy the stream removed before the session completed it.
	expiryStreamRemoved = "stream_removed"
	// expirySessionGone: the messages a session's consumer still owed when a delete took it
	// (sessionDelivery.deleteConsumer).
	expirySessionGone = "session_gone"
)

// deliveryExpiryReasons is the fixed list of envoy_session_delivery_expiries_total's reason label.
var deliveryExpiryReasons = []string{expiryKeptHour, expiryStreamRemoved, expirySessionGone}

// relayReplyWords are the session reply words; FixedCounter also serves metrics.Other at 0.
var relayReplyWords = []string{bus.RelayReplyReceived, bus.RelayReplyProgress, bus.RelayReplyDone, bus.RelayReplyNak}

// The states envoy_session_delivery_owed_oldest_seconds reads the oldest owed message by: the
// state of the session it is owed to (session.SessionRegistry.Lookup). A session past its gone
// horizon whose relay still runs answers nothing either, and reads unresponsive.
const (
	recipientLive         = "live"
	recipientUnresponsive = "unresponsive"
)

// deliveryOutcomes is the delivery series of one listener. A nil deliveryOutcomes counts nothing:
// a test's delivery that reads no count.
type deliveryOutcomes struct {
	outcomes   *metrics.FixedCounter
	refusals   *metrics.FixedCounter
	expiries   *metrics.FixedCounter
	handovers  *metrics.FixedCounter
	openTotals *metrics.FixedCounter
	moves      *metrics.FixedCounter
	replies    *metrics.FixedCounter
	// presence is the owed messages the presence observer left for its next cycle to read
	// (presenceObserver.cycle).
	presence *metrics.FixedGauge
	// relays is the session relay whose identity records the three gauges read at each scrape
	// (follow); nil until one follows, and the gauges read 0.
	relays atomic.Pointer[sessionRelays]
}

// newDeliveryOutcomes registers the delivery series on met, every series of their lists written
// from the start: the counters at 0, and the gauges computed at each scrape from the records of
// the relay that follows them (follow).
func newDeliveryOutcomes(met *metrics.Registry) *deliveryOutcomes {
	o := &deliveryOutcomes{
		outcomes: met.NewFixedCounter(deliveryOutcomesMetric,
			"Outcomes of the deliveries the listener's session relays made, each counted once by the relay that owns the frame: sent (each copy of a frame), received (the relay's first receipt of a message above its stream's boundary, the delivered count), done (its first completion), nak (a session's nak), redelivered (a repeated stored identity, a server delivery count above 1, or a sequence at or below the largest prior-delivered position read by the relay's starts on that stream; except the copy after a session nak), refused, expired, dead_letter, gap, other",
			metrics.Label{Name: "outcome", Values: deliveryOutcomeValues}),
		refusals: met.NewFixedCounter(deliveryRefusalsMetric,
			"Messages a session relay refused, once each, by the reason of the first refusal: too_large, or the edge's verdict (not_in_project, project_not_held, ambiguous_key, prototype_key, dispatch_project_unread, answer_unknown), other",
			metrics.Label{Name: "reason", Values: deliveryRefusalReasons}),
		expiries: met.NewFixedCounter(deliveryExpiriesMetric,
			"Owed messages the delivery path dropped, by reason: kept_hour (a kept role copy past its keep window), stream_removed (a framed copy the stream removed before its completion), session_gone (the messages a deleted session consumer still owed), other",
			metrics.Label{Name: "reason", Values: deliveryExpiryReasons}),
		handovers: met.NewFixedCounter(handoverReceiptsMetric,
			"First receipts of a session relay for a message at or below its stream's boundary, the stream's last sequence when the relay first saw that stream or last recreated its consumer there: messages an earlier relay may have framed and counted"),
		openTotals: met.NewFixedCounter(openReceiptsTotalMetric,
			"Receipts a session relay took and saw no completion for, counted when the relay ends; a run that a new run of the same relay replaces adds nothing"),
		moves: met.NewFixedCounter(relayMovesMetric,
			"Session relay starts that take a session over from another listener, once for each relay at its first consumer start, by kind: machine (an estimate: the session's previous entry named consumer delivery on another machine id), binding (an estimate: the session's previous relay ran in another process of this machine, whose binding this process took), other",
			metrics.Label{Name: "kind", Values: relayMoveKinds}),
		replies: met.NewFixedCounter(relayRepliesMetric,
			"Replies on a relay frame's reply subject, once each by word: received, progress, done, nak, other; the socket's marked withheld answers count nothing",
			metrics.Label{Name: "word", Values: relayReplyWords}),
		presence: met.NewFixedGauge(presenceBacklogMetric,
			"Owed messages, framed to a session with no completion seen, that the presence observer has yet to read for their presence in the stream: those its last cycle left over its bound of reads, or after a read that failed"),
	}
	met.NewFixedGaugeFunc(openReceiptsMetric,
		"Receipts the listener's session relays hold open now: taken, and no completion seen",
		func(...string) float64 { return float64(o.relays.Load().openReceiptsNow()) })
	met.NewFixedGaugeFunc(awaitingReceiptMetric,
		"Distinct stored messages the listener's session relays framed to a session with no receipt yet; a copy sent again counts once",
		func(...string) float64 { return float64(o.relays.Load().awaitingReceiptsNow()) })
	met.NewFixedGaugeFunc(owedOldestMetric,
		"Age in seconds of the oldest stored message a session relay of this listener framed and saw no completion for, by the state of the session it is owed to: live, unresponsive, other; 0 when none is owed",
		func(values ...string) float64 { return o.relays.Load().owedOldestSeconds(values[0]) },
		metrics.Label{Name: "recipient_state", Values: []string{recipientLive, recipientUnresponsive}})
	return o
}

// follow has the gauges read relays' identity records from here on.
func (o *deliveryOutcomes) follow(relays *sessionRelays) {
	if o != nil {
		o.relays.Store(relays)
	}
}

// count counts one outcome.
func (o *deliveryOutcomes) count(outcome string) {
	if o != nil {
		o.outcomes.Inc(outcome)
	}
}

// replied counts one reply by word, not a delivery outcome: repeated and unknown replies count
// too, but the socket's own marked answer to a withheld frame is no session's reply.
func (o *deliveryOutcomes) replied(word string, withheld bool) {
	if o != nil && !withheld {
		o.replies.Inc(word)
	}
}

// sent counts one copy a relay published, and redelivered beside it when the relay classified it
// as a repeat by stored identity, server delivery count or that stream's prior-delivered position.
// The load harness's count_at_send fault (fault_count_at_send.go, the tag envoyharnessfault) counts
// received here as well; every other build counts nothing more.
func (o *deliveryOutcomes) sent(redelivered bool) {
	if o == nil {
		return
	}
	o.outcomes.Inc(outcomeSent)
	faultCountReceivedAtSend(o)
	if redelivered {
		o.outcomes.Inc(outcomeRedelivered)
	}
}

// received counts a relay's first receipt of a message: as a receipt after a hand-over where its
// sequence is at or below that stream's boundary, and as received otherwise.
func (o *deliveryOutcomes) received(handover bool) {
	if o == nil {
		return
	}
	if handover {
		o.handovers.Inc()
		return
	}
	o.outcomes.Inc(outcomeReceived)
}

// refused counts a relay's first refusal of a message, under reason.
func (o *deliveryOutcomes) refused(reason string) {
	if o == nil {
		return
	}
	o.outcomes.Inc(outcomeRefused)
	o.refusals.Inc(reason)
}

// expired counts n owed messages the delivery path dropped, under reason.
func (o *deliveryOutcomes) expired(reason string, n uint64) {
	if o == nil || n == 0 {
		return
	}
	o.outcomes.Add(int64(n), outcomeExpired)
	o.expiries.Add(int64(n), reason)
}

// relayEnded counts the open receipts of a relay the finisher ended.
func (o *deliveryOutcomes) relayEnded(open int) {
	if o != nil {
		o.openTotals.Add(int64(open))
	}
}

// moved counts one relay start that took a session over from another listener, by kind.
func (o *deliveryOutcomes) moved(kind string) {
	if o != nil {
		o.moves.Inc(kind)
	}
}

// presenceBacklog serves n, the owed messages the presence observer's last cycle left to read.
func (o *deliveryOutcomes) presenceBacklog(n int) {
	if o != nil {
		o.presence.Set(float64(n))
	}
}

// listenerDeliverySeries is the series of a session's registration and delivery a listener builds
// on its registry: the refused registrations by cause (registration_refusals.go), the sessions
// without their consumer and the consumers' restarts (sessionConsumerCounts), and the delivery
// outcomes. main builds them here, and so does the test that holds every label of them to a fixed
// list.
type listenerDeliverySeries struct {
	refusals  *registrationRefusals
	consumers *sessionConsumerCounts
	outcomes  *deliveryOutcomes
}

// newListenerDeliverySeries registers a listener's registration and delivery series on met.
func newListenerDeliverySeries(met *metrics.Registry) listenerDeliverySeries {
	return listenerDeliverySeries{
		refusals:  newRegistrationRefusals(met),
		consumers: newSessionConsumerCounts(met),
		outcomes:  newDeliveryOutcomes(met),
	}
}
