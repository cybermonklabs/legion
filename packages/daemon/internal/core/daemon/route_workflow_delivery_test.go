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

// This catches routing a stop to no notice, treating publication or a show as carriage, accepting
// an unrelated attempt or turn, and failing to carry the original obligation at the end of the turn
// that showed it, before its work point.
func TestWorkflowStopNoticeCarriedAtTurnEnd(t *testing.T) {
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
	orphan, _ = daemon.StepWorkflowDelivery(l, dl, orphan, daemon.WorkflowDeliveryDeliveryEvent(
		delivery.NewTurnEnded(5057, delivery.Turn{Agent: wfOwner, Launch: 1, Obs: delivery.Obs{Conn: 1, Frame: 1}})))
	if len(orphan.Notices) != 1 || orphan.Notices[0].Ref != ref {
		t.Fatalf("a carry that ended no entry discarded its binding: %+v", orphan.Notices)
	}

	// A turn may show the in-flight attempt before the publish result arrives. The show carries
	// nothing; the turn's end carries the obligation, and the later result must still settle its
	// pending effect without ending the obligation twice.
	early, _ := daemon.StepWorkflowDelivery(l, dl, s, daemon.WorkflowDeliveryDeliveryEvent(
		delivery.NewNoticeShown(5060, delivery.NoticeShown{Notice: publish.Notice, Agent: wfOwner, Launch: 1, Attempt: 1})))
	if _, held := wfFind(early.Workflow.Table, ref); !held {
		t.Fatal("the matching shown event before the publish result carried the obligation before its turn ended")
	}
	early, _ = daemon.StepWorkflowDelivery(l, dl, early, daemon.WorkflowDeliveryDeliveryEvent(
		delivery.NewTurnEnded(5065, delivery.Turn{Agent: wfOwner, Launch: 1, Obs: delivery.Obs{Conn: 1, Frame: 1}})))
	if _, held := wfFind(early.Workflow.Table, ref); held {
		t.Fatal("the end of the turn that showed the in-flight attempt did not carry the obligation")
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
	// Control: a turn of the recipient that showed no notice of this route is refused and carries
	// nothing.
	unshownEnd := delivery.NewTurnEnded(5150, delivery.Turn{Agent: wfOwner, Launch: 1, Obs: delivery.Obs{Conn: 1, Frame: 1}})
	after, denied := daemon.StepWorkflowDelivery(l, dl, s, daemon.WorkflowDeliveryDeliveryEvent(unshownEnd))
	want := []daemon.WorkflowDeliveryEffect{{Part: daemon.PartRoute, Route: daemon.WorkflowDeliveryRefusal{
		Kind: daemon.RefuseDeliveryEvent, Event: delivery.EventTurnEnded,
	}}}
	if !reflect.DeepEqual(after, s) || !reflect.DeepEqual(denied, want) {
		t.Fatalf("a turn that showed no notice answered %+v, changed state %t; want %+v and no change", denied, !reflect.DeepEqual(after, s), want)
	}
	shown := delivery.NoticeShown{Notice: publish.Notice, Agent: wfOwner, Launch: 1, Attempt: 2}
	s, _ = daemon.StepWorkflowDelivery(l, dl, s, daemon.WorkflowDeliveryDeliveryEvent(delivery.NewNoticeShown(5200, shown)))
	if _, ok := wfFind(s.Workflow.Table, ref); !ok {
		t.Fatal("a different attempt closed the obligation")
	}
	shown.Attempt = 1
	s, effects = daemon.StepWorkflowDelivery(l, dl, s, daemon.WorkflowDeliveryDeliveryEvent(delivery.NewNoticeShown(5300, shown)))
	if _, ok := wfFind(s.Workflow.Table, ref); !ok || len(s.Notices) != 1 || wfCarries(effects) != 0 {
		t.Fatalf("the show alone ended the obligation (held %t), its binding (%+v) or carried it (%d notice_carried)",
			ok, s.Notices, wfCarries(effects))
	}
	// A turn_ended of another launch of the recipient is refused: only the showing launch's turn carries.
	otherLaunch := delivery.NewTurnEnded(5350, delivery.Turn{Agent: wfOwner, Launch: 2, Obs: delivery.Obs{Conn: 1, Frame: 2}})
	if after, denied := daemon.StepWorkflowDelivery(l, dl, s, daemon.WorkflowDeliveryDeliveryEvent(otherLaunch)); !reflect.DeepEqual(after, s) ||
		!reflect.DeepEqual(denied, want) {
		t.Fatalf("another launch's turn_ended answered %+v; want %+v and no change", denied, want)
	}
	s, effects = daemon.StepWorkflowDelivery(l, dl, s, daemon.WorkflowDeliveryDeliveryEvent(
		delivery.NewTurnEnded(5400, delivery.Turn{Agent: wfOwner, Launch: 1, Obs: delivery.Obs{Conn: 1, Frame: 2}})))
	if _, ok := wfFind(s.Workflow.Table, ref); ok {
		t.Fatal("the end of the recipient turn that showed the notice did not carry the original notice obligation")
	}
	if n := wfCarries(effects); n != 1 {
		t.Fatalf("the turn's end emitted %d delivery notice_carried, want 1", n)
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

// A pod loss after a turn showed the stop's notice leaves the table obligation open and the notice
// bound: the notice goes again to the next launch, and only the end of that launch's showing turn
// carries the obligation.
func TestWorkflowStopNoticeOwedAcrossAPodLoss(t *testing.T) {
	t.Parallel()
	l, dl := daemon.DefaultLimits(), delivery.Defaults()
	line := []workflow.LineStep{{Phase: workflow.StepPhase, Role: "auditor", Claim: wfClaim("auditor")},
		{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: wfClaim(workflow.Implementer), Implements: true}}
	s := daemon.WorkflowDeliveryState{Workflow: wfOpened(l, wfAt(1, line))}
	var effects []daemon.WorkflowDeliveryEffect
	step := func(e delivery.Event) {
		t.Helper()
		s, effects = daemon.StepWorkflowDelivery(l, dl, s, daemon.WorkflowDeliveryDeliveryEvent(e))
		for _, f := range effects {
			if f.Part == daemon.PartRoute {
				t.Fatalf("the route refused %s: %+v", e.Kind, f.Route)
			}
		}
	}
	step(delivery.NewFacts(4900, wfOwner, delivery.Facts{Launch: 1, Ready: true, Recipient: true}))
	step(delivery.NewUp(4950, delivery.Up{Agent: wfOwner, Launch: 1}))
	s, effects = daemon.StepWorkflowDelivery(l, dl, s, daemon.WorkflowDeliveryWorkflowEvent(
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
	step(delivery.NewPublished(5100, wfPublishID(effects), delivery.PublishAccepted))
	shown := delivery.NewNoticeShown(5200, delivery.NoticeShown{Notice: first.Notice, Agent: wfOwner, Launch: 1, Attempt: 1})

	t.Run("control: a show followed by its turn's end carries the obligation once", func(t *testing.T) {
		t.Parallel()
		carries, at := 0, s
		for _, e := range []delivery.Event{shown,
			delivery.NewTurnEnded(5300, delivery.Turn{Agent: wfOwner, Launch: 1, Obs: delivery.Obs{Conn: 1, Frame: 1}})} {
			var effects []daemon.WorkflowDeliveryEffect
			at, effects = daemon.StepWorkflowDelivery(l, dl, at, daemon.WorkflowDeliveryDeliveryEvent(e))
			carries += wfCarries(effects)
		}
		if _, held := wfFind(at.Workflow.Table, ref); held || carries != 1 || len(at.Notices) != 0 {
			t.Fatalf("over the show and its turn's end: obligation held %t, %d notice_carried, bindings %+v; want ended, 1, none",
				held, carries, at.Notices)
		}
	})
	t.Run("a pod loss after the show leaves the obligation owed until the next launch's turn ends", func(t *testing.T) {
		t.Parallel()
		s, effects := s, effects
		step := func(e delivery.Event) {
			t.Helper()
			s, effects = daemon.StepWorkflowDelivery(l, dl, s, daemon.WorkflowDeliveryDeliveryEvent(e))
			for _, f := range effects {
				if f.Part == daemon.PartRoute {
					t.Fatalf("the route refused %s: %+v", e.Kind, f.Route)
				}
			}
		}
		step(shown)
		if _, held := wfFind(s.Workflow.Table, ref); !held || wfCarries(effects) != 0 || len(s.Notices) != 1 {
			t.Fatalf("at the show: obligation held %t, %d notice_carried, bindings %+v; want held, 0, one",
				held, wfCarries(effects), s.Notices)
		}
		step(delivery.NewDown(5300, delivery.Down{Agent: wfOwner, Launch: 1, Cause: "pod gone", Cut: true}))
		if _, held := wfFind(s.Workflow.Table, ref); !held || wfCarries(effects) != 0 || len(s.Notices) != 1 {
			t.Fatalf("after the pod loss: obligation held %t, %d notice_carried, bindings %+v; want held, 0, one",
				held, wfCarries(effects), s.Notices)
		}
		stale := delivery.NewTurnEnded(5350, delivery.Turn{Agent: wfOwner, Launch: 1, Obs: delivery.Obs{Conn: 1, Frame: 1}})
		if after, refused := daemon.StepWorkflowDelivery(l, dl, s, daemon.WorkflowDeliveryDeliveryEvent(stale)); !reflect.DeepEqual(after, s) ||
			len(refused) != 1 || refused[0].Part != daemon.PartRoute {
			t.Fatalf("the lost launch's turn_ended answered %+v; want a refusal and no change", refused)
		}
		step(delivery.NewUp(5400, delivery.Up{Agent: wfOwner, Launch: 2}))
		step(delivery.NewFacts(5400, wfOwner, delivery.Facts{Launch: 2, Ready: true, Recipient: true}))
		again := wfPublishOf(effects)
		if again.Notice != first.Notice || again.Launch != 2 || again.Attempt != 2 {
			t.Fatalf("launch 2's facts published %+v; want %s again to launch 2", again, first.Notice)
		}
		step(delivery.NewPublished(5500, wfPublishID(effects), delivery.PublishAccepted))
		step(delivery.NewNoticeShown(5600, delivery.NoticeShown{Notice: first.Notice, Agent: wfOwner, Launch: 2, Attempt: 2}))
		if _, held := wfFind(s.Workflow.Table, ref); !held {
			t.Fatal("the show on launch 2 carried the obligation before its turn ended")
		}
		step(delivery.NewTurnEnded(5700, delivery.Turn{Agent: wfOwner, Launch: 2, Obs: delivery.Obs{Conn: 1, Frame: 1}}))
		if _, held := wfFind(s.Workflow.Table, ref); held || wfCarries(effects) != 1 || len(s.Notices) != 0 {
			t.Fatalf("after launch 2's turn ended: obligation held %t, %d notice_carried, bindings %+v; want ended, 1, none",
				held, wfCarries(effects), s.Notices)
		}
	})
}

// wfCarries counts the delivery notice_carried effects of a composed step.
func wfCarries(effects []daemon.WorkflowDeliveryEffect) int {
	n := 0
	for _, f := range effects {
		if f.Part == daemon.PartDelivery && f.Delivery.Kind == delivery.EffectNoticeCarried {
			n++
		}
	}
	return n
}

// wfPublishOf is the last delivery publish of a composed step, zero where there is none.
func wfPublishOf(effects []daemon.WorkflowDeliveryEffect) delivery.Publish {
	var p delivery.Publish
	for _, f := range effects {
		if f.Part == daemon.PartDelivery && f.Delivery.Kind == delivery.EffectPublish {
			p = f.Delivery.Publish
		}
	}
	return p
}

// wfPublishID is the effect id of the last delivery publish of a composed step, 0 where there is none.
func wfPublishID(effects []daemon.WorkflowDeliveryEffect) core.EffectID {
	var id core.EffectID
	for _, f := range effects {
		if f.Part == daemon.PartDelivery && f.Delivery.Kind == delivery.EffectPublish {
			id = f.Delivery.ID
		}
	}
	return id
}

// wfStopSent is the route after its owner's facts, launch 1's up and an auditor's failed report: the
// stop's notice bound and its attempt 1 accepted by launch 1 of the owner, which no turn has shown.
func wfStopSent(t *testing.T, facts delivery.Facts) daemon.WorkflowDeliveryState {
	t.Helper()
	l, dl := daemon.DefaultLimits(), delivery.Defaults()
	line := []workflow.LineStep{{Phase: workflow.StepPhase, Role: "auditor", Claim: wfClaim("auditor")},
		{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: wfClaim(workflow.Implementer), Implements: true}}
	s := daemon.WorkflowDeliveryState{Workflow: wfOpened(l, wfAt(1, line))}
	s, _ = daemon.StepWorkflowDelivery(l, dl, s, daemon.WorkflowDeliveryDeliveryEvent(delivery.NewFacts(4900, wfOwner, facts)))
	s, _ = daemon.StepWorkflowDelivery(l, dl, s, daemon.WorkflowDeliveryDeliveryEvent(
		delivery.NewUp(4950, delivery.Up{Agent: wfOwner, Launch: 1})))
	s, effects := daemon.StepWorkflowDelivery(l, dl, s, daemon.WorkflowDeliveryWorkflowEvent(
		daemon.WorkflowCoreEvent(wfIssue, workflow.NewReport(5000, wfReport("auditor", workflow.VerdictFail, "")))))
	if p := wfPublishOf(effects); p.Recipient != wfOwner || p.Launch != 1 || p.Attempt != 1 || len(s.Notices) != 1 {
		t.Fatalf("the failed report published %+v with bindings %+v; want the stop's notice bound and sent to launch 1", p, s.Notices)
	}
	s, _ = daemon.StepWorkflowDelivery(l, dl, s, daemon.WorkflowDeliveryDeliveryEvent(
		delivery.NewPublished(5100, wfPublishID(effects), delivery.PublishAccepted)))
	return s
}

// The route refuses, and changes nothing for, every delivery event that names none of its notices,
// publishes or sent launches: in a state with no notice, and in one whose stop's notice was sent to
// launch 1 of its owner. In that second state it admits the turn_started and the connected of
// launch 1, and refuses them of another launch and of another agent, and a turn_ended of launch 1
// that ends no turn it admitted and shows no notice.
func TestWorkflowDeliveryRejectsUnrelatedEvents(t *testing.T) {
	t.Parallel()
	l, dl := daemon.DefaultLimits(), delivery.Defaults()
	refusal := func(kind delivery.EventKind) []daemon.WorkflowDeliveryEffect {
		return []daemon.WorkflowDeliveryEffect{{Part: daemon.PartRoute, Route: daemon.WorkflowDeliveryRefusal{
			Kind: daemon.RefuseDeliveryEvent, Event: kind,
		}}}
	}
	sent := wfStopSent(t, delivery.Facts{Launch: 1, Ready: true, Recipient: true})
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
	for _, from := range []struct {
		name string
		s    daemon.WorkflowDeliveryState
	}{{"no notice", daemon.WorkflowDeliveryState{}}, {"a notice sent to launch 1", sent}} {
		for _, kind := range kinds {
			t.Run(from.name+"/"+string(kind), func(t *testing.T) {
				t.Parallel()
				next, effects := daemon.StepWorkflowDelivery(l, dl, from.s,
					daemon.WorkflowDeliveryDeliveryEvent(delivery.Event{Kind: kind, At: 123}))
				if !reflect.DeepEqual(next, from.s) || !reflect.DeepEqual(effects, refusal(kind)) {
					t.Fatalf("event %q returned state %+v and effects %+v, want unchanged state and %+v", kind, next, effects, refusal(kind))
				}
			})
		}
	}
	ownerSeen := func(s daemon.WorkflowDeliveryState) delivery.Obs {
		i := slices.IndexFunc(s.Delivery.Sessions, func(sess delivery.Session) bool { return sess.Agent == wfOwner })
		if i < 0 {
			return delivery.Obs{}
		}
		return s.Delivery.Sessions[i].Seen
	}
	turn := func(agent string, launch int64) delivery.Turn {
		return delivery.Turn{Agent: agent, Launch: launch, Obs: delivery.Obs{Conn: 1, Frame: 1}}
	}
	for _, c := range []struct {
		name string
		e    delivery.Event
		seen delivery.Obs // the owner's Seen after an admitted event
	}{
		{"admitted/turn_started of launch 1", delivery.NewTurnStarted(5200, turn(wfOwner, 1)), delivery.Obs{Conn: 1, Frame: 1}},
		{"admitted/connected of launch 1", delivery.NewConnected(5200, delivery.Connected{Agent: wfOwner, Launch: 1, Conn: 2}),
			delivery.Obs{Conn: 2}},
		{"refused/turn_started of launch 2", delivery.NewTurnStarted(5200, turn(wfOwner, 2)), delivery.Obs{}},
		{"refused/connected of launch 2", delivery.NewConnected(5200, delivery.Connected{Agent: wfOwner, Launch: 2, Conn: 2}),
			delivery.Obs{}},
		{"refused/turn_started of another agent", delivery.NewTurnStarted(5200, turn("LEG-1/other", 1)), delivery.Obs{}},
		{"refused/turn_ended of launch 1 with no turn admitted and nothing shown", delivery.NewTurnEnded(5200, turn(wfOwner, 1)),
			delivery.Obs{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			next, effects := daemon.StepWorkflowDelivery(l, dl, sent, daemon.WorkflowDeliveryDeliveryEvent(c.e))
			if c.seen == (delivery.Obs{}) {
				if !reflect.DeepEqual(next, sent) || !reflect.DeepEqual(effects, refusal(c.e.Kind)) {
					t.Fatalf("%s returned effects %+v and changed state %t, want %+v and no change", c.e.Kind, effects,
						!reflect.DeepEqual(next, sent), refusal(c.e.Kind))
				}
				return
			}
			if slices.ContainsFunc(effects, func(f daemon.WorkflowDeliveryEffect) bool { return f.Part == daemon.PartRoute }) ||
				ownerSeen(next) != c.seen {
				t.Fatalf("%s returned effects %+v and left the owner's Seen at %+v; want it admitted and Seen %+v", c.e.Kind, effects,
					ownerSeen(next), c.seen)
			}
		})
	}
}

// The route admits a turn_started of a launch a stop's notice was sent to, so it admits that turn's
// end too, also when the turn showed nothing: else delivery would hold the launch in a turn that
// ended, and replace a controller whose turn passed its bound.
func TestWorkflowStopRouteEndsTheTurnsItLetStart(t *testing.T) {
	t.Parallel()
	l, dl := daemon.DefaultLimits(), delivery.Defaults()
	offer := func(s daemon.WorkflowDeliveryState, e delivery.Event) (daemon.WorkflowDeliveryState, []daemon.WorkflowDeliveryEffect) {
		return daemon.StepWorkflowDelivery(l, dl, s, daemon.WorkflowDeliveryDeliveryEvent(e))
	}
	replaces := func(effects []daemon.WorkflowDeliveryEffect) int {
		n := 0
		for _, f := range effects {
			if f.Part == daemon.PartDelivery && f.Delivery.Kind == delivery.EffectReplace {
				n++
			}
		}
		return n
	}
	sent := wfStopSent(t, delivery.Facts{Launch: 1, Ready: true, Recipient: true, Controller: true})
	started, _ := offer(sent, delivery.NewTurnStarted(5200, delivery.Turn{Agent: wfOwner, Launch: 1, Obs: delivery.Obs{Conn: 1, Frame: 1}}))
	pastBound := delivery.NewTick(5300 + dl.ControllerTurnBound + 1000)

	t.Run("control: a turn whose end never comes is replaced past the controller's turn bound", func(t *testing.T) {
		t.Parallel()
		if _, effects := offer(started, pastBound); replaces(effects) != 1 {
			t.Fatalf("the tick past the bound returned %+v, want one replace", effects)
		}
	})
	t.Run("the end of a turn that showed nothing is admitted, and nothing is replaced", func(t *testing.T) {
		t.Parallel()
		ended, effects := offer(started, delivery.NewTurnEnded(5300, delivery.Turn{Agent: wfOwner, Launch: 1, Obs: delivery.Obs{Conn: 1, Frame: 2}}))
		if slices.ContainsFunc(effects, func(f daemon.WorkflowDeliveryEffect) bool { return f.Part == daemon.PartRoute }) {
			t.Fatalf("the route refused the end of a turn it let start: %+v", effects)
		}
		if _, effects := offer(ended, pastBound); replaces(effects) != 0 {
			t.Fatalf("the tick past the bound after the turn ended returned %+v, want no replace", effects)
		}
	})
}
