package raw

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

const phaseCarryTestFile = "carried/phases.jsonl"

func phaseCarryRecord(payload string) string {
	return fmt.Sprintf(`{"sourceSha256":"%s","line":%s}`, strings.Repeat("a", 64), payload)
}

func TestACarriedPhysicalPhaseStartsAtReachWithoutReplayingTheMove(t *testing.T) {
	t.Parallel()
	manifest := shortWindow(t)
	// Excluding phase messages from ordinary inputs must not discard initial state or add
	// their types to the kept log. A carried same-phase move seeds its ready mark at the reach
	// and replays nothing else.
	manifest.Lines = []string{"legion daemon started", "workflow: design gate registered"}
	for _, phase := range []string{"implementing", "merging"} {
		t.Run(phase, func(t *testing.T) {
			t.Parallel()
			payload := fmt.Sprintf(`{"time":"2001-03-05T08:40:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":%q,"to":%q,"trigger":"ready","status":"in_progress"}`, phase, phase)
			files := map[string]string{
				RawLogFile:                     jsonLines(bootLine),
				RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "07:00:00", "todo", "", nil),
				slotCarryTestFile:              jsonLines(slotCarryRecord(t, []string{"ACME-1"}, `{"time":"2001-03-05T08:20:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":999}`)),
				RawCarriedGatesFile:            jsonLines(phaseCarryRecord(`{"time":"2001-03-05T08:10:00Z","msg":"workflow: design gate registered","issue":"ACME-1","artifact":"art-spec","version":1,"open":true,"changes_requested":false,"step":"spec","gated_steps":["spec"]}`)),
			}
			before, err := Build(writeRawDir(t, manifest, files), BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			files[phaseCarryTestFile] = jsonLines(phaseCarryRecord(payload))
			w, err := Build(writeRawDir(t, manifest, files), BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			in := w.Issues["ACME-1"].Timeline
			reach := mustAt(t, "2001-03-05T09:00:00Z")
			if len(in.Segments) != 1 || in.Segments[0].Phase != phase || !in.Segments[0].Start.Equal(reach) {
				t.Fatalf("initial phase lost or admitted work synthesized: %+v", in.Segments)
			}
			wantMove := window.PhaseMove{At: mustAt(t, "2001-03-05T08:40:00Z"),
				From: phase, To: phase, RecordedFrom: phase, RecordedTo: phase, Trigger: "ready"}
			if !reflect.DeepEqual(in.Moves, []window.PhaseMove{wantMove}) || !reflect.DeepEqual(in.Ready, []time.Time{reach}) ||
				len(in.Waits) != 0 || len(in.Workflow) != 0 || len(in.FreshRetries) != 0 {
				t.Errorf("initial state replayed move effects, lost its start or lost its ready mark at the reach: %+v", in)
			}
			if !reflect.DeepEqual(before.Caps, w.Caps) || !reflect.DeepEqual(before.Boots, w.Boots) ||
				!reflect.DeepEqual(before.Parts, w.Parts) || !reflect.DeepEqual(before.DownSpans, w.DownSpans) {
				t.Error("phase seed changed cap, part, boot or last-line observations")
			}
		})
	}
}

// The reader reads a ready move in the log, the merger's merging to awaiting_merge, as merging
// with a ready mark, and every reader of ready marks counts a mark from the start of the current
// merging visit. So a carried ready move seeds its mark at the reach, where the seeded merging
// visit starts. Under legion-v19.57.3, which gives the slot back at the ready mark, the merger's
// turns after the issue's pre-reach slot went back and before the window's start are then no
// sight of a slot at the start. The reach opens before the first part's boot, so the release
// record names that build in force from the reach to the boot.
func TestACarriedReadyMoveSeedsItsReadyMarkAtTheReach(t *testing.T) {
	t.Parallel()
	for _, carriedSlot := range []bool{false, true} {
		t.Run(fmt.Sprintf("canonical slot carry=%v", carriedSlot), func(t *testing.T) {
			t.Parallel()
			manifest := shortWindow(t)
			manifest.Parts[0].Release, manifest.Parts[0].Rule = "legion-v19.57.3", "legion-v19.57.3"
			files := map[string]string{
				RawLogFile: jsonLines(bootLine,
					`{"time":"2001-03-05T09:20:00Z","msg":"admission: slot released","issue":"ACME-1","slots":0,"cap":4}`,
					`{"time":"2001-03-05T09:40:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-merger","generation":1}`,
					`{"time":"2001-03-05T09:55:00Z","msg":"supervise: a turn ended","claim":"legion-acme-acme-1-merger","generation":1}`),
				RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "07:00:00", "todo", "", nil),
				phaseCarryTestFile:             jsonLines(phaseCarryRecord(`{"time":"2001-03-05T08:40:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"merging","to":"awaiting_merge","trigger":"ready","status":"in_progress"}`)),
			}
			if carriedSlot {
				files[slotCarryTestFile] = jsonLines(slotCarryRecord(t, []string{"ACME-1"}, `{"time":"2001-03-05T08:20:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`))
			}
			w, err := Build(writeRawDir(t, manifest, files), recordOf(t, []string{"09:00:00", "09:00:05", reentryCommits["legion-v19.57.3"]}))
			if err != nil {
				t.Fatal(err)
			}
			in := w.Issues["ACME-1"].Timeline
			reach := mustAt(t, "2001-03-05T09:00:00Z")
			if !reflect.DeepEqual(in.Ready, []time.Time{reach}) {
				t.Errorf("carried ready move left the ready marks %v; want its mark at the reach %s", in.Ready, reach)
			}
			if len(in.Segments) != 1 || in.Segments[0].Phase != "merging" || !in.Segments[0].Start.Equal(reach) {
				t.Errorf("carried ready move does not stand in merging from the reach: %+v", in.Segments)
			}
			if len(in.Slots) != 1 || in.Slots[0].Inferred || !in.Slots[0].Start.Equal(reach) ||
				!in.Slots[0].End.Equal(mustAt(t, "2001-03-05T09:20:00Z")) {
				t.Errorf("the slot the daemon gave back at the ready mark is inferred again at the start: %+v", in.Slots)
			}
		})
	}
}

func TestReadWorkAndBuildShareCarriedPhysicalPhaseStretchEnds(t *testing.T) {
	t.Parallel()
	manifest := shortWindow(t)
	files := map[string]string{
		RawLogFile: jsonLines(bootLine,
			`{"time":"2001-03-05T10:30:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"reviewing","to":"implementing","trigger":"review_rejected","status":"in_progress"}`),
		RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "07:00:00", "todo", "", nil),
		phaseCarryTestFile:             jsonLines(phaseCarryRecord(`{"time":"2001-03-05T08:40:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"testing","to":"reviewing","trigger":"tester_passed","status":"in_progress"}`)),
		slotCarryTestFile:              jsonLines(slotCarryRecord(t, []string{"ACME-1"}, `{"time":"2001-03-05T08:20:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`)),
	}
	dir := writeRawDir(t, manifest, files)
	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	work, err := ReadWork(dir, manifest)
	if err != nil {
		t.Fatal(err)
	}
	ends := StretchEnds(w.Issues["ACME-1"])
	if len(ends) != 1 || !ends[0].Opened.Equal(mustAt(t, "2001-03-05T09:00:00Z")) || !reflect.DeepEqual(work.Ends["ACME-1"], ends) {
		t.Errorf("work reader and Build differ: work %+v; built %+v", work.Ends["ACME-1"], ends)
	}
}

func TestCarriedPhysicalPhaseBindsToTheRetainedGeneration(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, phaseAt, tail string
		want                bool
	}{
		{"old generation", "07:30:00", stateEvent("ACME-1", 2, "07:45:00", "backlog", "", nil) + stateEvent("ACME-1", 3, "08:00:00", "todo", "", nil), false},
		{"new generation", "08:30:00", stateEvent("ACME-1", 2, "07:45:00", "backlog", "", nil) + stateEvent("ACME-1", 3, "08:00:00", "todo", "", nil) + stateEvent("ACME-1", 4, "08:40:00", "in_progress", "", nil), true},
		{"held retry", "07:30:00", stateEvent("ACME-1", 2, "07:45:00", "in_progress", "", nil) + stateEvent("ACME-1", 3, "08:00:00", "todo", "", nil), true},
		{"Dispatch exit", "07:30:00", stateEvent("ACME-1", 2, "08:00:00", "backlog", "", nil), false},
		{"reversed Dispatch exit", "07:30:00", stateEvent("ACME-1", 2, "08:00:00", "backlog", "", nil) + stateEvent("ACME-1", 3, "08:20:00", "in_progress", "", nil), true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			payload := fmt.Sprintf(`{"time":"2001-03-05T%sZ","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`, row.phaseAt)
			dir := writeRawDir(t, shortWindow(t), map[string]string{
				RawLogFile:                     jsonLines(bootLine),
				RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "07:00:00", "todo", "", nil) + row.tail,
				phaseCarryTestFile:             jsonLines(phaseCarryRecord(payload)),
			})
			w, err := Build(dir, BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			in := w.Issues["ACME-1"].Timeline
			if got := segmentOf(w.Issues["ACME-1"], "implementing"); (got != nil) != row.want {
				t.Fatalf("generation binding = %+v; want carried work %t", in, row.want)
			}
			// readmit increments (v20.42.5 admit/admit.go:1328-1350),
			// but no release record or own generation line covers this
			// pre-reach path. A carried phase is not a generation anchor.
			if row.name == "new generation" && (len(in.Entries) != 2 || in.Entries[1].Generation != 0 ||
				in.Entries[1].GenerationState != "unanchored" || !in.Entries[1].At.Equal(mustAt(t, "2001-03-05T08:00:00Z"))) {
				t.Errorf("carry was attached to the old lifecycle: %+v", in.Entries)
			}
		})
	}
}

func TestACarriedPhaseDoesNotStartTheNextGenerationFromAnArchitectTurn(t *testing.T) {
	t.Parallel()
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile: jsonLines(bootLine,
			`{"time":"2001-03-05T10:00:00Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"backlog"}`,
			`{"time":"2001-03-05T11:00:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-architect","generation":2}`),
		RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "07:00:00", "todo", "", nil) +
			stateEvent("ACME-1", 2, "10:00:00", "backlog", "", nil) + stateEvent("ACME-1", 3, "10:30:00", "todo", "", nil),
		phaseCarryTestFile: jsonLines(phaseCarryRecord(`{"time":"2001-03-05T08:40:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`)),
	})
	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	in := w.Issues["ACME-1"].Timeline
	if len(in.Segments) != 1 || in.Segments[0].Phase != "implementing" || !in.Segments[0].End.Equal(mustAt(t, "2001-03-05T10:00:00Z")) || len(in.Turns) != 1 {
		t.Errorf("carry escaped its lifecycle or dropped the later turn: %+v", in)
	}
	if !slices.ContainsFunc(in.Workflow, func(span window.WorkflowSpan) bool {
		// The pre-reach history cannot exclude adoption/hand-over, whose
		// readmit increments at v20.42.5 admit/admit.go:1350. The turn's
		// number is a launch count, not that missing issue-run anchor.
		return span.Generation == 0 && span.State == window.WorkflowUnknown && span.Field == "workflow-run start"
	}) {
		t.Errorf("later architect turn silently became a workflow start: %+v", in.Workflow)
	}
	if !reentryUnread(w, "ACME-1", "unanchored") {
		t.Errorf("the unproved count has no explicit refusal: %+v", w.Unreadable)
	}
}

func TestCarriedPhaseInputsAreCheckedByBuildAndReadWork(t *testing.T) {
	t.Parallel()
	manifest := shortWindow(t)
	valid := phaseCarryRecord(`{"time":"2001-03-05T08:40:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`)
	for _, row := range []struct{ name, content, want string }{
		{"source", strings.Replace(valid, strings.Repeat("a", 64), "bad", 1), "source sha256"},
		{"at reach", strings.Replace(valid, "08:40:00", "09:00:00", 1), "not before log reach"},
		{"done", strings.Replace(valid, `"to":"implementing"`, `"to":"done"`, 1), "open physical phase"},
		{"duplicate", jsonLines(valid, valid), "repeats issue"},
		{"wrong kind", phaseCarryRecord(bootLine), "open physical phase"},
		{"unknown field", strings.Replace(valid, `{"sourceSha256"`, `{"extra":true,"sourceSha256"`, 1), "unknown field"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dir := writeRawDir(t, manifest, map[string]string{RawLogFile: jsonLines(bootLine), phaseCarryTestFile: row.content + "\n"})
			if _, err := Build(dir, BuildOptions{}); err == nil || !strings.Contains(err.Error(), row.want) {
				t.Errorf("Build = %v; want %q", err, row.want)
			}
			if _, err := ReadWork(dir, manifest); err == nil || !strings.Contains(err.Error(), row.want) {
				t.Errorf("ReadWork = %v; want %q under the caller's reach", err, row.want)
			}
		})
	}
}

func TestCarriedPhaseFileIsCheckedAgainstTheRawManifest(t *testing.T) {
	t.Parallel()
	dir := writeRawDir(t, shortWindow(t), map[string]string{RawLogFile: jsonLines(bootLine), phaseCarryTestFile: ""})
	if err := os.WriteFile(filepath.Join(dir, phaseCarryTestFile), []byte("not the manifested carry\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Build(dir, BuildOptions{}); err == nil || !strings.Contains(err.Error(), "sha256") || !strings.Contains(err.Error(), phaseCarryTestFile) {
		t.Fatalf("Build = %v; want raw-manifest refusal before parsing", err)
	}
}

func TestCarriedMultilinePhaseIsReadableByBuildAndReadWork(t *testing.T) {
	t.Parallel()
	payload := "{\n  \"time\":\"2001-03-05T08:40:00Z\", \"msg\":\"workflow: phase changed\",\n  \"issue\":\"ACME-1\", \"tree\":\"ACME-1\", \"from\":\"planning\", \"to\":\"implementing\", \"trigger\":\"planner_completed\", \"status\":\"in_progress\"\n}"
	held := SourcedLine{SourceSHA256: strings.Repeat("a", 64), Line: json.RawMessage(payload)}
	manifest := shortWindow(t)
	dir := writeRawDir(t, manifest, map[string]string{
		RawLogFile:                     jsonLines(bootLine),
		RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "07:00:00", "todo", "", nil),
		phaseCarryTestFile:             string(held.Encode()) + "\n",
	})
	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if segment := segmentOf(w.Issues["ACME-1"], "implementing"); segment == nil || !segment.Start.Equal(mustAt(t, "2001-03-05T09:00:00Z")) {
		t.Errorf("multiline physical phase was not seeded: %+v", w.Issues["ACME-1"].Timeline.Segments)
	}
	if _, err := ReadWork(dir, manifest); err != nil {
		t.Fatal(err)
	}
}

// The reach opens before the first part's boot at 09:00:05, so the release record names the build
// in force at the reach (958173da, legion-v20.42.5's tag), whose rule keeps implementing's slot: the
// first part is never extended back.
func TestACarriedOwnTreePhaseProvesPromotionWithoutInventingAHandover(t *testing.T) {
	t.Parallel()
	for _, carriedSlot := range []bool{false, true} {
		t.Run(fmt.Sprintf("canonical slot carry=%v", carriedSlot), func(t *testing.T) {
			t.Parallel()
			manifest := shortWindow(t)
			files := map[string]string{
				RawLogFile:                     jsonLines(bootLine),
				RawEventsDir + "/ACME-9.jsonl": stateEvent("ACME-9", 1, "08:00:00", "todo", "", nil),
				RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "08:10:00", "todo", "ACME-9", nil),
				phaseCarryTestFile:             jsonLines(phaseCarryRecord(`{"time":"2001-03-05T08:50:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`)),
			}
			if carriedSlot {
				files[slotCarryTestFile] = jsonLines(slotCarryRecord(t, []string{"ACME-1"}, `{"time":"2001-03-05T08:30:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`))
			}
			dir := writeRawDir(t, manifest, files)
			w, err := Build(dir, recordOf(t, []string{"09:00:00", "09:00:05", reentryCommits["legion-v20.42.5"]}))
			if err != nil {
				t.Fatal(err)
			}
			in := w.Issues["ACME-1"].Timeline
			reach := mustAt(t, "2001-03-05T09:00:00Z")
			if len(in.Entries) != 1 || in.Entries[0].Tree != "ACME-9" ||
				in.Entries[0].TreeAt(mustAt(t, "2001-03-05T08:49:00Z")) != "ACME-9" ||
				in.Entries[0].TreeAt(mustAt(t, "2001-03-05T08:50:00Z")) != "ACME-1" ||
				in.Entries[0].TreeAt(reach) != "ACME-1" {
				t.Fatalf("carry erased earlier membership or lost its own tree: %+v", in.Entries)
			}
			wantMove := window.PhaseMove{At: mustAt(t, "2001-03-05T08:50:00Z"),
				From: "planning", To: "implementing", RecordedFrom: "planning", RecordedTo: "implementing", Trigger: "planner_completed"}
			if !reflect.DeepEqual(in.Moves, []window.PhaseMove{wantMove}) {
				t.Errorf("carry lost or attributed its source observation: %+v", in.Moves)
			}
			if len(in.Handovers) != 0 || len(in.Ready) != 0 || len(in.Turns) != 0 ||
				len(in.Workflow) != 0 || len(in.Waits) != 0 || len(in.Slots) != 1 || in.Slots[0].Kind != "" ||
				in.Slots[0].Inferred == carriedSlot || !in.Slots[0].Start.Equal(reach) {
				t.Errorf("initial phase invented a native mark, transition, start or slot grant: %+v", in)
			}
			if len(in.Segments) != 1 || in.Segments[0].Phase != "implementing" || !in.Segments[0].Start.Equal(reach) {
				t.Errorf("carry changed initial work: %+v", in.Segments)
			}
			if slices.ContainsFunc(w.Unreadable, func(input window.UnreadableInput) bool {
				return input.Kind == "queued-root" && input.Subject == "ACME-1"
			}) {
				t.Errorf("proved promotion became unknown: %+v", w.Unreadable)
			}
			work, err := ReadWork(dir, manifest)
			if err != nil {
				t.Fatal(err)
			}
			if ends := StretchEnds(w.Issues["ACME-1"]); len(ends) != 0 ||
				!reflect.DeepEqual(work.Ends["ACME-1"], ends) {
				t.Errorf("phase seed invented a completed stretch: work %+v; built %+v", work.Ends["ACME-1"], ends)
			}
		})
	}
}

func TestCarriedPromotionProofDoesNotClearLaterOrUnprovedHandovers(t *testing.T) {
	t.Parallel()
	ownPhase := `{"time":"2001-03-05T08:50:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`
	ownership := `{"time":"2001-03-05T09:10:00Z","msg":"workflow: root waits on a person and keeps its admission slot","issue":"ACME-1","tree":"ACME-1","reason":"question q-1 is awaiting an answer","since_seq":1}`
	for _, row := range []struct {
		name, carried, events string
		lines                 []string
	}{
		{
			name:    "admitted is not promotion",
			carried: `{"time":"2001-03-05T08:50:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"awaiting_person","to":"admitted","trigger":"gate_opened","status":"todo"}`,
		},
		{
			name:    "member phase does not prove own-tree promotion",
			carried: strings.Replace(ownPhase, `"tree":"ACME-1"`, `"tree":"ACME-9"`, 1),
			lines:   []string{ownership},
		},
		{name: "ownership alone", lines: []string{ownership}},
		{
			name: "inferred phase before a future move",
			lines: []string{ownership,
				`{"time":"2001-03-05T10:30:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`},
		},
		{
			name: "native handover exactly at reach", carried: ownPhase,
			lines: []string{`{"time":"2001-03-05T09:00:00Z","msg":"admission hand-over","issue":"ACME-1","tree":"ACME-9","linger":1}`},
		},
		{
			name: "native handover after reach", carried: ownPhase,
			lines: []string{`{"time":"2001-03-05T09:30:00Z","msg":"admission hand-over","issue":"ACME-1","tree":"ACME-9","linger":1}`},
		},
		{
			name: "old generation phase", carried: ownPhase,
			events: stateEvent("ACME-1", 2, "08:51:00", "backlog", "ACME-9", nil) +
				stateEvent("ACME-1", 3, "08:55:00", "todo", "ACME-9", nil) +
				stateEvent("ACME-1", 4, "09:04:00", "todo", "ACME-9", nil),
			lines: []string{
				`{"time":"2001-03-05T09:00:00Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-9","status":"backlog"}`,
				`{"time":"2001-03-05T09:05:00Z","msg":"admission hand-over","issue":"ACME-1","tree":"ACME-9","linger":1}`,
				ownership,
			},
		},
		{
			name: "later exit and readmission", carried: ownPhase,
			events: stateEvent("ACME-1", 2, "09:15:00", "backlog", "ACME-9", nil) +
				stateEvent("ACME-1", 3, "09:40:00", "todo", "ACME-9", nil),
			lines: []string{
				`{"time":"2001-03-05T09:15:00Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"backlog"}`,
				`{"time":"2001-03-05T09:45:00Z","msg":"admission hand-over","issue":"ACME-1","tree":"ACME-9","linger":1}`,
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			files := map[string]string{
				RawLogFile:                     jsonLines(append([]string{bootLine}, row.lines...)...),
				RawEventsDir + "/ACME-9.jsonl": stateEvent("ACME-9", 1, "08:00:00", "todo", "", nil),
				RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "08:10:00", "todo", "ACME-9", nil) + row.events,
				slotCarryTestFile:              jsonLines(slotCarryRecord(t, []string{"ACME-1"}, `{"time":"2001-03-05T08:30:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`)),
			}
			if row.carried != "" {
				files[phaseCarryTestFile] = jsonLines(phaseCarryRecord(row.carried))
			}
			w, err := Build(writeRawDir(t, shortWindow(t), files), BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if row.name == "old generation phase" {
				in := w.Issues["ACME-1"].Timeline
				// The earlier pre-reach path has no build or own native
				// number; readmit (v20.42.5 admit/admit.go:1328-1350)
				// and adoption can increment without a retained status.
				if len(in.Entries) != 2 || in.Entries[1].Generation != 0 || in.Entries[1].GenerationState != "unanchored" ||
					!in.Entries[1].At.Equal(mustAt(t, "2001-03-05T09:00:00Z")) ||
					in.Entries[1].TreeAt(mustAt(t, "2001-03-05T09:05:00Z")) != "ACME-1" ||
					in.Entries[1].TreeAt(w.From) != "ACME-1" || len(in.Moves) != 0 {
					t.Errorf("fixture lost native readmission or carried the old generation's phase: %+v", in)
				}
				if len(in.Handovers) != 1 || !in.Handovers[0].At.Equal(mustAt(t, "2001-03-05T09:05:00Z")) ||
					in.Handovers[0].From != "ACME-9" || !in.Handovers[0].RunningBy.IsZero() {
					t.Errorf("fixture lost the newer unproved native mark: %+v", in.Handovers)
				}
				want := window.UnknownInitialHandover("ACME-1", mustAt(t, "2001-03-05T09:05:00Z"), w.From)
				if !slices.ContainsFunc(w.Unreadable, func(input window.UnreadableInput) bool {
					return reflect.DeepEqual(input, want)
				}) {
					t.Errorf("new generation lost its exact incomplete-history interval: want %+v; got %+v", want, w.Unreadable)
				}
			}
			if !slices.ContainsFunc(w.Unreadable, func(input window.UnreadableInput) bool {
				return input.Kind == "queued-root" && input.Subject == "ACME-1" && input.Reason == "unknown-initial-handover"
			}) {
				t.Errorf("unproved promotion became readable: timeline %+v; unreadable %+v", w.Issues["ACME-1"].Timeline, w.Unreadable)
			}
		})
	}
}

func TestCarriedPhaseObservationDoesNotAddAPreReachStretch(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ from, trigger string }{
		{"reviewing", "review_rejected"},
		{"merging", "conflict"},
	} {
		t.Run(row.trigger, func(t *testing.T) {
			t.Parallel()
			manifest := shortWindow(t)
			dir := writeRawDir(t, manifest, map[string]string{
				RawLogFile: jsonLines(bootLine,
					`{"time":"2001-03-05T10:15:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"implementing","to":"testing","trigger":"implementation_ready","status":"in_progress"}`,
					`{"time":"2001-03-05T10:30:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"testing","to":"reviewing","trigger":"tester_passed","status":"in_progress"}`,
					`{"time":"2001-03-05T10:45:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"reviewing","to":"implementing","trigger":"review_rejected","status":"in_progress"}`),
				RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "08:10:00", "todo", "", nil),
				phaseCarryTestFile: jsonLines(phaseCarryRecord(fmt.Sprintf(
					`{"time":"2001-03-05T08:50:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":%q,"to":"implementing","trigger":%q,"status":"in_progress"}`,
					row.from, row.trigger))),
			})
			w, err := Build(dir, BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			work, err := ReadWork(dir, manifest)
			if err != nil {
				t.Fatal(err)
			}
			in := w.Issues["ACME-1"]
			if len(in.Timeline.Moves) != 4 || in.Timeline.Moves[0].Cause != "" ||
				in.Timeline.Moves[3].Cause != CauseReviewChanges {
				t.Errorf("initial observation gained an execution cause or changed the real send-back: %+v", in.Timeline.Moves)
			}
			withoutWork := *in
			withoutWork.Timeline.Segments = nil
			if got := StretchEnds(&withoutWork); len(got) != 0 {
				t.Errorf("phase observations created stretches without work: %+v", got)
			}
			ends := StretchEnds(w.Issues["ACME-1"])
			if len(ends) != 1 || !ends[0].Opened.Equal(mustAt(t, "2001-03-05T10:15:00Z")) ||
				!ends[0].Move.At.Equal(mustAt(t, "2001-03-05T10:45:00Z")) || ends[0].Conflict ||
				!reflect.DeepEqual(work.Ends["ACME-1"], ends) {
				t.Errorf("pre-reach observation replayed work or changed later git wants: build %+v; work %+v",
					ends, work.Ends["ACME-1"])
			}
		})
	}
}
