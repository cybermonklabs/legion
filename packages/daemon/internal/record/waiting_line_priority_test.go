package record

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func openGate(root string, opened time.Time) TreeGate {
	approved := 1
	return TreeGate{Rows: map[DesignStep]DesignGate{DesignStepSpec: {Issue: root, Step: DesignStepSpec, LatestVersion: 1,
		ApprovedVersion: &approved, ApprovedMark: EventMark{Seq: 7, At: opened}, EverOpened: true}}}
}

func placesOf(places map[string]int) OrderPlace {
	return func(key string) (int, bool) {
		place, placed := places[key]
		return place, placed
	}
}

func TestLineByOrderOrdersTheWholeLineByDispatchsOrder(t *testing.T) {
	t.Parallel()
	base := time.Date(2026, 11, 24, 6, 0, 0, 0, time.UTC)
	opened, owedAt := base.Add(-3*time.Hour), base.Add(-time.Hour)
	treeRoot := withPriority(linePartIssue("LEGION-10", "LEGION-10", "in_progress", phase.Admitted, "M"), P1)
	child := withPriority(linePartIssue("LEGION-11", "LEGION-10", "todo", phase.Admitted, "N"), P0)
	parent := treeRoot.Key
	child.Parent = &parent
	returned := withPriority(linePartIssue("LEGION-20", "LEGION-20", "in_progress", phase.Implementing, "B"), P1)
	first := withPriority(linePartIssue("LEGION-30", "LEGION-30", "todo", phase.Admitted, "A"), P2)
	issues := []Issue{treeRoot, child, returned, first}
	facts := LineFacts{
		Lifecycles: map[string]treelifecycle.Lifecycle{
			"LEGION-10": {Tree: "LEGION-10", Authority: treelifecycle.AuthorityWorkflow},
			"LEGION-20": {Tree: "LEGION-20", Authority: treelifecycle.AuthorityWorkflow},
		},
		Gates:      map[string]TreeGate{"LEGION-10": openGate("LEGION-10", opened), "LEGION-20": openGate("LEGION-20", opened)},
		Owed:       map[string]OwedStart{"LEGION-20": {Issue: "LEGION-20", ID: 42, CreatedAt: owedAt}},
		ChildWaits: map[string]ChildWait{"LEGION-10": {Parent: "LEGION-10", Open: []OpenChild{{Key: "LEGION-11", Status: "todo", Released: true}}}},
	}
	slots := []Slot{{Issue: "LEGION-10", Index: 0, AdmittedAt: opened}}

	line, _ := Waiting(issues, slots, facts)
	if got, want := keysOf(WaitingIssues(line)), []string{"LEGION-20", "LEGION-11", "LEGION-30"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Waiting = %v, want age order then key order %v", got, want)
	}
	line = LineByOrder(line, placesOf(map[string]int{"LEGION-30": 0, "LEGION-11": 1, "LEGION-20": 3}))
	if got, want := keysOf(WaitingIssues(line)), []string{"LEGION-30", "LEGION-11", "LEGION-20"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ordered line = %v, want %v: the returned LEGION-20 at place 3 behind the new starts Dispatch's order puts "+
			"before it, since a free slot goes to the next eligible issue by committed rank (R58) and returned work goes "+
			"first only where that order does not tell two issues apart", got, want)
	}
	want := []struct {
		part  LinePart
		kind  LineKind
		place int
	}{
		{PartStarting, LineQueuedRoot, 1},
		{PartStarting, LineFirstPhase, 2},
		{PartReturned, LineReturning, 1},
	}
	for i, entry := range line {
		if w := want[i]; entry.Part != w.part || entry.Kind != w.kind || entry.PartPlace != w.place {
			t.Errorf("%s stands in part %v as %v, place %d; want part %v as %v, place %d",
				entry.Issue.Key, entry.Part, entry.Kind, entry.PartPlace, w.part, w.kind, w.place)
		}
	}
}

func TestLineByOrderPlacesTheOrderedFirstAndTheRestByPartAndCreation(t *testing.T) {
	t.Parallel()
	entry := func(key string, part LinePart) LineEntry { return LineEntry{Issue: Issue{Key: key}, Part: part} }
	line := []LineEntry{
		entry("LEGION-21", PartReturned),
		entry("LEGION-23", PartReturned),
		entry("LEGION-20", PartReturned),
		entry("LEGION-22", PartReturned),
		entry("LEGION-33", PartStarting),
		entry("LEGION-11", PartStarting),
		entry("LEGION-31", PartStarting),
		entry("LEGION-30", PartStarting),
	}
	place := placesOf(map[string]int{"LEGION-20": 0, "LEGION-30": 1, "LEGION-11": 2, "LEGION-21": 3})
	type stands struct {
		Key   string
		Part  LinePart
		Place int
	}
	var got []stands
	for _, ordered := range LineByOrder(line, place) {
		got = append(got, stands{ordered.Issue.Key, ordered.Part, ordered.PartPlace})
	}
	want := []stands{
		{"LEGION-20", PartReturned, 1},
		{"LEGION-30", PartStarting, 1},
		{"LEGION-11", PartStarting, 2},
		{"LEGION-21", PartReturned, 2},
		{"LEGION-23", PartReturned, 3},
		{"LEGION-22", PartReturned, 4},
		{"LEGION-31", PartStarting, 3},
		{"LEGION-33", PartStarting, 4},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("LineByOrder = %+v, want %+v: the whole line by Dispatch's places (R58), then what no place orders, the "+
			"returned part as it came before the starting issues by issue number", got, want)
	}
	for _, tc := range []struct {
		a, b   string
		before bool
	}{
		{"LEGION-30", "LEGION-11", true},
		{"LEGION-11", "LEGION-30", false},
		{"LEGION-21", "LEGION-11", false},
		{"LEGION-33", "LEGION-11", false},
		{"LEGION-11", "LEGION-33", true},
		{"LEGION-31", "LEGION-33", true},
		{"LEGION-33", "LEGION-31", false},
		{"LEGION-31", "LEGION-31", false},
	} {
		if got := OrderedBefore(tc.a, tc.b, place); got != tc.before {
			t.Errorf("OrderedBefore(%s, %s) = %t, want %t", tc.a, tc.b, got, tc.before)
		}
	}
}

// R58: a free slot goes to the next eligible issue by committed rank, or creation order without
// rank. With no order stored, and for each key the order does not place, the line goes by project
// and then issue number, which Dispatch takes from the project's counter as it creates the issue,
// never by the key's string: LEGION-9 before LEGION-10. A key that is not <project>-<number> is a
// fault and comes after every numbered key.
func TestTheLineOrdersWhatNoOrderPlacesByIssueNumber(t *testing.T) {
	t.Parallel()
	entry := func(key string) LineEntry { return LineEntry{Issue: Issue{Key: key}, Part: PartStarting} }
	line := []LineEntry{entry("LEGION-100"), entry("legion-7"), entry("LEGION-10"), entry("OTHER-2"), entry("LEGION-9"), entry("LEGION-11")}
	for _, tc := range []struct {
		name   string
		places map[string]int
		want   []string
	}{
		{"no order stored", map[string]int{}, []string{"LEGION-9", "LEGION-10", "LEGION-11", "LEGION-100", "OTHER-2", "legion-7"}},
		{"an order that places one key", map[string]int{"LEGION-100": 0}, []string{"LEGION-100", "LEGION-9", "LEGION-10", "LEGION-11", "OTHER-2", "legion-7"}},
	} {
		if got := keysOf(WaitingIssues(LineByOrder(line, placesOf(tc.places)))); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s: the starting part of the line = %v, want %v: the placed keys first, then project and issue number, Dispatch's creation order (R58), not the keys' string order, and a key of no number last",
				tc.name, got, tc.want)
		}
	}
	for _, tc := range []struct {
		a, b   string
		before bool
	}{
		{"LEGION-9", "LEGION-10", true},
		{"LEGION-10", "LEGION-9", false},
		{"legion-7", "LEGION-100", false},
		{"LEGION-100", "legion-7", true},
	} {
		if got := OrderedBefore(tc.a, tc.b, placesOf(nil)); got != tc.before {
			t.Errorf("OrderedBefore(%s, %s) with no order = %t, want %t", tc.a, tc.b, got, tc.before)
		}
	}
}

func TestTheActiveStatusesAreTheOnesDispatchsOrderCountsStarted(t *testing.T) {
	t.Parallel()
	for status, active := range map[string]bool{
		"in_progress": true, "testing": true, "needs_review": true, "retro": true,
		"todo": false, "backlog": false, "icebox": false, "triage": false, "done": false, "": false,
	} {
		if got := ActiveStatus(status); got != active {
			t.Errorf("ActiveStatus(%q) = %t, want %t: an active entry is one Dispatch shows started, the set its committed order counts "+
				"active (deliveryrank's Standing.Active: not todo and none of done, triage, icebox and backlog); a parked, backlogged or "+
				"done issue is none, so neither it nor the source of an outside take is admitted as one", status, got, active)
		}
	}
}
