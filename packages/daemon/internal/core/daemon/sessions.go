package daemon

import (
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
	"github.com/sjawhar/legion/daemon/internal/core/sessions"
)

// SessionsLimits are the limits of the sessions core and of the delivery core's place (both its
// cores), and Depth: how many times in one step a request of one core may pass to the other.
type SessionsLimits struct {
	Sessions sessions.Limits
	Delivery DeliveryLimits
	Depth    int64
}

// DefaultSessionsDepth is a Depth no request chain of the fixed sequences comes near.
const DefaultSessionsDepth = 16

func DefaultSessionsLimits() SessionsLimits {
	return SessionsLimits{
		Sessions: sessions.Defaults(),
		Delivery: DeliveryLimits{Delivery: delivery.Defaults(), Table: DefaultLimits()},
		Depth:    DefaultSessionsDepth,
	}
}

// SessionsState is the state of the sessions core and of the delivery core's place: the delivery
// core, the table and the Tellings.
type SessionsState struct {
	Sessions sessions.State
	Delivery DeliveryState
}

// SessionsEventKind names the kind of a SessionsEvent; the field of that kind carries its payload.
type SessionsEventKind string

const (
	// SessionsCoreEvent: Sessions is an event of the sessions core.
	SessionsCoreEvent SessionsEventKind = "sessions"
	// SessionsDeliveryEvent: Delivery is an event of the delivery core.
	SessionsDeliveryEvent SessionsEventKind = "delivery"
	// SessionsPointEvent: Point is a point event the table asked for.
	SessionsPointEvent SessionsEventKind = "point"
)

type SessionsEvent struct {
	Kind     SessionsEventKind
	Sessions sessions.Event
	Delivery delivery.Event
	Point    TableEvent
}

const coreSessions = "sessions"

// SessionsEffect is an effect of one core that passes out: Core is "sessions" (Sessions set),
// "delivery" (Delivery set) or "table" (Table set).
type SessionsEffect struct {
	Core     string
	Sessions sessions.Effect
	Delivery delivery.Effect
	Table    TableEffect
}

func NewSessionsCoreEvent(e sessions.Event) SessionsEvent {
	return SessionsEvent{Kind: SessionsCoreEvent, Sessions: e}
}

func NewSessionsDeliveryEvent(e delivery.Event) SessionsEvent {
	return SessionsEvent{Kind: SessionsDeliveryEvent, Delivery: e}
}

func NewSessionsPointEvent(at core.Time, ref ID, p Point) SessionsEvent {
	return SessionsEvent{Kind: SessionsPointEvent, Point: PointEvent(at, ref, p)}
}

// StepSessions is the composed step of the sessions core (internal/core/sessions), the delivery core
// and the table: it applies e to s under l, giving each event to the core that owns it and each
// request of one core to the other, in the same step.
//
//   - An event of the sessions core goes to sessions.Step. Its Open, Close and Moot go to the table
//     at the core's time, and the table's effects pass out. Its up, down, facts, tell (as
//     notice_ready) and wake (as task_ready) go to the delivery core at the core's time. Every other
//     effect of the core passes out.
//   - An event of the delivery core goes to StepDelivery, the delivery core's place. Its need,
//     no_need, replace, fail, progress, work and wait_ended go to the sessions core at the delivery
//     core's time; every other effect of that step passes out.
//   - A point event goes to the table. AtWorkPoint of an obligation of the delivery core's kinds goes
//     to the delivery core as its work point, of the sessions core's kind (a declared wait) to the
//     sessions core, and of any other kind passes out. Then the table hears the owner check of that
//     obligation, so a wait the sessions core ends at its work point tells no one. OwnerNotice and
//     ControllerNotice become a Telling of the delivery core's place. Every other effect of the
//     table passes out.
//
// Each core's effects are taken in the order the core makes them, each request at once. A request
// made at depth l.Depth, counting the event's own core as 0, passes out unrouted instead, so the
// step ends under every state; the runner gives it back as an event of the core it names. Each core
// keeps its own effect identities, and the step returns nil for no effects.
func StepSessions(l SessionsLimits, s SessionsState, e SessionsEvent) (SessionsState, []SessionsEffect) {
	c := &composing{l: l, s: s}
	switch e.Kind {
	case SessionsCoreEvent:
		c.sessions(l.Depth, e.Sessions)
	case SessionsDeliveryEvent:
		c.delivery(l.Depth, NewDeliveryCoreEvent(e.Delivery))
	case SessionsPointEvent:
		if e.Point.Kind == TablePoint {
			c.point(e.Point)
		}
	}
	return c.s, c.effects
}

// composing is one composed step under way: the state it writes and the effects that passed out.
type composing struct {
	l       SessionsLimits
	s       SessionsState
	effects []SessionsEffect
}

// sessions applies e to the sessions core and routes each of its effects at the core's time, with
// fuel requests left.
func (c *composing) sessions(fuel int64, e sessions.Event) {
	next, out := sessions.Step(c.l.Sessions, c.s.Sessions, e)
	c.s.Sessions = next
	for _, f := range out {
		c.fromSessions(fuel, next.Now, f)
	}
}

func (c *composing) fromSessions(fuel int64, at core.Time, f sessions.Effect) {
	switch f.Kind {
	case sessions.EffectOpen:
		c.table(OpenEvent(at, f.Open))
		return
	case sessions.EffectClose:
		c.table(CloseEvent(at, f.Close))
		return
	case sessions.EffectMoot:
		c.table(MootEvent(at, f.Moot))
		return
	}
	if e, ok := toDelivery(at, f); ok && fuel > 0 {
		c.delivery(fuel-1, NewDeliveryCoreEvent(e))
		return
	}
	c.effects = append(c.effects, SessionsEffect{Core: coreSessions, Sessions: f})
}

// toDelivery is the delivery core's event for a request of the sessions core, and whether f is one.
func toDelivery(at core.Time, f sessions.Effect) (delivery.Event, bool) {
	switch f.Kind {
	case sessions.EffectUp:
		return delivery.NewUp(at, delivery.Up(f.Up)), true
	case sessions.EffectDown:
		return delivery.NewDown(at, delivery.Down(f.Down)), true
	case sessions.EffectFacts:
		return delivery.NewFacts(at, f.Facts.Agent, delivery.Facts(f.Facts.Facts)), true
	case sessions.EffectTell:
		return delivery.NewNoticeReady(at, delivery.NoticeReady{Notice: f.Tell.Notice, To: f.Tell.To, Issue: f.Tell.Issue,
			Cause: f.Tell.Cause}), true
	case sessions.EffectWake:
		return delivery.NewTaskReady(at, delivery.TaskReady{Task: f.Wake.Task, Agent: f.Wake.Agent, Run: f.Wake.Run,
			Wait: f.Wake.Wait}), true
	}
	return delivery.Event{}, false
}

// delivery applies e to the delivery core's place and routes each effect of that step at the
// delivery core's time, with fuel requests left.
func (c *composing) delivery(fuel int64, e DeliveryEvent) {
	next, out := StepDelivery(c.l.Delivery, c.s.Delivery, e)
	c.s.Delivery = next
	c.fromDelivery(fuel, out)
}

func (c *composing) fromDelivery(fuel int64, out []DeliveryEffect) {
	at := c.s.Delivery.Delivery.Now
	for _, f := range out {
		if f.Core == coreDelivery {
			if e, ok := toSessions(at, f.Delivery); ok && fuel > 0 {
				c.sessions(fuel-1, e)
				continue
			}
		}
		c.effects = append(c.effects, SessionsEffect{Core: f.Core, Delivery: f.Delivery, Table: f.Table})
	}
}

// toSessions is the sessions core's event for a request of the delivery core, and whether f is one.
func toSessions(at core.Time, f delivery.Effect) (sessions.Event, bool) {
	switch f.Kind {
	case delivery.EffectNeed:
		return sessions.NewNeed(at, f.Need.Agent, f.Need.Ref), true
	case delivery.EffectNoNeed:
		return sessions.NewNoNeed(at, f.Need.Agent, f.Need.Ref), true
	case delivery.EffectReplace:
		return sessions.NewReplace(at, sessions.ReplaceAsked(f.Replace)), true
	case delivery.EffectFail:
		return sessions.NewFail(at, sessions.Fail(f.Fail)), true
	case delivery.EffectProgress:
		return sessions.NewProgress(at, f.Agent), true
	case delivery.EffectWork:
		return sessions.NewWork(at, f.Agent, sessions.Work(f.Work)), true
	case delivery.EffectWaitEnded:
		return sessions.NewWaitEnded(at, sessions.WaitEnded{Agent: f.WaitEnded.Agent, Cause: f.WaitEnded.Cause,
			Task: f.WaitEnded.Task}), true
	}
	return sessions.Event{}, false
}

// table applies e to the table and passes each of its effects out.
func (c *composing) table(e TableEvent) {
	t, out := StepTable(c.l.Delivery.Table, c.s.Delivery.Table, e)
	c.s.Delivery.Table = t
	for _, g := range out {
		c.passTable(g)
	}
}

func (c *composing) passTable(g TableEffect) {
	c.effects = append(c.effects, SessionsEffect{Core: coreTable, Table: g})
}

func (c *composing) point(e TableEvent) {
	at := e.At
	t, out := StepTable(c.l.Delivery.Table, c.s.Delivery.Table, e)
	c.s.Delivery.Table = t
	for _, g := range out {
		switch g.Kind {
		case AtWorkPoint:
			switch g.Ref.Kind {
			case delivery.KindDeliver, delivery.KindNotice:
				c.delivery(c.l.Depth, NewDeliveryCoreEvent(delivery.NewWorkPoint(at, g.Ref.Kind, g.Ref.Subject, g.Ref.Episode)))
			case sessions.KindWait:
				c.sessions(c.l.Depth, sessions.NewWorkPoint(at, g.Ref.Kind, g.Ref.Subject, g.Ref.Episode))
			default:
				c.passTable(g)
			}
			t, checked := StepTable(c.l.Delivery.Table, c.s.Delivery.Table, OwnerCheckEvent(at, g.Ref))
			c.s.Delivery.Table = t
			for _, h := range checked {
				if h.Kind == OwnerNotice {
					c.tell(at, h.Ref, "owner", h.To)
					continue
				}
				c.passTable(h)
			}
		case OwnerNotice:
			c.tell(at, g.Ref, "owner", g.To)
		case ControllerNotice:
			c.tell(at, g.Ref, "controller", "")
		default:
			c.passTable(g)
		}
	}
}

// tell makes the Telling of ref to who in the delivery core's place, as its point step does, and
// routes the effects of that step.
func (c *composing) tell(at core.Time, ref ID, who, to string) {
	r := &routing{l: c.l.Delivery, s: c.s.Delivery}
	r.tell(at, ref, who, to)
	c.s.Delivery = r.s
	c.fromDelivery(c.l.Depth, r.effects)
}
