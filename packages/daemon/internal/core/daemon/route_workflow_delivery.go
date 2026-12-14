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

// WorkflowDeliveryState is the project-scoped state of the workflow/table and delivery steps.
type WorkflowDeliveryState struct {
	Workflow WorkflowState
	Delivery delivery.State
	Notices  []WorkflowDeliveryNotice
}

const (
	PartDelivery Part = "delivery"
	PartRoute    Part = "route"
)

const RefuseExternalNoticeCarried = "refuse_external_notice_carried"

type WorkflowDeliveryRefusal struct {
	Kind string
	Ref  ID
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
		ref := ID{Kind: workflow.ObligationNotice, Subject: f.Issue + "/" + stop.Notice.Task, Episode: int64(stop.ID)}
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
}
