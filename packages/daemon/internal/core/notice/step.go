package notice

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core"
)

func (h Holder) takes() bool { return h.Eligible && (h.State == Running || h.State == Startable) }

func (h Holder) startable() bool { return h.Eligible && h.State == Startable }

func (h Holder) forController() Holder {
	if h.State == Startable {
		h.State = NotStartable
	}
	return h
}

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

func canSend(s State, x Notice) bool {
	h := holderOf(s, x.To)
	if x.LiveOnly {
		return !x.To.controller && h.LiveEligible && h.State == Running
	}
	return h.takes() && !(x.Kind == Upgrade && x.To.controller)
}

func keepLeft(l Limits, s State, x Notice) core.Time {
	return l.floor(max(0, x.Sent+l.Keep-s.Now))
}

func hasKeepLeft(l Limits, s State, x Notice) bool { return l.Grain <= x.Sent+l.Keep-s.Now }

func sendTo(l Limits, s State, x Notice) []Effect {
	if t := x.To; !t.controller {
		return []Effect{{Kind: Deliver, ID: x.ID, Role: t.role, Attempt: x.Attempts, KeepFor: keepLeft(l, s, x)}}
	}
	return []Effect{{Kind: Escalate, ID: x.ID, Attempt: x.Attempts, KeepFor: keepLeft(l, s, x)}}
}

func startFor(s State, x Notice) []Effect {
	if !x.LiveOnly && holderOf(s, x.To).startable() {
		return []Effect{{Kind: Start, ID: x.ID, Target: x.To}}
	}
	return nil
}

func moveOn(_ Limits, _ State, x Notice) (Notice, bool, []Effect) {
	return Notice{}, false, []Effect{{Kind: Issue, ID: x.ID}}
}

func publish(l Limits, s State, x Notice) (Notice, bool, []Effect) {
	if !canSend(s, x) || x.Deadline != 0 && s.Now >= x.Deadline {
		return moveOn(l, s, x)
	}
	y := x
	y.Attempts++
	y.Awaiting = true
	return y, true, append(sendTo(l, s, y), startFor(s, y)...)
}

func mustMove(l Limits, s State, x Notice) bool {
	return !x.Awaiting && (!canSend(s, x) || l.EndsAt(x) <= s.Now)
}

func settle(l Limits, s State, x Notice) (Notice, bool, []Effect) {
	if mustMove(l, s, x) {
		return moveOn(l, s, x)
	}
	return x, true, nil
}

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

func expire(l Limits, s State, x Notice, t Target) (Notice, bool, []Effect) {
	if x.To == t && !x.Awaiting {
		return moveOn(l, s, x)
	}
	return x, true, nil
}

func find(id string, xs []Notice) (Notice, bool) {
	for _, x := range xs {
		if x.ID == id {
			return x, true
		}
	}
	return Notice{}, false
}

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

func fresh(s State, e Event) Notice {
	return Notice{ID: e.ID, To: e.Target, Kind: e.NoticeKind, Created: s.Now, Sent: s.Now, Deadline: e.Deadline, LiveOnly: e.LiveOnly}
}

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
	case EventTaken:
		if x, held := find(e.ID, s.Notices); held && x.Deadline != 0 && e.At >= x.Deadline {
			_, _, effects := moveOn(l, s, x)
			s.Notices = update(e.ID, Notice{}, false, s.Notices)
			return s, effects
		}
		fallthrough
	case EventWithdrawUnsent:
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
