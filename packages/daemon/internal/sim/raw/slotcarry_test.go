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

const slotCarryTestFile = "carried/slots.jsonl"

// Use literal JSON rather than the new codec, so Build regressions compile on the old source.
func slotCarryRecord(t *testing.T, issues []string, payload string) string {
	t.Helper()
	keys, err := json.Marshal(issues)
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf(`{"issues":%s,"sourceSha256":"%s","line":%s}`, keys, strings.Repeat("a", 64), payload)
}

func TestCarriedSlotsSeedOnlySelectedIssuesBeforeOrdinaryReleases(t *testing.T) {
	t.Parallel()
	manifest := shortWindow(t)
	payload := `{"time":"2001-03-05T08:40:00Z","msg":"admission: a pass moved slots","slots":3,"cap":999,"taken":[{"issue":"ACME-4","reason":"root_readmitted"}],"given":[{"issue":"ACME-1","kind":"queued_root"},{"issue":"ACME-2","kind":"returning"},{"issue":"ACME-3","kind":"waiting_on_issue"}],"passed":[{"issue":"ACME-5","kind":"queued_root","place":4,"reason":"cap"}]}`
	dir := writeRawDir(t, manifest, map[string]string{
		RawLogFile: jsonLines(bootLine,
			`{"time":"2001-03-05T10:30:00Z","msg":"admission: slot released","issue":"ACME-1","slots":1,"cap":4}`),
		slotCarryTestFile:              jsonLines(slotCarryRecord(t, []string{"ACME-1", "ACME-2"}, payload)),
		RawEventsDir + "/ACME-2.jsonl": stateEvent("ACME-2", 2, "08:00:00", "triage", "", nil),
	})
	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for key, kind := range map[string]string{"ACME-1": "queued_root", "ACME-2": "returning"} {
		if w.Issues[key] == nil {
			t.Fatalf("no ordinary issue %s after carrying its slot", key)
		}
		slots := w.Issues[key].Timeline.Slots
		if len(slots) != 1 || !slots[0].Start.Equal(w.From.Add(-time.Duration(manifest.Before))) || !slots[0].Before || slots[0].Inferred || slots[0].Kind != kind {
			t.Fatalf("%s slots = %+v; want one actual pre-reach %s holding", key, slots, kind)
		}
	}
	if end := w.Issues["ACME-1"].Timeline.Slots[0].End; !end.Equal(mustAt(t, "2001-03-05T10:30:00Z")) {
		t.Errorf("ordinary release ended the carried slot at %s", end)
	}
	if !w.Issues["ACME-2"].Timeline.Slots[0].End.IsZero() {
		t.Error("another issue's release cleared ACME-2's carried grant")
	}
	for _, key := range []string{"ACME-3", "ACME-4", "ACME-5"} {
		if w.Issues[key] != nil {
			t.Errorf("carrying selected grants replayed another pass member %s", key)
		}
	}
}

func TestCarriedSlotsLeaveKeptMessagesAndBootObservationsUnchanged(t *testing.T) {
	t.Parallel()
	manifest := shortWindow(t)
	startMessage := "daemon: opening the store; a connection error that the next attempt can clear is tried again"
	manifest.Lines = []string{"legion daemon started", startMessage}
	second := manifest.Parts[0]
	second.Start = mustAt(t, "2001-03-05T10:59:00Z")
	second.Release, second.Rule = "legion-v22.14.1", "legion-v22.14.1"
	second.Commit = strings.Repeat("b", 40)
	manifest.Parts = append(manifest.Parts, second)
	files := map[string]string{
		RawLogFile: jsonLines(bootLine,
			`{"time":"2001-03-05T10:30:00Z","msg":"admission: a pass moved slots","slots":0,"cap":400,"given":[],"taken":[{"issue":"ACME-1","reason":"past_review"}],"passed":[]}`,
			`{"time":"2001-03-05T10:59:00Z","msg":"`+startMessage+`"}`,
			`{"time":"2001-03-05T11:00:00Z","msg":"legion daemon started","project":"ACME","admissionCap":7}`),
		RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "08:00:00", "triage", "", nil),
	}
	before, err := Build(writeRawDir(t, manifest, files), BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(before.Issues["ACME-1"].Timeline.Slots) != 0 || len(before.Parts) != 2 || len(before.Boots) != 2 || len(before.DownSpans) != 1 {
		t.Fatalf("control does not distinguish the carry and boot observations: %+v", before)
	}
	grant := `{"time":"2001-03-05T08:40:00Z","msg":"admission: a pass moved slots","slots":1,"cap":999,"given":[{"issue":"ACME-1","kind":"waiting_on_issue"}],"taken":[],"passed":[]}`
	files[slotCarryTestFile] = jsonLines(slotCarryRecord(t, []string{"ACME-1"}, grant))
	after, err := Build(writeRawDir(t, manifest, files), BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	slots := after.Issues["ACME-1"].Timeline.Slots
	if len(slots) != 1 || !slots[0].Start.Equal(mustAt(t, "2001-03-05T09:00:00Z")) || !slots[0].Before || slots[0].Inferred ||
		slots[0].Kind != "waiting_on_issue" || !slots[0].End.IsZero() {
		t.Errorf("carry was lost or enabled the excluded pass-message type: %+v", slots)
	}
	if !reflect.DeepEqual(before.Caps, after.Caps) || !reflect.DeepEqual(before.Parts, after.Parts) ||
		!reflect.DeepEqual(before.Boots, after.Boots) || !reflect.DeepEqual(before.DownSpans, after.DownSpans) {
		t.Error("carried grant changed caps, parts, boots or down spans")
	}
	if !after.DownSpans[0].From.Equal(mustAt(t, "2001-03-05T09:00:05Z")) {
		t.Errorf("carry or an excluded pass changed the last-line observation: %+v", after.DownSpans)
	}
}

func TestACarriedOnlySlotNamesItsSourceWithoutInventingAnIssue(t *testing.T) {
	t.Parallel()
	payload := `{"time":"2001-03-05T08:40:00Z","msg":"admission: slot taken","issue":"ACME-99","slots":1,"cap":4}`
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile:        jsonLines(bootLine),
		slotCarryTestFile: jsonLines(slotCarryRecord(t, []string{"ACME-99"}, payload)),
	})
	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if w.Issues["ACME-99"] != nil {
		t.Error("carried-only input invented ACME-99")
	}
	if !slices.ContainsFunc(w.Unreadable, func(input window.UnreadableInput) bool {
		return input.Kind == "unplaced-slot" && input.Subject == "ACME-99" &&
			strings.Contains(input.Reason, "2001-03-05T08:40:00Z") && strings.Contains(input.Reason, strings.Repeat("a", 64))
	}) {
		t.Errorf("missing grant identity in unreadable inputs: %+v", w.Unreadable)
	}
}

func TestCarriedSlotFilesRefuseInvalidSourcesAndSelections(t *testing.T) {
	t.Parallel()
	grant := `{"time":"2001-03-05T08:40:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`
	valid := slotCarryRecord(t, []string{"ACME-1"}, grant)
	for _, row := range []struct {
		name, file, content, want string
	}{
		{"source sha256", slotCarryTestFile, strings.Replace(valid, strings.Repeat("a", 64), "not-a-digest", 1), "source sha256"},
		{"wrong issue", slotCarryTestFile, slotCarryRecord(t, []string{"ACME-2"}, grant), "slot grant"},
		{"empty selection", slotCarryTestFile, slotCarryRecord(t, []string{}, grant), "selects no slot"},
		{"repeated issue", slotCarryTestFile, slotCarryRecord(t, []string{"ACME-1", "ACME-1"}, grant), "repeated slot grant"},
		{"repeated across records", slotCarryTestFile, jsonLines(valid, valid), "repeats issue"},
		{"released slot", slotCarryTestFile, slotCarryRecord(t, []string{"ACME-1"}, strings.Replace(grant, "slot taken", "slot released", 1)), "slot grant"},
		{"passed candidate", slotCarryTestFile, slotCarryRecord(t, []string{"ACME-1"}, `{"time":"2001-03-05T08:40:00Z","msg":"admission: a pass moved slots","slots":0,"cap":4,"given":[],"taken":[],"passed":[{"issue":"ACME-1","kind":"queued_root","place":1,"reason":"cap"}]}`), "slot grant"},
		{"at reach", slotCarryTestFile, strings.Replace(valid, "08:40:00", "09:00:00", 1), "not before log reach"},
		{"unknown field", slotCarryTestFile, strings.Replace(valid, `{"issues":`, `{"extra":true,"issues":`, 1), "unknown field"},
		{"unknown carry file", "carried/other.jsonl", valid, "unrecognized raw input file"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			dir := writeRawDir(t, shortWindow(t), map[string]string{RawLogFile: jsonLines(bootLine), row.file: row.content + "\n"})
			if _, err := Build(dir, BuildOptions{}); err == nil || !strings.Contains(err.Error(), row.want) {
				t.Fatalf("Build = %v; want %q", err, row.want)
			}
		})
	}
}

func TestCarriedSlotFileIsCheckedAgainstTheRawManifest(t *testing.T) {
	t.Parallel()
	payload := `{"time":"2001-03-05T08:40:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile:        jsonLines(bootLine),
		slotCarryTestFile: jsonLines(slotCarryRecord(t, []string{"ACME-1"}, payload)),
	})
	if err := os.WriteFile(filepath.Join(dir, slotCarryTestFile), []byte("not the manifested carry\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Build(dir, BuildOptions{}); err == nil || !strings.Contains(err.Error(), "sha256") || !strings.Contains(err.Error(), slotCarryTestFile) {
		t.Fatalf("Build = %v; want the carry's raw-manifest digest refusal before its parse error", err)
	}
}

func TestReadWorkKeepsSlotCarryOutsideItsGitWorkInputs(t *testing.T) {
	t.Parallel()
	manifest := shortWindow(t)
	files := map[string]string{
		RawLogFile:                     jsonLines(bootLine),
		RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "08:00:00", "todo", "", nil),
	}
	before, err := ReadWork(writeRawDir(t, manifest, files), manifest)
	if err != nil {
		t.Fatal(err)
	}
	// A narrow work reader does not even parse this file. Build's strict checks are separate.
	files[slotCarryTestFile] = "not a Git-work input\n"
	after, err := ReadWork(writeRawDir(t, manifest, files), manifest)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, after) {
		t.Errorf("slot carry changed recorded Git work: before %+v, after %+v", before, after)
	}
}
