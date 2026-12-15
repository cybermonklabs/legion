package daemon_test

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// A later turn of launch 1 shows the stop's notice, and then an earlier turn's turn_ended reaches the
// route: a repeat of it, one delivered behind the later turn's start, or one read late from an older
// connection. Every event is offered to the route, refused or not. That end must carry nothing: the
// obligation stays open until the showing turn ends. The delivery core refuses such an end by its
// Seen watermark once the later turn's turn_started, or the newer connection's connected, reached it
// (TestAnEarlierTurnsEndAfterALaterTurnsShowCarriesNothing in internal/core/delivery); this test
// catches a route that keeps those frames from it. In this slice the old outbox carries the stop's
// notice and the composed step opens no obligation for it, so this route is off the production path:
// the test is the route's acceptance for when it carries the notice again.
func TestWorkflowStopNoticeIsNotCarriedByAnEarlierTurnsEnd(t *testing.T) {
	t.Parallel()
	l, dl := daemon.DefaultLimits(), delivery.Defaults()
	line := []workflow.LineStep{{Phase: workflow.StepPhase, Role: "auditor", Claim: wfClaim("auditor")},
		{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: wfClaim(workflow.Implementer), Implements: true}}
	s := daemon.WorkflowDeliveryState{Workflow: wfOpened(l, wfAt(1, line))}
	s, _ = daemon.StepWorkflowDelivery(l, dl, s, daemon.WorkflowDeliveryDeliveryEvent(
		delivery.NewFacts(4900, wfOwner, delivery.Facts{Launch: 1, Ready: true, Recipient: true})))
	s, _ = daemon.StepWorkflowDelivery(l, dl, s, daemon.WorkflowDeliveryDeliveryEvent(
		delivery.NewUp(4950, delivery.Up{Agent: wfOwner, Launch: 1})))
	s, effects := daemon.StepWorkflowDelivery(l, dl, s, daemon.WorkflowDeliveryWorkflowEvent(
		daemon.WorkflowCoreEvent(wfIssue, workflow.NewReport(5000, wfReport("auditor", workflow.VerdictFail, "")))))
	var stop workflow.Effect
	for _, e := range effects {
		if e.Part == daemon.PartWorkflow && e.Workflow.Workflow.Kind == workflow.EffectStop {
			stop = e.Workflow.Workflow
		}
	}
	ref := daemon.ID{Kind: workflow.ObligationNotice, Subject: core.WorkflowNoticeSubject("LEG-7", "a"), Episode: int64(stop.ID)}
	first := wfPublishOf(effects)
	if stop.ID == 0 || first.Recipient != wfOwner || first.Launch != 1 || first.Attempt != 1 {
		t.Fatalf("stop=%+v publish=%+v: want the stop and its first publish to launch 1", stop, first)
	}
	s, _ = daemon.StepWorkflowDelivery(l, dl, s, daemon.WorkflowDeliveryDeliveryEvent(
		delivery.NewPublished(5100, wfPublishID(effects), delivery.PublishAccepted)))
	if _, held := wfFind(s.Workflow.Table, ref); !held {
		t.Fatal("the stop's notice obligation ended before any turn of the recipient")
	}

	// A refusal does not stop a case: the route refuses turn_started and connected.
	offer := func(s daemon.WorkflowDeliveryState, events ...delivery.Event) (daemon.WorkflowDeliveryState, int) {
		carries := 0
		for _, e := range events {
			var effects []daemon.WorkflowDeliveryEffect
			s, effects = daemon.StepWorkflowDelivery(l, dl, s, daemon.WorkflowDeliveryDeliveryEvent(e))
			carries += wfCarries(effects)
		}
		return s, carries
	}
	turn := func(conn, frame int64) delivery.Turn {
		return delivery.Turn{Agent: wfOwner, Launch: 1, Obs: delivery.Obs{Conn: conn, Frame: frame}}
	}
	show := delivery.NewNoticeShown(5500, delivery.NoticeShown{Notice: first.Notice, Agent: wfOwner, Launch: 1, Attempt: 1})
	// Every case below sends this same end after the show.
	earlierEnd := delivery.NewTurnEnded(5600, turn(1, 2))

	t.Run("control: the end of the turn that showed the notice carries the obligation once", func(t *testing.T) {
		t.Parallel()
		after, carries := offer(s, delivery.NewTurnStarted(5200, turn(1, 1)), delivery.NewTurnEnded(5300, turn(1, 2)),
			delivery.NewTurnStarted(5400, turn(1, 3)), show, delivery.NewTurnEnded(5700, turn(1, 4)))
		if _, held := wfFind(after.Workflow.Table, ref); held || carries != 1 || len(after.Notices) != 0 {
			t.Fatalf("over two turns, the second showing the notice: obligation held %t, %d notice_carried, bindings %+v; want ended, 1, none",
				held, carries, after.Notices)
		}
	})
	for _, c := range []struct {
		name     string
		before   []delivery.Event
		laterEnd delivery.Event
	}{
		{
			name: "a repeat of the earlier turn's end on the same connection",
			before: []delivery.Event{delivery.NewTurnStarted(5200, turn(1, 1)), delivery.NewTurnEnded(5300, turn(1, 2)),
				delivery.NewTurnStarted(5400, turn(1, 3)), show},
			laterEnd: delivery.NewTurnEnded(5700, turn(1, 4)),
		},
		{
			name:     "the earlier turn's end delivered behind the later turn's start",
			before:   []delivery.Event{delivery.NewTurnStarted(5200, turn(1, 1)), delivery.NewTurnStarted(5400, turn(1, 3)), show},
			laterEnd: delivery.NewTurnEnded(5700, turn(1, 4)),
		},
		{
			name: "the earlier turn's end read late from an older connection",
			before: []delivery.Event{delivery.NewTurnStarted(5200, turn(1, 1)),
				delivery.NewConnected(5300, delivery.Connected{Agent: wfOwner, Launch: 1, Conn: 2}),
				delivery.NewTurnStarted(5400, turn(2, 1)), show},
			laterEnd: delivery.NewTurnEnded(5700, turn(2, 2)),
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			at, carries := offer(s, c.before...)
			if _, held := wfFind(at.Workflow.Table, ref); !held || carries != 0 {
				t.Fatalf("up to the later turn's show: obligation held %t, %d notice_carried; want held, 0", held, carries)
			}
			at, carries = offer(at, earlierEnd)
			if _, held := wfFind(at.Workflow.Table, ref); !held || carries != 0 {
				t.Fatalf("the earlier turn's end after the later turn's show: obligation held %t, %d notice_carried; want held, 0 until the later turn ends",
					held, carries)
			}
			at, carries = offer(at, c.laterEnd)
			if _, held := wfFind(at.Workflow.Table, ref); held || carries != 1 || len(at.Notices) != 0 {
				t.Fatalf("the later turn's end: obligation held %t, %d notice_carried, bindings %+v; want ended, 1, none",
					held, carries, at.Notices)
			}
		})
	}
}
