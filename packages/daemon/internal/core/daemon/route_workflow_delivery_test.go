package daemon_test

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// This catches routing a stop to no notice, treating publication as carriage, accepting an
// unrelated attempt, and failing to carry the original obligation before its work point.
func TestWorkflowStopNoticeCarriedOnShown(t *testing.T) {
	t.Parallel()
	l, dl := daemon.DefaultLimits(), delivery.Defaults()
	line := []workflow.LineStep{{Phase: workflow.StepPhase, Role: "auditor", Claim: wfClaim("auditor")},
		{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: wfClaim(workflow.Implementer), Implements: true}}
	issue := wfAt(1, line)
	s := daemon.WorkflowDeliveryState{
		Workflow: wfOpened(l, issue),
		Delivery: delivery.State{Sessions: []delivery.Session{{Agent: wfOwner, Known: true, Up: true, Launch: 1,
			Facts: delivery.Facts{Launch: 1, Ready: true, Recipient: true}}}},
	}
	s, effects := daemon.StepWorkflowDelivery(l, dl, s, daemon.WorkflowDeliveryWorkflowEvent(
		daemon.WorkflowCoreEvent(wfIssue, workflow.NewReport(5000, wfReport("auditor", workflow.VerdictFail, "")))))
	var stop workflow.Effect
	var publish delivery.Publish
	var publishID int64
	for _, e := range effects {
		if e.Part == daemon.PartWorkflow && e.Workflow.Workflow.Kind == workflow.EffectStop {
			stop = e.Workflow.Workflow
		}
		if e.Part == daemon.PartDelivery && e.Delivery.Kind == delivery.EffectPublish {
			publish, publishID = e.Delivery.Publish, int64(e.Delivery.ID)
		}
	}
	ref := daemon.ID{Kind: workflow.ObligationNotice, Subject: "LEG-7/a", Episode: int64(stop.ID)}
	if stop.ID == 0 || publish.Notice == "" || publishID == 0 || publish.Recipient != wfOwner || publish.Launch != 1 || publish.Attempt != 1 {
		t.Fatalf("stop=%+v publish=%+v id=%d: want the original stop and its first publish", stop, publish, publishID)
	}
	entry, ok := wfFind(s.Workflow.Table, ref)
	if !ok || entry.WorkDue || entry.OwnerTold || entry.ControllerTold {
		t.Fatalf("the original notice obligation = %+v, found %t; want open before any point", entry, ok)
	}
	if len(s.Notices) != 1 || s.Notices[0].Notice != publish.Notice || s.Notices[0].Ref != ref || len(s.Delivery.Owed) != 0 {
		t.Fatalf("bindings=%+v delivery owed=%+v; want one binding to the original obligation and no duplicate wait", s.Notices, s.Delivery.Owed)
	}
	for _, part := range []daemon.Part{daemon.PartTable, daemon.PartWorkflow} {
		forged := daemon.WorkflowDeliveryWorkflowEvent(daemon.WorkflowTableEvent(daemon.NoticeCarriedEvent(5050, ref)))
		forged.Part = part
		after, denied := daemon.StepWorkflowDelivery(l, dl, s, forged)
		if !reflect.DeepEqual(after, s) {
			t.Fatalf("external carry with outer part %q changed state: got %+v, want %+v", part, after, s)
		}
		want := []daemon.WorkflowDeliveryEffect{{Part: daemon.PartRoute, Route: daemon.WorkflowDeliveryRefusal{
			Kind: daemon.RefuseExternalNoticeCarried, Ref: ref,
		}}}
		if !reflect.DeepEqual(denied, want) {
			t.Fatalf("external carry with outer part %q answered %+v, want %+v", part, denied, want)
		}
	}

	s, _ = daemon.StepWorkflowDelivery(l, dl, s, daemon.WorkflowDeliveryDeliveryEvent(
		delivery.NewPublished(5100, core.EffectID(publishID), delivery.PublishAccepted)))
	if _, ok := wfFind(s.Workflow.Table, ref); !ok {
		t.Fatal("publish acceptance closed the obligation before a recipient turn")
	}
	shown := delivery.NoticeShown{Notice: publish.Notice, Agent: wfOwner, Launch: 1, Attempt: 2}
	s, _ = daemon.StepWorkflowDelivery(l, dl, s, daemon.WorkflowDeliveryDeliveryEvent(delivery.NewNoticeShown(5200, shown)))
	if _, ok := wfFind(s.Workflow.Table, ref); !ok {
		t.Fatal("a different attempt closed the obligation")
	}
	shown.Attempt = 1
	s, effects = daemon.StepWorkflowDelivery(l, dl, s, daemon.WorkflowDeliveryDeliveryEvent(delivery.NewNoticeShown(5300, shown)))
	if _, ok := wfFind(s.Workflow.Table, ref); ok {
		t.Fatal("the matching recipient turn did not carry the original notice obligation")
	}
	if len(s.Notices) != 0 {
		t.Fatalf("binding remains after carry: %+v", s.Notices)
	}
	for _, effect := range effects {
		if effect.Part == daemon.PartWorkflow && effect.Workflow.Part == daemon.PartTable && effect.Workflow.Table.Kind == daemon.RefuseEnd {
			t.Fatalf("the carry named an unopened obligation: %+v", effect.Workflow.Table)
		}
	}
}
