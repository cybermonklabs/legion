package collect

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// Literal carry paths and existing consumer APIs keep these regressions compilable before
// phase carry exists. The missing behavior, not a missing new symbol, must distinguish them.
const phaseCarryPath = "carried/phases.jsonl"

func phaseObservation(clock, from, to string) string {
	return fmt.Sprintf(`{ "time":"2001-03-05T%sZ", "msg":"workflow: phase changed", "issue":"ACME-1", "tree":"ACME-1", "from":%q, "to":%q, "trigger":"planner_completed", "status":"in_progress" }`, clock, from, to)
}

func phaseCarryFixture(t *testing.T, out string) (*fixture, string) {
	t.Helper()
	f := newFixture(t, out)
	f.cfg.DispatchURL = f.dispatchServing(t, "["+acmeOneStatus(1, "07:00:00", "todo")+"]")
	plain := slotlessDaemonInput(t, f)
	f.cfg.Logs = []string{plain}
	return f, plain
}

func requireInitialPhysicalPhase(t *testing.T, w window.Window, key, phase, source string) {
	t.Helper()
	iss := w.Issues[key]
	if iss == nil {
		t.Fatalf("no built issue %s", key)
	}
	reach := w.From.Add(-time.Duration(w.Before))
	if len(iss.Timeline.Segments) != 1 || iss.Timeline.Segments[0].Phase != phase || !iss.Timeline.Segments[0].Start.Equal(reach) {
		t.Fatalf("initial physical phase = %+v; want only %s from %s", iss.Timeline.Segments, phase, reach)
	}
	parsed, err := raw.ParseLogLine([]byte(source))
	if err != nil {
		t.Fatal(err)
	}
	observed, ok := parsed.(raw.PhaseChanged)
	if !ok || observed.Issue != key || string(observed.To) != phase || !observed.Time.Before(reach) {
		t.Fatalf("source expectation is no pre-reach %s phase of %s: %s", phase, key, source)
	}
	// These fixtures' physical phases fold to themselves. Retain the original observation,
	// not a replay at reach or a derived execution cause/drop.
	want := window.PhaseMove{At: observed.Time, From: string(observed.From), To: string(observed.To),
		RecordedFrom: string(observed.From), RecordedTo: string(observed.To), Trigger: string(observed.Trigger)}
	if !reflect.DeepEqual(iss.Timeline.Moves, []window.PhaseMove{want}) {
		t.Errorf("initial state lost or replayed its source observation: got %+v; want %+v", iss.Timeline.Moves, want)
	}
	if len(iss.Timeline.Ready) != 0 || len(iss.Timeline.FreshRetries) != 0 || len(iss.Timeline.Workflow) != 0 {
		t.Errorf("seeding initial state replayed effects or left its workflow start unknown: %+v", iss.Timeline)
	}
}

func TestACollectionCarriesThePhysicalPhaseWithoutAnInReachMove(t *testing.T) {
	t.Parallel()
	dirs := t.TempDir()
	control, carried := filepath.Join(dirs, "control"), filepath.Join(dirs, "carried")
	f, _ := phaseCarryFixture(t, control)
	grant := `{"time":"2001-03-05T08:20:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":999}`
	f.cfg.Logs = append(f.cfg.Logs, writeInput(t, t.TempDir(), "grant.jsonl", grant+"\n"))
	if _, err := Collect(context.Background(), f.cfg); err != nil {
		t.Fatal(err)
	}
	before, err := raw.Build(control, raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	phase := phaseObservation("08:40:00", "planning", "implementing")
	source := phase + "\n" + `{"time":"2001-03-05T08:59:00Z","msg":"not kept","padding":"` + strings.Repeat("x", 1<<16) + `"}` + "\n"
	cfg := f.cfg
	cfg.Out = carried
	cfg.Logs = append(slices.Clone(cfg.Logs), writeInput(t, t.TempDir(), "phase.jsonl", source))
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	after, err := raw.Build(carried, raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	requireInitialPhysicalPhase(t, after, "ACME-1", "implementing", phase)
	requireCarriedSlot(t, after, "ACME-1", "")
	if !reflect.DeepEqual(before.Caps, after.Caps) || !reflect.DeepEqual(before.Parts, after.Parts) ||
		!reflect.DeepEqual(before.Boots, after.Boots) || !reflect.DeepEqual(before.DownSpans, after.DownSpans) ||
		!bytes.Equal(readRaw(t, control, raw.RawLogFile), readRaw(t, carried, raw.RawLogFile)) {
		t.Error("physical phase carry changed ordinary log, cap or boot facts")
	}
	var record struct {
		SourceSHA256 string          `json:"sourceSha256"`
		Line         json.RawMessage `json:"line"`
	}
	decodeRaw(t, bytes.TrimSpace(readRaw(t, carried, phaseCarryPath)), &record)
	sum := sha256.Sum256([]byte(source))
	if string(record.Line) != phase || record.SourceSHA256 != fmt.Sprintf("%x", sum) {
		t.Errorf("lost exact source payload or complete digest: %+v", record)
	}
	var marker map[string]json.RawMessage
	decodeRaw(t, readRaw(t, carried, collectMarkerFile), &marker)
	if string(marker["carriedPhases"]) != `"carried/phases.jsonl"` || after.RawFiles[phaseCarryPath] == "" {
		t.Error("marker or manifest does not own the phase carry")
	}
}

func TestPreReachPhysicalPhaseIsFencedByLifecycleAndGeneration(t *testing.T) {
	t.Parallel()
	phase := phaseObservation("07:30:00", "planning", "implementing")
	for _, row := range []struct {
		name, fence, events string
	}{
		{"leave", `{"time":"2001-03-05T08:00:00Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"backlog"}`, ""},
		{"reopen", `{"time":"2001-03-05T08:00:00Z","msg":"admission orphan","issue":"ACME-1"}`, ""},
		{"generation", "", "[" + strings.Join([]string{acmeOneStatus(1, "07:00:00", "todo"), acmeOneStatus(2, "07:45:00", "backlog"), acmeOneStatus(3, "08:00:00", "todo")}, ",") + "]"},
		{"linger", `{"time":"2001-03-05T08:00:00Z","msg":"workflow: tree lingers","tree":"ACME-1","generation":1,"until":"2001-03-05T08:20:00Z"}`, ""},
		{"linger closed", `{"time":"2001-03-05T08:00:00Z","msg":"workflow: linger closed the tree","tree":"ACME-1","generation":1,"issues":1}`, ""},
		{"hold release", `{"time":"2001-03-05T08:00:00Z","msg":"workflow: a held phase is released","issue":"ACME-1","phase":"implementing","reason":"operator_retry"}`, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			out := filepath.Join(t.TempDir(), "raw")
			f, _ := phaseCarryFixture(t, out)
			if row.events != "" {
				f.cfg.DispatchURL = f.dispatchServing(t, row.events)
			}
			// Visit the fence first, then the older observation: a tombstone must survive.
			f.cfg.Logs = append(f.cfg.Logs, writeInput(t, t.TempDir(), "fence.jsonl", row.fence+"\n"), writeInput(t, t.TempDir(), "phase.jsonl", phase+"\n"))
			if _, err := Collect(context.Background(), f.cfg); err != nil {
				t.Fatal(err)
			}
			// A stale carry from a collector without the fence must also be removed on refresh.
			sum := sha256.Sum256([]byte(phase + "\n"))
			writeRecord(t, out, phaseCarryPath, []byte(fmt.Sprintf(`{"sourceSha256":"%x","line":%s}`+"\n", sum, phase)))
			f.cfg.Resume, f.cfg.RefreshLogs = true, true
			if _, err := Collect(context.Background(), f.cfg); err != nil {
				t.Fatal(err)
			}
			w, err := raw.Build(out, raw.BuildOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if len(w.Issues["ACME-1"].Timeline.Segments) != 0 {
				t.Errorf("fenced phase supplied work: %+v", w.Issues["ACME-1"].Timeline.Segments)
			}
			if content := rawFiles(t, out)[phaseCarryPath]; len(content) != 0 {
				t.Errorf("fenced phase survived: %s", content)
			}
		})
	}
}

func TestPreReachPhasesUseRecordedTimeAndStableDuplicateOrder(t *testing.T) {
	t.Parallel()
	implementing := phaseObservation("08:40:00", "planning", "implementing")
	tested := phaseObservation("08:40:00", "implementing", "testing")
	left := `{"time":"2001-03-05T08:40:00Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"backlog"}`
	for _, row := range []struct {
		name                string
		lines               []string
		again, want, source string
	}{
		{"latest recorded time", []string{implementing}, phaseObservation("08:00:00", "admitted", "planning"), "implementing", implementing},
		{"equal time", []string{implementing, tested}, "", "testing", tested},
		{"duplicate does not move again", []string{implementing, tested}, implementing, "testing", tested},
		{"reverse equal time", []string{tested, implementing}, tested, "implementing", implementing},
		{"move then leave", []string{implementing, left}, implementing, "", ""},
		{"leave then move", []string{left, implementing}, left, "implementing", implementing},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			out := filepath.Join(t.TempDir(), "raw")
			f, _ := phaseCarryFixture(t, out)
			f.cfg.Logs = append(f.cfg.Logs, writeInput(t, t.TempDir(), "latest.jsonl", strings.Join(row.lines, "\n")+"\n"))
			if row.again != "" {
				f.cfg.Logs = append(f.cfg.Logs, writeInput(t, t.TempDir(), "older-or-copy.jsonl", row.again+"\n"))
			}
			if _, err := Collect(context.Background(), f.cfg); err != nil {
				t.Fatal(err)
			}
			w, err := raw.Build(out, stretchRecord(t))
			if err != nil {
				t.Fatal(err)
			}
			if row.want == "" {
				if got := w.Issues["ACME-1"].Timeline.Segments; len(got) != 0 {
					t.Errorf("equal-time exit did not fence the phase: %+v", got)
				}
			} else {
				requireInitialPhysicalPhase(t, w, "ACME-1", row.want, row.source)
			}
		})
	}
}

// A root's todo over in_progress before the reach, with no hold in its history, is held to the
// reader's rule: a read build in force at each move, and the carried phase of the root's run that
// stands at 08:00, the evidence that the root neither lingers nor stands done there. The todo
// opens no run, so the carried physical phase is the root's initial state.
func TestARootTodoOverAnActiveStatusKeepsItsCarriedPhysicalPhase(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	f, _ := phaseCarryFixture(t, out)
	f.cfg.DispatchURL = f.dispatchServing(t, heldRootRetried())
	phase := phaseObservation("07:30:00", "planning", "implementing")
	f.cfg.Logs = append(f.cfg.Logs, writeInput(t, t.TempDir(), "phase.jsonl", phase+"\n"))
	if _, err := Collect(context.Background(), f.cfg); err != nil {
		t.Fatal(err)
	}
	w, err := raw.Build(out, stretchRecord(t))
	if err != nil {
		t.Fatal(err)
	}
	requireInitialPhysicalPhase(t, w, "ACME-1", "implementing", phase)
}

func TestAResumeRecomputesPhysicalPhaseWithoutRewritingTheKeptLog(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	f, _ := phaseCarryFixture(t, out)
	phase := phaseObservation("08:40:00", "planning", "implementing")
	f.cfg.Logs = append(f.cfg.Logs, writeInput(t, t.TempDir(), "phase.jsonl", phase+"\n"))
	if _, err := Collect(context.Background(), f.cfg); err != nil {
		t.Fatal(err)
	}
	log := readRaw(t, out, raw.RawLogFile)
	// A complete but stale carry must not substitute for the gathered phase on resume.
	writeRaw(t, out, phaseCarryPath, nil)
	f.cfg.Resume = true
	if _, err := Collect(context.Background(), f.cfg); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(log, readRaw(t, out, raw.RawLogFile)) {
		t.Error("resume rewrote ordinary input")
	}
	w, err := raw.Build(out, stretchRecord(t))
	if err != nil {
		t.Fatal(err)
	}
	requireInitialPhysicalPhase(t, w, "ACME-1", "implementing", phase)
	if err := os.Remove(filepath.Join(out, phaseCarryPath)); err != nil {
		t.Fatal(err)
	}
	if _, err := Collect(context.Background(), f.cfg); err != nil {
		t.Fatal(err)
	}
	if len(readRaw(t, out, phaseCarryPath)) == 0 {
		t.Error("resume did not recover a missing phase carry")
	}
}

func TestARefreshRewritesPhaseCarryUnderTheGenerationRuleAndOwnsEmptyFiles(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	f, plain := phaseCarryFixture(t, out)
	f.cfg.DispatchURL = f.dispatchServing(t, "["+strings.Join([]string{acmeOneStatus(1, "07:00:00", "todo"), acmeOneStatus(2, "07:45:00", "backlog"), acmeOneStatus(3, "08:00:00", "todo")}, ",")+"]")
	phase := phaseObservation("07:30:00", "planning", "implementing")
	source := phase + "\n"
	f.cfg.Logs = append(f.cfg.Logs, writeInput(t, t.TempDir(), "phase.jsonl", source))
	if _, err := Collect(context.Background(), f.cfg); err != nil {
		t.Fatal(err)
	}
	// Simulate an older collector that failed to apply the generation fence.
	sum := sha256.Sum256([]byte(source))
	writeRecord(t, out, phaseCarryPath, []byte(fmt.Sprintf(`{"sourceSha256":"%x","line":%s}`+"\n", sum, phase)))
	log := readRaw(t, out, raw.RawLogFile)
	f.cfg.Resume, f.cfg.RefreshLogs = true, true
	for _, logs := range [][]string{f.cfg.Logs, {plain}} {
		f.cfg.Logs = logs
		if _, err := Collect(context.Background(), f.cfg); err != nil {
			t.Fatal(err)
		}
		if content := readRaw(t, out, phaseCarryPath); len(content) != 0 {
			t.Errorf("refresh retained a fenced phase: %s", content)
		}
		w, err := raw.Build(out, raw.BuildOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if w.RawFiles[phaseCarryPath] == "" || !bytes.Equal(log, readRaw(t, out, raw.RawLogFile)) {
			t.Error("refresh lost empty-file ownership or changed ordinary log bytes")
		}
		var marker map[string]json.RawMessage
		decodeRaw(t, readRaw(t, out, collectMarkerFile), &marker)
		if string(marker["carriedPhases"]) != `"carried/phases.jsonl"` {
			t.Error("refresh marker lost empty phase carry")
		}
	}
}

func TestACollectionChecksTheWholeSourceBeforePublishingPhaseCarry(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	f, plain := phaseCarryFixture(t, out)
	phase := phaseObservation("08:40:00", "planning", "implementing") + "\n"
	dir := t.TempDir()
	source := writeInput(t, dir, "phase.jsonl", phase+`{"time":"2001-03-05T08:59:00Z","msg":"source continues"}`+"\n")
	sum := sha256.Sum256([]byte(phase))
	f.cfg.Logs = []string{plain, source}
	f.cfg.Manifests = []string{writeInput(t, dir, "manifest.sha256", fmt.Sprintf("%x  phase.jsonl\n", sum))}
	mark := f.mark()
	if _, err := Collect(context.Background(), f.cfg); err == nil || !strings.Contains(err.Error(), "did not arrive whole") {
		t.Fatalf("collection = %v; want complete-source digest refusal", err)
	}
	if _, present := rawFiles(t, out)[phaseCarryPath]; present || len(f.since(mark)) != 0 {
		t.Error("a source that failed its digest published a phase or reached remote reads")
	}
}

func TestCarriedPhysicalPhaseBytesSurviveMultilineCollectionAndRefresh(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	f, _ := phaseCarryFixture(t, out)
	phase := strings.ReplaceAll(phaseObservation("08:40:00", "planning", "implementing"), ", ", ",\n  ")
	source := "[\n" + phase + "\n]\n"
	f.cfg.Logs = append(f.cfg.Logs, writeInput(t, t.TempDir(), "phase.json", source))
	for range 2 {
		if _, err := Collect(context.Background(), f.cfg); err != nil {
			t.Fatal(err)
		}
		var record struct {
			SourceSHA256 string `json:"sourceSha256"`
			Line         string `json:"line"`
		}
		decodeRaw(t, readRaw(t, out, phaseCarryPath), &record)
		sum := sha256.Sum256([]byte(source))
		if record.Line != phase || record.SourceSHA256 != fmt.Sprintf("%x", sum) {
			t.Errorf("multiline phase payload or source digest changed: %+v", record)
		}
		w, err := raw.Build(out, stretchRecord(t))
		if err != nil {
			t.Fatal(err)
		}
		requireInitialPhysicalPhase(t, w, "ACME-1", "implementing", phase)
		f.cfg.Resume, f.cfg.RefreshLogs = true, true
	}
}

// stretchRecord is a release record of the fixtures' build, 958173da, over the day: the reach opens
// before the first part's boot, so the record names the build in force until that boot, never the
// first part extended back.
func stretchRecord(t *testing.T) raw.BuildOptions {
	t.Helper()
	return raw.BuildOptions{ReleaseRecord: []raw.ReleaseSpan{{From: at(t, "2001-03-05T06:00:00Z"), To: at(t, "2001-03-05T12:00:00Z"),
		Daemon: "running", Builds: []raw.ReleaseBuild{{Commit: "958173da0ea4cd03290a1964edf9eb92e6685200"}},
		Evidence: []string{"synthetic deployment record"}}}}
}

func TestCandidateReleaseCollectionCarriesAggregatePhaseAndKeepsMember(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, aggregate, fence string
		generation             bool
		want                   int
	}{
		{"task done is not a tree exit", "implementing", "", false, 2},
		{"missing aggregate stays fenced out of open carries", "", "", false, 1},
		{"aggregate done fences the tree", "done", "", false, 0},
		{"native leave still fences the tree", "implementing", `{"time":"2001-03-05T08:50:00Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"backlog"}`, false, 0},
		{"root generation still fences members", "implementing", "", true, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			c := &collection{reach: at(t, "2001-03-05T09:00:00Z"),
				issues: map[string]*issueFacts{"ACME-1": {}, "ACME-2": {}}}
			digest := strings.Repeat("a", 64)
			lines := []string{
				`{"time":"2001-03-05T08:30:00Z","msg":"workflow: phase changed","issue":"ACME-2","tree":"ACME-1","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`,
				fmt.Sprintf(`{"time":"2001-03-05T08:40:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","task":"t1","from":"testing","to":"done","issuePhase":%q,"trigger":"tester_passed","status":"in_progress"}`, row.aggregate),
			}
			if row.fence != "" {
				lines = append(lines, row.fence)
			}
			if row.generation {
				c.issues["ACME-1"].todos = []generationTodo{{at: at(t, "2001-03-05T08:50:00Z")}}
			}
			for _, line := range lines {
				parsed, err := raw.ParseLogLine([]byte(line))
				if err != nil {
					t.Fatal(err)
				}
				if err := c.carryPhase([]byte(line), parsed, &digest); err != nil {
					t.Fatal(err)
				}
			}
			carried, _, _ := c.carriedPhaseLines()
			if len(carried) != row.want {
				t.Fatalf("physical carries=%d, want %d: %s", len(carried), row.want, carried)
			}
			if row.name == "missing aggregate stays fenced out of open carries" {
				_, phase, err := raw.ParseCarriedPhaseLine(carried[0])
				if err != nil || phase.Issue != "ACME-2" {
					t.Fatalf("missing aggregate carried an incomplete root or dropped the member: %+v, %v", phase, err)
				}
				return
			}
			for _, line := range carried {
				_, phase, err := raw.ParseCarriedPhaseLine(line)
				if err != nil || phase.PhysicalPhase() != raw.PhaseImplementing {
					t.Fatalf("collector did not preserve an open physical observation: %+v, %v", phase, err)
				}
				if phase.Issue == "ACME-1" && (phase.Task != "t1" || phase.To != raw.PhaseDone) {
					t.Fatalf("collector erased the task transition: %+v", phase)
				}
			}
		})
	}
}
