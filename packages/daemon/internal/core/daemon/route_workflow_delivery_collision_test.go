package daemon_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// A delivery notice obligation of another producer that already sits in the table, with the same
// unqualified subject and episode as the workflow stop's, stays distinct, and carrying the stop
// leaves it. The foreign obligation is seeded into the table only; this slice's delivery.State
// never holds an unbound notice (see the invariant below).
func TestWorkflowDeliveryCarriesOnlyItsOwnNotice(t *testing.T) {
	t.Parallel()
	l, dl := daemon.DefaultLimits(), delivery.Defaults()
	line := []workflow.LineStep{{Phase: workflow.StepPhase, Role: "auditor", Claim: wfClaim("auditor")},
		{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: wfClaim(workflow.Implementer), Implements: true}}
	issue := wfAt(1, line)
	ws := wfOpened(l, issue)
	// Episode 4 is the id the workflow stop's own notice will take, so the two obligations share an
	// unqualified subject and episode and differ only by producer prefix.
	deliveryOpen := core.Open{Kind: "notice", Subject: core.DeliveryNoticeSubject("LEG-7", "a"), Episode: 4,
		Owner: "LEG-7", WorkLimit: core.NoticeBound}
	ws.Table, _ = daemon.StepTable(l, ws.Table, daemon.OpenEvent(1000, deliveryOpen))
	s := daemon.WorkflowDeliveryState{
		Workflow: ws,
		Delivery: delivery.State{Sessions: []delivery.Session{{Agent: wfOwner, Known: true, Up: true, Launch: 1,
			Facts: delivery.Facts{Launch: 1, Ready: true, Recipient: true}}}},
	}
	s, effects := daemon.StepWorkflowDelivery(l, dl, s, daemon.WorkflowDeliveryWorkflowEvent(
		daemon.WorkflowCoreEvent(wfIssue, workflow.NewReport(5000, wfReport("auditor", workflow.VerdictFail, "")))))
	var stop workflow.Effect
	var publish delivery.Publish
	for _, effect := range effects {
		if effect.Part == daemon.PartWorkflow && effect.Workflow.Workflow.Kind == workflow.EffectStop {
			stop = effect.Workflow.Workflow
		}
		if effect.Part == daemon.PartDelivery && effect.Delivery.Kind == delivery.EffectPublish {
			publish = effect.Delivery.Publish
		}
	}
	if stop.ID != 4 || len(s.Workflow.Table.Entries) != 2 {
		t.Fatalf("two producer opens at episode 4 must remain distinct: stop=%+v table=%+v", stop, s.Workflow.Table.Entries)
	}
	workflowRef := daemon.ID{Kind: "notice", Subject: core.WorkflowNoticeSubject("LEG-7", "a"), Episode: 4}
	deliveryRef := daemon.ID{Kind: "notice", Subject: core.DeliveryNoticeSubject("LEG-7", "a"), Episode: 4}
	if _, ok := wfFind(s.Workflow.Table, workflowRef); !ok {
		t.Fatalf("missing workflow notice %+v", workflowRef)
	}
	if _, ok := wfFind(s.Workflow.Table, deliveryRef); !ok {
		t.Fatalf("missing delivery notice %+v", deliveryRef)
	}
	if publish.Notice == "" {
		t.Fatalf("workflow notice was not published: %+v", effects)
	}
	s, _ = daemon.StepWorkflowDelivery(l, dl, s, daemon.WorkflowDeliveryDeliveryEvent(delivery.NewNoticeShown(5100,
		delivery.NoticeShown{Notice: publish.Notice, Agent: publish.Recipient, Launch: publish.Launch, Attempt: publish.Attempt})))
	if _, ok := wfFind(s.Workflow.Table, workflowRef); !ok {
		t.Fatal("the show carried the workflow notice before its turn ended")
	}
	s, _ = daemon.StepWorkflowDelivery(l, dl, s, daemon.WorkflowDeliveryDeliveryEvent(delivery.NewTurnEnded(5150,
		delivery.Turn{Agent: publish.Recipient, Launch: publish.Launch, Obs: delivery.Obs{Conn: 1, Frame: 1}})))
	if _, ok := wfFind(s.Workflow.Table, workflowRef); ok {
		t.Fatal("the carried workflow notice is still open")
	}
	if _, ok := wfFind(s.Workflow.Table, deliveryRef); !ok {
		t.Fatal("carrying the workflow notice also ended the separate delivery notice")
	}
}

// Every delivery notice in the wrapper's state stays bound to a workflow stop across the whole
// lifecycle. The planted control that skips the stop notice's binding fails this test.
func TestWorkflowDeliveryNoticesStayBound(t *testing.T) {
	t.Parallel()
	l, dl := daemon.DefaultLimits(), delivery.Defaults()
	line := []workflow.LineStep{{Phase: workflow.StepPhase, Role: "auditor", Claim: wfClaim("auditor")},
		{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: wfClaim(workflow.Implementer), Implements: true}}
	issue := wfAt(1, line)
	s := daemon.WorkflowDeliveryState{Workflow: wfOpened(l, issue)}
	bound := func(where string) {
		for _, n := range s.Delivery.Notices {
			if !hasBinding(s.Notices, n.ID) {
				t.Fatalf("%s: delivery notice %q has no workflow binding: %+v", where, n.ID, s.Notices)
			}
		}
	}
	var publish delivery.Publish
	step := func(where string, e daemon.WorkflowDeliveryEvent) {
		var effects []daemon.WorkflowDeliveryEffect
		s, effects = daemon.StepWorkflowDelivery(l, dl, s, e)
		bound(where)
		for _, f := range effects {
			if f.Part == daemon.PartDelivery && f.Delivery.Kind == delivery.EffectPublish {
				publish = f.Delivery.Publish
			}
		}
	}
	step("facts", daemon.WorkflowDeliveryDeliveryEvent(delivery.NewFacts(4900, wfOwner, delivery.Facts{Launch: 1, Ready: true, Recipient: true})))
	step("up", daemon.WorkflowDeliveryDeliveryEvent(delivery.NewUp(4950, delivery.Up{Agent: wfOwner, Launch: 1})))
	step("stop", daemon.WorkflowDeliveryWorkflowEvent(daemon.WorkflowCoreEvent(wfIssue, workflow.NewReport(5000, wfReport("auditor", workflow.VerdictFail, "")))))
	if len(s.Delivery.Notices) != 1 {
		t.Fatalf("the stop did not ready its delivery notice: %+v", s.Delivery.Notices)
	}
	step("tick", daemon.WorkflowDeliveryDeliveryEvent(delivery.NewTick(5050)))
	if publish.Notice == "" {
		t.Fatalf("the stop notice was not published: %+v", s.Delivery.Notices)
	}
	step("shown", daemon.WorkflowDeliveryDeliveryEvent(delivery.NewNoticeShown(5100,
		delivery.NoticeShown{Notice: publish.Notice, Agent: publish.Recipient, Launch: publish.Launch, Attempt: publish.Attempt})))
	if len(s.Delivery.Notices) != 1 || len(s.Notices) != 1 {
		t.Fatalf("the show alone carried the notice: delivery=%+v bindings=%+v", s.Delivery.Notices, s.Notices)
	}
	step("turn ended", daemon.WorkflowDeliveryDeliveryEvent(delivery.NewTurnEnded(5150,
		delivery.Turn{Agent: publish.Recipient, Launch: publish.Launch, Obs: delivery.Obs{Conn: 1, Frame: 1}})))
	if len(s.Delivery.Notices) != 0 || len(s.Notices) != 0 {
		t.Fatalf("the carry left a notice or binding behind: delivery=%+v bindings=%+v", s.Delivery.Notices, s.Notices)
	}
}

func hasBinding(bindings []daemon.WorkflowDeliveryNotice, notice string) bool {
	for _, b := range bindings {
		if b.Notice == notice {
			return true
		}
	}
	return false
}
