package daemon_test

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
)

// The world of the routed step's fixed cases: a worker whose owner is the project's controller, and
// the controller, both up and taking notices, under the default limits of both cores. The worker's
// task is ready at 2000, so the deliver obligation it opens has, under DefaultLimits, its work point
// at 122000, its deadline P = 3770000 later, its controller point s/2 + n + 3r = 1890000 before the
// deadline and its outage point r = 10000 before it.
const (
	routedWorker     = "worker-a"
	routedController = "ctl"
	routedTask       = "T1"
	// routedSubject is the deliver obligation's subject: the worker's task, since a task id is unique
	// per agent only.
	routedSubject = routedWorker + "/" + routedTask

	readyAt           core.Time = 2_000
	taskWorkPoint     core.Time = readyAt + 120_000
	taskDeadline      core.Time = taskWorkPoint + 3_770_000
	taskControlPoint  core.Time = taskDeadline - 1_890_000
	taskOutagePoint   core.Time = taskDeadline - 10_000
	ownerTelling                = "tell:owner:deliver:" + routedSubject + ":1"
	controllerTelling           = "tell:controller:deliver:" + routedSubject + ":1"
)

var (
	routedDefaults = daemon.DeliveryLimits{Delivery: delivery.Defaults(), Table: daemon.DefaultLimits()}
	// owedTask is the deliver obligation the task's ready opens: the delivery core's first episode.
	owedTask = daemon.ID{Kind: delivery.KindDeliver, Subject: routedSubject, Episode: 1}
)

// routedEvent is one event of a fixed case, built from the state before it, since the delivery
// core's events name the effects it emitted.
type routedEvent func(daemon.DeliveryState) daemon.DeliveryEvent

func fixedEvent(e delivery.Event) routedEvent {
	return func(daemon.DeliveryState) daemon.DeliveryEvent { return daemon.NewDeliveryCoreEvent(e) }
}

func agentComesUp(agent string, controller bool) []routedEvent {
	return []routedEvent{
		fixedEvent(delivery.NewUp(1_000, delivery.Up{Agent: agent, Launch: 1})),
		fixedEvent(delivery.NewFacts(1_000, agent, delivery.Facts{Launch: 1, Ready: true, Sendable: true,
			Recipient: true, Controller: controller, Owner: routedController, Owners: []string{routedController}})),
	}
}

func taskOf(s daemon.DeliveryState) delivery.Task {
	for _, u := range s.Delivery.Tasks {
		if u.ID == routedTask {
			return u
		}
	}
	return delivery.Task{}
}

func noticeOf(s daemon.DeliveryState, id string) delivery.Notice {
	for _, n := range s.Delivery.Notices {
		if n.ID == id {
			return n
		}
	}
	return delivery.Notice{}
}

func entryOf(s daemon.DeliveryState, id daemon.ID) (daemon.Entry, bool) {
	for _, e := range s.Table.Entries {
		if e.ID == id {
			return e, true
		}
	}
	return daemon.Entry{}, false
}

var (
	taskReady = fixedEvent(delivery.NewTaskReady(readyAt, delivery.TaskReady{Task: routedTask, Agent: routedWorker,
		Run: "R1", Role: "implementer"}))
	taskRendered = func(s daemon.DeliveryState) daemon.DeliveryEvent {
		return daemon.NewDeliveryCoreEvent(delivery.NewRendered(3_000, delivery.Rendered{Effect: taskOf(s).Effect, Digest: "d"}))
	}
	promptAccepted = func(s daemon.DeliveryState) daemon.DeliveryEvent {
		return daemon.NewDeliveryCoreEvent(delivery.NewPromptAnswer(4_000, delivery.PromptAnswer{Effect: taskOf(s).Effect,
			Obs: delivery.Obs{Conn: 1, Frame: 1}, Outcome: delivery.AnswerAccepted}))
	}
	turnStarts = fixedEvent(delivery.NewTurnStarted(5_000, delivery.Turn{Agent: routedWorker, Launch: 1,
		Obs: delivery.Obs{Conn: 1, Frame: 2}}))
	restart        = fixedEvent(delivery.NewRestart(5_000))
	workPointComes = func(daemon.DeliveryState) daemon.DeliveryEvent {
		return daemon.NewDeliveryPointEvent(taskWorkPoint, owedTask, daemon.PointWork)
	}
	controlPointComes = func(daemon.DeliveryState) daemon.DeliveryEvent {
		return daemon.NewDeliveryPointEvent(taskControlPoint, owedTask, daemon.PointController)
	}
	tellingPublished = func(s daemon.DeliveryState) daemon.DeliveryEvent {
		return daemon.NewDeliveryCoreEvent(delivery.NewPublished(123_000, noticeOf(s, ownerTelling).Attempt.Effect,
			delivery.PublishAccepted))
	}
	tellingShown = func(s daemon.DeliveryState) daemon.DeliveryEvent {
		n := noticeOf(s, ownerTelling)
		return daemon.NewDeliveryCoreEvent(delivery.NewNoticeShown(123_500, delivery.NoticeShown{Agent: n.Attempt.Recipient,
			Launch: n.Attempt.Launch, Notice: n.ID, Attempt: n.Attempt.N}))
	}
)

func world() []routedEvent {
	return slices.Concat(agentComesUp(routedWorker, false), agentComesUp(routedController, true))
}

// accepted is the world up to the worker's acceptance of its task's prompt: the task is accepted and
// has not started.
func accepted() []routedEvent {
	return slices.Concat(world(), []routedEvent{taskReady, taskRendered, promptAccepted})
}

// deliveryEffectIndex and tableEffectIndex are the index of the first effect of their core for which
// has is true, -1 where there is none.
func deliveryEffectIndex(effects []daemon.DeliveryEffect, has func(delivery.Effect) bool) int {
	return slices.IndexFunc(effects, func(f daemon.DeliveryEffect) bool { return f.Core == "delivery" && has(f.Delivery) })
}

func tableEffectIndex(effects []daemon.DeliveryEffect, has func(daemon.TableEffect) bool) int {
	return slices.IndexFunc(effects, func(f daemon.DeliveryEffect) bool { return f.Core == "table" && has(f.Table) })
}

func deliveryKind(k delivery.EffectKind) func(delivery.Effect) bool {
	return func(f delivery.Effect) bool { return f.Kind == k }
}

func tableKind(k daemon.TableEffectKind) func(daemon.TableEffect) bool {
	return func(g daemon.TableEffect) bool { return g.Kind == k }
}

type routedCase struct {
	name   string
	before []routedEvent
	event  routedEvent
	check  func(before, after daemon.DeliveryState, effects []daemon.DeliveryEffect) error
	// controls are wrong rules of the routing; under each the check must fail.
	controls []routedFault
}

func routedCases() []routedCase {
	return []routedCase{
		{
			name: "an Open opens an entry with its points", before: world(), event: taskReady,
			controls: []routedFault{openUnrouted},
			check: func(_, after daemon.DeliveryState, effects []daemon.DeliveryEffect) error {
				want := []daemon.Entry{{ID: owedTask, Owner: routedController, Created: readyAt, WorkPoint: taskWorkPoint,
					ControllerPoint: taskControlPoint, OutagePoint: taskOutagePoint, Deadline: taskDeadline}}
				if !reflect.DeepEqual(after.Table.Entries, want) {
					return fmt.Errorf("the entries are %+v, want %+v", after.Table.Entries, want)
				}
				asks := []daemon.DeliveryEffect{
					{Core: "table", Table: daemon.TableEffect{ID: 1, Kind: daemon.AskPoint, Ref: owedTask, Point: daemon.PointWork, At: taskWorkPoint}},
					{Core: "table", Table: daemon.TableEffect{ID: 2, Kind: daemon.AskPoint, Ref: owedTask, Point: daemon.PointController, At: taskControlPoint}},
					{Core: "table", Table: daemon.TableEffect{ID: 3, Kind: daemon.AskPoint, Ref: owedTask, Point: daemon.PointOutage, At: taskOutagePoint}},
				}
				if len(effects) < 3 || !reflect.DeepEqual(effects[:3], asks) {
					return fmt.Errorf("the effects begin %+v, want the asks %+v", effects, asks)
				}
				if i := deliveryEffectIndex(effects, deliveryKind(delivery.EffectOpen)); i >= 0 {
					return fmt.Errorf("the delivery core's Open passed out: %+v", effects[i])
				}
				return nil
			},
		},
		{
			name: "a deliver obligation closes when its task's turn starts", before: accepted(), event: turnStarts,
			controls: []routedFault{closeUnrouted},
			check: func(before, after daemon.DeliveryState, effects []daemon.DeliveryEffect) error {
				if _, held := entryOf(before, owedTask); !held {
					return errors.New("no entry of the task before its turn")
				}
				if after.Table.Entries != nil {
					return fmt.Errorf("the entries are %+v after the turn started, want none", after.Table.Entries)
				}
				if want := []daemon.Highest{{Kind: delivery.KindDeliver, Subject: routedSubject, Episode: 1}}; !reflect.DeepEqual(after.Table.Highest, want) {
					return fmt.Errorf("the Highest list is %+v, want %+v", after.Table.Highest, want)
				}
				if deliveryEffectIndex(effects, deliveryKind(delivery.EffectTaskStarted)) < 0 {
					return fmt.Errorf("the delivery core did not confirm the task: %+v", effects)
				}
				if i := deliveryEffectIndex(effects, deliveryKind(delivery.EffectClose)); i >= 0 {
					return fmt.Errorf("the delivery core's Close passed out: %+v", effects[i])
				}
				return nil
			},
		},
		{
			name:   "a work point resends an accepted, never-started task and then tells the owner through a telling notice",
			before: accepted(), event: workPointComes,
			controls: []routedFault{ownerCheckFirst, workPointOut, noticeUntold},
			check: func(before, after daemon.DeliveryState, effects []daemon.DeliveryEffect) error {
				if u := taskOf(before); u.Phase != delivery.TaskAccepted || u.Started {
					return fmt.Errorf("the task is %s, started %v, before its work point; want accepted and never started", u.Phase, u.Started)
				}
				resend := deliveryEffectIndex(effects, func(f delivery.Effect) bool {
					return f.Kind == delivery.EffectPrompt && f.Prompt.Task == routedTask && f.Prompt.Invocation == 1 && f.Prompt.Send == 2
				})
				tell := deliveryEffectIndex(effects, func(f delivery.Effect) bool {
					return f.Kind == delivery.EffectPublish && f.Publish.Notice == ownerTelling && f.Publish.Recipient == routedController &&
						f.Publish.Telling && f.Publish.Cause == "owner"
				})
				if resend < 0 || tell < resend {
					return fmt.Errorf("the resend is effect %d and the owner's telling notice effect %d of %+v; want the resend, then the telling", resend, tell, effects)
				}
				if i := tableEffectIndex(effects, func(g daemon.TableEffect) bool {
					return g.Kind == daemon.AtWorkPoint || g.Kind == daemon.OwnerNotice
				}); i >= 0 {
					return fmt.Errorf("the table's %s passed out", effects[i].Table.Kind)
				}
				if want := []daemon.Telling{{Notice: ownerTelling, Ref: owedTask}}; !reflect.DeepEqual(after.Tellings, want) {
					return fmt.Errorf("the tellings are %+v, want %+v", after.Tellings, want)
				}
				if e, held := entryOf(after, owedTask); !held || !e.WorkDue || !e.OwnerTold {
					return fmt.Errorf("the entry is %+v (held %v), want its work point come and its owner told", e, held)
				}
				return nil
			},
		},
		{
			name:   "the telling notice carried ends the entry",
			before: slices.Concat(accepted(), []routedEvent{workPointComes, tellingPublished}), event: tellingShown,
			controls: []routedFault{carryUnrouted},
			check: func(before, after daemon.DeliveryState, effects []daemon.DeliveryEffect) error {
				if n := noticeOf(before, ownerTelling); n.Phase != delivery.NoticeAccepted {
					return fmt.Errorf("the telling notice is %+v before it is shown, want accepted", n)
				}
				if after.Tellings != nil {
					return fmt.Errorf("the tellings are %+v after the notice was carried, want none", after.Tellings)
				}
				if after.Table.Entries != nil {
					return fmt.Errorf("the entries are %+v after the telling was carried, want none", after.Table.Entries)
				}
				if i := deliveryEffectIndex(effects, deliveryKind(delivery.EffectNoticeCarried)); i >= 0 {
					return fmt.Errorf("the delivery core's NoticeCarried passed out: %+v", effects[i])
				}
				return nil
			},
		},
		{
			name: "a controller notice tells the controller through a telling notice", before: accepted(), event: controlPointComes,
			controls: []routedFault{noticeUntold},
			check: func(_, after daemon.DeliveryState, effects []daemon.DeliveryEffect) error {
				if want := []daemon.Telling{{Notice: controllerTelling, Ref: owedTask}}; !reflect.DeepEqual(after.Tellings, want) {
					return fmt.Errorf("the tellings are %+v, want %+v", after.Tellings, want)
				}
				if deliveryEffectIndex(effects, func(f delivery.Effect) bool {
					return f.Kind == delivery.EffectPublish && f.Publish.Notice == controllerTelling &&
						f.Publish.Recipient == routedController && f.Publish.Telling && f.Publish.Cause == "controller"
				}) < 0 {
					return fmt.Errorf("no publish of the controller's telling notice to the controller in %+v", effects)
				}
				if i := tableEffectIndex(effects, tableKind(daemon.ControllerNotice)); i >= 0 {
					return fmt.Errorf("the table's controller notice passed out: %+v", effects[i])
				}
				if e, held := entryOf(after, owedTask); !held || !e.ControllerTold {
					return fmt.Errorf("the entry is %+v (held %v), want its controller told", e, held)
				}
				return nil
			},
		},
		{
			name: "a restart reaches both cores", before: accepted(), event: restart,
			controls: []routedFault{restartClears},
			check: func(before, after daemon.DeliveryState, effects []daemon.DeliveryEffect) error {
				if u := taskOf(after); !u.Doubt || u.Deadline != 5_000+routedDefaults.Delivery.ResultBound {
					return fmt.Errorf("the task is %+v after the restart, want it in doubt until the result bound", u)
				}
				if deliveryEffectIndex(effects, func(f delivery.Effect) bool {
					return f.Kind == delivery.EffectAskState && f.AskState.Agent == routedWorker
				}) < 0 {
					return fmt.Errorf("the delivery core did not ask the worker's state after the restart: %+v", effects)
				}
				if !reflect.DeepEqual(after.Table, before.Table) {
					return fmt.Errorf("the table is %+v after the restart, want %+v unchanged", after.Table, before.Table)
				}
				if i := tableEffectIndex(effects, func(daemon.TableEffect) bool { return true }); i >= 0 {
					return fmt.Errorf("the table's restart answered %+v", effects[i])
				}
				return nil
			},
		},
	}
}

// runRouted applies evs from the empty state with step and answers the state before the last event,
// the state after it, and its effects.
func runRouted(step routedStepFunc, evs []routedEvent) (daemon.DeliveryState, daemon.DeliveryState, []daemon.DeliveryEffect) {
	var before, s daemon.DeliveryState
	var effects []daemon.DeliveryEffect
	for _, ev := range evs {
		before = s
		s, effects = step(routedDefaults, s, ev(s))
	}
	return before, s, effects
}

func TestStepDeliveryRoutes(t *testing.T) {
	t.Parallel()
	for _, c := range routedCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			evs := append(slices.Clone(c.before), c.event)
			before, after, effects := runRouted(daemon.StepDelivery, evs)
			if err := c.check(before, after, effects); err != nil {
				t.Fatal(err)
			}
			// The control: the same events under a wrong rule must fail the check, so the check can fail.
			for _, f := range c.controls {
				_, prefix, _ := runRouted(daemon.StepDelivery, c.before)
				wrong, wrongEffects := faultedStep(f)(routedDefaults, prefix, c.event(prefix))
				if c.check(prefix, wrong, wrongEffects) == nil {
					t.Errorf("the check passes under the wrong rule %q too", f)
				}
			}
		})
	}
}
