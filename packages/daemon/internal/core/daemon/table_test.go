package daemon

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
)

const (
	issue     = "LEG-7"
	architect = "LEG-1/architect"
)

// The points of a deliver obligation opened at 1000 under DefaultLimits: work 2 min after creation,
// the deadline P = 31 min 40 s (s/2 + n + 4r) after the work point, the alert point 2r before the
// deadline and the outage point r before it.
const (
	opened      core.Time = 1_000
	workPoint   core.Time = opened + 120_000
	deadline    core.Time = workPoint + 1_900_000
	alertPoint  core.Time = deadline - 20_000
	outagePoint core.Time = deadline - 10_000
)

var task = ID{Kind: "step", Subject: issue, Episode: 3}

func deliver(id ID) core.Open {
	return core.Open{Kind: id.Kind, Subject: id.Subject, Episode: id.Episode, Owner: architect, WorkLimit: core.DeliverBound}
}

func opening(id ID) TableEvent { return OpenEvent(opened, deliver(id)) }

func closing(at core.Time, id ID, outcome core.Outcome) TableEvent {
	return CloseEvent(at, core.Close{Kind: id.Kind, Subject: id.Subject, Episode: id.Episode, Outcome: outcome})
}

func mooting(at core.Time, id ID, by core.Withdrawal) TableEvent {
	return MootEvent(at, core.Moot{Kind: id.Kind, Subject: id.Subject, Episode: id.Episode, By: by})
}

// entryAt is the entry deliver(id) opens at 1000 under DefaultLimits, before any point.
func entryAt(id ID) Entry {
	return Entry{
		ID: id, Owner: architect, Created: opened,
		WorkPoint: workPoint, AlertPoint: alertPoint, OutagePoint: outagePoint, Deadline: deadline,
	}
}

// highest is the Highest list of ids, each the highest of its kind and subject.
func highest(ids ...ID) []Highest {
	var hs []Highest
	for _, id := range ids {
		hs = append(hs, Highest{Kind: id.Kind, Subject: id.Subject, Episode: id.Episode})
	}
	return hs
}

func asks(first core.EffectID, id ID) []TableEffect {
	return []TableEffect{
		{ID: first, Kind: AskPoint, Ref: id, Point: PointWork, At: workPoint},
		{ID: first + 1, Kind: AskPoint, Ref: id, Point: PointAlert, At: alertPoint},
		{ID: first + 2, Kind: AskPoint, Ref: id, Point: PointOutage, At: outagePoint},
	}
}

func with(e Entry, f func(*Entry)) Entry {
	f(&e)
	return e
}

// tableStep is one event of a sequence and the whole table and effect list StepTable answers it with.
type tableStep struct {
	event   TableEvent
	table   Table
	effects []TableEffect
}

// tableCase is one sequence from start: control names the fault in StepTable that the case fails on.
type tableCase struct {
	name    string
	control string
	start   Table
	steps   []tableStep
}

func TestStepTable(t *testing.T) {
	t.Parallel()
	for _, c := range tableCases() {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := c.start
			for i, st := range c.steps {
				given := cloneTable(s)
				got, effects := StepTable(DefaultLimits(), s, st.event)
				if !reflect.DeepEqual(s, given) {
					t.Fatalf("event %d (%s) changed the table StepTable was given; this case catches: %s", i+1, st.event.Kind, c.control)
				}
				if !reflect.DeepEqual(got, st.table) {
					t.Errorf("after event %d (%s) the table is\n%s\nwant\n%s\nthis case catches: %s", i+1, st.event.Kind, encoded(got), encoded(st.table), c.control)
				}
				if !reflect.DeepEqual(effects, st.effects) {
					t.Errorf("event %d (%s) emitted\n%s\nwant\n%s\nthis case catches: %s", i+1, st.event.Kind, encoded(effects), encoded(st.effects), c.control)
				}
				s = st.table
			}
		})
	}
}

func tableCases() []tableCase {
	hi := highest(task)
	open := Table{Entries: []Entry{entryAt(task)}, Highest: hi, LastEffect: 3}
	ended := Table{Highest: hi, LastEffect: 3}
	other := ID{Kind: "step", Subject: issue, Episode: 4}
	lower := ID{Kind: "step", Subject: issue, Episode: 2}
	notice := ID{Kind: "notice", Subject: issue, Episode: 1}
	due := with(entryAt(task), func(e *Entry) { e.WorkDue = true })
	told := with(due, func(e *Entry) { e.OwnerTold = true })
	return []tableCase{
		{
			name:    "an open makes one entry with its points, asks for each point and raises its Highest",
			control: "an open that makes no entry, computes a point from another limit, or leaves its Highest",
			steps:   []tableStep{{opening(task), open, asks(1, task)}},
		},
		{
			name:    "an open at or below its Highest makes nothing, also once its entry ended",
			control: "an open that makes a second entry of one episode, or opens again an episode that ended or a lower one",
			start:   open,
			steps: []tableStep{
				{OpenEvent(5_000, deliver(task)), open, nil},
				{closing(6_000, task, "delivered"), ended, nil},
				{OpenEvent(7_000, deliver(task)), ended, nil},
				{OpenEvent(8_000, deliver(lower)), ended, nil},
			},
		},
		{
			name:    "a close or moot of an episode never opened is refused, and one at or below its Highest with no entry is late",
			control: "a close of an episode never opened that the table takes or ignores, or a late one it refuses",
			start:   open,
			steps: []tableStep{
				{closing(6_000, other, "delivered"), Table{Entries: open.Entries, Highest: hi, LastEffect: 4},
					[]TableEffect{{ID: 4, Kind: RefuseEnd, Ref: other}}},
				{mooting(7_000, lower, core.Backlog), Table{Entries: open.Entries, Highest: hi, LastEffect: 4}, nil},
				{closing(8_000, notice, "told"), Table{Entries: open.Entries, Highest: hi, LastEffect: 5},
					[]TableEffect{{ID: 5, Kind: "refuse_close", Ref: notice}}},
			},
		},
		{
			name:    "a notice's close is refused and no other event ends it, so it ends only by withdrawal",
			control: "a notice close that prunes it, or an event the table does not take that ends it",
			start:   Table{Entries: []Entry{entryAt(notice)}, Highest: highest(notice), LastEffect: 3},
			steps: []tableStep{
				{closing(2_000, notice, "published"),
					Table{Entries: []Entry{entryAt(notice)}, Highest: highest(notice), LastEffect: 4},
					[]TableEffect{{ID: 4, Kind: "refuse_close", Ref: notice}}},
				{TableEvent{Kind: "publish_result", At: 2_500, Ref: notice},
					Table{Entries: []Entry{entryAt(notice)}, Highest: highest(notice), LastEffect: 4}, nil},
				{TableEvent{Kind: "notice_carried", At: 3_000, Ref: notice},
					Table{Entries: []Entry{entryAt(notice)}, Highest: highest(notice), LastEffect: 4}, nil},
			},
		},
		{
			name:    "notice can end by withdrawal",
			control: "a notice withdrawal that is refused or ignored",
			start:   Table{Entries: []Entry{entryAt(notice)}, Highest: highest(notice), LastEffect: 3},
			steps: []tableStep{
				{mooting(2_000, notice, core.RunEnd), Table{Highest: highest(notice), LastEffect: 3}, nil},
			},
		},
		{
			name:    "a moot ends its entry only when a withdrawing event made it, and a late close changes nothing",
			control: "a moot whose By is no withdrawing event that ends the entry, or a late close that changes the table",
			start:   open,
			steps: []tableStep{
				{mooting(6_000, task, "the reviewer answered"), Table{Entries: open.Entries, Highest: hi, LastEffect: 4},
					[]TableEffect{{ID: 4, Kind: RefuseMoot, Ref: task}}},
				{mooting(7_000, task, core.Backlog), Table{Highest: hi, LastEffect: 4}, nil},
				{closing(8_000, task, "delivered"), Table{Highest: hi, LastEffect: 4}, nil},
			},
		},
		{
			name:    "the work point goes to the core first, and its owner check tells the owner once",
			control: "a work point that tells the owner itself, early, twice, or not at all",
			start:   open,
			steps: []tableStep{
				{PointEvent(workPoint-1, task, PointWork), open, nil},
				{OwnerCheckEvent(workPoint-1, task), open, nil},
				{PointEvent(workPoint, task, PointWork), Table{Entries: []Entry{due}, Highest: hi, LastEffect: 4},
					[]TableEffect{{ID: 4, Kind: AtWorkPoint, Ref: task}}},
				{PointEvent(workPoint+5, task, PointWork), Table{Entries: []Entry{due}, Highest: hi, LastEffect: 4}, nil},
				{OwnerCheckEvent(workPoint+5, task), Table{Entries: []Entry{told}, Highest: hi, LastEffect: 5},
					[]TableEffect{{ID: 5, Kind: OwnerNotice, Ref: task, To: architect}}},
				{OwnerCheckEvent(workPoint+6, task), Table{Entries: []Entry{told}, Highest: hi, LastEffect: 5}, nil},
			},
		},
		{
			name:    "an entry its core closes at the work point leaves its owner untold",
			control: "an owner check that tells the owner of an entry that ended",
			start:   open,
			steps: []tableStep{
				{PointEvent(workPoint, task, PointWork), Table{Entries: []Entry{due}, Highest: hi, LastEffect: 4},
					[]TableEffect{{ID: 4, Kind: AtWorkPoint, Ref: task}}},
				{closing(workPoint, task, "delivered"), Table{Highest: hi, LastEffect: 4}, nil},
				{OwnerCheckEvent(workPoint, task), Table{Highest: hi, LastEffect: 4}, nil},
			},
		},
		{
			name:    "the alert point alerts the issue once, and tells no agent",
			control: "an alert point that alerts nobody, alerts twice, alerts early, names a recipient or tells the controller",
			start:   open,
			steps: []tableStep{
				{PointEvent(alertPoint-1, task, PointAlert), open, nil},
				{PointEvent(alertPoint+20_000, task, PointAlert),
					Table{Entries: []Entry{with(entryAt(task), func(e *Entry) { e.Alerted = true })}, Highest: hi, LastEffect: 4},
					[]TableEffect{{ID: 4, Kind: IssueAlert, Ref: task}}},
				{PointEvent(alertPoint+30_000, task, PointAlert),
					Table{Entries: []Entry{with(entryAt(task), func(e *Entry) { e.Alerted = true })}, Highest: hi, LastEffect: 4}, nil},
			},
		},
		{
			name:    "the alert point alerts an obligation whose owner was told, whatever the owner read",
			control: "an alert point that skips an obligation whose owner a turn told",
			start:   open,
			steps: []tableStep{
				{PointEvent(workPoint, task, PointWork), Table{Entries: []Entry{due}, Highest: hi, LastEffect: 4},
					[]TableEffect{{ID: 4, Kind: AtWorkPoint, Ref: task}}},
				{OwnerCheckEvent(workPoint, task), Table{Entries: []Entry{told}, Highest: hi, LastEffect: 5},
					[]TableEffect{{ID: 5, Kind: OwnerNotice, Ref: task, To: architect}}},
				{PointEvent(alertPoint, task, PointAlert),
					Table{Entries: []Entry{with(told, func(e *Entry) { e.Alerted = true })}, Highest: hi, LastEffect: 6},
					[]TableEffect{{ID: 6, Kind: IssueAlert, Ref: task}}},
			},
		},
		{
			name:    "a point event of the controller's old word does nothing",
			control: "a point of 0d2156a2's controller point that still tells the controller",
			start:   open,
			steps:   []tableStep{{PointEvent(alertPoint, task, "controller"), open, nil}},
		},
		{
			name:    "an event the table does not take changes nothing, also after the owner was told",
			control: "an event the table does not take that ends an entry, told or not",
			start:   open,
			steps: []tableStep{
				{TableEvent{Kind: "notice_carried", At: 2_000, Ref: task}, open, nil},
				{PointEvent(workPoint, task, PointWork), Table{Entries: []Entry{due}, Highest: hi, LastEffect: 4},
					[]TableEffect{{ID: 4, Kind: AtWorkPoint, Ref: task}}},
				{OwnerCheckEvent(workPoint, task), Table{Entries: []Entry{told}, Highest: hi, LastEffect: 5},
					[]TableEffect{{ID: 5, Kind: OwnerNotice, Ref: task, To: architect}}},
				{TableEvent{Kind: "notice_carried", At: workPoint + 60_000, Ref: task},
					Table{Entries: []Entry{told}, Highest: hi, LastEffect: 5}, nil},
			},
		},
		{
			name:    "a restart reaches no table: an event of that word keeps every entry",
			control: "an event of a restart's word that drops or changes an entry",
			start:   open,
			steps:   []tableStep{{TableEvent{Kind: "restart", At: 9_000}, open, nil}},
		},
		{
			name:    "a point of an entry that ended does nothing",
			control: "a point that acts on an entry that ended",
			start:   ended,
			steps:   []tableStep{{PointEvent(outagePoint, task, PointOutage), ended, nil}},
		},
		outageCase(other),
		{
			name:    "the outage item count skips zero when it wraps",
			control: "an outage item numbered 0, which names none, or a join that takes the issue's id",
			start:   Table{Entries: open.Entries, Highest: hi, LastEffect: 3, Outage: OutageRow{LastItem: -1, LastEffect: 20}},
			steps: []tableStep{
				{PointEvent(outagePoint, task, PointOutage),
					Table{Entries: []Entry{with(entryAt(task), func(e *Entry) { e.Outage = 1 })}, Highest: hi, LastEffect: 3,
						Outage: OutageRow{Item: 1, LastItem: 1, Members: []ID{task}, LastEffect: 21}},
					[]TableEffect{{ID: 21, Kind: OutageJoin, Ref: task, Item: 1}}},
			},
		},
		untilCase(),
		{
			name:    "an open with no bound a core names and no Until is refused and makes no entry",
			control: "an open of an invalid work limit that makes an entry",
			start:   open,
			steps: []tableStep{
				{OpenEvent(2_000, core.Open{Kind: "wait", Subject: "w1", Episode: 1, Owner: architect}),
					Table{Entries: open.Entries, Highest: hi, LastEffect: 4},
					[]TableEffect{{ID: 4, Kind: RefuseOpen, Ref: ID{Kind: "wait", Subject: "w1", Episode: 1}}}},
				{OpenEvent(3_000, core.Open{Kind: "wait", Subject: "w2", Episode: 1, Owner: architect, WorkLimit: "a bound no core names"}),
					Table{Entries: open.Entries, Highest: hi, LastEffect: 5},
					[]TableEffect{{ID: 5, Kind: RefuseOpen, Ref: ID{Kind: "wait", Subject: "w2", Episode: 1}}}},
			},
		},
	}
}

// outageCase: two entries join outage item 1 at their outage points, each appended to its members;
// the item ends when its last member ends, and a later outage point opens item 2. The outage effects
// take the outage row's ids, and the issue's counter stays where it was.
func outageCase(other ID) tableCase {
	third := ID{Kind: "notice", Subject: issue, Episode: 9}
	hs := highest(other, third)
	one := with(entryAt(task), func(e *Entry) { e.Outage = 1 })
	two := with(entryAt(other), func(e *Entry) { e.Outage = 1 })
	return tableCase{
		name:    "each entry open at its outage point joins the open outage item, which ends when none of it is open",
		control: "an outage item that ends while an entry of it is open, an entry that misses its item or its members, or an outage effect of the issue's id",
		start:   Table{Entries: []Entry{entryAt(task), entryAt(other), entryAt(third)}, Highest: hs, LastEffect: 9, Outage: OutageRow{LastEffect: 40}},
		steps: []tableStep{
			{PointEvent(outagePoint, task, PointOutage),
				Table{Entries: []Entry{one, entryAt(other), entryAt(third)}, Highest: hs, LastEffect: 9,
					Outage: OutageRow{Item: 1, LastItem: 1, Members: []ID{task}, LastEffect: 41}},
				[]TableEffect{{ID: 41, Kind: OutageJoin, Ref: task, Item: 1}}},
			{PointEvent(outagePoint+1, other, PointOutage),
				Table{Entries: []Entry{one, two, entryAt(third)}, Highest: hs, LastEffect: 9,
					Outage: OutageRow{Item: 1, LastItem: 1, Members: []ID{task, other}, LastEffect: 42}},
				[]TableEffect{{ID: 42, Kind: OutageJoin, Ref: other, Item: 1}}},
			{closing(outagePoint+2, task, "delivered"),
				Table{Entries: []Entry{two, entryAt(third)}, Highest: hs, LastEffect: 9,
					Outage: OutageRow{Item: 1, LastItem: 1, Members: []ID{other}, LastEffect: 42}}, nil},
			{mooting(outagePoint+3, other, core.EntrySuperseded),
				Table{Entries: []Entry{entryAt(third)}, Highest: hs, LastEffect: 9, Outage: OutageRow{LastItem: 1, LastEffect: 43}},
				[]TableEffect{{ID: 43, Kind: OutageEnd, Item: 1}}},
			{PointEvent(outagePoint+4, third, PointOutage),
				Table{Entries: []Entry{with(entryAt(third), func(e *Entry) { e.Outage = 2 })}, Highest: hs, LastEffect: 9,
					Outage: OutageRow{Item: 2, LastItem: 2, Members: []ID{third}, LastEffect: 44}},
				[]TableEffect{{ID: 44, Kind: OutageJoin, Ref: third, Item: 2}}},
		},
	}
}

// The issues of a project share its one outage row: an entry joins the item another issue's entry
// opened, the end of an entry leaves the item open while another issue's member is in it, and the end
// of its last member, of any issue, ends it. Each issue's effects take its own counter, so the ids of
// two issues repeat, while the outage effects take the row's and stay unique in the project. Each
// step starts from its issue's table beside the row the step before left.
func TestTheIssuesShareTheOutageRow(t *testing.T) {
	t.Parallel()
	foreign := ID{Kind: "step", Subject: "LEG-8/a", Episode: 1}
	mine, theirs := highest(task), highest(foreign)
	joined := func(id ID, item int64) Entry { return with(entryAt(id), func(e *Entry) { e.Outage = item }) }
	tables := map[string]Table{
		issue:   {Entries: []Entry{entryAt(task)}, Highest: mine, LastEffect: 3},
		"LEG-8": {Entries: []Entry{entryAt(foreign)}, Highest: theirs, LastEffect: 3},
	}
	row := OutageRow{LastItem: 4, LastEffect: 7}
	for i, st := range []struct {
		name    string
		issue   string
		event   TableEvent
		table   Table
		effects []TableEffect
	}{
		{"LEG-8's entry opens item 5", "LEG-8", PointEvent(outagePoint, foreign, PointOutage),
			Table{Entries: []Entry{joined(foreign, 5)}, Highest: theirs, LastEffect: 3,
				Outage: OutageRow{Item: 5, LastItem: 5, Members: []ID{foreign}, LastEffect: 8}},
			[]TableEffect{{ID: 8, Kind: OutageJoin, Ref: foreign, Item: 5}}},
		{"LEG-7's entry joins the item LEG-8 holds", issue, PointEvent(outagePoint+1, task, PointOutage),
			Table{Entries: []Entry{joined(task, 5)}, Highest: mine, LastEffect: 3,
				Outage: OutageRow{Item: 5, LastItem: 5, Members: []ID{foreign, task}, LastEffect: 9}},
			[]TableEffect{{ID: 9, Kind: OutageJoin, Ref: task, Item: 5}}},
		{"LEG-7's alert takes LEG-7's id, which LEG-8's next alert takes too", issue, PointEvent(alertPoint+30_000, task, PointAlert),
			Table{Entries: []Entry{with(joined(task, 5), func(e *Entry) { e.Alerted = true })}, Highest: mine, LastEffect: 4,
				Outage: OutageRow{Item: 5, LastItem: 5, Members: []ID{foreign, task}, LastEffect: 9}},
			[]TableEffect{{ID: 4, Kind: IssueAlert, Ref: task}}},
		{"LEG-8's alert takes LEG-8's id", "LEG-8", PointEvent(alertPoint+30_000, foreign, PointAlert),
			Table{Entries: []Entry{with(joined(foreign, 5), func(e *Entry) { e.Alerted = true })}, Highest: theirs, LastEffect: 4,
				Outage: OutageRow{Item: 5, LastItem: 5, Members: []ID{foreign, task}, LastEffect: 9}},
			[]TableEffect{{ID: 4, Kind: IssueAlert, Ref: foreign}}},
		{"LEG-8's entry ends and the item stays open for LEG-7's", "LEG-8", closing(outagePoint+2, foreign, "delivered"),
			Table{Highest: theirs, LastEffect: 4, Outage: OutageRow{Item: 5, LastItem: 5, Members: []ID{task}, LastEffect: 9}}, nil},
		{"LEG-7's entry, the last member, ends and the item ends", issue, mooting(outagePoint+3, task, core.EntrySuperseded),
			Table{Highest: mine, LastEffect: 4, Outage: OutageRow{LastItem: 5, LastEffect: 10}},
			[]TableEffect{{ID: 10, Kind: OutageEnd, Item: 5}}},
	} {
		start := tables[st.issue]
		start.Outage = row
		given := cloneTable(start)
		got, effects := StepTable(DefaultLimits(), start, st.event)
		if !reflect.DeepEqual(start, given) {
			t.Fatalf("step %d (%s) changed the table StepTable was given", i+1, st.name)
		}
		if !reflect.DeepEqual(got, st.table) {
			t.Errorf("after step %d (%s) the table is\n%s\nwant\n%s", i+1, st.name, encoded(got), encoded(st.table))
		}
		if !reflect.DeepEqual(effects, st.effects) {
			t.Errorf("step %d (%s) emitted\n%s\nwant\n%s", i+1, st.name, encoded(effects), encoded(st.effects))
		}
		row = st.table.Outage
		st.table.Outage = OutageRow{}
		tables[st.issue] = st.table
	}
}

// untilCase: a declared wait names the time its work limit ends; its work point is that time, and
// its other points count from it as from any work point.
func untilCase() tableCase {
	wait := ID{Kind: "wait", Subject: "w1", Episode: 1}
	const until core.Time = 50_000
	return tableCase{
		name:    "an open with Until has its work point at Until, whatever its bound",
		control: "an open that reads its bound's limit while it names Until",
		steps: []tableStep{
			{OpenEvent(opened, core.Open{Kind: wait.Kind, Subject: wait.Subject, Episode: wait.Episode, Owner: architect, WorkLimit: core.DeliverBound, Until: until}),
				Table{Entries: []Entry{{
					ID: wait, Owner: architect, Created: opened,
					WorkPoint: until, AlertPoint: until + 1_900_000 - 20_000, OutagePoint: until + 1_900_000 - 10_000, Deadline: until + 1_900_000,
				}}, Highest: highest(wait), LastEffect: 3},
				[]TableEffect{
					{ID: 1, Kind: AskPoint, Ref: wait, Point: PointWork, At: until},
					{ID: 2, Kind: AskPoint, Ref: wait, Point: PointAlert, At: until + 1_900_000 - 20_000},
					{ID: 3, Kind: AskPoint, Ref: wait, Point: PointOutage, At: until + 1_900_000 - 10_000},
				}},
		},
	}
}

func TestCloseRequiresKindSpecificOutcome(t *testing.T) {
	kinds := map[string][]core.Outcome{
		"start": {"started"}, "deliver": {},
		"step": {"delivered", "advanced"},
		"wait": {},
		"save": {}, "notice": {}, "unknown": {},
	}
	outcomes := []core.Outcome{"started", "delivered", "advanced", "woken", "task", "news", "new_wait", "saved", "", "published"}
	for kind, valid := range kinds {
		for _, outcome := range outcomes {
			id := ID{Kind: kind, Subject: "issue", Episode: 1}
			before := Table{Entries: []Entry{entryAt(id)}, Highest: highest(id), LastEffect: 3}
			got, effects := StepTable(DefaultLimits(), before, closing(2000, id, outcome))
			want := Table{Highest: highest(id), LastEffect: 3}
			var wantEffects []TableEffect
			if !slices.Contains(valid, outcome) {
				want = Table{Entries: before.Entries, Highest: before.Highest, LastEffect: 4}
				wantEffects = []TableEffect{{ID: 4, Kind: "refuse_close", Ref: id}}
			}
			if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(effects, wantEffects) {
				t.Errorf("kind %q outcome %q: got %s / %s, want %s / %s", kind, outcome,
					encoded(got), encoded(effects), encoded(want), encoded(wantEffects))
			}
		}
	}
}
func TestEachBoundNamesItsWorkLimit(t *testing.T) {
	t.Parallel()
	l := Limits{Runner: 1, Turn: 2, Start: 3, WorkStart: 40, WorkDeliver: 50}
	for _, c := range []struct {
		bound core.Bound
		want  core.Time
		named bool
	}{
		{core.StartBound, 40, true},
		{core.DeliverBound, 50, true},
		{"notice", 0, false},
		{"", 0, false},
		{"a bound no core names", 0, false},
	} {
		if got, named := l.Work(c.bound); got != c.want || named != c.named {
			t.Errorf("Work(%q) = %d, %t, want %d, %t", c.bound, got, named, c.want, c.named)
		}
	}
}

// R7, version of 2026-12-19: with r 10 s, n 1 min and s 1 h, the escalation budget
// P = s/2 + n + 4r is 31 min 40 s; it was s + 2n + 5r, 1 h 2 min 50 s, while a controller point told
// the controller.
func TestTheDefaultBudgetIsThirtyOneMinutesFortySeconds(t *testing.T) {
	t.Parallel()
	if got, want := DefaultLimits().Budget(), core.Time((31*60+40)*1000); got != want {
		t.Errorf("Budget() = %d ms, want %d ms", got, want)
	}
}

func cloneTable(t Table) Table {
	t.Entries = slices.Clone(t.Entries)
	t.Highest = slices.Clone(t.Highest)
	t.Outage.Members = slices.Clone(t.Outage.Members)
	return t
}

func encoded(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err.Error()
	}
	return string(b)
}
