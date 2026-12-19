package daemon_test

import (
	"math"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/daemon"
)

// The fixed seeds of the comparison; each draws its own limits and 400 events.
var comparisonSeeds = []uint64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}

// The tables each fixed sequence starts from, each one issue's table beside an outage row of its
// project that a project's run reaches: the empty one; one at the edge of its counters, where the
// outage item count passes the last int64 and wraps past 0, and the issue's and the outage row's
// effect identities wrap; one where the item count is the last int64 itself, so the next item is
// the least int64; and one whose open item only other issues' obligations joined, so this issue's
// entries join an item another issue holds and end while it keeps other members, and the issue's
// counter starts where the row's stood, as a new issue's row does.
var starts = []daemon.Table{
	{},
	{LastEffect: math.MaxInt64 - 3, Outage: daemon.OutageRow{LastItem: -1, LastEffect: math.MaxInt64 - 1}},
	{Outage: daemon.OutageRow{LastItem: math.MaxInt64}},
	{LastEffect: 40, Outage: daemon.OutageRow{Item: 7, LastItem: 7, Members: foreignMembers, LastEffect: 40}},
}

// foreignMembers are obligations, in an outage item, of issues neither generator draws an event of.
var foreignMembers = []daemon.ID{
	{Kind: "step", Subject: "LEG-90/a/1/implementer/1", Episode: 4},
	{Kind: "wait", Subject: "LEG-80/w1", Episode: 1},
}

// foreignPool is the obligations of the project's other issues that genRow joins to the outage
// item: foreignMembers and others of those issues.
var foreignPool = append(slices.Clone(foreignMembers),
	daemon.ID{Kind: "step", Subject: "LEG-70/b/2/tester/1", Episode: 2},
	daemon.ID{Kind: "start", Subject: "LEG-70/b/2/tester/agent-wait", Episode: 1},
	daemon.ID{Kind: "notice", Subject: "LEG-80", Episode: 3},
)

const sequenceLength = 400

var (
	genKinds = []string{"step", "notice", "wait"}
	// Subjects of one issue, LEG-1, as one issue's table holds: an obligation's issue is its subject
	// before the first "/".
	genSubjects = []string{"LEG-1", "LEG-1/w1", "LEG-1/a/1/implementer/1"}
	genOwners   = []string{"LEG-1/architect", "LEG-2/architect", ""}
	genBounds   = []core.Bound{core.StartBound, core.DeliverBound, "", "a bound no core names"}
	genOutcomes = []core.Outcome{core.Started, core.Delivered, core.Advanced, "woken", "task", "news", "new_wait", "saved", "", "published"}
	genBys      = []core.Withdrawal{core.EntrySuperseded, core.TaskWithdrawn, core.NoLongerWanted,
		core.Backlog, core.ProjectPause, core.RunEnd, core.NothingToTell, "task_stopped", "task stopped", "the reviewer answered", ""}
	// "controller" is the word of 0d2156a2's controller point, which no rule names now.
	genPoints = []daemon.Point{daemon.PointWork, daemon.PointAlert, daemon.PointOutage, "a point no entry has", "controller"}
)

// tableInput is one event of an issue's run and the project's outage row when it comes: the event
// steps the issue's table beside that row, as runOf applies each (row, event) of an issue's run in
// Cores/Daemon/TableSpec.lean.
type tableInput struct {
	Row   daemon.OutageRow
	Event daemon.TableEvent
}

// sequence is the limits and the issue's run that seed draws, each event from the table the events
// before it made from start, beside the outage row the project's other issues left. The events of
// start obligations and the other issues' acts come from streams of their own, so the draws of the
// others stay as they were. In the run of an even seed the other issues stay quiet, as in a project
// where they owe nothing, so the issue's own joins meet the item count at the edges its start sets,
// which an item another issue opened first would pass.
func sequence(seed uint64, start daemon.Table) (daemon.Limits, []tableInput) {
	r := rand.New(rand.NewPCG(seed, seed^0x6532))
	l := genLimits(r)
	var rows *rand.Rand
	if seed%2 == 1 {
		rows = rand.New(rand.NewPCG(seed, seed^0x6534))
	}
	return l, genEvents(r, rand.New(rand.NewPCG(seed, seed^0x6533)), rows, l, start, sequenceLength)
}

// genLimits draws the composed step's limits: the defaults, or small values (zero and odd ones, so
// s/2 truncates), now and then a negative or a huge one, so the copy's int64 arithmetic, its
// division and its wrap-around are compared too.
func genLimits(r *rand.Rand) daemon.Limits {
	if r.IntN(3) == 0 {
		return daemon.DefaultLimits()
	}
	f := func() core.Time {
		switch r.IntN(20) {
		case 0:
			return -core.Time(r.Int64N(1_000))
		case 1:
			return core.Time(math.MaxInt64 - r.Int64N(1_000))
		default:
			return core.Time(r.Int64N(5_000))
		}
	}
	return daemon.Limits{Runner: f(), Turn: f(), Start: f(), WorkStart: f(), WorkDeliver: f()}
}

// genEvents draws n events: opens of every bound, of an Until (past ones too), of no work limit and
// of episodes at or below their Highest; closes and moots of open entries, of episodes that ended and
// of ones never opened, by withdrawing events and others; point events of each point before, at and
// after it; owner checks before and after a work point and of identities with no entry; and events
// the table does not take, the words of a carried notice and of a restart among them (some after
// downtime past many points). After some of them it draws on held an event of a start obligation
// (genStartEvent). Before each event it draws on rows, where rows is not nil, what the other issues
// did to the outage row (genRow). Runner time never goes back.
func genEvents(r, held, rows *rand.Rand, l daemon.Limits, start daemon.Table, n int) []tableInput {
	t := start
	at := core.Time(1_700_000_000_000 + r.Int64N(1_000_000))
	ins := make([]tableInput, 0, n)
	step := func(e daemon.TableEvent) {
		if rows != nil {
			t.Outage = genRow(rows, t)
		}
		ins = append(ins, tableInput{Row: t.Outage, Event: e})
		t, _ = daemon.StepTable(l, t, e)
	}
	for range n {
		step(genEvent(r, t, &at))
		if e, ok := genStartEvent(held, t, &at); ok {
			step(e)
		}
	}
	return ins
}

// genRow draws, before one event in four, what the project's other issues did to its outage row
// since the issue's last event, as their own steps do it: one of their obligations joins the open
// item, opening the next one where none is open; one of theirs that joined ends, ending the item
// where it was the last member; or, while no item is open, items opened and ended one after another.
// Each join and end of an item takes the row's next effect id. It never adds or removes a member of
// t's issue, so the row stays one that a project's run reaches beside t.
func genRow(r *rand.Rand, t daemon.Table) daemon.OutageRow {
	o := t.Outage
	if r.IntN(4) != 0 {
		return o
	}
	var theirs, free []daemon.ID
	for _, m := range o.Members {
		if _, mine := find(t, m); !mine {
			theirs = append(theirs, m)
		}
	}
	for _, id := range foreignPool {
		if !slices.Contains(o.Members, id) {
			free = append(free, id)
		}
	}
	switch k := r.IntN(6); {
	case k < 3 && len(free) > 0:
		if o.Item == 0 {
			o.LastItem = nextItem(o.LastItem)
			o.Item = o.LastItem
		}
		o.Members = append(slices.Clone(o.Members), pick(r, free))
		o.LastEffect++
	case k < 5 && len(theirs) > 0:
		id := pick(r, theirs)
		o.Members = slices.DeleteFunc(slices.Clone(o.Members), func(m daemon.ID) bool { return m == id })
		if len(o.Members) == 0 {
			o.Members = nil
			if o.Item != 0 {
				o.LastEffect++
				o.Item = 0
			}
		}
	case o.Item == 0:
		for range 1 + r.IntN(3) {
			o.LastItem = nextItem(o.LastItem)
			o.LastEffect += 2
		}
	}
	return o
}

// nextItem is the item opened after last: 0 names none, also once the count passes the last int64.
func nextItem(last int64) int64 {
	if last+1 == 0 {
		return 1
	}
	return last + 1
}

// genStartBys are the withdrawals a held start's obligation is drawn to end by: the four the workflow
// core moots one by, and backlog and project pause, leaf words the table still takes.
var genStartBys = []core.Withdrawal{core.EntrySuperseded, core.TaskWithdrawn, core.NoLongerWanted,
	core.RunEnd, core.Backlog, core.ProjectPause}

// genStartEvent draws, after one in twelve events, an event of the kind the workflow core opens for a
// busy agent's held start, as that core sends it: a fresh open under the start bound, or, of a start
// entry t holds, its close as started or its withdrawal.
func genStartEvent(r *rand.Rand, t daemon.Table, at *core.Time) (daemon.TableEvent, bool) {
	if r.IntN(12) != 0 {
		return daemon.TableEvent{}, false
	}
	*at += core.Time(r.Int64N(2_000))
	var held []daemon.ID
	for _, e := range t.Entries {
		if e.ID.Kind == "start" {
			held = append(held, e.ID)
		}
	}
	if len(held) == 0 || r.IntN(3) == 0 {
		id := daemon.ID{Kind: "start", Subject: pick(r, genSubjects), Episode: 1}
		for _, h := range t.Highest {
			if h.Kind == id.Kind && h.Subject == id.Subject {
				id.Episode = h.Episode + 1
			}
		}
		return daemon.OpenEvent(*at, core.Open{Kind: id.Kind, Subject: id.Subject, Episode: id.Episode,
			Owner: pick(r, genOwners[:2]), WorkLimit: core.StartBound}), true
	}
	id := pick(r, held)
	if r.IntN(2) == 0 {
		return daemon.CloseEvent(*at, core.Close{Kind: id.Kind, Subject: id.Subject, Episode: id.Episode,
			Outcome: core.Started}), true
	}
	return daemon.MootEvent(*at, core.Moot{Kind: id.Kind, Subject: id.Subject, Episode: id.Episode,
		By: pick(r, genStartBys)}), true
}

func genEvent(r *rand.Rand, t daemon.Table, at *core.Time) daemon.TableEvent {
	*at += core.Time(r.Int64N(2_000))
	switch r.IntN(20) {
	case 0, 1, 2, 3:
		id := genID(r)
		o := core.Open{Kind: id.Kind, Subject: id.Subject, Episode: id.Episode, Owner: pick(r, genOwners),
			WorkLimit: pick(r, genBounds)}
		if r.IntN(4) == 0 {
			o.Until = *at + core.Time(r.Int64N(10_000_000)) - 1_000_000
		}
		return daemon.OpenEvent(*at, o)
	case 4, 5:
		id, _ := genRef(r, t)
		return daemon.CloseEvent(*at, core.Close{Kind: id.Kind, Subject: id.Subject, Episode: id.Episode,
			Outcome: pick(r, genOutcomes)})
	case 6, 7:
		id, _ := genRef(r, t)
		return daemon.MootEvent(*at, core.Moot{Kind: id.Kind, Subject: id.Subject, Episode: id.Episode, By: pick(r, genBys)})
	case 8, 9, 10, 11, 12:
		id, e := genRef(r, t)
		p := pick(r, genPoints)
		if e != nil {
			if when := pointTime(r, *e, p); when > *at && when-*at < 100_000_000 {
				*at = when
			}
		}
		return daemon.PointEvent(*at, id, p)
	case 13, 14, 15:
		id, _ := genRef(r, t)
		return daemon.OwnerCheckEvent(*at, id)
	case 16, 17:
		id, _ := genRef(r, t)
		return daemon.TableEvent{Kind: "notice_carried", At: *at, Ref: id}
	case 18:
		if r.IntN(3) == 0 {
			*at += core.Time(r.Int64N(10_000_000))
		}
		return daemon.TableEvent{Kind: "restart", At: *at}
	default:
		id, _ := genRef(r, t)
		return daemon.TableEvent{Kind: "an event no rule names", At: *at, Ref: id}
	}
}

func genID(r *rand.Rand) daemon.ID {
	return daemon.ID{Kind: pick(r, genKinds), Subject: pick(r, genSubjects), Episode: r.Int64N(6) - 1}
}

// genRef is an entry of t, or now and then an identity t may hold no entry of.
func genRef(r *rand.Rand, t daemon.Table) (daemon.ID, *daemon.Entry) {
	if len(t.Entries) == 0 || r.IntN(5) == 0 {
		return genID(r), nil
	}
	e := t.Entries[r.IntN(len(t.Entries))]
	return e.ID, &e
}

// pointTime is a runner time near e's point p: just before it, at it, soon after or long after.
func pointTime(r *rand.Rand, e daemon.Entry, p daemon.Point) core.Time {
	when := e.OutagePoint
	switch p {
	case daemon.PointWork:
		when = e.WorkPoint
	case daemon.PointAlert:
		when = e.AlertPoint
	}
	switch r.IntN(4) {
	case 0:
		return when - 1
	case 1:
		return when
	case 2:
		return when + core.Time(r.Int64N(10_000))
	}
	return when + core.Time(r.Int64N(10_000_000))
}

func pick[T any](r *rand.Rand, xs []T) T {
	return xs[r.IntN(len(xs))]
}

// The fixed sequences reach every input of the table and every rule's outcome; a generator that
// stopped drawing one fails here, before the comparison could pass without it.
func TestFixedSeedsReachEveryInput(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for _, start := range starts {
		for _, seed := range comparisonSeeds {
			l, ins := sequence(seed, start)
			tab := start
			for _, in := range ins {
				for _, c := range rowCases(tab, in.Row) {
					seen[c] = true
				}
				tab.Outage = in.Row
				e := in.Event
				for _, c := range casesOf(l, tab, e) {
					seen[c] = true
				}
				next, effects := daemon.StepTable(l, tab, e)
				for _, eff := range effects {
					seen["effect "+string(eff.Kind)] = true
				}
				if tab.Outage.LastItem == -1 && next.Outage.LastItem == 1 {
					seen["outage item count skips 0"] = true
				}
				if tab.Outage.LastItem == math.MaxInt64 && next.Outage.LastItem == math.MinInt64 {
					seen["outage item count wraps past the last int64"] = true
				}
				if tab.Outage.LastEffect == math.MaxInt64 && next.Outage.LastEffect == math.MinInt64 {
					seen["outage effect count wraps past the last int64"] = true
				}
				if tab.LastEffect == math.MaxInt64 && next.LastEffect == math.MinInt64 {
					seen["issue effect count wraps past the last int64"] = true
				}
				tab = next
			}
		}
	}
	for _, c := range everyInput {
		if !seen[c] {
			t.Errorf("no fixed sequence reaches %q", c)
		}
	}
}

var everyInput = []string{
	"fresh open of a start bound", "fresh open of a deliver bound", "fresh open with Until",
	"open of no work limit", "open at or below its Highest", "first open of an episode at or below 0",
	"close of an open entry", "late close", "close of an episode never opened", "invalid close of an open entry",
	"moot by a withdrawing event", "moot by another event", "moot by task_stopped, no longer a withdrawal",
	"moot of an episode never opened",
	"early point", "early alert point", "point of an identity with no entry", "late outage point",
	"owner check before the work point", "owner check of an identity with no entry",
	"a carried notice's word of an entry before any notice", "a carried notice's word of an entry after a notice",
	"a restart's word with entries", "event no rule names", "outage item count skips 0",
	"outage item count wraps past the last int64", "outage effect count wraps past the last int64",
	"issue effect count wraps past the last int64",
	"a join to an item another issue holds", "an end of an entry whose item keeps other members",
	"an end that empties the members",
	"the outage row changed between two events of the issue",
	"another issue opened an item between two events of the issue",
	"another issue ended the item between two events of the issue",
	"another issue joined the item an entry of the issue is in, between two of its events",
	"effect ask_point", "effect work_point", "effect owner_notice", "effect issue_alert",
	"effect outage_join", "effect outage_end", "effect refuse_open", "effect refuse_end", "effect refuse_moot", "effect refuse_close",
}

// rowCases names the inputs of everyInput that the project's other issues made, changing the outage
// row from tab's to row between two events of tab's issue.
func rowCases(tab daemon.Table, row daemon.OutageRow) []string {
	before := tab.Outage
	if reflect.DeepEqual(row, before) {
		return nil
	}
	cases := []string{"the outage row changed between two events of the issue"}
	if before.Item == 0 && row.Item != 0 {
		cases = append(cases, "another issue opened an item between two events of the issue")
	}
	if before.Item != 0 && row.Item == 0 {
		cases = append(cases, "another issue ended the item between two events of the issue")
	}
	inItem := slices.ContainsFunc(tab.Entries, func(x daemon.Entry) bool { return x.Outage != 0 })
	if inItem && row.Item == before.Item && len(row.Members) > len(before.Members) {
		cases = append(cases, "another issue joined the item an entry of the issue is in, between two of its events")
	}
	return cases
}

// casesOf names the inputs of everyInput that e is, applied to tab.
func casesOf(l daemon.Limits, tab daemon.Table, e daemon.TableEvent) []string {
	var cases []string
	add := func(ok bool, name string) {
		if ok {
			cases = append(cases, name)
		}
	}
	id := refOf(e)
	entry, held := find(tab, id)
	above := aboveHighest(tab, id)
	switch e.Kind {
	case daemon.TableOpen:
		_, named := l.Work(e.Open.WorkLimit)
		fresh := above && e.Open.Until == 0
		add(fresh && e.Open.WorkLimit == core.StartBound, "fresh open of a start bound")
		add(fresh && e.Open.WorkLimit == core.DeliverBound, "fresh open of a deliver bound")
		add(above && e.Open.Until != 0, "fresh open with Until")
		add(fresh && !named, "open of no work limit")
		add(!above, "open at or below its Highest")
		add(above && e.Open.Episode <= 0, "first open of an episode at or below 0")
	case daemon.TableClose:
		valid := core.ValidOutcome(e.Close.Kind, e.Close.Outcome)
		add(held && valid, "close of an open entry")
		add(!held && !above && valid, "late close")
		add(!held && above && valid, "close of an episode never opened")
		add(held && !valid, "invalid close of an open entry")
		cases = append(cases, endOfJoined(tab, entry, held && valid)...)
	case daemon.TableMoot:
		add(held && withdrawingBy(e.Moot.By), "moot by a withdrawing event")
		add(held && !withdrawingBy(e.Moot.By), "moot by another event")
		add(held && e.Moot.By == "task_stopped", "moot by task_stopped, no longer a withdrawal")
		add(!held && above, "moot of an episode never opened")
		cases = append(cases, endOfJoined(tab, entry, held && withdrawingBy(e.Moot.By))...)
	case daemon.TablePoint:
		add(held && e.Point == daemon.PointWork && e.At < entry.WorkPoint, "early point")
		add(held && e.Point == daemon.PointAlert && e.At < entry.AlertPoint && !entry.Alerted, "early alert point")
		add(!held, "point of an identity with no entry")
		add(held && e.Point == daemon.PointOutage && e.At > entry.Deadline, "late outage point")
		add(held && e.Point == daemon.PointOutage && e.At >= entry.OutagePoint && entry.Outage == 0 &&
			tab.Outage.Item != 0 && slices.ContainsFunc(tab.Outage.Members, func(m daemon.ID) bool {
			_, mine := find(tab, m)
			return !mine
		}), "a join to an item another issue holds")
	case daemon.TableOwnerCheck:
		add(held && !entry.WorkDue, "owner check before the work point")
		add(!held, "owner check of an identity with no entry")
	default:
		// The table takes neither a carried notice nor a restart; their words are reached with
		// entries in every state the removed rules distinguished, so both copies ignore them there.
		add(e.Kind == "notice_carried" && held && !entry.OwnerTold && !entry.Alerted,
			"a carried notice's word of an entry before any notice")
		add(e.Kind == "notice_carried" && held && (entry.OwnerTold || entry.Alerted),
			"a carried notice's word of an entry after a notice")
		add(e.Kind == "restart" && len(tab.Entries) > 0, "a restart's word with entries")
		add(true, "event no rule names")
	}
	return cases
}

// endOfJoined names the end of entry, where ends says the event ends it and entry joined the open
// item: an end whose item keeps other members, or the end that empties the members.
func endOfJoined(tab daemon.Table, entry daemon.Entry, ends bool) []string {
	if !ends || entry.Outage == 0 || tab.Outage.Item == 0 {
		return nil
	}
	if slices.ContainsFunc(tab.Outage.Members, func(m daemon.ID) bool { return m != entry.ID }) {
		return []string{"an end of an entry whose item keeps other members"}
	}
	return []string{"an end that empties the members"}
}

func refOf(e daemon.TableEvent) daemon.ID {
	switch e.Kind {
	case daemon.TableOpen:
		return daemon.ID{Kind: e.Open.Kind, Subject: e.Open.Subject, Episode: e.Open.Episode}
	case daemon.TableClose:
		return daemon.ID{Kind: e.Close.Kind, Subject: e.Close.Subject, Episode: e.Close.Episode}
	case daemon.TableMoot:
		return daemon.ID{Kind: e.Moot.Kind, Subject: e.Moot.Subject, Episode: e.Moot.Episode}
	}
	return e.Ref
}

func find(t daemon.Table, id daemon.ID) (daemon.Entry, bool) {
	for _, e := range t.Entries {
		if e.ID == id {
			return e, true
		}
	}
	return daemon.Entry{}, false
}

func aboveHighest(t daemon.Table, id daemon.ID) bool {
	for _, h := range t.Highest {
		if h.Kind == id.Kind && h.Subject == id.Subject {
			return h.Episode < id.Episode
		}
	}
	return true
}

func withdrawingBy(by core.Withdrawal) bool {
	return slices.Contains([]core.Withdrawal{core.EntrySuperseded, core.TaskWithdrawn,
		core.NoLongerWanted, core.Backlog, core.ProjectPause, core.RunEnd, core.NothingToTell}, by)
}
