package bus

import (
	"strings"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/servicedurables"
)

// DurableAcksMetric counts the acknowledgements a program sends for a service durable of its own,
// by the durable's value (servicedurables.Label) and the outcome: DurableAcked for an
// acknowledgement, DurableTerminal for a message a term or the durable's delivery limit ends
// (docs/architecture.md, "Service durables").
const DurableAcksMetric = "envoy_service_durable_acknowledgements_total"

// The outcomes of DurableAcksMetric.
const (
	DurableAcked    = "acked"
	DurableTerminal = "terminal"
)

// DurableAcks counts, in DurableAcksMetric, each answer a program sends a service durable of its
// own that settles a message there: an acknowledgement (Ack), a term (Term), and an answer to the
// last delivery the durable's delivery limit allows that is no acknowledgement (Ended), after
// which the server delivers the message no more. A program counts where it sends the answer, when
// it sends it, so the count has no lag and no gap at a recreated durable or a change of process.
// It counts nothing for a delivery it never took, the last one included, and nothing for an answer
// that asks for the message again. Counting changes no answer a program sends.
//
// Every value of the durable label is served at 0 from the program's start. A nil DurableAcks
// counts nothing, so a program, or a test, that registers none sends the same answers.
type DurableAcks struct {
	counter *metrics.FixedCounter
}

// NewDurableAcks registers DurableAcksMetric on r and answers the counts of it.
func NewDurableAcks(r *metrics.Registry) *DurableAcks {
	return &DurableAcks{counter: r.NewFixedCounter(DurableAcksMetric,
		"Answers a program sent a service durable of its own that settle a message there, when it sent them, by the durable's value: acked for an acknowledgement, terminal for a message a term or the durable's delivery limit ended",
		metrics.Label{Name: "durable", Values: servicedurables.Values()},
		metrics.Label{Name: "outcome", Values: []string{DurableAcked, DurableTerminal}},
	)}
}

// Ack counts an acknowledgement the program sent for a message of the durable named durable, a
// consumer name, under its value (servicedurables.Label), as DurableAcked.
func (a *DurableAcks) Ack(durable string) {
	a.count(durable, DurableAcked)
}

// Term counts a term the program sent for a message of the durable named durable, as
// DurableTerminal: the server delivers that message no more. No program sends a term today: the
// listener and Dispatch answer with an acknowledgement or a NAK alone.
func (a *DurableAcks) Term(durable string) {
	a.count(durable, DurableTerminal)
}

// Ended counts, as DurableTerminal, an answer the program sent the last delivery the delivery
// limit of the durable named durable allows that is no acknowledgement: a negative
// acknowledgement, which asks for a delivery the server makes no more, so the limit ends the
// message there. The caller judges the delivery the last from the message's delivery count and the
// limit it gave the durable.
func (a *DurableAcks) Ended(durable string) {
	a.count(durable, DurableTerminal)
}

func (a *DurableAcks) count(durable, outcome string) {
	if a == nil {
		return
	}
	a.counter.Inc(servicedurables.Label(durable), outcome)
}

// IsServiceDurable reports whether info, a consumer of the stream, is a service durable
// (docs/architecture.md, "Service durables"): it has a durable name, which a passed-over counter
// (pendingOn makes one with Name alone) and an operator's ephemeral consumer lack, and it is
// neither a session's consumer (SessionConsumerName) nor the census's own (CensusDurable).
func IsServiceDurable(info *jetstream.ConsumerInfo) bool {
	return info.Config.Durable != "" && !strings.HasPrefix(info.Name, sessionConsumerPrefix) && info.Name != CensusDurable
}
