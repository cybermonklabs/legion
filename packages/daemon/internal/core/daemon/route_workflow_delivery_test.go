package daemon_test

import (
	"reflect"
	"slices"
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
	s := daemon.WorkflowDeliveryState{Workflow: wfOpened(l, issue)}
	s, _ = daemon.StepWorkflowDelivery(l, dl, s, daemon.WorkflowDeliveryDeliveryEvent(
		delivery.NewFacts(4900, wfOwner, delivery.Facts{Launch: 1, Ready: true, Recipient: true})))
	s, _ = daemon.StepWorkflowDelivery(l, dl, s, daemon.WorkflowDeliveryDeliveryEvent(
		delivery.NewUp(4950, delivery.Up{Agent: wfOwner, Launch: 1})))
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
	ref := daemon.ID{Kind: workflow.ObligationNotice, Subject: core.WorkflowNoticeSubject("LEG-7", "a"), Episode: int64(stop.ID)}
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
		delivery.NewBegin(5055, core.EffectID(publishID))))

	// A receipt cannot discard a binding when it did not end that binding's obligation.
	orphan := s
	orphan.Workflow.Table.Entries = slices.DeleteFunc(slices.Clone(s.Workflow.Table.Entries), func(e daemon.Entry) bool {
		return e.ID == ref
	})
	orphan, _ = daemon.StepWorkflowDelivery(l, dl, orphan, daemon.WorkflowDeliveryDeliveryEvent(
		delivery.NewNoticeShown(5056, delivery.NoticeShown{Notice: publish.Notice, Agent: wfOwner, Launch: 1, Attempt: 1})))
	if len(orphan.Notices) != 1 || orphan.Notices[0].Ref != ref {
		t.Fatalf("a carry that ended no entry discarded its binding: %+v", orphan.Notices)
	}

	// A turn may show the in-flight attempt before the publish result arrives. The later
	// result must still settle its pending effect without ending the obligation twice.
	early, _ := daemon.StepWorkflowDelivery(l, dl, s, daemon.WorkflowDeliveryDeliveryEvent(
		delivery.NewNoticeShown(5060, delivery.NoticeShown{Notice: publish.Notice, Agent: wfOwner, Launch: 1, Attempt: 1})))
	if _, held := wfFind(early.Workflow.Table, ref); held {
		t.Fatal("the matching shown event before the publish result did not carry the obligation")
	}
	if len(early.Notices) != 0 || len(early.Publishes) != 1 {
		t.Fatalf("after early carry, notices=%+v publishes=%+v; want only the in-flight publish", early.Notices, early.Publishes)
	}
	early, denied := daemon.StepWorkflowDelivery(l, dl, early, daemon.WorkflowDeliveryDeliveryEvent(
		delivery.NewPublished(5070, core.EffectID(publishID), delivery.PublishAccepted)))
	if len(early.Publishes) != 0 || len(early.Delivery.Pending) != 0 {
		t.Fatalf("the late publish result left publishes=%+v pending=%+v; effects=%+v", early.Publishes, early.Delivery.Pending, denied)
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

func TestWorkflowDeliveryRejectsUnrelatedEvents(t *testing.T) {
	t.Parallel()
	kinds := []delivery.EventKind{
		delivery.EventTaskReady, delivery.EventTaskWithdrawn, delivery.EventNoticeReady,
		delivery.EventNoticeWithdrawn, delivery.EventCompactAsked, delivery.EventConnected,
		delivery.EventTurnStarted, delivery.EventTurnEnded, delivery.EventStepSeen,
		delivery.EventActivityReported, delivery.EventPromptResult, delivery.EventLateRefusal,
		delivery.EventTurnOutcome, delivery.EventRendered, delivery.EventPrepared,
		delivery.EventPromptAnswer, delivery.EventAgentState, delivery.EventCompactEnded,
		delivery.EventWorkPoint, delivery.EventBegin, delivery.EventPublished,
		delivery.EventNoticeShown, delivery.EventKind("unknown"),
	}
	for _, kind := range kinds {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			s := daemon.WorkflowDeliveryState{}
			next, effects := daemon.StepWorkflowDelivery(daemon.DefaultLimits(), delivery.Defaults(), s,
				daemon.WorkflowDeliveryDeliveryEvent(delivery.Event{Kind: kind, At: 123}))
			want := []daemon.WorkflowDeliveryEffect{{Part: daemon.PartRoute, Route: daemon.WorkflowDeliveryRefusal{
				Kind: daemon.RefuseDeliveryEvent, Event: kind,
			}}}
			if !reflect.DeepEqual(next, s) || !reflect.DeepEqual(effects, want) {
				t.Fatalf("event %q returned state %+v and effects %+v, want unchanged state and %+v", kind, next, effects, want)
			}
		})
	}
}
