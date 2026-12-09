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
	// their types to the kept log. A same-phase move ordinarily creates a ready mark.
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
			if len(in.Segments) != 1 || in.Segments[0].Phase != phase || !in.Segments[0].Start.Equal(mustAt(t, "2001-03-05T09:00:00Z")) {
				t.Fatalf("initial phase lost or admitted work synthesized: %+v", in.Segments)
			}
			if len(in.Moves) != 0 || len(in.Ready) != 0 || len(in.Waits) != 0 || len(in.Workflow) != 0 || len(in.FreshRetries) != 0 {
				t.Errorf("initial state replayed move effects or lost its start: %+v", in)
			}
			if !reflect.DeepEqual(before.Caps, w.Caps) || !reflect.DeepEqual(before.Boots, w.Boots) ||
				!reflect.DeepEqual(before.Parts, w.Parts) || !reflect.DeepEqual(before.DownSpans, w.DownSpans) {
				t.Error("phase seed changed cap, part, boot or last-line observations")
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
			if row.name == "new generation" && (len(in.Entries) != 2 || in.Entries[1].Generation != 2 || !in.Entries[1].At.Equal(mustAt(t, "2001-03-05T08:00:00Z"))) {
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
		return span.Generation == 2 && span.State == window.WorkflowUnknown
	}) {
		t.Errorf("later architect turn silently became a workflow start: %+v", in.Workflow)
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
