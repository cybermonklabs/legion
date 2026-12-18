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

// holderOf is what the core was last told of t's holder: the first entry of its role, else the zero
// Holder (holderOf, lookup).
func holderOf(s State, t Target) Holder {
	if t.controller {
		return s.Controller
	}
	for _, p := range s.Holders {
		if p.Role == t.role {
			return p.Holder
		}
	}
	return Holder{}
}

// canSend says x may go to its current target: the target takes it, and an upgrade notice never
// goes to the controller.
func canSend(s State, x Notice) bool {
	return holderOf(s, x.Target()).takes() && !(x.Kind == Upgrade && x.Target().controller)
}

// keepLeft is the time Envoy is asked to keep x's next publish at its current target: the time
// left of the keep from x's first publish there, Sent plus Keep less the clock (0 once that is
// gone, as the model's truncated subtraction of times gives), floored to Envoy's grain, since
// Envoy takes whole minutes only (Limits.floor, bus.ParseKeepFor). The first publish at a target
// asks for the whole keep, since Sent is that publish's time, and each later one for what is left,
// so Envoy's copy ends by Sent plus Keep however often the core publishes again; flooring only
// shortens it.
func keepLeft(l Limits, s State, x Notice) core.Time {
	return l.floor(max(0, x.Sent+l.Keep-s.Now))
}

// hasKeepLeft says at least one grain of the keep at x's current target is left: the core
// publishes x again only while it is (onResult's Failed). With less left, the notice waits at its
// target for its bound or its dead letter, as with none left, since Envoy takes no keep under one
// grain.
func hasKeepLeft(l Limits, s State, x Notice) bool { return s.Now+l.Grain <= x.Sent+l.Keep }

// sendTo is the publish of x's current attempt to its current target, asking for the keep left
// there.
func sendTo(l Limits, s State, x Notice) []Effect {
	if t := x.Target(); !t.controller {
		return []Effect{{Kind: Deliver, ID: x.ID, Role: t.role, Attempt: x.Attempts, KeepFor: keepLeft(l, s, x)}}
	}
	return []Effect{{Kind: Escalate, ID: x.ID, Attempt: x.Attempts, KeepFor: keepLeft(l, s, x)}}
}

// startFor is a start of x's target for x, where its holder is startable.
func startFor(s State, x Notice) []Effect {
	if holderOf(s, x.Target()).startable() {
		return []Effect{{Kind: Start, ID: x.ID, Target: x.Target()}}
	}
	return nil
}

// moveOn is x leaving its current target: an upgrade notice onto its issue with one alert; a plain
// notice at the controller into the outage item; a plain notice at its recipient to the controller
// when the controller takes it, else into the outage item. A notice that goes to the controller
// starts the controller's bound now and awaits the answer to that publish. The bool says the
// notice stays held.
func moveOn(l Limits, s State, x Notice) (Notice, bool, []Effect) {
	switch {
	case x.Kind == Upgrade:
		return Notice{}, false, []Effect{{Kind: Issue, ID: x.ID}, {Kind: Alert, ID: x.ID}}
	case x.Target().controller, !s.Controller.takes():
		return Notice{}, false, []Effect{{Kind: Outage, ID: x.ID}}
	}
	y := x
	y.Escalated, y.Attempts, y.Sent, y.Awaiting = true, x.Attempts+1, s.Now, true
	return y, true, append(sendTo(l, s, y), startFor(s, y)...)
}

// publish is x's next publish to its current target, awaiting its answer, or its move on where the
// target does not take it. The bound at that target stays: Sent does not move, and the publish asks
// Envoy for the keep left (keepLeft).
func publish(l Limits, s State, x Notice) (Notice, bool, []Effect) {
	if !canSend(s, x) {
		return moveOn(l, s, x)
	}
	y := x
	y.Attempts++
	y.Awaiting = true
	return y, true, append(sendTo(l, s, y), startFor(s, y)...)
}

// mustMove says x must leave its current target: it awaits no answer, and the target does not take
// it or its bound there ended.
func mustMove(l Limits, s State, x Notice) bool {
	return !x.Awaiting && (!canSend(s, x) || x.Sent+l.Bound(x.Target()) <= s.Now)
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
// bound while the keep at its target has time left, and otherwise waits there for its bound, so no
// publish asks Envoy to keep a copy past that bound.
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

// expire is Envoy's dead letter of the copy of x it kept for t: x moves on from t now, where t is
// its current target and it awaits no answer. A dead letter of a copy for a target x has left, or
// one that comes while its publish has no answer, changes nothing.
func expire(l Limits, s State, x Notice, t Target) (Notice, bool, []Effect) {
	if x.Target() == t && !x.Awaiting {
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
func fresh(s State, id string, t Target, k Kind) Notice {
	return Notice{ID: id, To: t, Kind: k, Created: s.Now, Sent: s.Now}
}

// holderStarts asks a start for each notice that waits at t, in the order they are held, where the
// new holder h is startable.
func holderStarts(ns []Notice, t Target, h Holder) []Effect {
	if !h.startable() {
		return nil
	}
	var effects []Effect
	for _, x := range ns {
		if x.Target() == t {
			effects = append(effects, Effect{Kind: Start, ID: x.ID, Target: t})
		}
	}
	return effects
}

// apply is the event's own change. A raise of an id the core holds changes nothing; a new notice is
// created now and published. A result answers the notice's current publish only; any other result
// changes nothing. A dead letter goes to the expire rule of the notice it names, and a take receipt
// ends the notice it names, as a session that took it does, wherever it waits; either changes
// nothing where the core holds no such notice. A holder event records the holder and asks a start
// for each notice that waits at a target made startable.
func apply(l Limits, s State, e Event) (State, []Effect) {
	switch e.Kind {
	case EventRaise:
		if _, held := find(e.ID, s.Notices); held {
			return s, nil
		}
		y, kept, effects := publish(l, s, fresh(s, e.ID, e.Target, e.NoticeKind))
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
	case EventTaken:
		if _, held := find(e.ID, s.Notices); held {
			s.Notices = update(e.ID, Notice{}, false, s.Notices)
		}
		return s, nil
	case EventHolder:
		return setHolder(s, e.Target, e.Holder), holderStarts(s.Notices, e.Target, e.Holder)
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
