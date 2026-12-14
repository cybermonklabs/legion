package daemon

import (
	"slices"
	"strconv"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/delivery"
)

// DeliveryLimits are the limits of both cores.
type DeliveryLimits struct {
	Delivery delivery.Limits
	Table    Limits
}

// Telling is a notice the composed step made to tell Ref's owner or the controller.
type Telling struct {
	Notice string
	Ref    ID
}

// DeliveryState is the state of both cores and the Tellings whose carriage the table waits for, in
// the order they were made; Tellings is nil when it empties.
type DeliveryState struct {
	Delivery delivery.State
	Table    Table
	Tellings []Telling
}

// DeliveryEventKind names the kind of a DeliveryEvent; the field of that kind carries its payload.
type DeliveryEventKind string

const (
	// DeliveryCoreEvent: Delivery is an event of the delivery core.
	DeliveryCoreEvent DeliveryEventKind = "delivery"
	// DeliveryPointEvent: Point is a point event the table asked for.
	DeliveryPointEvent DeliveryEventKind = "point"
)

type DeliveryEvent struct {
	Kind     DeliveryEventKind
	Delivery delivery.Event
	Point    TableEvent
}

// The cores a DeliveryEffect comes from.
const (
	coreDelivery = "delivery"
	coreTable    = "table"
)

// DeliveryEffect is an effect of one core that passes out: Core is "delivery" (Delivery set) or
// "table" (Table set).
type DeliveryEffect struct {
	Core     string
	Delivery delivery.Effect
	Table    TableEffect
}

func NewDeliveryCoreEvent(e delivery.Event) DeliveryEvent {
	return DeliveryEvent{Kind: DeliveryCoreEvent, Delivery: e}
}

func NewDeliveryPointEvent(at core.Time, ref ID, p Point) DeliveryEvent {
	return DeliveryEvent{Kind: DeliveryPointEvent, Point: PointEvent(at, ref, p)}
}

// StepDelivery is the composed step of the delivery core (internal/core/delivery) and the obligation
// table: it applies e to s under l, giving each event to the core that owns it and carrying the
// effects of one core that the other applies, in the same step.
//
//   - An event of the delivery core goes to delivery.Step. Its Open, Close and Moot go to the table as
//     events at the core's time, and the table's effects pass out. NoticeCarried reaches the table
//     for the first matching notice obligation held before the core step and, if a Telling matches,
//     also ends that Telling and reaches the table for the obligation it names. An unmatched
//     NoticeCarried ends nothing. Every other effect of the core passes out. A restart goes to the
//     delivery core and then to the table.
//   - A point event goes to the table. AtWorkPoint of an obligation of the delivery core's kinds goes
//     to the core as its work point; of any other kind it passes out. Then the table hears the owner
//     check of that obligation. OwnerNotice and ControllerNotice become a Telling: a notice of the
//     delivery core, made to tell the owner or the project's controller (To "" routes to it), whose
//     carriage the table hears. Every other effect of the table passes out.
//
// The routing calls each core at a fixed depth and never itself, so its Lean copy
// (internal/core/lean/Cores/Daemon/Delivery.lean) is structurally recursive. Each core keeps its own
// effect identities, effects pass out in the order the cores make them, and the step returns nil
// for no effects.
func StepDelivery(l DeliveryLimits, s DeliveryState, e DeliveryEvent) (DeliveryState, []DeliveryEffect) {
	r := &routing{l: l, s: s}
	switch e.Kind {
	case DeliveryCoreEvent:
		at := r.deliver(e.Delivery)
		if e.Delivery.Kind == delivery.EventRestart {
			r.table(RestartEvent(at))
		}
	case DeliveryPointEvent:
		if e.Point.Kind == TablePoint {
			r.point(e.Point)
		}
	}
	return r.s, r.effects
}

type routing struct {
	l       DeliveryLimits
	s       DeliveryState
	effects []DeliveryEffect
}

// deliver applies e to the delivery core and routes each of its effects at the core's time, which
// it answers.
func (r *routing) deliver(e delivery.Event) core.Time {
	owed := r.s.Delivery.Owed
	d, out := delivery.Step(r.l.Delivery, r.s.Delivery, e)
	r.s.Delivery = d
	for _, f := range out {
		if f.Kind == delivery.EffectNoticeCarried {
			i := slices.IndexFunc(owed, func(o delivery.Owed) bool {
				return o.Kind == delivery.KindNotice && o.Subject == f.NoticeCarried.Notice
			})
			if i >= 0 {
				o := owed[i]
				r.table(NoticeCarriedEvent(d.Now, ID{Kind: o.Kind, Subject: o.Subject, Episode: o.Episode}))
			}
		}
		r.route(d.Now, f)
	}
	return d.Now
}

func (r *routing) route(at core.Time, f delivery.Effect) {
	switch f.Kind {
	case delivery.EffectOpen:
		r.table(OpenEvent(at, f.Open))
	case delivery.EffectClose:
		r.table(CloseEvent(at, f.Close))
	case delivery.EffectMoot:
		r.table(MootEvent(at, f.Moot))
	case delivery.EffectNoticeCarried:
		if i := r.telling(f.NoticeCarried.Notice); i >= 0 {
			ref := r.s.Tellings[i].Ref
			tellings := slices.Delete(slices.Clone(r.s.Tellings), i, i+1)
			if len(tellings) == 0 {
				tellings = nil
			}
			r.s.Tellings = tellings
			r.table(NoticeCarriedEvent(at, ref))
		}
	default:
		r.effects = append(r.effects, DeliveryEffect{Core: coreDelivery, Delivery: f})
	}
}

// table applies e to the table and passes each of its effects out.
func (r *routing) table(e TableEvent) {
	t, out := StepTable(r.l.Table, r.s.Table, e)
	r.s.Table = t
	for _, g := range out {
		r.pass(g)
	}
}

func (r *routing) pass(g TableEffect) {
	r.effects = append(r.effects, DeliveryEffect{Core: coreTable, Table: g})
}

func (r *routing) point(e TableEvent) {
	at := e.At
	t, out := StepTable(r.l.Table, r.s.Table, e)
	r.s.Table = t
	for _, g := range out {
		switch g.Kind {
		case AtWorkPoint:
			if g.Ref.Kind == delivery.KindDeliver || g.Ref.Kind == delivery.KindNotice {
				r.deliver(delivery.NewWorkPoint(at, g.Ref.Kind, g.Ref.Subject, g.Ref.Episode))
			} else {
				r.pass(g)
			}
			t, checked := StepTable(r.l.Table, r.s.Table, OwnerCheckEvent(at, g.Ref))
			r.s.Table = t
			for _, h := range checked {
				r.checked(at, h)
			}
		case OwnerNotice:
			r.tell(at, g.Ref, "owner", g.To)
		case ControllerNotice:
			r.tell(at, g.Ref, "controller", "")
		default:
			r.pass(g)
		}
	}
}

// checked handles an effect of an owner check, which tells the owner and asks for no point.
func (r *routing) checked(at core.Time, h TableEffect) {
	if h.Kind == OwnerNotice {
		r.tell(at, h.Ref, "owner", h.To)
		return
	}
	r.pass(h)
}

// tell makes the Telling of ref to who, unless one of its notice is held, and owes its notice to to.
func (r *routing) tell(at core.Time, ref ID, who, to string) {
	id := "tell:" + who + ":" + ref.Kind + ":" + ref.Subject + ":" + strconv.FormatInt(ref.Episode, 10)
	if r.telling(id) < 0 {
		r.s.Tellings = append(slices.Clone(r.s.Tellings), Telling{Notice: id, Ref: ref})
	}
	r.deliver(delivery.NewNoticeReady(at, delivery.NoticeReady{Notice: id, To: to, Cause: who, Telling: true}))
}

// telling is the index of the first Telling of notice id, -1 where none is.
func (r *routing) telling(id string) int {
	return slices.IndexFunc(r.s.Tellings, func(t Telling) bool { return t.Notice == id })
}
