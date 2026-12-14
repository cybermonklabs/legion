package daemon_test

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
	"github.com/sjawhar/legion/daemon/internal/core/sessions"
)

// The world of the composed step's fixed cases: issue I1 in the workflow and admitted, its owner the
// controller, and two agents the sessions core starts and the delivery core comes to know: the
// controller (no issue) and the worker a1 of I1, wanted for a step. The worker declares wait w1 for a
// minute at 10000, so its work point is 70000.
const (
	fixedController           = "ctl"
	fixedWorker               = "a1"
	fixedIssue                = "I1"
	fixedWait                 = "w1"
	fixedWaitAt     core.Time = 10_000
	fixedWaitFor    core.Time = 60_000
	// fixedWaitSubject is the wait's obligation subject.
	fixedWaitSubject = fixedWorker + "/" + fixedWait
)

var composedDefaults = daemon.DefaultSessionsLimits()

// composedEvent is one event of a fixed case, built from the state before it, since an answer names
// the launch or the obligation that state holds.
type composedEvent func(daemon.SessionsState) daemon.SessionsEvent

func sessionsEvent(e sessions.Event) composedEvent {
	return func(daemon.SessionsState) daemon.SessionsEvent { return daemon.NewSessionsCoreEvent(e) }
}

func deliveryEvent(e delivery.Event) composedEvent {
	return func(daemon.SessionsState) daemon.SessionsEvent { return daemon.NewSessionsDeliveryEvent(e) }
}

func launchOf(s daemon.SessionsState, agent string) int64 {
	for _, a := range s.Sessions.Agents {
		if a.Key == agent {
			return a.Launch
		}
	}
	return 0
}

func registered(agent string, at core.Time) composedEvent {
	return func(s daemon.SessionsState) daemon.SessionsEvent {
		return daemon.NewSessionsCoreEvent(sessions.NewRegistered(at, sessions.Registered{Agent: agent, Launch: launchOf(s, agent),
			Session: "s-" + agent}))
	}
}

func ready(agent string, at core.Time) composedEvent {
	return func(s daemon.SessionsState) daemon.SessionsEvent {
		return daemon.NewSessionsCoreEvent(sessions.NewReady(at, agent, launchOf(s, agent)))
	}
}

// composedWorld is the world up to both agents ready, but for the worker's ready, which the caller
// adds where it wants it; taskStopped says whether a person stopped the worker's task.
func composedWorld(taskStopped bool) []composedEvent {
	return []composedEvent{
		sessionsEvent(sessions.NewIssueFacts(1_000, sessions.IssueFacts{Issue: fixedIssue, Status: sessions.Workflow, Rank: 1,
			Owners: []string{fixedController}, Pod: "p1"})),
		sessionsEvent(sessions.NewPodSeen(1_000, sessions.PodSeen{Issue: fixedIssue, Pod: "p1", PodUID: "u1", Volume: "v1"})),
		sessionsEvent(sessions.NewAdmitted(2_000, fixedIssue, 7)),
		sessionsEvent(sessions.NewDesired(3_000, sessions.Desired{Agent: fixedController, Role: "controller", Backend: "codex",
			NoPlugin: true, Wants: []sessions.Want{{Reason: sessions.ReasonController, Ref: "c"}}})),
		sessionsEvent(sessions.NewDesired(3_000, sessions.Desired{Agent: fixedWorker, Issue: fixedIssue, Role: "implementer",
			Backend: "codex", NoPlugin: true, Wants: []sessions.Want{{Reason: sessions.ReasonStep, Ref: "T1"}},
			TaskStopped: taskStopped})),
		registered(fixedController, 4_000), ready(fixedController, 4_000), registered(fixedWorker, 4_000),
	}
}

func worldReady(taskStopped bool) []composedEvent {
	return append(composedWorld(taskStopped), ready(fixedWorker, 5_000))
}

var waitDeclared = sessionsEvent(sessions.NewWaitDeclared(fixedWaitAt, sessions.WaitDeclared{Wait: fixedWait, Agent: fixedWorker,
	Run: "R1", For: fixedWaitFor}))

func tableEntry(s daemon.SessionsState, kind, subject string) (daemon.Entry, bool) {
	for _, e := range s.Delivery.Table.Entries {
		if e.ID.Kind == kind && e.ID.Subject == subject {
			return e, true
		}
	}
	return daemon.Entry{}, false
}

// waitWorkPoint is the work point event of the worker's declared wait, at its work point.
func waitWorkPoint(s daemon.SessionsState) daemon.SessionsEvent {
	e, _ := tableEntry(s, sessions.KindWait, fixedWaitSubject)
	return daemon.NewSessionsPointEvent(e.WorkPoint, e.ID, daemon.PointWork)
}

func deliveryTask(s daemon.SessionsState, agent, id string) (delivery.Task, bool) {
	for _, u := range s.Delivery.Delivery.Tasks {
		if u.Agent == agent && u.ID == id {
			return u, true
		}
	}
	return delivery.Task{}, false
}

func deliverySession(s daemon.SessionsState, agent string) delivery.Session {
	for _, x := range s.Delivery.Delivery.Sessions {
		if x.Agent == agent {
			return x
		}
	}
	return delivery.Session{}
}

func sessionsAgent(s daemon.SessionsState, agent string) sessions.Agent {
	for _, a := range s.Sessions.Agents {
		if a.Key == agent {
			return a
		}
	}
	return sessions.Agent{}
}

// carriedEntry is the table's entry of the deliver obligation the delivery core holds for the task
// carrier (<agent>/<task id>), whatever subject the obligation was opened under.
func carriedEntry(s daemon.SessionsState, carrier string) (daemon.Entry, bool) {
	for _, o := range s.Delivery.Delivery.Owed {
		if o.Kind != delivery.KindDeliver || o.Carrier != carrier {
			continue
		}
		for _, e := range s.Delivery.Table.Entries {
			if e.ID == (daemon.ID{Kind: o.Kind, Subject: o.Subject, Episode: o.Episode}) {
				return e, true
			}
		}
	}
	return daemon.Entry{}, false
}

type composedCase struct {
	name string
	// limits, where not nil, are the limits of the case's last event; the others run under the
	// defaults.
	limits *daemon.SessionsLimits
	before []composedEvent
	event  composedEvent
	check  func(before, after daemon.SessionsState, effects []daemon.SessionsEffect) error
	// controls are wrong rules of the routing; under each the check must fail.
	controls []composedFault
}

func composedCases() []composedCase {
	none := composedDefaults
	none.Requests = 0
	return []composedCase{
		{
			name:   "a declared wait's work point wakes its agent: the wait ends, the wake's deliver obligation opens in the same step, and no one is told",
			before: append(worldReady(false), waitDeclared), event: waitWorkPoint,
			controls: []composedFault{dropWake, waitToDelivery, waitCheckFirst},
			check: func(before, after daemon.SessionsState, effects []daemon.SessionsEffect) error {
				open, held := tableEntry(before, sessions.KindWait, fixedWaitSubject)
				if !held {
					return errors.New("the table holds no entry of the wait before its work point")
				}
				if e, held := tableEntry(after, sessions.KindWait, fixedWaitSubject); held {
					return fmt.Errorf("the wait's entry %+v is still held after its wake", e)
				}
				// The wake's task names the episode it closes.
				task := "wait:" + fixedWaitSubject + ":" + strconv.FormatInt(open.ID.Episode, 10)
				if _, held := deliveryTask(after, fixedWorker, task); !held {
					return fmt.Errorf("the delivery core holds no task %s after the wake", task)
				}
				if _, held := carriedEntry(after, fixedWorker+"/"+task); !held {
					return fmt.Errorf("no deliver obligation of the wake's task is in the table: owed %+v, entries %+v",
						after.Delivery.Delivery.Owed, after.Delivery.Table.Entries)
				}
				if i := slices.IndexFunc(after.Delivery.Tellings, func(t daemon.Telling) bool { return t.Ref.Kind == sessions.KindWait }); i >= 0 {
					return fmt.Errorf("the wait's owner was told: %+v", after.Delivery.Tellings[i])
				}
				return nil
			},
		},
		{
			name: "a ready agent's up and facts reach the delivery core", before: composedWorld(false), event: ready(fixedWorker, 5_000),
			controls: []composedFault{dropUp, dropFacts},
			check: func(_, after daemon.SessionsState, _ []daemon.SessionsEffect) error {
				if x := deliverySession(after, fixedWorker); !x.Up || !x.Known || !x.Facts.Ready {
					return fmt.Errorf("the delivery core holds the worker as %+v after its ready, want up and known ready", x)
				}
				return nil
			},
		},
		{
			name: "an end's down reaches the delivery core", before: worldReady(false),
			event: func(s daemon.SessionsState) daemon.SessionsEvent {
				return daemon.NewSessionsCoreEvent(sessions.NewEnded(6_000, sessions.Ended{Agent: fixedWorker, Launch: launchOf(s, fixedWorker),
					Cause: "killed"}))
			},
			controls: []composedFault{dropDown},
			check: func(before, after daemon.SessionsState, _ []daemon.SessionsEffect) error {
				if !deliverySession(before, fixedWorker).Up {
					return errors.New("the worker is not up in the delivery core before its end")
				}
				if deliverySession(after, fixedWorker).Up {
					return errors.New("the worker is still up in the delivery core after its end")
				}
				return nil
			},
		},
		{
			name: "a failed agent's tell reaches the delivery core as a notice owed to its owner", before: worldReady(false),
			event: func(s daemon.SessionsState) daemon.SessionsEvent {
				return daemon.NewSessionsCoreEvent(sessions.NewFail(6_000, sessions.Fail{Agent: fixedWorker, Launch: launchOf(s, fixedWorker),
					Cause: "died"}))
			},
			controls: []composedFault{dropTell},
			check: func(before, after daemon.SessionsState, _ []daemon.SessionsEffect) error {
				id := fmt.Sprintf("failed:%s:%d", fixedWorker, launchOf(before, fixedWorker))
				if !slices.ContainsFunc(after.Delivery.Delivery.Notices, func(n delivery.Notice) bool {
					return n.ID == id && n.To == fixedController
				}) {
					return fmt.Errorf("the delivery core owes no notice %s to %s: %+v", id, fixedController, after.Delivery.Delivery.Notices)
				}
				if _, held := tableEntry(after, delivery.KindNotice, id); !held {
					return fmt.Errorf("the table holds no obligation of the notice %s", id)
				}
				return nil
			},
		},
		{
			name: "a notice's need and no_need reach the sessions core as a want of its route",
			before: append(worldReady(false), func(s daemon.SessionsState) daemon.SessionsEvent {
				return daemon.NewSessionsCoreEvent(sessions.NewEnded(6_000, sessions.Ended{Agent: fixedWorker, Launch: launchOf(s, fixedWorker),
					Cause: "killed"}))
			}),
			event:    deliveryEvent(delivery.NewNoticeReady(7_000, delivery.NoticeReady{Notice: "N1", To: fixedWorker, Issue: fixedIssue, Cause: "overdue"})),
			controls: []composedFault{dropNeed},
			check: func(_, after daemon.SessionsState, _ []daemon.SessionsEffect) error {
				if a := sessionsAgent(after, fixedWorker); !slices.Contains(a.Wants, sessions.Want{Reason: sessions.ReasonNotice, Ref: "N1"}) {
					return fmt.Errorf("the worker's wants are %+v after the notice's need, want the notice N1", a.Wants)
				}
				return nil
			},
		},
		{
			name: "a notice's no_need takes the want back",
			before: append(worldReady(false), func(s daemon.SessionsState) daemon.SessionsEvent {
				return daemon.NewSessionsCoreEvent(sessions.NewEnded(6_000, sessions.Ended{Agent: fixedWorker, Launch: launchOf(s, fixedWorker),
					Cause: "killed"}))
			}, deliveryEvent(delivery.NewNoticeReady(7_000, delivery.NoticeReady{Notice: "N1", To: fixedWorker, Issue: fixedIssue, Cause: "overdue"}))),
			event:    deliveryEvent(delivery.NewNoticeWithdrawn(8_000, "N1", "its work ended")),
			controls: []composedFault{dropNoNeed},
			check: func(before, after daemon.SessionsState, _ []daemon.SessionsEffect) error {
				want := sessions.Want{Reason: sessions.ReasonNotice, Ref: "N1"}
				if !slices.Contains(sessionsAgent(before, fixedWorker).Wants, want) {
					return errors.New("the worker holds no want of the notice before its withdrawal")
				}
				if a := sessionsAgent(after, fixedWorker); slices.Contains(a.Wants, want) {
					return fmt.Errorf("the worker still wants the notice after its withdrawal: %+v", a.Wants)
				}
				return nil
			},
		},
		{
			name: "a task's work reaches the sessions core", before: worldReady(false),
			event:    deliveryEvent(delivery.NewTaskReady(6_000, delivery.TaskReady{Task: "T1", Agent: fixedWorker, Run: "R1", Role: "implementer"})),
			controls: []composedFault{dropWork},
			check: func(_, after daemon.SessionsState, _ []daemon.SessionsEffect) error {
				if w := sessionsAgent(after, fixedWorker).Work; !w.Owes {
					return fmt.Errorf("the sessions core holds the worker's work as %+v after its task came, want it owing", w)
				}
				return nil
			},
		},
		{
			name: "a task for a waiting worker ends its wait through wait_ended", before: append(worldReady(false), waitDeclared),
			event:    deliveryEvent(delivery.NewTaskReady(20_000, delivery.TaskReady{Task: "T1", Agent: fixedWorker, Run: "R1", Role: "implementer"})),
			controls: []composedFault{dropWaitEnded},
			check: func(before, after daemon.SessionsState, _ []daemon.SessionsEffect) error {
				if !deliverySession(before, fixedWorker).Facts.Waiting {
					return errors.New("the delivery core does not hold the worker waiting before the task")
				}
				if len(after.Sessions.Waits) != 0 {
					return fmt.Errorf("the sessions core still holds the waits %+v after the task came", after.Sessions.Waits)
				}
				if e, held := tableEntry(after, sessions.KindWait, fixedWaitSubject); held {
					return fmt.Errorf("the wait's entry %+v is still held after the task came", e)
				}
				return nil
			},
		},
		{
			name: "a step that needs more requests than it may apply is refused whole", limits: &none, before: composedWorld(false),
			event:    ready(fixedWorker, 5_000),
			controls: []composedFault{partialCommit, requestPassesOut},
			check: func(before, after daemon.SessionsState, effects []daemon.SessionsEffect) error {
				if want := []daemon.SessionsEffect{{Core: "step"}}; !reflect.DeepEqual(effects, want) {
					return fmt.Errorf("the step answered %+v, want only %+v", effects, want)
				}
				if !reflect.DeepEqual(after, before) {
					return errors.New("the refused step changed the state")
				}
				return nil
			},
		},
	}
}

// runComposed applies evs from the empty state with step under the default limits, and the last
// event under l, and answers the state before the last event, the state after it, and its effects.
func runComposed(step composedStepFunc, l daemon.SessionsLimits, evs []composedEvent) (daemon.SessionsState, daemon.SessionsState, []daemon.SessionsEffect) {
	var before, s daemon.SessionsState
	var effects []daemon.SessionsEffect
	for i, ev := range evs {
		limits := composedDefaults
		if i == len(evs)-1 {
			limits = l
		}
		before = s
		s, effects = step(limits, s, ev(s))
	}
	return before, s, effects
}

func TestStepSessionsRoutes(t *testing.T) {
	t.Parallel()
	for _, c := range composedCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			l := composedDefaults
			if c.limits != nil {
				l = *c.limits
			}
			evs := append(slices.Clone(c.before), c.event)
			before, after, effects := runComposed(daemon.StepSessions, l, evs)
			if err := c.check(before, after, effects); err != nil {
				t.Fatal(err)
			}
			// The control: the same events under a wrong rule must fail the check, so the check can fail.
			for _, f := range c.controls {
				_, prefix, _ := runComposed(daemon.StepSessions, composedDefaults, c.before)
				wrong, wrongEffects := composedFaultedStep(f)(l, prefix, c.event(prefix))
				if c.check(prefix, wrong, wrongEffects) == nil {
					t.Errorf("the check passes under the wrong rule %q too", f)
				}
			}
		})
	}
}
