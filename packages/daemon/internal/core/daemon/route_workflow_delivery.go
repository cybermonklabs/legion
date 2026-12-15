package daemon

import (
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// WorkflowDeliveryNotice binds a delivery notice to the workflow obligation it carries.
// The runner persists this binding with both cores' states.
type WorkflowDeliveryNotice struct {
	Notice string
	Ref    ID
}

// WorkflowDeliveryPublish retains the source of an in-flight publish even if its notice is
// shown before its publish result returns.
type WorkflowDeliveryPublish struct {
	Effect core.EffectID
	Notice string
}

// WorkflowDeliveryState is the project-scoped state of the workflow/table and delivery steps.
//
// Invariant of this slice: every notice in Delivery is bound to a workflow stop. The wrapper
// refuses every outside NoticeReady, and the stop's own NoticeReady is bound in the same step, so
// no unbound delivery notice can reach this state. The later agents-wiring step lifts the invariant
// when delivery is composed in full.
type WorkflowDeliveryState struct {
	Workflow  WorkflowState
	Delivery  delivery.State
	Notices   []WorkflowDeliveryNotice
	Publishes []WorkflowDeliveryPublish
}

const (
	PartDelivery Part = "delivery"
	PartRoute    Part = "route"
)

const (
	RefuseExternalNoticeCarried = "refuse_external_notice_carried"
	RefuseDeliveryEvent         = "refuse_delivery_event"
)

type WorkflowDeliveryRefusal struct {
	Kind  string
	Ref   ID
	Event delivery.EventKind
}

type WorkflowDeliveryEvent struct {
	Part     Part
	Workflow WorkflowEvent
	Delivery delivery.Event
}

func WorkflowDeliveryWorkflowEvent(e WorkflowEvent) WorkflowDeliveryEvent {
	return WorkflowDeliveryEvent{Part: e.Part, Workflow: e}
}

func WorkflowDeliveryDeliveryEvent(e delivery.Event) WorkflowDeliveryEvent {
	return WorkflowDeliveryEvent{Part: PartDelivery, Delivery: e}
}

type WorkflowDeliveryEffect struct {
	Part     Part
	Workflow WorkflowEffect
	Delivery delivery.Effect
	Route    WorkflowDeliveryRefusal
}

// StepWorkflowDelivery routes a workflow stop through delivery. The workflow stop remains an
// effect so its payload can be materialized under the delivery notice ID; it is not a second send.
// Only a matching delivery notice_carried gives the original table obligation its carry.
func StepWorkflowDelivery(l Limits, dl delivery.Limits, s WorkflowDeliveryState, e WorkflowDeliveryEvent) (WorkflowDeliveryState, []WorkflowDeliveryEffect) {
	r := &workflowDeliveryRouting{limits: l, deliveryLimits: dl, state: s}
	switch e.Part {
	case PartWorkflow, PartTable:
		if e.Workflow.Part == PartTable && e.Workflow.Table.Kind == TableNoticeCarried {
			r.effects = append(r.effects, WorkflowDeliveryEffect{Part: PartRoute, Route: WorkflowDeliveryRefusal{
				Kind: RefuseExternalNoticeCarried, Ref: e.Workflow.Table.Ref,
			}})
			break
		}
		r.workflow(e.Workflow)
	case PartDelivery:
		if !r.allowsDelivery(e.Delivery) {
			r.effects = append(r.effects, WorkflowDeliveryEffect{Part: PartRoute, Route: WorkflowDeliveryRefusal{
				Kind: RefuseDeliveryEvent, Event: e.Delivery.Kind,
			}})
			break
		}
		r.delivery(e.Delivery)
	}
	return r.state, r.effects
}

type workflowDeliveryRouting struct {
	limits         Limits
	deliveryLimits delivery.Limits
	state          WorkflowDeliveryState
	effects        []WorkflowDeliveryEffect
}

// allowsDelivery admits lifecycle and retry facts, and results or receipts only for this route's
// own notices and publishes. Of a recipient's stream it admits what the carriage of a sent notice
// reads: the turn_started and connected of a launch one of its notices was sent to, which move
// delivery's Seen past every earlier frame of that launch, so that an earlier turn's end cannot
// carry a notice a later turn showed (delivery/stream.go); a turn_ended of a launch whose turn
// showed one of its notices, since that turn's end carries the notice; and the turn_ended of a turn
// whose start it admitted, else delivery would hold that launch in a turn that ended. Task and
// general delivery inputs belong to the agents wiring.
func (r *workflowDeliveryRouting) allowsDelivery(e delivery.Event) bool {
	switch e.Kind {
	case delivery.EventFacts, delivery.EventUp, delivery.EventDown, delivery.EventTick, delivery.EventRestart:
		return true
	case delivery.EventNoticeShown:
		return slices.ContainsFunc(r.state.Notices, func(n WorkflowDeliveryNotice) bool { return n.Notice == e.NoticeShown.Notice })
	case delivery.EventTurnStarted:
		return r.sentTo(e.Turn.Agent, e.Turn.Launch, false)
	case delivery.EventConnected:
		return r.sentTo(e.Connected.Agent, e.Connected.Launch, false)
	case delivery.EventTurnEnded:
		return r.sentTo(e.Turn.Agent, e.Turn.Launch, true) || r.inTurn(e.Turn.Agent, e.Turn.Launch)
	case delivery.EventBegin:
		return slices.ContainsFunc(r.state.Publishes, func(p WorkflowDeliveryPublish) bool { return p.Effect == e.Effect })
	case delivery.EventPublished:
		return slices.ContainsFunc(r.state.Publishes, func(p WorkflowDeliveryPublish) bool {
			return p.Effect == e.Published.Effect
		})
	}
	return false
}

// sentTo says whether one of the route's notices has an attempt sent to agent's launch; with shown,
// an attempt that a turn of that launch showed.
func (r *workflowDeliveryRouting) sentTo(agent string, launch int64, shown bool) bool {
	return slices.ContainsFunc(r.state.Delivery.Notices, func(n delivery.Notice) bool {
		return n.Attempt.N != 0 && (n.Attempt.Shown || !shown) && n.Attempt.Recipient == agent && n.Attempt.Launch == launch &&
			slices.ContainsFunc(r.state.Notices, func(b WorkflowDeliveryNotice) bool { return b.Notice == n.ID })
	})
}

// inTurn says whether delivery holds agent's launch in a turn. Of the events that set a turn, this
// route admits only turn_started.
func (r *workflowDeliveryRouting) inTurn(agent string, launch int64) bool {
	i := slices.IndexFunc(r.state.Delivery.Sessions, func(s delivery.Session) bool { return s.Agent == agent })
	return i >= 0 && r.state.Delivery.Sessions[i].Launch == launch && r.state.Delivery.Sessions[i].Activity == delivery.ActivityTurn
}

func (r *workflowDeliveryRouting) workflow(e WorkflowEvent) {
	next, effects := StepWorkflow(r.limits, r.state.Workflow, e)
	r.state.Workflow = next
	at := e.Workflow.At
	if e.Part == PartTable {
		at = e.Table.At
	}
	for _, f := range effects {
		r.effects = append(r.effects, WorkflowDeliveryEffect{Part: f.Part, Workflow: f})
		if f.Part != PartWorkflow || f.Workflow.Kind != workflow.EffectStop {
			continue
		}
		stop := f.Workflow
		ref := ID{Kind: workflow.ObligationNotice, Subject: core.WorkflowNoticeSubject(f.Issue, stop.Notice.Task), Episode: int64(stop.ID)}
		if !slices.ContainsFunc(r.state.Workflow.Table.Entries, func(entry Entry) bool { return entry.ID == ref }) {
			continue
		}
		// Length-prefix the issue so identities cannot collide when issue keys contain delimiters.
		id := fmt.Sprintf("workflow-stop:%d:%s:%d", len(f.Issue), f.Issue, stop.ID)
		if slices.ContainsFunc(r.state.Notices, func(n WorkflowDeliveryNotice) bool { return n.Notice == id }) {
			continue
		}
		r.state.Notices = append(slices.Clone(r.state.Notices), WorkflowDeliveryNotice{Notice: id, Ref: ref})
		r.delivery(delivery.NewNoticeReady(at, delivery.NoticeReady{
			Notice: id, To: stop.Notice.To, Issue: f.Issue, Cause: stop.Notice.Kind, Telling: true,
		}))
	}
}

func (r *workflowDeliveryRouting) delivery(e delivery.Event) {
	next, effects := delivery.Step(r.deliveryLimits, r.state.Delivery, e)
	r.state.Delivery = next
	for _, f := range effects {
		r.effects = append(r.effects, WorkflowDeliveryEffect{Part: PartDelivery, Delivery: f})
		if f.Kind == delivery.EffectPublish && slices.ContainsFunc(r.state.Notices, func(n WorkflowDeliveryNotice) bool {
			return n.Notice == f.Publish.Notice
		}) {
			r.state.Publishes = append(slices.Clone(r.state.Publishes), WorkflowDeliveryPublish{Effect: f.ID, Notice: f.Publish.Notice})
		}
		if f.Kind != delivery.EffectNoticeCarried {
			continue
		}
		index := slices.IndexFunc(r.state.Notices, func(n WorkflowDeliveryNotice) bool { return n.Notice == f.NoticeCarried.Notice })
		if index < 0 {
			continue
		}
		ref := r.state.Notices[index].Ref
		if !slices.ContainsFunc(r.state.Workflow.Table.Entries, func(entry Entry) bool { return entry.ID == ref }) {
			continue
		}
		r.workflow(WorkflowTableEvent(NoticeCarriedEvent(core.Time(e.At), ref)))
		if slices.ContainsFunc(r.state.Workflow.Table.Entries, func(entry Entry) bool { return entry.ID == ref }) {
			continue
		}
		r.state.Notices = slices.Delete(slices.Clone(r.state.Notices), index, index+1)
		if len(r.state.Notices) == 0 {
			r.state.Notices = nil
		}
	}
	if len(r.state.Publishes) != 0 {
		r.state.Publishes = slices.DeleteFunc(slices.Clone(r.state.Publishes), func(p WorkflowDeliveryPublish) bool {
			return !slices.ContainsFunc(r.state.Delivery.Pending, func(pending delivery.Pending) bool {
				return pending.ID == p.Effect && pending.Kind == delivery.EffectPublish
			})
		})
		if len(r.state.Publishes) == 0 {
			r.state.Publishes = nil
		}
	}
}
