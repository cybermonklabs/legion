package daemon_test

import (
	"reflect"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
	"github.com/sjawhar/legion/daemon/internal/core/sessions"
)

// composedFault names one wrong rule of the composed step's routing.
type composedFault string

// The planted faults of the comparison: a request or an obligation dropped, given to the wrong core
// or as the wrong event, or passed out with requests left, and a work point given out of its order.
// A request or an obligation given twice, or a Moot given as a Close, leaves the same answer (every
// consumer ignores a repeat, and the table ends a held entry by either), so no comparison of answers
// sees it; the Lean route theorems over the routing's calls (Cores/Daemon/SessionsTrace.lean) refute
// those.
const (
	dropWake        composedFault = "the routing drops the sessions core's wake"
	dropWork        composedFault = "the routing drops the delivery core's work"
	waitToDelivery  composedFault = "a declared wait's work point goes to the delivery core"
	dropOpen        composedFault = "the routing drops the sessions core's Open"
	wakeAsNotice    composedFault = "the routing gives the delivery core a wake as a notice_ready"
	passOutWithFuel composedFault = "a request passes out although its call had requests left"
	waitCheckFirst  composedFault = "the owner check runs before a declared wait's work point"
	// The controls of the fixed cases.
	dropUp        composedFault = "the routing drops the sessions core's up"
	dropDown      composedFault = "the routing drops the sessions core's down"
	dropFacts     composedFault = "the routing drops the sessions core's facts"
	dropTell      composedFault = "the routing drops the sessions core's tell"
	dropNeed      composedFault = "the routing drops the delivery core's need"
	dropNoNeed    composedFault = "the routing drops the delivery core's no_need"
	dropReplace   composedFault = "the routing drops the delivery core's replace"
	dropFail      composedFault = "the routing drops the delivery core's fail"
	dropProgress  composedFault = "the routing drops the delivery core's progress"
	dropWaitEnded composedFault = "the routing drops the delivery core's wait_ended"
	waitUnrouted  composedFault = "the sessions core's Open, Close and Moot pass out unrouted"
)

var everyComposedFault = []composedFault{dropWake, dropWork, waitToDelivery, dropOpen, wakeAsNotice, passOutWithFuel,
	waitCheckFirst, dropUp, dropDown, dropFacts, dropTell, dropNeed, dropNoNeed, dropReplace, dropFail, dropProgress,
	dropWaitEnded, waitUnrouted}

// The request each drop fault drops, by the kind of the effect that makes it.
var droppedRequest = map[composedFault]string{
	dropWake: string(sessions.EffectWake), dropUp: string(sessions.EffectUp), dropDown: string(sessions.EffectDown),
	dropFacts: string(sessions.EffectFacts), dropTell: string(sessions.EffectTell),
	dropWork: string(delivery.EffectWork), dropNeed: string(delivery.EffectNeed), dropNoNeed: string(delivery.EffectNoNeed),
	dropReplace: string(delivery.EffectReplace), dropFail: string(delivery.EffectFail),
	dropProgress: string(delivery.EffectProgress), dropWaitEnded: string(delivery.EffectWaitEnded),
}

func composedFaultedStep(f composedFault) composedStepFunc { return composedCopy(f, nil) }

// composedCopy is a copy of StepSessions's rules, built from the exported steps of both cores, the
// delivery core's place and the table, with the wrong rule f in place of its right one; saw, where
// not nil, hears the name of each branch the copy takes. TestComposedCopyIsTheStepWithoutItsFault
// pins composedCopy("", nil) to StepSessions, so a faulted step differs from StepSessions only where
// its fault does, and the branches the copy names are the step's.
func composedCopy(f composedFault, saw func(string)) composedStepFunc {
	if saw == nil {
		saw = func(string) {}
	}
	return func(l daemon.SessionsLimits, s daemon.SessionsState, e daemon.SessionsEvent) (daemon.SessionsState, []daemon.SessionsEffect) {
		c := &faultedComposing{f: f, saw: saw, l: l, s: s}
		switch e.Kind {
		case daemon.SessionsCoreEvent:
			c.sessions(l.Depth, 0, e.Sessions)
		case daemon.SessionsDeliveryEvent:
			if e.Delivery.Kind == delivery.EventRestart {
				saw("delivery restart to its place")
			}
			c.delivery(l.Depth, 0, daemon.NewDeliveryCoreEvent(e.Delivery))
		case daemon.SessionsPointEvent:
			if e.Point.Kind != daemon.TablePoint {
				saw("point event that is no point")
				break
			}
			c.point(e.Point)
		default:
			saw("event of no kind")
		}
		return c.s, c.out
	}
}

type faultedComposing struct {
	f   composedFault
	saw func(string)
	l   daemon.SessionsLimits
	s   daemon.SessionsState
	out []daemon.SessionsEffect
}

// sessions applies e at request depth depth, with fuel requests left.
func (c *faultedComposing) sessions(fuel, depth int64, e sessions.Event) {
	if depth > 0 {
		c.saw("request reaches depth " + strconv.FormatInt(depth, 10))
	}
	next, out := sessions.Step(c.l.Sessions, c.s.Sessions, e)
	c.s.Sessions = next
	for _, f := range out {
		c.fromSessions(fuel, depth, next.Now, f)
	}
}

func (c *faultedComposing) fromSessions(fuel, depth int64, at core.Time, f sessions.Effect) {
	switch {
	case (f.Kind == sessions.EffectOpen || f.Kind == sessions.EffectClose || f.Kind == sessions.EffectMoot) && c.f != waitUnrouted:
		c.saw("sessions " + string(f.Kind) + " to the table")
		switch {
		case f.Kind == sessions.EffectOpen && c.f == dropOpen:
		case f.Kind == sessions.EffectOpen:
			c.table(daemon.OpenEvent(at, f.Open))
		case f.Kind == sessions.EffectClose:
			if f.Close.Outcome == "woken" {
				c.saw("sessions close woken to the table")
			}
			c.table(daemon.CloseEvent(at, f.Close))
		default:
			c.table(daemon.MootEvent(at, f.Moot))
		}
		return
	}
	if e, ok := sessionsRequest(at, f); ok {
		switch {
		case droppedRequest[c.f] == string(f.Kind):
			return
		case fuel > 0 && c.f != passOutWithFuel:
			c.saw("sessions " + string(f.Kind) + " to the delivery core")
			if c.f == wakeAsNotice && f.Kind == sessions.EffectWake {
				e = delivery.NewNoticeReady(at, delivery.NoticeReady{Notice: f.Wake.Task, To: f.Wake.Agent, Cause: "wake"})
			}
			c.delivery(fuel-1, depth+1, daemon.NewDeliveryCoreEvent(e))
			return
		default:
			c.saw("request passes out at the depth")
		}
	}
	c.saw("sessions effect passes out")
	c.out = append(c.out, daemon.SessionsEffect{Core: "sessions", Sessions: f})
}

// sessionsRequest is the delivery core's event for a request of the sessions core.
func sessionsRequest(at core.Time, f sessions.Effect) (delivery.Event, bool) {
	switch f.Kind {
	case sessions.EffectUp:
		return delivery.NewUp(at, delivery.Up{Agent: f.Up.Agent, Launch: f.Up.Launch, Abandoned: f.Up.Abandoned}), true
	case sessions.EffectDown:
		return delivery.NewDown(at, delivery.Down{Agent: f.Down.Agent, Launch: f.Down.Launch, Cause: f.Down.Cause,
			OOM: f.Down.OOM, Cut: f.Down.Cut}), true
	case sessions.EffectFacts:
		x := f.Facts.Facts
		return delivery.NewFacts(at, f.Facts.Agent, delivery.Facts{Launch: x.Launch, Ready: x.Ready, Sendable: x.Sendable,
			Recipient: x.Recipient, Blocked: x.Blocked, Frozen: x.Frozen, Controller: x.Controller, Owner: x.Owner,
			Owners: x.Owners, Waiting: x.Waiting, Role: x.Role}), true
	case sessions.EffectTell:
		return delivery.NewNoticeReady(at, delivery.NoticeReady{Notice: f.Tell.Notice, To: f.Tell.To, Issue: f.Tell.Issue,
			Cause: f.Tell.Cause}), true
	case sessions.EffectWake:
		return delivery.NewTaskReady(at, delivery.TaskReady{Task: f.Wake.Task, Agent: f.Wake.Agent, Run: f.Wake.Run,
			Wait: f.Wake.Wait}), true
	}
	return delivery.Event{}, false
}

// deliveryRequest is the sessions core's event for a request of the delivery core.
func deliveryRequest(at core.Time, f delivery.Effect) (sessions.Event, bool) {
	switch f.Kind {
	case delivery.EffectNeed:
		return sessions.NewNeed(at, f.Need.Agent, f.Need.Ref), true
	case delivery.EffectNoNeed:
		return sessions.NewNoNeed(at, f.Need.Agent, f.Need.Ref), true
	case delivery.EffectReplace:
		return sessions.NewReplace(at, sessions.ReplaceAsked{Agent: f.Replace.Agent, Launch: f.Replace.Launch,
			When: f.Replace.When, Reason: f.Replace.Reason}), true
	case delivery.EffectFail:
		return sessions.NewFail(at, sessions.Fail{Agent: f.Fail.Agent, Launch: f.Fail.Launch, Cause: f.Fail.Cause}), true
	case delivery.EffectProgress:
		return sessions.NewProgress(at, f.Agent), true
	case delivery.EffectWork:
		return sessions.NewWork(at, f.Agent, sessions.Work{Busy: f.Work.Busy, Owes: f.Work.Owes, Queued: f.Work.Queued,
			Quiet: f.Work.Quiet}), true
	case delivery.EffectWaitEnded:
		return sessions.NewWaitEnded(at, sessions.WaitEnded{Agent: f.WaitEnded.Agent, Cause: f.WaitEnded.Cause,
			Task: f.WaitEnded.Task}), true
	}
	return sessions.Event{}, false
}

// delivery applies e to the delivery core's place at request depth depth, with fuel requests left.
func (c *faultedComposing) delivery(fuel, depth int64, e daemon.DeliveryEvent) {
	if depth > 0 {
		c.saw("request reaches depth " + strconv.FormatInt(depth, 10))
	}
	next, out := daemon.StepDelivery(c.l.Delivery, c.s.Delivery, e)
	c.s.Delivery = next
	c.fromDelivery(fuel, depth, out)
}

func (c *faultedComposing) fromDelivery(fuel, depth int64, out []daemon.DeliveryEffect) {
	at := c.s.Delivery.Delivery.Now
	for _, f := range out {
		if f.Core == "delivery" {
			if e, ok := deliveryRequest(at, f.Delivery); ok {
				switch {
				case droppedRequest[c.f] == string(f.Delivery.Kind):
					continue
				case fuel > 0 && c.f != passOutWithFuel:
					c.saw("delivery " + string(f.Delivery.Kind) + " to the sessions core")
					c.sessions(fuel-1, depth+1, e)
					continue
				default:
					c.saw("request passes out at the depth")
				}
			}
		}
		c.saw("delivery place effect " + f.Core + " passes out")
		c.out = append(c.out, daemon.SessionsEffect{Core: f.Core, Delivery: f.Delivery, Table: f.Table})
	}
}

func (c *faultedComposing) table(e daemon.TableEvent) {
	t, out := daemon.StepTable(c.l.Delivery.Table, c.s.Delivery.Table, e)
	c.s.Delivery.Table = t
	for _, g := range out {
		c.passTable(g)
	}
}

func (c *faultedComposing) passTable(g daemon.TableEffect) {
	c.saw("table effect " + string(g.Kind) + " passes out")
	c.out = append(c.out, daemon.SessionsEffect{Core: "table", Table: g})
}

func (c *faultedComposing) ownerCheck(at core.Time, ref daemon.ID) {
	t, checked := daemon.StepTable(c.l.Delivery.Table, c.s.Delivery.Table, daemon.OwnerCheckEvent(at, ref))
	c.s.Delivery.Table = t
	for _, h := range checked {
		if h.Kind == daemon.OwnerNotice {
			c.saw("owner notice telling")
			c.tell(at, h.Ref, "owner", h.To)
			continue
		}
		c.passTable(h)
	}
}

func (c *faultedComposing) point(e daemon.TableEvent) {
	at := e.At
	t, out := daemon.StepTable(c.l.Delivery.Table, c.s.Delivery.Table, e)
	c.s.Delivery.Table = t
	if len(out) == 0 {
		c.saw("point the table ignores")
	}
	for _, g := range out {
		switch g.Kind {
		case daemon.AtWorkPoint:
			wait := g.Ref.Kind == sessions.KindWait
			if wait && c.f == waitCheckFirst {
				c.ownerCheck(at, g.Ref)
			}
			switch {
			case g.Ref.Kind == delivery.KindDeliver || g.Ref.Kind == delivery.KindNotice || (wait && c.f == waitToDelivery):
				c.saw(g.Ref.Kind + " work point to the delivery core")
				c.delivery(c.l.Depth, 0, daemon.NewDeliveryCoreEvent(delivery.NewWorkPoint(at, g.Ref.Kind, g.Ref.Subject, g.Ref.Episode)))
			case wait:
				c.saw("work point to the sessions core")
				c.sessions(c.l.Depth, 0, sessions.NewWorkPoint(at, g.Ref.Kind, g.Ref.Subject, g.Ref.Episode))
				if _, held := find(c.s.Delivery.Table, g.Ref); held {
					c.saw("wait work point leaves the wait open")
				} else {
					c.saw("wait work point ends the wait")
				}
			default:
				c.saw("work point of another core passes out")
				c.passTable(g)
			}
			if !(wait && c.f == waitCheckFirst) {
				c.ownerCheck(at, g.Ref)
			}
		case daemon.OwnerNotice:
			c.saw("owner notice telling")
			c.tell(at, g.Ref, "owner", g.To)
		case daemon.ControllerNotice:
			c.saw("controller notice telling")
			c.tell(at, g.Ref, "controller", "")
		default:
			c.passTable(g)
		}
	}
}

// tell is the delivery core's place's own telling, by its exported step: the Telling unless held,
// then the notice_ready of its notice.
func (c *faultedComposing) tell(at core.Time, ref daemon.ID, who, to string) {
	id := "tell:" + who + ":" + ref.Kind + ":" + ref.Subject + ":" + strconv.FormatInt(ref.Episode, 10)
	held := false
	for _, t := range c.s.Delivery.Tellings {
		held = held || t.Notice == id
	}
	if !held {
		c.s.Delivery.Tellings = append(append([]daemon.Telling(nil), c.s.Delivery.Tellings...), daemon.Telling{Notice: id, Ref: ref})
	}
	next, out := daemon.StepDelivery(c.l.Delivery, c.s.Delivery, daemon.NewDeliveryCoreEvent(
		delivery.NewNoticeReady(at, delivery.NoticeReady{Notice: id, To: to, Cause: who, Telling: true})))
	c.s.Delivery = next
	c.fromDelivery(c.l.Depth, 0, out)
}

// The copy of the routing with no wrong rule answers as StepSessions after every event of the fixed
// composed sequences, so a faulted step differs from StepSessions only through its fault; and each
// wrong rule changes an answer of the fixed sequences, so no fault passes unexercised.
func TestComposedCopyIsTheStepWithoutItsFault(t *testing.T) {
	t.Parallel()
	copied := composedFaultedStep("")
	for _, run := range fixedComposedSequences() {
		s := run.start
		for i, e := range run.events {
			want, wantEffects := daemon.StepSessions(run.limits, s, e)
			got, gotEffects := copied(run.limits, s, e)
			if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(gotEffects, wantEffects) {
				t.Fatalf("seed %d, event %d, %+v: the copy of the routing answers otherwise than StepSessions", run.seed, i, e)
			}
			s = want
		}
	}
	for _, f := range everyComposedFault {
		if _, _, ok := firstComposedChange(composedFaultedStep(f)); !ok {
			t.Errorf("no fixed composed sequence has an event that %q changes", f)
		}
	}
}

// firstComposedChange is the first fixed composed sequence and event at which step answers otherwise
// than StepSessions, given the same state.
func firstComposedChange(step composedStepFunc) (composedRun, int, bool) {
	for _, run := range fixedComposedSequences() {
		s := run.start
		for i, e := range run.events {
			want, wantEffects := daemon.StepSessions(run.limits, s, e)
			got, gotEffects := step(run.limits, s, e)
			if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(gotEffects, wantEffects) {
				return run, i, true
			}
			s = want
		}
	}
	return composedRun{}, 0, false
}
