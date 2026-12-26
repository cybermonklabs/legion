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

func TestLineByOrderOrdersTheStartingPartOfTheLineByDispatchsOrder(t *testing.T) {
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
	line = LineByOrder(line, placesOf(map[string]int{"LEGION-30": 0, "LEGION-11": 1, "LEGION-20": 2}))
	if got, want := keysOf(WaitingIssues(line)), []string{"LEGION-20", "LEGION-30", "LEGION-11"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("ordered line = %v, want the returned issue first and the starting part in Dispatch's order %v", got, want)
	}
	want := []struct {
		part  LinePart
		kind  LineKind
		place int
	}{
		{PartReturned, LineReturning, 1},
		{PartStarting, LineQueuedRoot, 1},
		{PartStarting, LineFirstPhase, 2},
	}
	for i, entry := range line {
		if w := want[i]; entry.Part != w.part || entry.Kind != w.kind || entry.PartPlace != w.place {
			t.Errorf("%s stands in part %v as %v, place %d; want part %v as %v, place %d",
				entry.Issue.Key, entry.Part, entry.Kind, entry.PartPlace, w.part, w.kind, w.place)
		}
	}
}

func TestLineByOrderPlacesTheOrderedFirstAndTheRestByKey(t *testing.T) {
	t.Parallel()
	entry := func(key string, part LinePart) LineEntry { return LineEntry{Issue: Issue{Key: key}, Part: part} }
	line := []LineEntry{
		entry("LEGION-21", PartReturned),
		entry("LEGION-20", PartReturned),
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
		{"LEGION-21", PartReturned, 1},
		{"LEGION-20", PartReturned, 2},
		{"LEGION-30", PartStarting, 1},
		{"LEGION-11", PartStarting, 2},
		{"LEGION-31", PartStarting, 3},
		{"LEGION-33", PartStarting, 4},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("LineByOrder = %+v, want %+v: the returned part as it came, then the starting issues Dispatch's order places, by place, then the rest by key", got, want)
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
