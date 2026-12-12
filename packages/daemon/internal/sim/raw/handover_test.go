package raw

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// These native calls set HandedOverFrom even when the issue keeps an existing slot. A later
// own-tree phase move proves the clear happened by then; it does not timestamp the promotion.
func TestNativeHandoverReaderPreservesTheSetAndRunningBound(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"handover", "orphan"} {
		for _, running := range []string{"", "09:55:00", "10:30:00"} {
			t.Run(kind+"/"+running, func(t *testing.T) {
				t.Parallel()
				handover := `{"time":"2001-03-05T09:45:00Z","level":"INFO","msg":"admission hand-over","issue":"ACME-1","tree":"ACME-9","linger":1}`
				if kind == "orphan" {
					handover = `{"time":"2001-03-05T09:45:00Z","level":"INFO","msg":"admission orphan","issue":"ACME-1","parent":"ACME-9"}`
				}
				lines := []string{bootLine,
					`{"time":"2001-03-05T09:15:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-9","from":"admitted","to":"planning","trigger":"gate_opened","status":"in_progress"}`,
					`{"time":"2001-03-05T09:16:00Z","level":"INFO","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`,
					handover,
				}
				if running != "" {
					lines = append(lines, fmt.Sprintf(`{"time":"2001-03-05T%sZ","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`, running))
				}
				dir := writeRawDir(t, shortWindow(t), map[string]string{
					RawLogFile:                     jsonLines(lines...),
					RawEventsDir + "/ACME-9.jsonl": stateEvent("ACME-9", 1, "09:00:00", "todo", "", nil),
					RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "09:10:00", "todo", "ACME-9", nil),
				})
				w, err := Build(dir, BuildOptions{})
				if err != nil {
					t.Fatal(err)
				}
				want := handoverProjection{At: mustAt(t, "2001-03-05T09:45:00Z"), From: "ACME-9"}
				if running != "" {
					want.RunningBy = mustAt(t, "2001-03-05T"+running+"Z")
				}
				in := w.Issues["ACME-1"].Timeline
				if got := projectHandovers(t, in); !reflect.DeepEqual(got, []handoverProjection{want}) {
					t.Errorf("handover evidence = %+v; want %+v", got, want)
				}
				if len(in.Entries) != 1 || in.Entries[0].Tree != "ACME-9" || in.Entries[0].TreeAt(w.From) != "ACME-1" {
					t.Errorf("handover changed earlier ownership or lost its own tree: %+v", in.Entries)
				}
				unknown := slices.ContainsFunc(w.Unreadable, func(input window.UnreadableInput) bool {
					return input.Kind == "queued-root" && input.Subject == "ACME-1" && input.Reason == "unknown-initial-handover"
				})
				if unknown != (running != "09:55:00") {
					t.Errorf("unknown initial handover = %v; native running bound = %q", unknown, running)
				}
			})
		}
	}
}

func TestNativeHandoverWithoutItsFormerTreeRemainsUnreadable(t *testing.T) {
	t.Parallel()
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile: jsonLines(bootLine,
			`{"time":"2001-03-05T10:00:00Z","level":"INFO","msg":"admission orphan","issue":"ACME-1","parent":"ACME-9"}`),
	})
	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	// A log-only handover names no issue the window holds: like a carried-only slot
	// (TestACarriedOnlySlotNamesItsSourceWithoutInventingAnIssue), it invents no issue
	// and is reported as unreadable instead.
	if in := w.Issues["ACME-1"]; in != nil {
		t.Fatalf("orphan line without an entry invented ACME-1 with handovers %+v", projectHandovers(t, in.Timeline))
	}
	if !slices.ContainsFunc(w.Unreadable, func(input window.UnreadableInput) bool {
		return input.Kind == "unplaced-queued-root" && input.Subject == "ACME-1"
	}) {
		t.Errorf("missing handover source was not reported: %+v", w.Unreadable)
	}
}

// Native putNewRoot and readmit share the orphan line. readmit writes HandedOverFrom only when
// the record's previous tree is another tree; a fresh root writes none. A guess from Dispatch
// that the issue joined its parent's tree is no membership the daemon recorded.
func TestNativeOrphanLinesMarkOnlyAReadmissionFromAnotherTree(t *testing.T) {
	t.Parallel()
	orphan := `{"time":"2001-03-05T09:45:00Z","level":"INFO","msg":"admission orphan","issue":"ACME-1","parent":"ACME-9"}`
	for _, row := range []struct {
		name        string
		lines       []string
		root, child string
		want        []handoverProjection
		entries     int
	}{
		{
			name: "a fresh orphan root",
			lines: []string{
				`{"time":"2001-03-05T09:30:00Z","level":"INFO","msg":"admission: an issue waits for the Dispatch children under it","issue":"ACME-9","tree":"ACME-9","generation":5,"children":1}`,
				orphan,
				`{"time":"2001-03-05T09:50:00Z","level":"INFO","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`},
			root: stateEvent("ACME-9", 1, "09:00:00", "todo", "", nil),
			child: stateEvent("ACME-1", 1, "09:40:00", "todo", "ACME-9", nil) +
				stateEvent("ACME-1", 2, "09:42:00", "todo", "ACME-9", nil),
			entries: 1,
		},
		{
			name: "an orphan readmitted from another tree",
			lines: []string{
				`{"time":"2001-03-05T09:10:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-9","from":"admitted","to":"planning","trigger":"gate_opened","status":"in_progress"}`,
				`{"time":"2001-03-05T09:20:00Z","level":"INFO","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-9","status":"backlog"}`,
				`{"time":"2001-03-05T09:25:00Z","level":"INFO","msg":"workflow: issue left the workflow","issue":"ACME-9","tree":"ACME-9","status":"done"}`,
				orphan},
			root: stateEvent("ACME-9", 1, "09:00:00", "todo", "", nil) + stateEvent("ACME-9", 2, "09:25:00", "done", "", nil),
			child: stateEvent("ACME-1", 1, "09:05:00", "todo", "ACME-9", nil) +
				stateEvent("ACME-1", 2, "09:20:00", "backlog", "ACME-9", nil) +
				stateEvent("ACME-1", 3, "09:40:00", "todo", "ACME-9", nil),
			want:    []handoverProjection{{At: mustAt(t, "2001-03-05T09:45:00Z"), From: "ACME-9"}},
			entries: 2,
		},
		{
			name: "a readmission whose recorded tree is its own",
			lines: []string{
				`{"time":"2001-03-05T09:10:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"admitted","to":"planning","trigger":"gate_opened","status":"in_progress"}`,
				`{"time":"2001-03-05T09:12:00Z","level":"INFO","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`,
				orphan,
				`{"time":"2001-03-05T09:46:00Z","level":"INFO","msg":"admission hand-over","issue":"ACME-1","tree":"ACME-1","linger":1}`},
			root:    stateEvent("ACME-9", 1, "09:00:00", "backlog", "", nil),
			child:   stateEvent("ACME-1", 1, "09:05:00", "todo", "", nil),
			entries: 1,
		},
		{
			name: "an own-root reentry must not inherit its Dispatch parent's tree",
			lines: []string{
				`{"time":"2001-03-05T09:10:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"admitted","to":"planning","trigger":"gate_opened","status":"in_progress"}`,
				`{"time":"2001-03-05T09:20:00Z","level":"INFO","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"backlog"}`,
				orphan,
				`{"time":"2001-03-05T09:50:00Z","level":"INFO","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`},
			root: stateEvent("ACME-9", 1, "09:00:00", "todo", "", nil),
			child: stateEvent("ACME-1", 1, "09:05:00", "todo", "", nil) +
				stateEvent("ACME-1", 2, "09:20:00", "backlog", "", nil) +
				stateEvent("ACME-1", 3, "09:40:00", "todo", "ACME-9", nil),
			entries: 2,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dir := writeRawDir(t, shortWindow(t), map[string]string{
				RawLogFile:                     jsonLines(append([]string{bootLine}, row.lines...)...),
				RawEventsDir + "/ACME-9.jsonl": row.root,
				RawEventsDir + "/ACME-1.jsonl": row.child,
			})
			w, err := Build(dir, BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			in := w.Issues["ACME-1"].Timeline
			if got := projectHandovers(t, in); !reflect.DeepEqual(got, row.want) {
				t.Errorf("handover evidence = %+v; want %+v", got, row.want)
			}
			if len(in.Entries) != row.entries || in.Entries[len(in.Entries)-1].TreeAt(w.From) != "ACME-1" {
				t.Errorf("entries = %+v; want %d ending in the issue's own tree", in.Entries, row.entries)
			}
			if len(in.Entries) > 0 && in.Entries[len(in.Entries)-1].Generation != uint64(row.entries) {
				t.Errorf("generation = %d; fixture starts at one and has %d entries", in.Entries[len(in.Entries)-1].Generation, row.entries)
			}
			// The run refuses exactly these kinds (sim's admissionInputError).
			if slices.ContainsFunc(w.Unreadable, func(input window.UnreadableInput) bool {
				return input.Kind == "queued-root" || input.Kind == "unplaced-queued-root"
			}) {
				t.Errorf("native admission made the window unreadable: %+v", w.Unreadable)
			}
		})
	}
}

// Legacy ownership can identify unresolved initial history, but it is not a native admission
// notice and must not manufacture a HandedOverFrom fact.
func TestNativeOwnershipOnlyHistoryDoesNotInventAHandoverFact(t *testing.T) {
	t.Parallel()
	for _, named := range []bool{false, true} {
		t.Run(fmt.Sprint(named), func(t *testing.T) {
			t.Parallel()
			lines := []string{bootLine,
				`{"time":"2001-03-05T09:12:00Z","level":"INFO","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`,
				`{"time":"2001-03-05T09:30:00Z","level":"INFO","msg":"workflow: root waits on a person and keeps its admission slot","issue":"ACME-1","tree":"ACME-1","reason":"question q-1 is awaiting an answer","since_seq":1}`,
			}
			if named {
				lines = slices.Insert(lines, 1, `{"time":"2001-03-05T09:10:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-9","from":"admitted","to":"planning","trigger":"gate_opened","status":"in_progress"}`)
			}
			dir := writeRawDir(t, shortWindow(t), map[string]string{
				RawLogFile:                     jsonLines(lines...),
				RawEventsDir + "/ACME-9.jsonl": stateEvent("ACME-9", 1, "09:00:00", "todo", "", nil),
				RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "09:05:00", "todo", "ACME-9", nil),
			})
			w, err := Build(dir, BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if got := projectHandovers(t, w.Issues["ACME-1"].Timeline); len(got) != 0 {
				t.Errorf("ownership-only history invented handover evidence: %+v", got)
			}
		})
	}
}

type handoverProjection struct {
	At        time.Time `json:"at"`
	From      string    `json:"from"`
	RunningBy time.Time `json:"runningBy"`
}

func projectHandovers(t *testing.T, in window.IssueTimeline) []handoverProjection {
	t.Helper()
	data, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	var projected struct {
		Handovers []handoverProjection `json:"handovers"`
	}
	if err := json.Unmarshal(data, &projected); err != nil {
		t.Fatal(err)
	}
	return projected.Handovers
}

func TestNativeOrphanNeedsAnEntryForEarlierDaemonMembership(t *testing.T) {
	t.Parallel()
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile: jsonLines(bootLine,
			`{"time":"2001-03-05T09:10:00Z","level":"INFO","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-9","status":"backlog"}`,
			`{"time":"2001-03-05T09:45:00Z","level":"INFO","msg":"admission orphan","issue":"ACME-1","parent":"ACME-9"}`),
		RawEventsDir + "/ACME-9.jsonl": stateEvent("ACME-9", 1, "09:00:00", "todo", "", nil),
		RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "09:40:00", "todo", "ACME-9", nil),
	})
	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := projectHandovers(t, w.Issues["ACME-1"].Timeline); len(got) != 0 {
		t.Errorf("unplaced earlier membership invented a handover: %+v", got)
	}
	if !slices.ContainsFunc(w.Unreadable, func(input window.UnreadableInput) bool {
		return input.Kind == "unplaced-queued-root" && input.Subject == "ACME-1"
	}) {
		t.Errorf("missing earlier membership entry was not reported: %+v", w.Unreadable)
	}
}
