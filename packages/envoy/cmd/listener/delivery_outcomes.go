package main

import (
	"sync/atomic"

	"github.com/cybermonklabs/legion/packages/envoy/eventline"
	"github.com/cybermonklabs/legion/packages/envoy/internal/copyrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	deliveryOutcomesMetric   = "envoy_session_delivery_outcomes_total"
	deliveryRefusalsMetric   = "envoy_session_delivery_refusals_total"
	deliveryExpiriesMetric   = "envoy_session_delivery_expiries_total"
	handoverReceiptsMetric   = "envoy_session_delivery_handover_receipts_total"
	openReceiptsTotalMetric  = "envoy_session_delivery_open_receipts_total"
	historyEvictedMetric     = "envoy_session_delivery_history_evicted_total"
	openReceiptsMetric       = "envoy_session_delivery_open_receipts"
	awaitingReceiptMetric    = "envoy_session_delivery_awaiting_receipt"
	owedOldestMetric         = "envoy_session_delivery_owed_oldest_seconds"
	presenceBacklogMetric    = "envoy_session_delivery_presence_backlog"
	expiryPlaceAgeMetric     = "envoy_expiry_walk_place_age_seconds"
	expiryKnownFromAgeMetric = "envoy_expiry_walk_known_from_age_seconds"
	expiryFrontOverdueMetric = "envoy_expiry_front_overdue_seconds"
)

const (
	outcomeSent        = string(eventline.DeliverySent)
	outcomeReceived    = string(eventline.DeliveryReceived)
	outcomeDone        = string(eventline.DeliveryDone)
	outcomeNak         = string(eventline.DeliveryNak)
	outcomeRedelivered = string(eventline.DeliveryRedelivered)
	outcomeRefused     = string(eventline.DeliveryRefused)
	outcomeExpired     = "expired"
	outcomeDeadLetter  = string(eventline.DeliveryDeadLetter)
	outcomeGap         = string(eventline.DeliveryGap)
)

var deliveryOutcomeValues = []string{outcomeSent, outcomeReceived, outcomeDone, outcomeNak, outcomeRedelivered, outcomeRefused, outcomeExpired, outcomeDeadLetter, outcomeGap}

const refusalTooLarge = "too_large"

var deliveryRefusalReasons = append([]string{refusalTooLarge, withheldNotInProject, withheldProjectNotHeld, withheldAmbiguousKey, withheldPrototypeKey, withheldDispatchProjectUnread, withheldAnswerUnknown, withheldPrivateProject, withheldFrameUnread, withheldAnotherSessionForm, withheldSessionList, native.ForgedSourceReason, topicMismatchReason, copyrules.ForgedTopic}, copyrules.LaneRefusals()...)

const (
	expiryKeptHour      = eventline.ExpiredKeptHour
	expiryStreamRemoved = eventline.ExpiredStreamRemoved
	expirySessionGone   = eventline.ExpiredSessionGone
)

var deliveryExpiryReasons = []string{string(expiryKeptHour), string(expiryStreamRemoved), string(expirySessionGone)}

const (
	recipientLive         = listenerwire.SessionLive
	recipientUnresponsive = listenerwire.SessionUnresponsive
)

type deliveryOutcomes struct {
	outcomes   *metrics.FixedCounter
	refusals   *metrics.FixedCounter
	expiries   *metrics.FixedCounter
	handovers  *metrics.FixedCounter
	openTotals *metrics.FixedCounter
	evictions  *metrics.FixedCounter
	moves      *metrics.FixedCounter
	presence   *metrics.FixedGauge
	relays     atomic.Pointer[sessionRelays]
}

func newDeliveryOutcomes(met *metrics.Registry) *deliveryOutcomes {
	o := &deliveryOutcomes{
		outcomes: met.NewFixedCounter(deliveryOutcomesMetric,
			"Outcomes of the listener's deliveries to sessions: sent (each copy of a frame), received (the relay's first receipt of a message above its stream's boundary, the delivered count), done (its first completion), nak (a session's nak), redelivered (a repeated stored identity, a server delivery count above 1, or a sequence at or below the largest prior-delivered position read by the relay's starts on that stream; except the copy after a session nak), refused, expired, dead_letter (each confirmed publish of a dead letter to a message's sender, one more where the message is ended again), gap, other",
			metrics.Label{Name: "outcome", Values: deliveryOutcomeValues}),
		refusals: met.NewFixedCounter(deliveryRefusalsMetric,
			"Messages a session relay refused, once each, by the reason of the first refusal: too_large, the edge's verdict (not_in_project, project_not_held, ambiguous_key, prototype_key, dispatch_project_unread, answer_unknown), the private-project rule's off the edge (private_project_not_named, frame_unread, or the edge's reason for a frame no read can place), a copy on another session's per-session form (another_session_form), a session's list, its own included (session_list), a message whose topic or role mark names what the subject it is stored on does not, or cannot be read, or whose envelope holds a doubled field (forged_topic), or a message on the broker's or the notice lane that its writer did not store (lane_header_block, lane_direct_get, lane_message_id), other",
			metrics.Label{Name: "reason", Values: deliveryRefusalReasons}),
		expiries: met.NewFixedCounter(deliveryExpiriesMetric,
			"Owed messages the delivery path dropped, by reason: kept_hour (a kept role copy past its keep window), stream_removed (a framed copy the stream removed before its completion), session_gone (the messages a deleted session consumer still owed), other",
			metrics.Label{Name: "reason", Values: deliveryExpiryReasons}),
		handovers: met.NewFixedCounter(handoverReceiptsMetric,
			"First receipts of a session relay for a message at or below its stream's boundary, the stream's last sequence when the relay first saw that stream or last had its consumer made again or its messages put back there: messages an earlier relay may have framed and counted"),
		openTotals: met.NewFixedCounter(openReceiptsTotalMetric,
			"Receipts a session relay took and saw no completion for, counted when the relay ends; a run that a new run of the same relay replaces adds nothing"),
		evictions: met.NewFixedCounter(historyEvictedMetric,
			"Messages a session relay acknowledged without a counted completion and then forgot, the lowest stream sequence first, past the number it keeps for a session: a later answer to one counts nothing"),
		moves: met.NewFixedCounter(relayMovesMetric,
			"Session relay starts that take a session over from another listener, once for each relay at its first consumer start, by kind: machine (an estimate: the session's previous entry named consumer delivery on another machine id), binding (an estimate: the session's previous relay ran in another process of this machine, whose binding this process took), other",
			metrics.Label{Name: "kind", Values: relayMoveKinds}),
		presence: met.NewFixedGauge(presenceBacklogMetric,
			"Owed messages, framed to a session with no completion seen, whose presence in the stream the presence observer has not settled: those its last cycle left over its bound of reads or after a read that failed, and those it could not read with no proof that the stream removed them"),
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
	met.NewFixedGaugeFunc(expiryPlaceAgeMetric,
		"Age in seconds of the oldest stored message the expiry walk has not passed, as this listener last read it, and in front of a message that the server cannot load, that of the last one it has passed; 0 when the walk has passed every stored message or the stream has no age limit",
		func(...string) float64 { return o.relays.Load().expiryPlaceAgeSeconds() })
	met.NewFixedGaugeFunc(expiryKnownFromAgeMetric,
		"Seconds since the expiry walk last took its known_from sequence: at its first walk of the stream, or when messages can have left the stream before it read them; 0 until the walk has a place",
		func(...string) float64 { return o.relays.Load().expiryKnownFromAgeSeconds() })
	met.NewFixedGaugeFunc(expiryFrontOverdueMetric,
		"Seconds for which this listener has seen one message stand as the stream's first with no time or over the stream's age limit, which a message that the server cannot load does; 0 otherwise",
		func(...string) float64 { return o.relays.Load().expiryFrontOverdueSeconds() })
	return o
}

func (o *deliveryOutcomes) follow(relays *sessionRelays) {
	if o != nil {
		o.relays.Store(relays)
	}
}

type countedDelivery struct {
	streamSeq     uint64
	subject       string
	role          string
	session       string
	deliveryCount uint64
}

func (d countedDelivery) write(outcome eventline.DeliveryOutcome) {
	kind, recipient := eventline.RecipientSession, d.session
	if d.role != "" {
		kind, recipient = eventline.RecipientRole, d.role
	}
	eventline.NewDelivery(d.streamSeq, d.subject, kind, recipient, outcome, d.deliveryCount).Write()
}

func (o *deliveryOutcomes) count(outcome eventline.DeliveryOutcome, n uint64) {
	if o == nil {
		return
	}
	switch outcome := outcome.(type) {
	case eventline.ExpiryReason:
		o.outcomes.Add(int64(n), outcomeExpired)
		o.expiries.Add(int64(n), string(outcome))
	case eventline.DeliveryResult:
		o.outcomes.Add(int64(n), string(outcome))
	}
}

func (o *deliveryOutcomes) one(d countedDelivery, outcome eventline.DeliveryOutcome) {
	d.write(outcome)
	o.count(outcome, 1)
}

func (o *deliveryOutcomes) many(session string, n uint64, outcome eventline.DeliveryOutcome) {
	eventline.NewDeliveries(session, n, outcome).Write()
	o.count(outcome, n)
}

func (o *deliveryOutcomes) sent(d countedDelivery, redelivered bool) {
	o.one(d, eventline.DeliverySent)
	if redelivered {
		o.one(d, eventline.DeliveryRedelivered)
	}
}

func (o *deliveryOutcomes) received(d countedDelivery, handover bool) {
	if !handover {
		o.one(d, eventline.DeliveryReceived)
	} else if o != nil {
		o.handovers.Inc()
	}
}

func (o *deliveryOutcomes) done(d countedDelivery) { o.one(d, eventline.DeliveryDone) }

func (o *deliveryOutcomes) nak(d countedDelivery) { o.one(d, eventline.DeliveryNak) }

func (o *deliveryOutcomes) refused(d countedDelivery, reason string) {
	o.one(d, eventline.DeliveryRefused)
	if o != nil {
		o.refusals.Inc(reason)
	}
}

func (o *deliveryOutcomes) expired(session string, reason eventline.ExpiryReason, n uint64) {
	if n > 0 {
		o.many(session, n, reason)
	}
}

func (o *deliveryOutcomes) keptExpired(d countedDelivery) { o.one(d, expiryKeptHour) }

func (o *deliveryOutcomes) deadLetter(d countedDelivery) { o.one(d, eventline.DeliveryDeadLetter) }

func (o *deliveryOutcomes) gap(session string) { o.many(session, 1, eventline.DeliveryGap) }

func (o *deliveryOutcomes) relayEnded(open int) {
	if o != nil {
		o.openTotals.Add(int64(open))
	}
}

func (o *deliveryOutcomes) historyEvicted() {
	if o != nil {
		o.evictions.Inc()
	}
}

func (o *deliveryOutcomes) moved(kind string) {
	if o != nil {
		o.moves.Inc(kind)
	}
}

func (o *deliveryOutcomes) presenceBacklog(n int) {
	if o != nil {
		o.presence.Set(float64(n))
	}
}

type listenerDeliverySeries struct {
	refusals  *registrationRefusals
	consumers *sessionConsumerCounts
	outcomes  *deliveryOutcomes
}

func newListenerDeliverySeries(met *metrics.Registry) listenerDeliverySeries {
	return listenerDeliverySeries{
		refusals:  newRegistrationRefusals(met),
		consumers: newSessionConsumerCounts(met),
		outcomes:  newDeliveryOutcomes(met),
	}
}
