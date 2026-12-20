package bus

import (
	"context"
	"errors"
	"log/slog"
	"sync"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/metrics"
)

// The logical publication counters registered by NewPublishes.
const (
	LogicalPublishesMetric      = "envoy_logical_publishes_total"
	LogicalPublishRecordsMetric = "envoy_logical_publish_records_total"
	LogicalPublishRetriesMetric = "envoy_logical_publish_retries_total"
)

// The fixed producer labels of the logical publication counters.
const (
	ProducerListenerPublish = "listener_publish"
	ProducerListenerSend    = "listener_send"
	ProducerWebhook         = "webhook"
	ProducerDispatchOutbox  = "dispatch_outbox"
)

// The native transports of a logical publication; mixed operations use metrics.Other.
const (
	TransportCore       = "core"
	TransportJetStream  = "jetstream"
	TransportUnobserved = "unobserved"
)

// Publishes counts producer operations separately from the native records and refused sends
// they make. It is registered once on the process's served registry.
type Publishes struct {
	logical, records, retries *metrics.FixedCounter
}

// NewPublishes registers the three logical publication counters, with their fixed label lists.
func NewPublishes(registry *metrics.Registry) *Publishes {
	producer := metrics.Label{Name: "producer", Values: []string{ProducerListenerPublish, ProducerListenerSend, ProducerWebhook, ProducerDispatchOutbox, metrics.Other}}
	return &Publishes{
		logical: registry.NewFixedCounter(LogicalPublishesMetric, "Logical producer publications, once per handling or committed outbox event", producer,
			metrics.Label{Name: "transport", Values: []string{TransportCore, TransportJetStream, TransportUnobserved, metrics.Other}}),
		records: registry.NewFixedCounter(LogicalPublishRecordsMetric, "Native stored records made by logical publications, including partial success", producer),
		retries: registry.NewFixedCounter(LogicalPublishRetriesMetric, "Native sends proven to have stored no new record; unknown sends count neither", producer),
	}
}

// PublishObservation is evidence from one native send, before a producer transforms its error.
// Acknowledged preserves the native acknowledgement even for a duplicate. Refused means the
// server answered that it stored nothing. A local no-send has Sent false. An unanswered send
// has neither Acknowledged nor Refused, and proves no storage outcome. A native entry's report of
// the transport it selected (reportSelectedTransport) carries no send, and has Sent false.
type PublishObservation struct {
	EventID, Subject, MsgID     string
	Transport                   string
	Ack                         StoredAck
	Acknowledged, Refused, Sent bool
	Err                         error
}

// PublishObserver receives each native send's evidence, including every synchronous resend.
// It must be safe to call concurrently. It adds no request or delivery decision.
type PublishObserver func(PublishObservation)

type publishObserverKey struct{}

// WithPublishObserver attaches observation to the caller's existing context without changing
// its deadline or cancellation. Internal work with another lifetime does not inherit it.
func WithPublishObserver(ctx context.Context, observer PublishObserver) context.Context {
	if observer == nil {
		return ctx
	}
	return context.WithValue(ctx, publishObserverKey{}, observer)
}

func publishObserver(ctx context.Context) PublishObserver {
	observer, _ := ctx.Value(publishObserverKey{}).(PublishObserver)
	return observer
}

// WithoutPublishObserver is ctx with no publication observer: its sends report to no operation,
// while its deadline, cancellation and every other value stay ctx's own. A producer's internal
// write made under an observed operation's context, which stores no record of that operation's
// envelope, takes it. WithPublishObserver with a nil observer leaves ctx's observer in place.
func WithoutPublishObserver(ctx context.Context) context.Context {
	if publishObserver(ctx) == nil {
		return ctx
	}
	return context.WithValue(ctx, publishObserverKey{}, PublishObserver(nil))
}

type publishIdentityKey struct{}
type publishIdentity struct{ eventID, msgID string }

func withPublishIdentity(ctx context.Context, eventID, msgID string) context.Context {
	if publishObserver(ctx) == nil {
		return ctx
	}
	return context.WithValue(ctx, publishIdentityKey{}, publishIdentity{eventID, msgID})
}

func storedObservation(ctx context.Context, subject, transport string) (PublishObserver, PublishObservation) {
	observer := publishObserver(ctx)
	if observer == nil {
		return nil, PublishObservation{}
	}
	identity, _ := ctx.Value(publishIdentityKey{}).(publishIdentity)
	return observer, PublishObservation{EventID: identity.eventID, Subject: subject, MsgID: identity.msgID, Transport: transport}
}

// reportSelectedTransport tells ctx's observer, at a native entry and before any check that can end
// the publish unsent, the transport that entry selected: a logical publication that never reaches
// its send still counts that transport, never other for want of an observation.
func reportSelectedTransport(ctx context.Context, eventID, subject, transport string) {
	if observer := publishObserver(ctx); observer != nil {
		observer(PublishObservation{EventID: eventID, Subject: subject, Transport: transport})
	}
}

// serverPublishRefusal accepts only positive server evidence, never a timeout or an arbitrary
// error a producer later returns. Permission denials here are correlated by subject and send.
func serverPublishRefusal(err error) bool {
	var api *nats.APIError
	return errors.As(err, &api) || errors.Is(err, ErrPublishDenied) ||
		errors.Is(err, nats.ErrNoStreamResponse) || errors.Is(err, nats.ErrNoResponders)
}

type publicationIdentity struct{ subject, msgID string }

type publicationEvidence struct {
	unknown, recorded, warned bool
	// A later new record cannot resolve the lost acknowledgement of an earlier copy.
	beforeRecord bool
	eventID      string
	// duplicateAt names the copy an existing producer read may resolve.
	duplicateAt uint64
}

// LogicalPublish holds only this handling's evidence. A later handling cannot resolve an
// earlier one's lost answer. The outbox retains it while an event is pending under this
// process's publisher hold.
type LogicalPublish struct {
	counts   *Publishes
	producer string
	// readsBack is set for an operation whose producer reads back the copy each Duplicate
	// acknowledgement names (BeginReadBack): only that read, through StoredCopy, counts the
	// record of a send whose acknowledgement was Duplicate.
	readsBack  bool
	mu         sync.Mutex
	transports uint8
	finished   bool
	ended      bool
	evidence   map[publicationIdentity]publicationEvidence
}

// Observer is nil when this operation is uninstrumented, so callers need no extra context or
// callback work on a producer that was given no counters.
func (p *LogicalPublish) Observer() PublishObserver {
	if p == nil {
		return nil
	}
	return p.Observe
}

// Begin starts one operation. Finish counts it once, after all its copies; outbox callers call
// Finish only for ids returned by their first committed guarded publication update.
func (p *Publishes) Begin(producer string) *LogicalPublish {
	if p == nil {
		return nil
	}
	return &LogicalPublish{counts: p, producer: producer}
}

// BeginReadBack starts one operation of a producer that reads back the stored copy each
// Duplicate acknowledgement names, as the listener's send and publish routes do. A Duplicate
// acknowledgement counts its retry and no record, whatever send before it went unanswered and
// whether it answers a resend (StoredAck.Resent): only the producer's read of that copy, which
// it reports through StoredCopy, counts a record.
func (p *Publishes) BeginReadBack(producer string) *LogicalPublish {
	operation := p.Begin(producer)
	if operation != nil {
		operation.readsBack = true
	}
	return operation
}

// StoredCopy reports an existing ownership read at a Duplicate acknowledgement's sequence.
// Only the request's original fresh EventID proves its ownership. An outgoing envelope that
// retained an earlier sender's EventID cannot resolve ownership, even on a successful read.
// Raw hand-offs have no native envelope EventID; their caller compares the hand-off's envelope.
func (p *LogicalPublish) StoredCopy(subject string, sequence uint64, storedEventID, requestEventID string) {
	if p == nil || sequence == 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for key, state := range p.evidence {
		if key.subject != subject || state.duplicateAt != sequence {
			continue
		}
		if state.eventID != "" && state.eventID != requestEventID {
			p.warnUnresolved(key, &state, "no_readback")
		} else {
			if storedEventID == requestEventID && !state.recorded {
				p.counts.records.Inc(p.producer)
				state.recorded = true
			}
			state.unknown = state.beforeRecord
		}
		p.evidence[key] = state
	}
}

// ReadBackFailed reports a failed existing ownership read, without adding any request.
func (p *LogicalPublish) ReadBackFailed(subject string, sequence uint64) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for key, state := range p.evidence {
		if key.subject == subject && state.duplicateAt == sequence {
			p.warnUnresolved(key, &state, "readback_failed")
			p.evidence[key] = state
		}
	}
}

func (p *LogicalPublish) warnUnresolved(key publicationIdentity, state *publicationEvidence, cause string) {
	if !state.unknown || state.warned {
		return
	}
	slog.Warn("envoy logical publish ownership unresolved",
		slog.String("producer", p.producer), slog.String("subject", key.subject),
		slog.String("message_id", key.msgID), slog.String("cause", cause))
	state.warned = true
}

func (p *LogicalPublish) Observe(observation PublishObservation) {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	switch observation.Transport {
	case TransportCore:
		p.transports |= 1
	case TransportJetStream:
		p.transports |= 2
	case TransportUnobserved:
		p.transports |= 4
	}
	if !observation.Sent {
		return
	}
	key := publicationIdentity{observation.Subject, observation.MsgID}
	state := p.evidence[key]
	switch {
	case observation.Acknowledged && !observation.Ack.Duplicate:
		p.counts.records.Inc(p.producer)
		state.recorded = true
		state.beforeRecord = state.beforeRecord || state.unknown
	case observation.Acknowledged:
		p.counts.retries.Inc(p.producer)
		state.eventID = observation.EventID
		if p.readsBack {
			state.duplicateAt = observation.Ack.Sequence
		} else {
			p.warnUnresolved(key, &state, "no_readback")
		}
	case observation.Refused:
		p.counts.retries.Inc(p.producer)
	default:
		if !state.unknown {
			state.warned = false
		}
		state.unknown = true
	}
	if p.ended {
		p.warnUnresolved(key, &state, "no_readback")
	}
	if observation.MsgID != "" {
		if p.evidence == nil {
			p.evidence = make(map[publicationIdentity]publicationEvidence)
		}
		p.evidence[key] = state
	}
}

func (p *LogicalPublish) Finish() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.finished {
		return
	}
	p.finished = true
	p.ended = true
	p.unresolved()
	transport := TransportUnobserved
	switch p.transports {
	case 1:
		transport = TransportCore
	case 2:
		transport = TransportJetStream
	case 3:
		transport = metrics.Other
	}
	p.counts.logical.Inc(p.producer, transport)
}

// Unresolved reports outcomes discarded without completing a logical publication, as when an
// outbox publisher hold ends. It never changes the logical, record or retry counters.
func (p *LogicalPublish) Unresolved() {
	if p == nil {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.ended = true
	p.unresolved()
}

func (p *LogicalPublish) unresolved() {
	for key, state := range p.evidence {
		p.warnUnresolved(key, &state, "no_readback")
		p.evidence[key] = state
	}
}
