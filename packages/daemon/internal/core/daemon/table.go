// Package daemon is the daemon's composed step. It gives each event to the core that owns it and
// holds the tables of obligations that every core opens, closes and withdraws through the effects
// Open, Close and Moot of internal/core. Like every core it reads no clock, database, network or
// random source and starts no goroutine; the runner applies each event and carries out its effects.
//
// # The obligation table
//
// An obligation is work the daemon owes, named by its ID: the kind, the subject and the episode the
// core gave it. Its issue is its subject before the first "/". Each issue has its own Table: its open
// obligations, each an Entry, for each kind and subject the highest episode it opened (Highest), and
// the counter its effects take their ids from; beside it lies the project's one OutageRow, which
// every issue of the project shares. StepTable applies one TableEvent to one issue's Table and the
// outage row in it. Time is the runner's monotone time in milliseconds, carried by each event.
//
//   - Open at t makes one entry, created at t, when its episode is above the Highest of its kind and
//     subject, or none was opened; its episode becomes that Highest. An Open at or below it makes
//     nothing: it is a replay. Its work point is its Until where that is nonzero, else t plus the work
//     limit of its Bound; its deadline the work point plus the budget P = s/2 + n + 4r, its alert
//     point the deadline minus 2r and its outage point the deadline minus r. The step asks the runner
//     for a point event at each of its three points. An Open with no Until and a Bound no core names
//     is refused: it makes no entry, and the step answers RefuseOpen.
//   - A point event at or after its point, of an entry, acts once: the work point answers
//     AtWorkPoint; the alert point answers IssueAlert, which writes the entry on its issue and posts
//     one alert, tells no agent, the controller included, and comes whatever the owner's turns read;
//     and the outage point puts the entry in the project's open outage item, opening the next item
//     where none is open, and appends it to the item's members.
//   - The owner is never told at the work point itself. The composed step gives AtWorkPoint to the
//     core that opened the entry, applies the Close or Moot that core answers, and then gives the
//     table an owner check; an owner check of an entry whose work point came tells its owner, once.
//     So a wait that its core ends at its work point, such as a declared wait's wake, tells no one.
//   - A Close must have an outcome valid for its kind; invalid outcomes are refused. Notice
//     obligations have no valid Close: they end only by withdrawal in this slice, since no event
//     carries a notice until the session feed returns with the stop route. Other entries end by a
//     valid Close or a withdrawing Moot. An entry that ends after it joined an item leaves the item's
//     members; when the open item has no member left, of any issue, the item ends. A valid Close or
//     withdrawing Moot of an unheld ID is late at or below its Highest and refused above it. An
//     invalid Moot is refused.
//   - The table takes no restart: no field lives only in memory, so the runner's restart gives it
//     nothing.
//
// No event moves an entry's deadline or a point, and no event lowers a Highest, so an episode that
// ended is never opened again. Every list keeps the order of its appends, StepTable returns nil for
// each list it empties and for no effects, and an effect's ID is minted from a counter: OutageJoin
// and OutageEnd take the outage row's LastEffect+1, so the outage ids stay unique in the project
// whichever issue joins or ends, and every other effect takes its issue's LastEffect+1. The step
// reads and writes the outage row only where NeedsOutage holds: at an outage point, and at the end
// of an entry that joined an item.
package daemon

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// Limits are the composed step's allowances and the work limit of each core.Bound. The proofs hold
// for every value; DefaultLimits holds the proposed ones.
type Limits struct {
	// Runner (r) bounds the time from an event's runner time to its commit and the acceptance of its
	// effects.
	Runner core.Time
	// Turn (n) bounds the time from a send to a running session to a turn that carries it.
	Turn core.Time
	// Start (s) is the start limit; the budget gives the owner's start s/2 of it.
	Start core.Time
	// WorkStart and WorkDeliver are the work limits of core.StartBound and core.DeliverBound.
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

// Work is the work limit of b, and whether a core names b.
func (l Limits) Work(b core.Bound) (core.Time, bool) {
	switch b {
	case core.StartBound:
		return l.WorkStart, true
	case core.DeliverBound:
		return l.WorkDeliver, true
	}
	return 0, false
}

// Budget is the escalation budget P = s/2 + n + 4r from an obligation's work point to its deadline:
// the owner's start s/2 and its turn n, one r for the owner's act, and one r each for the alert and
// the outage item (R7, version of 2026-12-19).
func (l Limits) Budget() core.Time {
	return l.Start/2 + l.Turn + 4*l.Runner
}

// ID names one obligation.
type ID struct {
	Kind    string
	Subject string
	Episode int64
}

// withdrawing says whether a Moot's By is one of the shared leaf's withdrawals.
func withdrawing(by core.Withdrawal) bool {
	switch by {
	case core.EntrySuperseded, core.TaskWithdrawn, core.NoLongerWanted, core.Backlog,
		core.ProjectPause, core.RunEnd, core.NothingToTell:
		return true
	}
	return false
}

// Entry is one open obligation. WorkDue says its work point came; Outage is the outage item it
// joined, 0 none.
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

// Highest is the highest episode of one kind and subject that the table opened.
type Highest struct {
	Kind    string
	Subject string
	Episode int64
}

// OutageRow is the project's outage item. Item is the item open now, 0 none; LastItem the last item
// opened; Members the identities of the open obligations, of every issue of the project, in Item,
// in the order they joined; LastEffect the counter OutageJoin and OutageEnd take their ids from,
// which every issue's join and end share, so Dispatch's key (project, item, effect) names one write.
type OutageRow struct {
	Item       int64
	LastItem   int64
	Members    []ID
	LastEffect core.EffectID
}

// Table is one issue's open obligations in the order they opened, the Highest of each kind and
// subject in the order first opened, the counter its effects take their ids from, and the project's
// outage row.
type Table struct {
	Entries    []Entry
	Highest    []Highest
	LastEffect core.EffectID
	Outage     OutageRow
}

// NeedsOutage says whether the step of e on t may read or write the outage row: e is the point event
// of an outage point, or t holds an entry in an item, whose end leaves the item. The runner locks the
// outage row only where it holds.
func (t Table) NeedsOutage(e TableEvent) bool {
	return e.Kind == TablePoint && e.Point == PointOutage || inItem(t.Entries)
}

// inItem says whether an entry of entries joined an outage item.
func inItem(entries []Entry) bool {
	return slices.ContainsFunc(entries, func(x Entry) bool { return x.Outage != 0 })
}

// Point names one of an entry's three points.
type Point string

const (
	PointWork   Point = "work"
	PointAlert  Point = "alert"
	PointOutage Point = "outage"
)

// TableEventKind names the kind of a TableEvent; the field of that kind carries its payload.
type TableEventKind string

const (
	TableOpen       TableEventKind = "open"
	TableClose      TableEventKind = "close"
	TableMoot       TableEventKind = "moot"
	TablePoint      TableEventKind = "point"
	TableOwnerCheck TableEventKind = "owner_check"
)

// TableEvent is one input of the table. Ref names the entry of a point or an owner check.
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

// TableEffectKind names the kind of a TableEffect.
type TableEffectKind string

const (
	// AskPoint asks the runner for a point event of Ref's Point at At.
	AskPoint TableEffectKind = "ask_point"
	// AtWorkPoint tells the core that opened Ref that its work point came.
	AtWorkPoint TableEffectKind = "work_point"
	// OwnerNotice tells To, Ref's owner, that Ref is open after its work point.
	OwnerNotice TableEffectKind = "owner_notice"
	// IssueAlert writes Ref, open at its alert point, on its issue as a Dispatch message and gives the
	// deployment's alert route one alert of it. It names no recipient: no agent carries it, and the
	// project's controller is not told.
	IssueAlert TableEffectKind = "issue_alert"
	// OutageJoin puts Ref in the project's outage item Item.
	OutageJoin TableEffectKind = "outage_join"
	// OutageEnd ends the outage item Item: no entry of it is open.
	OutageEnd TableEffectKind = "outage_end"
	// RefuseOpen answers an Open of Ref that names no work limit: no Until and a Bound no core names.
	RefuseOpen TableEffectKind = "refuse_open"
	// RefuseEnd answers a Close or Moot of Ref, an episode above its Highest: one the table never
	// opened.
	RefuseEnd TableEffectKind = "refuse_end"
	// RefuseMoot answers a Moot of Ref whose By names no withdrawing event; it changes nothing.
	RefuseMoot TableEffectKind = "refuse_moot"
	// RefuseClose rejects a Close whose outcome is invalid for its obligation kind.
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

// StepTable applies e to t under l.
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

// emit answers e with the next id of the issue's counter.
func (st *stepping) emit(e TableEffect) {
	st.t.LastEffect++
	e.ID = st.t.LastEffect
	st.effects = append(st.effects, e)
}

// emitOutage answers e, an OutageJoin or OutageEnd, with the next id of the outage row's counter.
func (st *stepping) emitOutage(e TableEffect) {
	st.t.Outage.LastEffect++
	e.ID = st.t.Outage.LastEffect
	st.effects = append(st.effects, e)
}

// find is the index of the first entry of id, -1 where none is.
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

// above says whether id's episode is above the Highest of its kind and subject, or none was opened.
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

// end applies a Close, or a Moot by a withdrawing event, of id: it prunes id's entry; with none, the
// event is late at or below id's Highest and refused above it.
func (st *stepping) end(id ID) {
	if i := st.find(id); i >= 0 {
		st.prune(id, st.t.Entries[i])
	} else if st.above(id) {
		st.emit(TableEffect{Kind: RefuseEnd, Ref: id})
	}
}

// prune removes id's entries, x the first. Where x joined an item, id leaves the item's members, and
// where that leaves the open item no member, the item ends. Where x joined no item, the step neither
// reads nor writes the outage row.
func (st *stepping) prune(id ID, x Entry) {
	entries := slices.DeleteFunc(slices.Clone(st.t.Entries), func(e Entry) bool { return e.ID == id })
	if len(entries) == 0 {
		entries = nil
	}
	st.t.Entries = entries
	if x.Outage == 0 {
		return
	}
	members := slices.DeleteFunc(slices.Clone(st.t.Outage.Members), func(m ID) bool { return m == id })
	if len(members) == 0 {
		members = nil
	}
	st.t.Outage.Members = members
	if st.t.Outage.Item == 0 || len(members) != 0 {
		return
	}
	st.emitOutage(TableEffect{Kind: OutageEnd, Item: st.t.Outage.Item})
	st.t.Outage.Item = 0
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
		if st.t.Outage.Item == 0 {
			// 0 names no item, also once the count passes the last int64.
			st.t.Outage.LastItem++
			if st.t.Outage.LastItem == 0 {
				st.t.Outage.LastItem = 1
			}
			st.t.Outage.Item = st.t.Outage.LastItem
		}
		e.Outage = st.t.Outage.Item
		st.put(i, e)
		st.t.Outage.Members = append(slices.Clone(st.t.Outage.Members), id)
		st.emitOutage(TableEffect{Kind: OutageJoin, Ref: id, Item: e.Outage})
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
