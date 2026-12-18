package raw

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// This is the raw-reader counterpart of TestChildStatusAndWorkflowRecordDecideWhenTheParentStarts:
// Dispatch-only backlog and triage children hold a parent, but a daemon leave proves a parked
// record even when admission predates the reach. A leave during the wait ends it at that line.
func TestChildStatusAndDaemonRecordDecideTheRawChildrenWait(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, status, tree, leave, end string
		wait                           bool
	}{
		{name: "done", status: "done"},
		{name: "icebox", status: "icebox"},
		{name: "unrecorded backlog", status: "backlog", wait: true, end: "11:30:00"},
		{name: "unrecorded triage", status: "triage", wait: true, end: "11:30:00"},
		{name: "live recorded backlog", status: "backlog", tree: "ACME-1", wait: true, end: "11:30:00"},
		{name: "live recorded triage", status: "triage", tree: "ACME-1", wait: true, end: "11:30:00"},
		{name: "parked backlog without entry", status: "backlog", leave: "09:30:00"},
		{name: "parked triage without entry", status: "triage", leave: "09:30:00"},
		{name: "backlog leaves during wait without entry", status: "backlog", leave: "11:00:00", wait: true, end: "11:00:00"},
		{name: "triage leaves during wait without entry", status: "triage", leave: "11:00:00", wait: true, end: "11:00:00"},
		{name: "recorded parked backlog", status: "backlog", tree: "ACME-1", leave: "11:00:00", wait: true, end: "11:00:00"},
		{name: "recorded parked triage", status: "triage", tree: "ACME-1", leave: "11:00:00", wait: true, end: "11:00:00"},
		{name: "parked member at todo", status: "todo", tree: "ACME-1", leave: "11:00:00", wait: true, end: "11:30:00"},
		{name: "parked member at unknown status", status: "custom", tree: "ACME-1", leave: "11:00:00", wait: true, end: "11:30:00"},
		{name: "parked own tree at todo", status: "todo", tree: "ACME-2", leave: "11:00:00", wait: true, end: "11:00:00"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			lines := []string{
				bootLine,
				`{"time":"2001-03-05T10:00:00Z","level":"INFO","msg":"workflow: design gate registered","issue":"ACME-1","artifact":"art-1","version":1,"open":true,"changes_requested":false,"step":"spec","gated_steps":["spec"]}`,
			}
			if row.tree != "" {
				lines = append(lines, fmt.Sprintf(`{"time":"2001-03-05T09:10:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-2","tree":%q,"from":"admitted","to":"planning","trigger":"gate_opened","status":"in_progress"}`, row.tree))
			}
			if row.leave != "" {
				lines = append(lines, fmt.Sprintf(`{"time":"2001-03-05T%sZ","level":"INFO","msg":"workflow: issue left the workflow","issue":"ACME-2","tree":"ACME-1","status":"backlog"}`, row.leave))
			}
			dir := writeRawDir(t, shortWindow(t), map[string]string{
				RawLogFile:                     jsonLines(lines...),
				RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "09:00:00", "todo", "", nil),
				RawEventsDir + "/ACME-2.jsonl": stateEvent("ACME-2", 1, "09:10:00", row.status, "ACME-1", nil) +
					stateEvent("ACME-2", 2, "11:30:00", "done", "ACME-1", nil),
			})
			w, err := Build(dir, BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			child := w.Issues["ACME-2"].Timeline
			if row.tree == "" && len(child.Entries) != 0 {
				t.Fatalf("fixture has an admission entry: %+v", child.Entries)
			}
			if row.leave != "" && len(child.Leaves) != 1 {
				t.Fatalf("fixture lost its daemon leave: %+v", child.Leaves)
			}
			var want []window.Wait
			if row.wait {
				want = []window.Wait{{Kind: "children", Start: mustAt(t, "2001-03-05T10:00:00Z"),
					End: mustAt(t, "2001-03-05T"+row.end+"Z"), EndedBy: "child_done", On: []string{"ACME-2"}}}
			}
			if got := w.Issues["ACME-1"].Timeline.Waits; !reflect.DeepEqual(got, want) {
				t.Errorf("parent waits = %+v; want %+v", got, want)
			}
		})
	}
}

// Both notices explicitly name the issue's own tree before any phase move does. Its former
// root has already left; that exit must not erase the real children wait under its own gate.
func TestWaitNoticesMoveAnEntryToItsOwnLiveTree(t *testing.T) {
	t.Parallel()
	for _, children := range []bool{true, false} {
		name := "person"
		if children {
			name = "children"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			notice := func(clock string) string {
				if children {
					return fmt.Sprintf(`{"time":"2001-03-05T%sZ","level":"INFO","msg":"admission: an issue waits for the Dispatch children under it","issue":"ACME-1","tree":"ACME-1","generation":1,"children":1}`, clock)
				}
				return fmt.Sprintf(`{"time":"2001-03-05T%sZ","level":"INFO","msg":"workflow: root waits on a person and keeps its admission slot","issue":"ACME-1","tree":"ACME-1","reason":"question q-1 is awaiting an answer","since_seq":1}`, clock)
			}
			dir := writeRawDir(t, shortWindow(t), map[string]string{
				RawLogFile: jsonLines(
					bootLine,
					`{"time":"2001-03-05T09:45:00Z","level":"INFO","msg":"workflow: issue left the workflow","issue":"ACME-9","tree":"ACME-9","status":"done"}`,
					`{"time":"2001-03-05T09:50:00Z","level":"INFO","msg":"workflow: design gate registered","issue":"ACME-1","artifact":"art-1","version":1,"open":true,"changes_requested":false,"step":"spec","gated_steps":["spec"]}`,
					notice("10:00:00"), notice("10:10:00"),
					`{"time":"2001-03-05T11:00:00Z","level":"INFO","msg":"workflow: design gate closed","issue":"ACME-1","artifact":"art-1","version":2,"event":"version"}`,
				),
				RawEventsDir + "/ACME-9.jsonl": stateEvent("ACME-9", 1, "09:00:00", "todo", "", nil) +
					stateEvent("ACME-9", 2, "09:45:00", "done", "", nil),
				RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "09:10:00", "todo", "ACME-9", nil),
				RawEventsDir + "/ACME-2.jsonl": stateEvent("ACME-2", 1, "09:20:00", "backlog", "ACME-1", nil),
			})
			w, err := Build(dir, BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			wantEntries := []window.Entry{{At: mustAt(t, "2001-03-05T09:10:00Z"), Tree: "ACME-9", Generation: 1,
				Trees: []window.TreeAt{{At: mustAt(t, "2001-03-05T10:00:00Z"), Tree: "ACME-1"}}}}
			in := w.Issues["ACME-1"].Timeline
			if !reflect.DeepEqual(in.Entries, wantEntries) {
				t.Errorf("Entries = %+v; want %+v", in.Entries, wantEntries)
			}
			var waits []window.Wait
			person := false
			for _, wait := range in.Waits {
				if wait.Kind == "children" {
					waits = append(waits, wait)
				}
				person = person || wait.Kind == "person"
			}
			wantWaits := []window.Wait{{Kind: "children", Start: mustAt(t, "2001-03-05T10:00:00Z"),
				End: mustAt(t, "2001-03-05T11:00:00Z"), EndedBy: "gate_closed", On: []string{"ACME-2"}, Told: children}}
			if !reflect.DeepEqual(waits, wantWaits) {
				t.Errorf("children waits = %+v; want %+v", waits, wantWaits)
			}
			if person != !children {
				t.Errorf("person wait present = %t; want %t", person, !children)
			}
		})
	}
}

func TestAnOldChildrenNoticeCannotRenameAReopenedGeneration(t *testing.T) {
	t.Parallel()
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile: jsonLines(
			bootLine,
			`{"time":"2001-03-05T09:20:00Z","level":"INFO","msg":"admission: an issue waits for the Dispatch children under it","issue":"ACME-1","tree":"ACME-9","generation":1,"children":1}`,
			`{"time":"2001-03-05T10:00:00Z","level":"INFO","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-9","status":"backlog"}`,
			`{"time":"2001-03-05T10:35:00Z","level":"INFO","msg":"admission: an issue waits for the Dispatch children under it","issue":"ACME-1","tree":"ACME-1","generation":2,"children":1}`,
			`{"time":"2001-03-05T10:40:00Z","level":"INFO","msg":"admission: an issue waits for the Dispatch children under it","issue":"ACME-1","tree":"ACME-9","generation":1,"children":1}`,
		),
		RawEventsDir + "/ACME-9.jsonl": stateEvent("ACME-9", 1, "09:00:00", "todo", "", nil),
		RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "09:10:00", "todo", "ACME-9", nil) +
			stateEvent("ACME-1", 2, "10:00:00", "backlog", "ACME-9", nil) +
			stateEvent("ACME-1", 3, "10:30:00", "todo", "", nil),
	})
	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	want := []window.Entry{
		{At: mustAt(t, "2001-03-05T09:10:00Z"), Tree: "ACME-9", Generation: 1},
		{At: mustAt(t, "2001-03-05T10:30:00Z"), Tree: "ACME-1", Generation: 2, Reopen: true},
	}
	if got := w.Issues["ACME-1"].Timeline.Entries; !reflect.DeepEqual(got, want) {
		t.Errorf("Entries = %+v; want %+v", got, want)
	}
}

func TestAnOldTreeLineCannotMoveALaterEntry(t *testing.T) {
	t.Parallel()
	want := window.Entry{At: mustAt(t, "2001-03-05T10:30:00Z"), Tree: "ACME-1", Generation: 2, Reopen: true}
	iss := issueTrace{key: "ACME-1", entries: []window.Entry{want}}
	iss.movedInto("ACME-9", mustAt(t, "2001-03-05T10:00:00Z"))
	if !reflect.DeepEqual(iss.entries, []window.Entry{want}) {
		t.Errorf("Entries = %+v; want the later entry unchanged: %+v", iss.entries, want)
	}
}

// The root has an admitted visit and an open gate but no worker segment. sim.treeStopped reads
// sim.leftByRecord in this case: Dispatch supplies an exit only when this generation has no
// authoritative daemon leave, done move or linger. An old generation's exit stops no new one.
func TestAMembersChildrenWaitUsesItsRootsAuthoritativeExit(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, status, statusAt, leave, reopen, reopenStatus, end, endedBy string
		wait                                                              bool
	}{
		{name: "Dispatch done before wait", status: "done", statusAt: "09:45:00"},
		{name: "Dispatch done during wait", status: "done", statusAt: "10:30:00", wait: true, end: "10:30:00", endedBy: "left_workflow"},
		{name: "Dispatch park before wait", status: "backlog", statusAt: "09:45:00"},
		{name: "Dispatch park during wait", status: "backlog", statusAt: "10:30:00", wait: true, end: "10:30:00", endedBy: "left_workflow"},
		{name: "daemon leave overrides early status", status: "done", statusAt: "09:45:00", leave: "11:00:00", wait: true, end: "11:00:00", endedBy: "left_workflow"},
		{name: "transient park before daemon leave", status: "backlog", statusAt: "09:45:00", leave: "11:00:00", reopen: "09:46:00", reopenStatus: "in_progress", wait: true, end: "11:00:00", endedBy: "left_workflow"},
		{name: "exit before readmission", status: "done", statusAt: "09:30:00", leave: "09:30:00", reopen: "09:45:00", reopenStatus: "todo", wait: true, end: "11:30:00", endedBy: "child_done"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			lines := []string{
				bootLine,
				`{"time":"2001-03-05T09:05:00Z","level":"INFO","msg":"workflow: design gate registered","issue":"ACME-9","artifact":"art-9","version":1,"open":true,"changes_requested":false,"step":"spec","gated_steps":["spec"]}`,
			}
			rootEvents := stateEvent("ACME-9", 1, "09:00:00", "todo", "", nil) +
				stateEvent("ACME-9", 2, row.statusAt, row.status, "", nil)
			if row.leave != "" {
				lines = append(lines, fmt.Sprintf(`{"time":"2001-03-05T%sZ","level":"INFO","msg":"workflow: issue left the workflow","issue":"ACME-9","tree":"ACME-9","status":%q}`, row.leave, row.status))
			}
			if row.reopen != "" {
				rootEvents += stateEvent("ACME-9", 3, row.reopen, row.reopenStatus, "", nil)
				if row.reopenStatus == "todo" {
					lines = append(lines, `{"time":"2001-03-05T09:50:00Z","level":"INFO","msg":"workflow: design gate registered","issue":"ACME-9","artifact":"art-10","version":1,"open":true,"changes_requested":false,"step":"spec","gated_steps":["spec"]}`)
				}
			}
			dir := writeRawDir(t, shortWindow(t), map[string]string{
				RawLogFile:                     jsonLines(lines...),
				RawEventsDir + "/ACME-9.jsonl": rootEvents,
				RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "09:55:00", "todo", "ACME-9", nil),
				RawEventsDir + "/ACME-2.jsonl": stateEvent("ACME-2", 1, "10:00:00", "backlog", "ACME-1", nil) +
					stateEvent("ACME-2", 2, "11:30:00", "done", "ACME-1", nil),
			})
			w, err := Build(dir, BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			root := w.Issues["ACME-9"].Timeline
			if len(root.Segments) != 0 {
				t.Fatalf("fixture unexpectedly works its root: %+v", root.Segments)
			}
			if row.leave == "" && (len(root.Leaves) != 0 || len(root.Moves) != 0) {
				t.Fatalf("fixture has a daemon exit: %+v", root)
			}
			var want []window.Wait
			if row.wait {
				want = []window.Wait{{Kind: "children", Start: mustAt(t, "2001-03-05T10:00:00Z"),
					End: mustAt(t, "2001-03-05T"+row.end+"Z"), EndedBy: row.endedBy, On: []string{"ACME-2"}}}
			}
			if got := w.Issues["ACME-1"].Timeline.Waits; !reflect.DeepEqual(got, want) {
				t.Errorf("member waits = %+v; want %+v", got, want)
			}
		})
	}
}
