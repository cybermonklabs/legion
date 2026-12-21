package notice

import "github.com/sjawhar/legion/daemon/internal/core"

// Carrier is one of the two writes the runner makes after a notice leaves its recipient.
type Carrier string

const (
	IssueCarrier Carrier = "issue"
	AlertCarrier Carrier = "alert"
)

// OutageContribution identifies a failed write for the project's shared outage collector.
// An empty Carrier means no contribution.
type OutageContribution struct {
	ID      string
	Carrier Carrier
}

// CarrierEvent is an ordinary notice event or the failure of one of its fallback writes.
type CarrierEvent struct {
	event   Event
	failure OutageContribution
}

func CarrierNoticeEvent(e Event) CarrierEvent { return CarrierEvent{event: e} }

func CarrierFailedEvent(id string, carrier Carrier, at core.Time) CarrierEvent {
	return CarrierEvent{event: TickEvent(at), failure: OutageContribution{ID: id, Carrier: carrier}}
}

// Event is the underlying notice event, a tick at the failure time for a failed write.
func (e CarrierEvent) Event() Event { return e.event }

// Failure is the failed operation, or the zero value for an ordinary notice event.
func (e CarrierEvent) Failure() OutageContribution { return e.failure }

type CarrierResult struct {
	State   State
	Effects []Effect
	Outage  OutageContribution
}

// CarrierStep applies a notice event unchanged, or runs the ordinary tick at a carrier failure's
// time. It returns the failure separately so no carrier can re-enter the notice lifecycle.
func CarrierStep(l Limits, s State, e CarrierEvent) CarrierResult {
	next, effects := Step(l, s, e.event)
	return CarrierResult{State: next, Effects: effects, Outage: e.failure}
}
