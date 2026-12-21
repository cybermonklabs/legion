package notice

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// takes says h takes a notice: its issue is eligible, and its session runs or Legion can start one
// (Holder.takes).
func (h Holder) takes() bool { return h.Eligible && (h.State == Running || h.State == Startable) }

// startable says h is an eligible holder Legion can start (Holder.startable).
func (h Holder) startable() bool { return h.Eligible && h.State == Startable }

// forController preserves eligibility but removes the state that can launch a role.
func (h Holder) forController() Holder {
	if h.State == Startable {
		h.State = NotStartable
	}
	return h
}

// holderOf is what the core was last told of t's holder: the first entry of its role, else the zero
// Holder (holderOf, lookup).
func holderOf(s State, t Target) Holder {
	if t.controller {
		return s.Controller.forController()
	}
	for _, p := range s.Holders {
		if p.Role == t.role {
			return p.Holder
		}
	}
	return Holder{}
}

// canSend checks eligibility for x's delivery mode. Only ordinary plain notices go to the controller.
func canSend(s State, x Notice) bool {
	h := holderOf(s, x.To)
	if x.LiveOnly {
		return !x.To.controller && h.LiveEligible && h.State == Running
	}
	return h.takes() && !(x.Kind == Upgrade && x.To.controller)
}

// keepLeft is the time Envoy is asked to keep x's next publish: the time left of the keep from x's
// first publish, Sent plus Keep less the clock (0 once that is gone, as the model's truncated
// subtraction of times gives), floored to Envoy's grain, since Envoy takes whole minutes only
// (Limits.floor, bus.ParseKeepFor). The first publish asks for the whole keep, since Sent is that
// publish's time, and each later one for what is left, so Envoy's copy ends by Sent plus Keep
// however often the core publishes again; flooring only shortens it.
func keepLeft(l Limits, s State, x Notice) core.Time {
	return l.floor(max(0, x.Sent+l.Keep-s.Now))
}

// hasKeepLeft says at least one grain of x's keep is left: the core publishes x again only while
// it is (onResult's Failed). With less left, the notice waits at its recipient for its bound or its
// dead letter, as with none left, since Envoy takes no keep under one grain. It compares the keep
// left with the grain, not the clock plus the grain with the keep's end: Sent plus Keep less the
// clock fits an int64 wherever notice.go's domain holds, and the clock plus a grain need not.
func hasKeepLeft(l Limits, s State, x Notice) bool { return l.Grain <= x.Sent+l.Keep-s.Now }

// sendTo is the publish of x's current attempt to its recipient, asking for the keep left.
func sendTo(l Limits, s State, x Notice) []Effect {
	if t := x.To; !t.controller {
		return []Effect{{Kind: Deliver, ID: x.ID, Role: t.role, Attempt: x.Attempts, KeepFor: keepLeft(l, s, x)}}
	}
	return []Effect{{Kind: Escalate, ID: x.ID, Attempt: x.Attempts, KeepFor: keepLeft(l, s, x)}}
}

// startFor asks for a start only for an ordinary notice whose holder is startable.
func startFor(s State, x Notice) []Effect {
	if !x.LiveOnly && holderOf(s, x.To).startable() {
		return []Effect{{Kind: Start, ID: x.ID, Target: x.To}}
	}
	return nil
}

// moveOn is x leaving its recipient: written on its issue as a Dispatch message, with one alert,
// and held no more. No agent carries it, the controller included, so no move publishes it
// anywhere; the issue write is the runner's, retried until Dispatch takes it. The bool says the
// notice stays held, and it never does.
func moveOn(_ Limits, _ State, x Notice) (Notice, bool, []Effect) {
	return Notice{}, false, []Effect{{Kind: Issue, ID: x.ID}, {Kind: Alert, ID: x.ID}}
}

// publish is x's next publish to its recipient, awaiting its answer, or its move on where the
// recipient does not take it. The bound stays: Sent does not move, and the publish asks Envoy for
// the keep left (keepLeft).
func publish(l Limits, s State, x Notice) (Notice, bool, []Effect) {
	if !canSend(s, x) {
		return moveOn(l, s, x)
	}
	y := x
	y.Attempts++
	y.Awaiting = true
	return y, true, append(sendTo(l, s, y), startFor(s, y)...)
}

// mustMove says x must leave its recipient: it awaits no answer, and the recipient does not take it
// or its bound ended.
func mustMove(l Limits, s State, x Notice) bool {
	return !x.Awaiting && (!canSend(s, x) || x.Sent+l.Bound(x.To) <= s.Now)
}

// settle moves x on when it must, after every event, and keeps it otherwise.
func settle(l Limits, s State, x Notice) (Notice, bool, []Effect) {
	if mustMove(l, s, x) {
		return moveOn(l, s, x)
	}
	return x, true, nil
}

// onResult is Envoy's answer o to x's current publish, which ends its wait for that answer: a
// stored or kept publish leaves x held, its receipt owed, since no answer says a session took it;
// a refusal moves it on at once; a failed publish moves on where it must, goes again under the same
// bound while its keep has time left, and otherwise waits for its bound, so no publish asks Envoy
// to keep a copy past that bound.
func onResult(l Limits, s State, x Notice, o Outcome) (Notice, bool, []Effect) {
	switch o.Kind {
	case Refused:
		return moveOn(l, s, x)
	case Failed:
		answered := x
		answered.Awaiting = false
		switch {
		case mustMove(l, s, answered):
			return moveOn(l, s, x)
		case hasKeepLeft(l, s, x):
			return publish(l, s, x)
		}
		return answered, true, nil
	}
	x.Awaiting = false
	return x, true, nil
}

// expire is Envoy's dead letter of the copy of x it kept for t: x moves on now, where t is its
// recipient and it awaits no answer. A dead letter of a copy for another target, or one that
// comes while its publish has no answer, changes nothing.
func expire(l Limits, s State, x Notice, t Target) (Notice, bool, []Effect) {
	if x.To == t && !x.Awaiting {
		return moveOn(l, s, x)
	}
	return x, true, nil
}

// find is the first notice of id.
func find(id string, xs []Notice) (Notice, bool) {
	for _, x := range xs {
		if x.ID == id {
			return x, true
		}
	}
	return Notice{}, false
}

// update replaces the first notice of id by y, or removes it where !kept.
func update(id string, y Notice, kept bool, xs []Notice) []Notice {
	for i, x := range xs {
		if x.ID != id {
			continue
		}
		out := slices.Clone(xs[:i])
		if kept {
			out = append(out, y)
		}
		return append(out, xs[i+1:]...)
	}
	return xs
}

// setHolder tells s that t's holder is h: the new entry first, and every older entry of its role
// removed.
func setHolder(s State, t Target, h Holder) State {
	if t.controller {
		s.Controller = h
		return s
	}
	holders := []RoleHolder{{Role: t.role, Holder: h}}
	for _, p := range s.Holders {
		if p.Role != t.role {
			holders = append(holders, p)
		}
	}
	s.Holders = holders
	return s
}

// fresh is the notice a raise creates: now, with no publish.
func fresh(s State, e Event) Notice {
	return Notice{ID: e.ID, To: e.Target, Kind: e.NoticeKind, Created: s.Now, Sent: s.Now, LiveOnly: e.LiveOnly}
}

// holderStarts starts for ordinary notices at a startable target, in the order they are held.
func holderStarts(ns []Notice, t Target, h Holder) []Effect {
	if !h.startable() {
		return nil
	}
	var effects []Effect
	for _, x := range ns {
		if x.To == t && !x.LiveOnly {
			effects = append(effects, Effect{Kind: Start, ID: x.ID, Target: t})
		}
	}
	return effects
}

// apply is the event's own change. A raise of an id the core holds changes nothing; a new notice is
// created now and published. A result answers the notice's current publish only; any other result
// changes nothing. A dead letter goes to the expire rule of the notice it names, and a take receipt
// ends the notice it names, as a session that took it does. A producer's withdrawal also removes
// its notice without an effect: no copy could have been stored, whether the core still awaits a
// publish answer or has no time left to retry. A holder event only starts for ordinary notices.
func apply(l Limits, s State, e Event) (State, []Effect) {
	switch e.Kind {
	case EventRaise:
		if _, held := find(e.ID, s.Notices); held {
			return s, nil
		}
		y, kept, effects := publish(l, s, fresh(s, e))
		if kept {
			s.Notices = append(slices.Clone(s.Notices), y)
		}
		return s, effects
	case EventResult:
		x, held := find(e.ID, s.Notices)
		if !held || x.Attempts != e.Attempt {
			return s, nil
		}
		y, kept, effects := onResult(l, s, x, e.Outcome)
		s.Notices = update(e.ID, y, kept, s.Notices)
		return s, effects
	case EventExpired:
		x, held := find(e.ID, s.Notices)
		if !held {
			return s, nil
		}
		y, kept, effects := expire(l, s, x, e.Target)
		s.Notices = update(e.ID, y, kept, s.Notices)
		return s, effects
	case EventTaken, EventWithdrawUnsent:
		s.Notices = update(e.ID, Notice{}, false, s.Notices)
		return s, nil
	case EventHolder:
		h := e.Holder
		if e.Target.controller {
			h = h.forController()
		}
		return setHolder(s, e.Target, h), holderStarts(s.Notices, e.Target, h)
	}
	return s, nil
}

// Step applies e to s under l: the clock moves to e's time where that is later, then the event, then
// every notice is settled, in the order they are held, against the state after the event. The
// event's effects come first, then each notice's.
func Step(l Limits, s State, e Event) (State, []Effect) {
	s.Now = max(s.Now, e.At)
	s, effects := apply(l, s, e)
	var notices []Notice
	for _, x := range s.Notices {
		y, kept, more := settle(l, s, x)
		if kept {
			notices = append(notices, y)
		}
		effects = append(effects, more...)
	}
	s.Notices = notices
	return s, effects
}
