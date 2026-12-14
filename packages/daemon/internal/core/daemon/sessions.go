package daemon

import (
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
	"github.com/sjawhar/legion/daemon/internal/core/sessions"
)

// SessionsLimits are the limits of the sessions core and of the delivery core's place (both its
// cores), and Requests: how many requests a step may apply for each agent either core holds, and once
// more for the step itself.
type SessionsLimits struct {
	Sessions sessions.Limits
	Delivery DeliveryLimits
	Requests int64
}

// DefaultSessionsRequests is far above the requests per agent any step of the fixed sequences
// applies.
const DefaultSessionsRequests = 16

// budget is how many requests a step from s may apply: l.Requests for each agent the sessions core
// holds, each session the delivery core holds, and the step itself, so an event that touches every
// agent, such as a pause, needs no more per agent in a large project than in a small one.
func (l SessionsLimits) budget(s SessionsState) int64 {
	return l.Requests * int64(1+len(s.Sessions.Agents)+len(s.Delivery.Delivery.Sessions))
}

func DefaultSessionsLimits() SessionsLimits {
	return SessionsLimits{
		Sessions: sessions.Defaults(),
		Delivery: DeliveryLimits{Delivery: delivery.Defaults(), Table: DefaultLimits()},
		Requests: DefaultSessionsRequests,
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
	// SessionsPointEvent: Point is a point event the table asked for, or the owner check of an
	// obligation of a core this step does not hold, which the runner gives once that core acted on
	// its work point.
	SessionsPointEvent SessionsEventKind = "point"
)

type SessionsEvent struct {
	Kind     SessionsEventKind
	Sessions sessions.Event
	Delivery delivery.Event
	Point    TableEvent
}

const (
	coreSessions = "sessions"
	coreStep     = "step"
)

// SessionsEffect is an effect that passes out: Core is "sessions" (Sessions set), "delivery"
// (Delivery set), "table" (Table set) or "step" (Overflow set).
type SessionsEffect struct {
	Core     string
	Sessions sessions.Effect
	Delivery delivery.Effect
	Table    TableEffect
	// Overflow refuses the step: its event needs more than Overflow requests, the step's budget. It
	// is the step's only effect, and the state is the one before the event.
	Overflow int64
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

// NewSessionsOwnerCheck is the owner check of ref, an obligation of a core this step does not hold.
func NewSessionsOwnerCheck(at core.Time, ref ID) SessionsEvent {
	return SessionsEvent{Kind: SessionsPointEvent, Point: OwnerCheckEvent(at, ref)}
}

// StepSessions is the composed step of the sessions core (internal/core/sessions), the delivery core
// and the table: it applies e to s under l, giving each event to the core that owns it and each
// request of one core to the other, in the same step.
//
//   - An event of the sessions core goes to sessions.Step, of the delivery core to StepDelivery, the
//     delivery core's place. A point event goes to the table.
//   - The sessions core's Open, Close and Moot go to the table at once, at the core's time. Its up,
//     down, facts, tell (as notice_ready) and wake (as task_ready) are requests to the delivery core
//     at the core's time. The delivery core's need, no_need, replace, fail, progress, work and
//     wait_ended are requests to the sessions core at the delivery core's time. Every other effect
//     passes out.
//   - AtWorkPoint of an obligation of the delivery core's kinds is a request to the delivery core,
//     of the sessions core's kind (a declared wait) to the sessions core; OwnerNotice and
//     ControllerNotice are requests to tell, a Telling of the delivery core's place. AtWorkPoint of
//     any other kind passes out, and the runner gives that obligation's owner check once its core
//     acted on it.
//
// The requests wait in one queue and are applied in the order they were made, so each core hears
// the other's requests in the order the other made them, and each core's effects leave in the order
// it made them. Once the queue is empty, the table hears the owner check of each work point of the
// event, in order, and the requests each makes are applied the same way: so the core that opened an
// obligation acts on its work point, and on all that follows from it, before its owner is told, and a
// wait the sessions core ends there tells no one.
//
// A step applies at most l.Requests requests for each agent either core holds, and once more. An
// event that needs more is refused whole: the step answers s and the one effect Overflow, so no
// request is left out of a commit. Each core keeps its own effect identities, and the step returns
// nil for no effects.
func StepSessions(l SessionsLimits, s SessionsState, e SessionsEvent) (SessionsState, []SessionsEffect) {
	c := &composing{l: l, s: s}
	var checks []ownerCheck
	switch e.Kind {
	case SessionsCoreEvent:
		c.sessions(e.Sessions)
	case SessionsDeliveryEvent:
		c.delivery(NewDeliveryCoreEvent(e.Delivery))
	case SessionsPointEvent:
		switch {
		case e.Point.Kind == TablePoint:
			checks = c.point(e.Point)
		case e.Point.Kind == TableOwnerCheck && !sessionsKind(e.Point.Ref.Kind):
			checks = []ownerCheck{{at: e.Point.At, ref: e.Point.Ref}}
		}
	}
	fuel := l.budget(s)
	if !c.drain(&fuel) {
		return s, []SessionsEffect{{Core: coreStep, Overflow: l.budget(s)}}
	}
	for _, k := range checks {
		c.ownerCheck(k)
		if !c.drain(&fuel) {
			return s, []SessionsEffect{{Core: coreStep, Overflow: l.budget(s)}}
		}
	}
	return c.s, c.effects
}

// sessionsKind says whether kind is the kind of an obligation a core of StepSessions opens.
func sessionsKind(kind string) bool {
	return kind == delivery.KindDeliver || kind == delivery.KindNotice || kind == sessions.KindWait
}

type requestKind int

const (
	toSessions requestKind = iota
	toDelivery
	toTell
)

// request is one request waiting in the step's queue: an event of the sessions core, an event of the
// delivery core, or a telling of the delivery core's place.
type request struct {
	kind     requestKind
	sessions sessions.Event
	delivery delivery.Event
	tell     ownerCheck
	who, to  string
}

// ownerCheck names an obligation at a time: the owner check of a work point, or the obligation a
// telling tells of.
type ownerCheck struct {
	at  core.Time
	ref ID
}

// composing is one composed step under way: the state it writes, the effects that passed out, and
// the requests waiting.
type composing struct {
	l       SessionsLimits
	s       SessionsState
	effects []SessionsEffect
	queue   []request
}

// drain applies the waiting requests in the order they were made, each taking one of fuel, and says
// false when one is left and fuel is not.
func (c *composing) drain(fuel *int64) bool {
	for len(c.queue) > 0 {
		if *fuel <= 0 {
			return false
		}
		*fuel--
		r := c.queue[0]
		c.queue = c.queue[1:]
		c.apply(r)
	}
	return true
}

func (c *composing) apply(r request) {
	switch r.kind {
	case toSessions:
		c.sessions(r.sessions)
	case toDelivery:
		c.delivery(NewDeliveryCoreEvent(r.delivery))
	case toTell:
		rt := &routing{l: c.l.Delivery, s: c.s.Delivery}
		rt.tell(r.tell.at, r.tell.ref, r.who, r.to)
		c.s.Delivery = rt.s
		c.fromDelivery(rt.effects)
	}
}

// sessions applies e to the sessions core.
func (c *composing) sessions(e sessions.Event) {
	next, out := sessions.Step(c.l.Sessions, c.s.Sessions, e)
	c.s.Sessions = next
	for _, f := range out {
		switch f.Kind {
		case sessions.EffectOpen:
			c.table(OpenEvent(next.Now, f.Open))
		case sessions.EffectClose:
			c.table(CloseEvent(next.Now, f.Close))
		case sessions.EffectMoot:
			c.table(MootEvent(next.Now, f.Moot))
		default:
			if d, ok := deliveryRequest(next.Now, f); ok {
				c.queue = append(c.queue, request{kind: toDelivery, delivery: d})
				continue
			}
			c.effects = append(c.effects, SessionsEffect{Core: coreSessions, Sessions: f})
		}
	}
}

// deliveryRequest is the delivery core's event for a request of the sessions core, and whether f is
// one.
func deliveryRequest(at core.Time, f sessions.Effect) (delivery.Event, bool) {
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

// delivery applies e to the delivery core's place.
func (c *composing) delivery(e DeliveryEvent) {
	next, out := StepDelivery(c.l.Delivery, c.s.Delivery, e)
	c.s.Delivery = next
	c.fromDelivery(out)
}

// fromDelivery takes the effects of one step of the delivery core's place, at the delivery core's
// time after it.
func (c *composing) fromDelivery(out []DeliveryEffect) {
	at := c.s.Delivery.Delivery.Now
	for _, f := range out {
		if f.Core == coreDelivery {
			if e, ok := sessionsRequest(at, f.Delivery); ok {
				c.queue = append(c.queue, request{kind: toSessions, sessions: e})
				continue
			}
		}
		c.effects = append(c.effects, SessionsEffect{Core: f.Core, Delivery: f.Delivery, Table: f.Table})
	}
}

// sessionsRequest is the sessions core's event for a request of the delivery core, and whether f is
// one.
func sessionsRequest(at core.Time, f delivery.Effect) (sessions.Event, bool) {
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

// tellLater queues the telling of ref to who, owed to to.
func (c *composing) tellLater(at core.Time, ref ID, who, to string) {
	c.queue = append(c.queue, request{kind: toTell, tell: ownerCheck{at: at, ref: ref}, who: who, to: to})
}

// point applies a point event to the table, queues the requests its effects make, and answers the
// owner check each work point of a core of this step is owed.
func (c *composing) point(e TableEvent) []ownerCheck {
	t, out := StepTable(c.l.Delivery.Table, c.s.Delivery.Table, e)
	c.s.Delivery.Table = t
	var checks []ownerCheck
	for _, g := range out {
		switch {
		case g.Kind == AtWorkPoint && (g.Ref.Kind == delivery.KindDeliver || g.Ref.Kind == delivery.KindNotice):
			c.queue = append(c.queue, request{kind: toDelivery,
				delivery: delivery.NewWorkPoint(e.At, g.Ref.Kind, g.Ref.Subject, g.Ref.Episode)})
			checks = append(checks, ownerCheck{at: e.At, ref: g.Ref})
		case g.Kind == AtWorkPoint && g.Ref.Kind == sessions.KindWait:
			c.queue = append(c.queue, request{kind: toSessions,
				sessions: sessions.NewWorkPoint(e.At, g.Ref.Kind, g.Ref.Subject, g.Ref.Episode)})
			checks = append(checks, ownerCheck{at: e.At, ref: g.Ref})
		case g.Kind == OwnerNotice:
			c.tellLater(e.At, g.Ref, "owner", g.To)
		case g.Kind == ControllerNotice:
			c.tellLater(e.At, g.Ref, "controller", "")
		default:
			c.passTable(g)
		}
	}
	return checks
}

// ownerCheck gives the table the owner check of k and queues the telling it asks for.
func (c *composing) ownerCheck(k ownerCheck) {
	t, out := StepTable(c.l.Delivery.Table, c.s.Delivery.Table, OwnerCheckEvent(k.at, k.ref))
	c.s.Delivery.Table = t
	for _, h := range out {
		if h.Kind == OwnerNotice {
			c.tellLater(k.at, h.Ref, "owner", h.To)
			continue
		}
		c.passTable(h)
	}
}
