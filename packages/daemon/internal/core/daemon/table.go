package daemon

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/daemon/internal/core"
)

type Limits struct {
	Runner      core.Time
	Turn        core.Time
	Start       core.Time
	WorkStart   core.Time
	WorkDeliver core.Time
}

func DefaultLimits() Limits {
	return Limits{
		Runner:      10_000,
		Turn:        60_000,
		Start:       3_600_000,
		WorkStart:   900_000,
		WorkDeliver: 120_000,
	}
}

func (l Limits) Work(b core.Bound) (core.Time, bool) {
	switch b {
	case core.StartBound:
		return l.WorkStart, true
	case core.DeliverBound:
		return l.WorkDeliver, true
	}
	return 0, false
}

func (l Limits) Budget() core.Time {
	return l.Start/2 + l.Turn + 4*l.Runner
}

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
	ID          ID
	Owner       string
	Created     core.Time
	WorkPoint   core.Time
	AlertPoint  core.Time
	OutagePoint core.Time
	Deadline    core.Time
	WorkDue     bool
	OwnerTold   bool
	Alerted     bool
	Outage      int64
}

type Highest struct {
	Kind    string
	Subject string
	Episode int64
}

type Table struct {
	Entries    []Entry
	Highest    []Highest
	Outage     int64
	LastOutage int64
	LastEffect core.EffectID
}

type Point string

const (
	PointWork   Point = "work"
	PointAlert  Point = "alert"
	PointOutage Point = "outage"
)

type TableEventKind string

const (
	TableOpen       TableEventKind = "open"
	TableClose      TableEventKind = "close"
	TableMoot       TableEventKind = "moot"
	TablePoint      TableEventKind = "point"
	TableOwnerCheck TableEventKind = "owner_check"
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

func OwnerCheckEvent(at core.Time, ref ID) TableEvent {
	return TableEvent{Kind: TableOwnerCheck, At: at, Ref: ref}
}

type TableEffectKind string

const (
	AskPoint    TableEffectKind = "ask_point"
	AtWorkPoint TableEffectKind = "work_point"
	OwnerNotice TableEffectKind = "owner_notice"
	IssueAlert  TableEffectKind = "issue_alert"
	OutageJoin  TableEffectKind = "outage_join"
	OutageEnd   TableEffectKind = "outage_end"
	RefuseOpen  TableEffectKind = "refuse_open"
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
	To    string
	Item  int64
}

func StepTable(l Limits, t Table, e TableEvent) (Table, []TableEffect) {
	st := &stepping{t: t}
	switch e.Kind {
	case TableOpen:
		st.open(l, e.At, e.Open)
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
	case TableOwnerCheck:
		st.ownerCheck(e.Ref)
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

func (st *stepping) put(i int, e Entry) {
	entries := slices.Clone(st.t.Entries)
	entries[i] = e
	st.t.Entries = entries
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

func (st *stepping) open(l Limits, at core.Time, o core.Open) {
	id := ID{Kind: o.Kind, Subject: o.Subject, Episode: o.Episode}
	if !st.above(id) {
		return
	}
	work := o.Until
	if work == 0 {
		limit, named := l.Work(o.WorkLimit)
		if !named {
			st.emit(TableEffect{Kind: RefuseOpen, Ref: id})
			return
		}
		work = at + limit
	}
	deadline := work + l.Budget()
	e := Entry{
		ID: id, Owner: o.Owner, Created: at,
		WorkPoint:   work,
		AlertPoint:  deadline - 2*l.Runner,
		OutagePoint: deadline - l.Runner,
		Deadline:    deadline,
	}
	st.t.Entries = append(slices.Clone(st.t.Entries), e)
	st.raise(id)
	st.emit(TableEffect{Kind: AskPoint, Ref: id, Point: PointWork, At: e.WorkPoint})
	st.emit(TableEffect{Kind: AskPoint, Ref: id, Point: PointAlert, At: e.AlertPoint})
	st.emit(TableEffect{Kind: AskPoint, Ref: id, Point: PointOutage, At: e.OutagePoint})
}

func (st *stepping) end(id ID) {
	switch {
	case st.find(id) >= 0:
		st.prune(id)
	case st.above(id):
		st.emit(TableEffect{Kind: RefuseEnd, Ref: id})
	}
}

func (st *stepping) prune(id ID) {
	entries := slices.DeleteFunc(slices.Clone(st.t.Entries), func(e Entry) bool { return e.ID == id })
	if len(entries) == 0 {
		entries = nil
	}
	st.t.Entries = entries
	if st.t.Outage == 0 || slices.ContainsFunc(entries, func(e Entry) bool { return e.Outage == st.t.Outage }) {
		return
	}
	st.emit(TableEffect{Kind: OutageEnd, Item: st.t.Outage})
	st.t.Outage = 0
}

func (st *stepping) point(at core.Time, id ID, p Point) {
	i := st.find(id)
	if i < 0 {
		return
	}
	e := st.t.Entries[i]
	switch {
	case p == PointWork && at >= e.WorkPoint && !e.WorkDue:
		e.WorkDue = true
		st.put(i, e)
		st.emit(TableEffect{Kind: AtWorkPoint, Ref: id})
	case p == PointAlert && at >= e.AlertPoint && !e.Alerted:
		e.Alerted = true
		st.put(i, e)
		st.emit(TableEffect{Kind: IssueAlert, Ref: id})
	case p == PointOutage && at >= e.OutagePoint && e.Outage == 0:
		if st.t.Outage == 0 {
			st.t.LastOutage++
			if st.t.LastOutage == 0 {
				st.t.LastOutage = 1
			}
			st.t.Outage = st.t.LastOutage
		}
		e.Outage = st.t.Outage
		st.put(i, e)
		st.emit(TableEffect{Kind: OutageJoin, Ref: id, Item: e.Outage})
	}
}

func (st *stepping) ownerCheck(id ID) {
	i := st.find(id)
	if i < 0 {
		return
	}
	e := st.t.Entries[i]
	if !e.WorkDue || e.OwnerTold {
		return
	}
	e.OwnerTold = true
	st.put(i, e)
	st.emit(TableEffect{Kind: OwnerNotice, Ref: id, To: e.Owner})
}
