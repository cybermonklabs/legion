package raw

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// A four-second Dispatch park is reversed without a leave or a new entry. A
// later gate registration proves the root's same generation still controls its
// member's children wait. This exercises leftAt through Build, not in isolation.
func TestAReversedDispatchParkKeepsTheRawMembersTreeLive(t *testing.T) {
	t.Parallel()
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile: jsonLines(
			bootLine,
			`{"time":"2001-03-05T09:45:00Z","level":"INFO","msg":"workflow: design gate registered","issue":"ACME-9","artifact":"art-9","version":1,"open":true,"changes_requested":false,"step":"spec","gated_steps":["spec"]}`,
		),
		RawEventsDir + "/ACME-9.jsonl": stateEvent("ACME-9", 1, "09:00:00", "todo", "", nil) +
			stateEvent("ACME-9", 2, "09:30:00", "backlog", "", nil) +
			stateEvent("ACME-9", 3, "09:30:04", "in_progress", "", nil),
		RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "09:55:00", "todo", "ACME-9", nil),
		RawEventsDir + "/ACME-2.jsonl": stateEvent("ACME-2", 1, "10:00:00", "backlog", "ACME-1", nil) +
			stateEvent("ACME-2", 2, "11:30:00", "done", "ACME-1", nil),
	})
	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	root := w.Issues["ACME-9"].Timeline
	if len(root.Entries) != 1 || len(root.Leaves) != 0 || len(root.Moves) != 0 || len(root.Segments) != 0 {
		t.Fatalf("fixture must retain one unworked generation with no daemon exit: %+v", root)
	}
	want := []window.Wait{{Kind: "children", Start: mustAt(t, "2001-03-05T10:00:00Z"),
		End: mustAt(t, "2001-03-05T11:30:00Z"), EndedBy: "child_done", On: []string{"ACME-2"}}}
	if got := w.Issues["ACME-1"].Timeline.Waits; !reflect.DeepEqual(got, want) {
		t.Errorf("member waits = %+v; want %+v", got, want)
	}
}

// The waiting root's own Dispatch park must follow leftAt, just like its tree's.
// With no daemon exit and active work in the same generation, its wait stays whole.
func TestAReversedDispatchParkKeepsTheWaitingRootLive(t *testing.T) {
	t.Parallel()
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile: jsonLines(
			bootLine,
			`{"time":"2001-03-05T09:45:00Z","level":"INFO","msg":"workflow: design gate registered","issue":"ACME-1","artifact":"art-1","version":1,"open":true,"changes_requested":false,"step":"spec","gated_steps":["spec"]}`,
		),
		RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "09:00:00", "todo", "", nil) +
			stateEvent("ACME-1", 2, "10:30:00", "backlog", "", nil) +
			stateEvent("ACME-1", 3, "10:30:04", "in_progress", "", nil),
		RawEventsDir + "/ACME-2.jsonl": stateEvent("ACME-2", 1, "10:00:00", "backlog", "ACME-1", nil) +
			stateEvent("ACME-2", 2, "11:30:00", "done", "ACME-1", nil),
	})
	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	root := w.Issues["ACME-1"].Timeline
	if len(root.Entries) != 1 || root.Entries[0].Tree != "ACME-1" ||
		len(root.Leaves) != 0 || len(root.Moves) != 0 || len(root.Segments) != 0 {
		t.Fatalf("fixture must retain one unworked root generation with no daemon exit: %+v", root)
	}
	want := []window.Wait{{Kind: "children", Start: mustAt(t, "2001-03-05T10:00:00Z"),
		End: mustAt(t, "2001-03-05T11:30:00Z"), EndedBy: "child_done", On: []string{"ACME-2"}}}
	if got := root.Waits; !reflect.DeepEqual(got, want) {
		t.Errorf("root waits = %+v; want %+v", got, want)
	}
}
