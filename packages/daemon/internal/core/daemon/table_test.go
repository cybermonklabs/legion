package daemon

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/core"
)

const (
	issue     = "LEG-7"
	architect = "LEG-1/architect"
)

const opened core.Time = 1_000

var task = ID{Kind: "step", Subject: issue, Episode: 3}

func deliver(id ID) core.Open {
	return core.Open{Kind: id.Kind, Subject: id.Subject, Episode: id.Episode, Owner: architect}
}

func opening(id ID) TableEvent { return OpenEvent(opened, deliver(id)) }

func closing(at core.Time, id ID, outcome core.Outcome) TableEvent {
	return CloseEvent(at, core.Close{Kind: id.Kind, Subject: id.Subject, Episode: id.Episode, Outcome: outcome})
}

func mooting(at core.Time, id ID, by core.Withdrawal) TableEvent {
	return MootEvent(at, core.Moot{Kind: id.Kind, Subject: id.Subject, Episode: id.Episode, By: by})
}

func entryAt(id ID) Entry {
	return Entry{ID: id, Owner: architect, Created: opened}
}

func highest(ids ...ID) []Highest {
	var hs []Highest
	for _, id := range ids {
		hs = append(hs, Highest{Kind: id.Kind, Subject: id.Subject, Episode: id.Episode})
	}
	return hs
}

type tableStep struct {
	event   TableEvent
	table   Table
	effects []TableEffect
}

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
				got, effects := StepTable(s, st.event)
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
	open := Table{Entries: []Entry{entryAt(task)}, Highest: hi}
	ended := Table{Highest: hi}
	other := ID{Kind: "step", Subject: issue, Episode: 4}
	lower := ID{Kind: "step", Subject: issue, Episode: 2}
	notice := ID{Kind: "notice", Subject: issue, Episode: 1}
	return []tableCase{
		{
			name:    "an open makes one entry with its owner and creation time, raises its Highest and asks for no point",
			control: "an open that makes no entry, asks the runner for a point, or leaves its Highest",
			steps:   []tableStep{{opening(task), open, nil}},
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
				{closing(6_000, other, "delivered"), Table{Entries: open.Entries, Highest: hi, LastEffect: 1},
					[]TableEffect{{ID: 1, Kind: RefuseEnd, Ref: other}}},
				{mooting(7_000, lower, core.Backlog), Table{Entries: open.Entries, Highest: hi, LastEffect: 1}, nil},
				{closing(8_000, notice, "told"), Table{Entries: open.Entries, Highest: hi, LastEffect: 2},
					[]TableEffect{{ID: 2, Kind: RefuseClose, Ref: notice}}},
			},
		},
		{
			name:    "a notice's close is refused and no other event ends it, so it ends only by withdrawal",
			control: "a notice close that prunes it, or an event the table does not take that ends it",
			start:   Table{Entries: []Entry{entryAt(notice)}, Highest: highest(notice), LastEffect: 3},
			steps: []tableStep{
				{closing(2_000, notice, "published"),
					Table{Entries: []Entry{entryAt(notice)}, Highest: highest(notice), LastEffect: 4},
					[]TableEffect{{ID: 4, Kind: RefuseClose, Ref: notice}}},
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
				{mooting(6_000, task, "the reviewer answered"), Table{Entries: open.Entries, Highest: hi, LastEffect: 1},
					[]TableEffect{{ID: 1, Kind: RefuseMoot, Ref: task}}},
				{mooting(7_000, task, core.Backlog), Table{Highest: hi, LastEffect: 1}, nil},
				{closing(8_000, task, "delivered"), Table{Highest: hi, LastEffect: 1}, nil},
			},
		},
		{
			name:    "a point of an obligation with no Until does nothing, whatever its name or time",
			control: "a point that tells the owner, alerts the issue, joins an outage or wakes a core of an obligation that asked for none",
			start:   open,
			steps: []tableStep{
				{PointEvent(opened+120_000, task, "work"), open, nil},
				{PointEvent(opened+1_880_000, task, "alert"), open, nil},
				{PointEvent(opened+1_890_000, task, "outage"), open, nil},
				{PointEvent(opened+1_890_000, task, "controller"), open, nil},
				{PointEvent(opened+86_400_000, task, PointUntil), open, nil},
			},
		},
		{
			name:    "an event the table does not take changes nothing",
			control: "an event the table does not take that ends or changes an entry",
			start:   open,
			steps: []tableStep{
				{TableEvent{Kind: "notice_carried", At: 2_000, Ref: task}, open, nil},
				{TableEvent{Kind: "owner_check", At: 2_000, Ref: task}, open, nil},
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
			steps:   []tableStep{{PointEvent(opened+86_400_000, task, PointUntil), ended, nil}},
		},
		untilCase(),
	}
}

func untilCase() tableCase {
	wait := ID{Kind: "wait", Subject: "w1", Episode: 1}
	const until core.Time = 50_000
	entry := Entry{ID: wait, Owner: architect, Created: opened, Until: until}
	held := Table{Entries: []Entry{entry}, Highest: highest(wait), LastEffect: 1}
	return tableCase{
		name:    "an open with Until asks its one point at Until, which wakes it there and not before",
		control: "an open with Until that asks for another point or none, or a wake before Until",
		steps: []tableStep{
			{OpenEvent(opened, core.Open{Kind: wait.Kind, Subject: wait.Subject, Episode: wait.Episode, Owner: architect, Until: until}),
				held, []TableEffect{{ID: 1, Kind: AskPoint, Ref: wait, Point: PointUntil, At: until}}},
			{PointEvent(until-1, wait, PointUntil), held, nil},
			{PointEvent(until, wait, "work"), held, nil},
			{PointEvent(until, wait, PointUntil), Table{Entries: []Entry{entry}, Highest: highest(wait), LastEffect: 2},
				[]TableEffect{{ID: 2, Kind: Wake, Ref: wait}}},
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
			got, effects := StepTable(before, closing(2000, id, outcome))
			want := Table{Highest: highest(id), LastEffect: 3}
			var wantEffects []TableEffect
			if !slices.Contains(valid, outcome) {
				want = Table{Entries: before.Entries, Highest: before.Highest, LastEffect: 4}
				wantEffects = []TableEffect{{ID: 4, Kind: RefuseClose, Ref: id}}
			}
			if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(effects, wantEffects) {
				t.Errorf("kind %q outcome %q: got %s / %s, want %s / %s", kind, outcome,
					encoded(got), encoded(effects), encoded(want), encoded(wantEffects))
			}
		}
	}
}

func cloneTable(t Table) Table {
	t.Entries = slices.Clone(t.Entries)
	t.Highest = slices.Clone(t.Highest)
	return t
}

func encoded(v any) string {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err.Error()
	}
	return string(b)
}
