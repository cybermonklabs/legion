package daemon

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/daemon/internal/core"
)

type ID struct {
	Kind    string
	Subject string
	Episode int64
}

func withdrawing(by core.Withdrawal) bool {
	switch by {
	case core.EntrySuperseded, core.TaskWithdrawn, core.NoLongerWanted, core.Backlog,
		core.ProjectPause, core.RunEnd, core.NothingToTell:
		return true
	}
	return false
}

type Entry struct {
	ID      ID
	Owner   string
	Created core.Time
	Until   core.Time
}

type Highest struct {
	Kind    string
	Subject string
	Episode int64
}

type Table struct {
	Entries    []Entry
	Highest    []Highest
	LastEffect core.EffectID
}

type Point string

const PointUntil Point = "until"

type TableEventKind string

const (
	TableOpen  TableEventKind = "open"
	TableClose TableEventKind = "close"
	TableMoot  TableEventKind = "moot"
	TablePoint TableEventKind = "point"
)

type TableEvent struct {
	Kind  TableEventKind
	At    core.Time
	Open  core.Open
	Close core.Close
	Moot  core.Moot
	Ref   ID
	Point Point
}

func OpenEvent(at core.Time, o core.Open) TableEvent {
	return TableEvent{Kind: TableOpen, At: at, Open: o}
}

func CloseEvent(at core.Time, c core.Close) TableEvent {
	return TableEvent{Kind: TableClose, At: at, Close: c}
}

func MootEvent(at core.Time, m core.Moot) TableEvent {
	return TableEvent{Kind: TableMoot, At: at, Moot: m}
}

func PointEvent(at core.Time, ref ID, p Point) TableEvent {
	return TableEvent{Kind: TablePoint, At: at, Ref: ref, Point: p}
}

type TableEffectKind string

const (
	AskPoint    TableEffectKind = "ask_point"
	Wake        TableEffectKind = "wake"
	RefuseEnd   TableEffectKind = "refuse_end"
	RefuseMoot  TableEffectKind = "refuse_moot"
	RefuseClose TableEffectKind = "refuse_close"
)

type TableEffect struct {
	ID    core.EffectID
	Kind  TableEffectKind
	Ref   ID
	Point Point
	At    core.Time
}

func StepTable(t Table, e TableEvent) (Table, []TableEffect) {
	st := &stepping{t: t}
	switch e.Kind {
	case TableOpen:
		st.open(e.At, e.Open)
	case TableClose:
		id := ID{Kind: e.Close.Kind, Subject: e.Close.Subject, Episode: e.Close.Episode}
		if !core.ValidOutcome(id.Kind, e.Close.Outcome) {
			st.emit(TableEffect{Kind: RefuseClose, Ref: id})
		} else {
			st.end(id)
		}
	case TableMoot:
		id := ID{Kind: e.Moot.Kind, Subject: e.Moot.Subject, Episode: e.Moot.Episode}
		if withdrawing(e.Moot.By) {
			st.end(id)
		} else {
			st.emit(TableEffect{Kind: RefuseMoot, Ref: id})
		}
	case TablePoint:
		st.point(e.At, e.Ref, e.Point)
	}
	return st.t, st.effects
}

type stepping struct {
	t       Table
	effects []TableEffect
}

func (st *stepping) emit(e TableEffect) {
	st.t.LastEffect++
	e.ID = st.t.LastEffect
	st.effects = append(st.effects, e)
}

func (st *stepping) find(id ID) int {
	for i, e := range st.t.Entries {
		if e.ID == id {
			return i
		}
	}
	return -1
}

func (st *stepping) above(id ID) bool {
	for _, h := range st.t.Highest {
		if h.Kind == id.Kind && h.Subject == id.Subject {
			return h.Episode < id.Episode
		}
	}
	return true
}

func (st *stepping) raise(id ID) {
	highest := slices.Clone(st.t.Highest)
	for i, h := range highest {
		if h.Kind == id.Kind && h.Subject == id.Subject {
			highest[i].Episode = id.Episode
			st.t.Highest = highest
			return
		}
	}
	st.t.Highest = append(highest, Highest{Kind: id.Kind, Subject: id.Subject, Episode: id.Episode})
}

func (st *stepping) open(at core.Time, o core.Open) {
	id := ID{Kind: o.Kind, Subject: o.Subject, Episode: o.Episode}
	if !st.above(id) {
		return
	}
	e := Entry{ID: id, Owner: o.Owner, Created: at, Until: o.Until}
	st.t.Entries = append(slices.Clone(st.t.Entries), e)
	st.raise(id)
	if e.Until != 0 {
		st.emit(TableEffect{Kind: AskPoint, Ref: id, Point: PointUntil, At: e.Until})
	}
}

func (st *stepping) end(id ID) {
	switch {
	case st.find(id) >= 0:
		entries := slices.DeleteFunc(slices.Clone(st.t.Entries), func(e Entry) bool { return e.ID == id })
		if len(entries) == 0 {
			entries = nil
		}
		st.t.Entries = entries
	case st.above(id):
		st.emit(TableEffect{Kind: RefuseEnd, Ref: id})
	}
}

func (st *stepping) point(at core.Time, id ID, p Point) {
	i := st.find(id)
	if i < 0 || p != PointUntil {
		return
	}
	if e := st.t.Entries[i]; e.Until != 0 && at >= e.Until {
		st.emit(TableEffect{Kind: Wake, Ref: id})
	}
}
