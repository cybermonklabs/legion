package raw

import (
	"crypto/sha256"
	"encoding/hex"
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

// writeRawDir writes a raw window directory of its own: every file of files under its
// slash-separated name, and raw.json holding manifest with the sha256 of each. It answers the
// directory, which Build reads.
func writeRawDir(t *testing.T, manifest RawManifest, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	manifest.Format = RawFormat
	manifest.Files = make(map[string]string, len(files))
	for name, content := range files {
		path := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256([]byte(content))
		manifest.Files[name] = hex.EncodeToString(sum[:])
	}
	encoded, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, RawManifestFile), encoded, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// jsonLines is one raw input file: each JSON object on a line of its own.
func jsonLines(line ...string) string { return strings.Join(line, "\n") + "\n" }

// shortWindow is the manifest of a window of 2001-03-05, from 10:00 to 12:00 with an hour of
// reach before it, under one part the boot line at 09:00:05 starts.
func shortWindow(t *testing.T) RawManifest {
	t.Helper()
	return RawManifest{
		Project:      "ACME",
		From:         mustAt(t, "2001-03-05T10:00:00Z"),
		To:           mustAt(t, "2001-03-05T12:00:00Z"),
		Before:       window.Duration(time.Hour),
		TickInterval: window.Duration(5 * time.Minute),
		Parts: []RawPart{{
			Start:   mustAt(t, "2001-03-05T09:00:00Z"),
			Release: "legion-v20.42.5",
			Commit:  "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			Rule:    "legion-v20.42.5",
		}},
	}
}

// bootLine is the `legion daemon started` line every window's first part snaps to.
const bootLine = `{"time":"2001-03-05T09:00:05Z","level":"INFO","msg":"legion daemon started","project":"ACME","admissionCap":4}`

// createdLine is the Dispatch event that creates ACME-1 at 09:05, in todo and labelled legion.
const createdLine = `{"id":101,"seq":1,"issue_key":"ACME-1","project":"ACME","type":"issue.created","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T09:05:00Z","payload":{"key":"ACME-1","project":"ACME","status":"todo","rank":"a0","priority":1,"labels":["legion"],"parent":null,"blocked_by":[],"changed":["status"]}}`

// segmentOf is the work segment of iss's visit to phase, or nil where it has none.
func segmentOf(iss *window.Issue, phase string) *window.WorkSegment {
	for i := range iss.Timeline.Segments {
		if iss.Timeline.Segments[i].Phase == phase {
			return &iss.Timeline.Segments[i]
		}
	}
	return nil
}

// Retro is the implementer's phase, as the daemon's own role for it is (internal/phase.RoleFor).
// So a retro visit's work segment is the implementer's and is no workerless stretch, a claim that
// fails in retro begins that role's hold, and the operator's retry of that worker with a fresh
// session, which no hold stood for, is recorded.
func TestRetroIsTheImplementersPhase(t *testing.T) {
	t.Parallel()
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile: jsonLines(
			bootLine,
			`{"time":"2001-03-05T10:00:10Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"admitted","to":"planning","trigger":"gate_opened","status":"in_progress"}`,
			`{"time":"2001-03-05T10:05:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`,
			`{"time":"2001-03-05T10:10:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"implementing","to":"testing","trigger":"implementation_ready","status":"in_progress"}`,
			`{"time":"2001-03-05T10:15:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"testing","to":"reviewing","trigger":"tester_passed","status":"in_progress"}`,
			`{"time":"2001-03-05T10:20:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"reviewing","to":"accepting","trigger":"review_approved","status":"in_progress"}`,
			`{"time":"2001-03-05T10:25:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"accepting","to":"retro","trigger":"sign_off","status":"in_progress"}`,
			`{"time":"2001-03-05T10:26:00Z","level":"INFO","msg":"supervise: launched","claim":"legion-acme-acme-1-implementer","generation":1,"incarnation":"00000000-0000-4000-8000-000000000001/1","resumed":false}`,
			`{"time":"2001-03-05T10:30:00Z","level":"INFO","msg":"supervise: a turn started","claim":"legion-acme-acme-1-implementer","generation":1}`,
			`{"time":"2001-03-05T10:40:00Z","level":"ERROR","msg":"supervise: claim failed","claim":"legion-acme-acme-1-implementer","cause":"died","why":"deaths with work outstanding ran out"}`,
			`{"time":"2001-03-05T10:50:00Z","level":"INFO","msg":"workflow: a held phase is released","issue":"ACME-1","phase":"retro","reason":"the operator retried this phase's worker"}`,
			`{"time":"2001-03-05T10:51:00Z","level":"INFO","msg":"supervise: launched","claim":"legion-acme-acme-1-implementer","generation":1,"incarnation":"00000000-0000-4000-8000-000000000001/1","resumed":false}`,
			`{"time":"2001-03-05T11:00:00Z","level":"INFO","msg":"workflow: a held phase is released","issue":"ACME-1","phase":"retro","reason":"the operator retried this phase's worker"}`,
		),
		RawEventsDir + "/ACME-1.jsonl": jsonLines(
			`{"id":101,"seq":1,"issue_key":"ACME-1","project":"ACME","type":"issue.created","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T09:30:00Z","payload":{"key":"ACME-1","project":"ACME","status":"todo","rank":"a0","priority":1,"labels":["legion"],"parent":null,"blocked_by":[],"changed":["status"]}}`,
		),
	})

	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	iss := w.Issues["ACME-1"]
	if iss == nil {
		t.Fatal("missing ACME-1")
	}

	wantSegment := window.WorkSegment{
		Phase:   "retro",
		Role:    "implementer",
		Start:   mustAt(t, "2001-03-05T10:25:00Z"),
		EndedBy: "open",
	}
	got := segmentOf(iss, "retro")
	if got == nil {
		t.Fatalf("no retro segment in %+v", iss.Timeline.Segments)
	}
	if *got != wantSegment {
		t.Errorf("retro segment = %+v, want %+v", *got, wantSegment)
	}

	wantHolds := []window.HoldSpan{{
		Start:   mustAt(t, "2001-03-05T10:40:00Z"),
		End:     mustAt(t, "2001-03-05T10:50:00Z"),
		EndedBy: "released",
		From:    "retro",
		Role:    "implementer",
		Reason:  "died",
	}}
	if !reflect.DeepEqual(iss.Holds, wantHolds) {
		t.Errorf("Holds = %+v, want %+v", iss.Holds, wantHolds)
	}

	wantRetries := []window.FreshRetry{{At: mustAt(t, "2001-03-05T11:00:00Z"), Phase: "retro", Role: "implementer"}}
	if !reflect.DeepEqual(iss.Timeline.FreshRetries, wantRetries) {
		t.Errorf("FreshRetries = %+v, want %+v", iss.Timeline.FreshRetries, wantRetries)
	}
}

// An issue that stands at the window's start in a phase its rule keeps a slot in, whose last slot
// line gave its slot back before the start and whose worker then started again, held a slot at the
// start by a path no line of the window shows: the reader gives it that slot span, from the end of
// its last slot until the rule gives it back.
func TestAnIssueHoldingASlotAtTheStartByNoLineGetsItsSlotSpan(t *testing.T) {
	t.Parallel()
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile: jsonLines(
			bootLine,
			`{"time":"2001-03-05T09:10:00Z","level":"INFO","msg":"admission: a pass moved slots","slots":1,"cap":4,"given":[{"issue":"ACME-1","kind":"queued_root"}],"taken":null,"passed":null}`,
			`{"time":"2001-03-05T09:12:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"admitted","to":"planning","trigger":"gate_opened","status":"in_progress"}`,
			`{"time":"2001-03-05T09:15:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`,
			`{"time":"2001-03-05T09:20:00Z","level":"INFO","msg":"admission: a pass moved slots","slots":0,"cap":4,"given":null,"taken":[{"issue":"ACME-1","reason":"waits"}],"passed":null}`,
			`{"time":"2001-03-05T09:40:00Z","level":"INFO","msg":"supervise: a turn started","claim":"legion-acme-acme-1-implementer","generation":1}`,
			`{"time":"2001-03-05T09:55:00Z","level":"INFO","msg":"supervise: a turn ended","claim":"legion-acme-acme-1-implementer","generation":1}`,
			`{"time":"2001-03-05T10:30:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"implementing","to":"testing","trigger":"implementation_ready","status":"in_progress"}`,
			`{"time":"2001-03-05T10:45:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"testing","to":"reviewing","trigger":"tester_passed","status":"in_progress"}`,
			`{"time":"2001-03-05T11:00:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"reviewing","to":"accepting","trigger":"review_approved","status":"in_progress"}`,
		),
		RawEventsDir + "/ACME-1.jsonl": jsonLines(createdLine),
	})

	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	want := []window.SlotSpan{
		{Start: mustAt(t, "2001-03-05T09:10:00Z"), End: mustAt(t, "2001-03-05T09:20:00Z"), Kind: "queued_root", Reason: "waits"},
		{Start: mustAt(t, "2001-03-05T09:20:00Z"), End: mustAt(t, "2001-03-05T11:00:00Z"), Inferred: true},
	}
	if got := w.Issues["ACME-1"].Timeline.Slots; !reflect.DeepEqual(got, want) {
		t.Errorf("Slots =\n  %+v\nwant\n  %+v", got, want)
	}
}

// A turn line's generation is its claim's, the count of the claim's launches, and not the issue's
// run generation. So the worker turn of a later launch, here the claim's third, of an issue whose
// one entry is its generation 1 and whose slot no line names is still the record's sight of the
// slot it held at the window's start: the reader gives it that slot span, from its entry into the
// run of phases that keep a slot until the rule gives it back.
func TestAWorkerTurnOfALaterLaunchOfItsClaimShowsTheSlotAtTheStart(t *testing.T) {
	t.Parallel()
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile: jsonLines(
			bootLine,
			`{"time":"2001-03-05T09:12:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"admitted","to":"planning","trigger":"gate_opened","status":"in_progress"}`,
			`{"time":"2001-03-05T09:15:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`,
			`{"time":"2001-03-05T09:40:00Z","level":"INFO","msg":"supervise: a turn started","claim":"legion-acme-acme-1-implementer","generation":3}`,
			`{"time":"2001-03-05T09:55:00Z","level":"INFO","msg":"supervise: a turn ended","claim":"legion-acme-acme-1-implementer","generation":3}`,
			`{"time":"2001-03-05T10:30:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"implementing","to":"testing","trigger":"implementation_ready","status":"in_progress"}`,
			`{"time":"2001-03-05T10:45:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"testing","to":"reviewing","trigger":"tester_passed","status":"in_progress"}`,
			`{"time":"2001-03-05T11:00:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"reviewing","to":"accepting","trigger":"review_approved","status":"in_progress"}`,
		),
		RawEventsDir + "/ACME-1.jsonl": jsonLines(createdLine),
	})

	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	in := w.Issues["ACME-1"].Timeline
	if len(in.Entries) != 1 || in.Entries[0].Generation != 1 || len(in.Turns) != 1 || in.Turns[0].Generation != 3 {
		t.Fatalf("the fixture lost its one generation-1 entry or its turn of claim generation 3: entries %+v, turns %+v", in.Entries, in.Turns)
	}
	want := []window.SlotSpan{
		{Start: mustAt(t, "2001-03-05T09:12:00Z"), End: mustAt(t, "2001-03-05T11:00:00Z"), Inferred: true},
	}
	if !reflect.DeepEqual(in.Slots, want) {
		t.Errorf("Slots =\n  %+v\nwant\n  %+v", in.Slots, want)
	}
}

// Under a rule that gives the slot back at the merger's ready mark (legion-v19.57.3), an issue
// that stands in merging at the window's start, holds a slot there by no line, and whose merger
// marks it ready after the start gives its slot back at that mark: the slot the reader infers at
// the start ends there. When a later part whose rule keeps no slot in merging boots after the
// start and before the mark, here legion-v20.42.5 starting at 10:20:05, its boot admission
// reconcile ends the standing merging slot at that `legion daemon started` instant (never at the
// earlier 10:20:00 first line, and never at the 10:30 mark).
// No part rule both ignores ready marks and keeps a slot in merging, so a mark under such a part
// cannot occur. The later-part row instead checks the boot's give-back for the standing phase.
func TestASlotInferredAtTheStartEndsAtALaterReadyMarkItsRuleReads(t *testing.T) {
	t.Parallel()
	lines := []string{
		bootLine,
		`{"time":"2001-03-05T09:12:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"admitted","to":"planning","trigger":"gate_opened","status":"in_progress"}`,
		`{"time":"2001-03-05T09:15:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`,
		`{"time":"2001-03-05T09:20:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"implementing","to":"testing","trigger":"implementation_ready","status":"in_progress"}`,
		`{"time":"2001-03-05T09:25:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"testing","to":"reviewing","trigger":"tester_passed","status":"in_progress"}`,
		`{"time":"2001-03-05T09:30:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"reviewing","to":"accepting","trigger":"review_approved","status":"in_progress"}`,
		`{"time":"2001-03-05T09:35:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"accepting","to":"retro","trigger":"sign_off","status":"in_progress"}`,
		`{"time":"2001-03-05T09:40:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"retro","to":"merging","trigger":"retro_completed","status":"in_progress"}`,
		`{"time":"2001-03-05T09:45:00Z","level":"INFO","msg":"supervise: a turn started","claim":"legion-acme-acme-1-merger","generation":1}`,
		`{"time":"2001-03-05T09:55:00Z","level":"INFO","msg":"supervise: a turn ended","claim":"legion-acme-acme-1-merger","generation":1}`,
	}
	ready := `{"time":"2001-03-05T10:30:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"merging","to":"awaiting_merge","trigger":"ready","status":"in_progress"}`
	mark := mustAt(t, "2001-03-05T10:30:00Z")
	for _, row := range []struct {
		name string
		// restart boots a part under legion-v20.42.5 at 10:20:05, before the mark.
		restart bool
		rule    string
		end     time.Time
	}{
		{name: "the rule reads the mark", rule: "legion-v19.57.3", end: mark},
		{name: "a later boot gives back the slot for its standing phase", restart: true, rule: "legion-v20.42.5", end: mustAt(t, "2001-03-05T10:20:05Z")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			manifest := shortWindow(t)
			manifest.Parts[0].Release, manifest.Parts[0].Rule = "legion-v19.57.3", "legion-v19.57.3"
			log := slices.Clone(lines)
			if row.restart {
				manifest.Parts = append(manifest.Parts, RawPart{
					Start: mustAt(t, "2001-03-05T10:20:00Z"), Release: "legion-v20.42.5",
					Commit: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", Rule: "legion-v20.42.5",
				})
				log = append(log,
					`{"time":"2001-03-05T10:20:00Z","level":"INFO","msg":"legion workflow boot stage","stage":"prompts"}`,
					`{"time":"2001-03-05T10:20:05Z","level":"INFO","msg":"legion daemon started","project":"ACME","admissionCap":4}`,
				)
			}
			dir := writeRawDir(t, manifest, map[string]string{
				RawLogFile:                     jsonLines(append(log, ready)...),
				RawEventsDir + "/ACME-1.jsonl": jsonLines(createdLine),
			})

			w, err := Build(dir, BuildOptions{})
			if err != nil {
				t.Fatalf("Build: %v", err)
			}
			in := w.Issues["ACME-1"].Timeline
			var rule string
			for _, part := range w.Parts {
				if !mark.Before(part.From) && mark.Before(part.To) {
					rule = part.Rule
				}
			}
			if !reflect.DeepEqual(in.Ready, []time.Time{mark}) || rule != row.rule {
				t.Fatalf("the fixture lost its ready mark at %s under %s: ready marks %v, rule %q", mark, row.rule, in.Ready, rule)
			}
			want := []window.SlotSpan{{Start: mustAt(t, "2001-03-05T09:12:00Z"), End: row.end, Inferred: true}}
			if !reflect.DeepEqual(in.Slots, want) {
				t.Errorf("Slots =\n  %+v\nwant\n  %+v", in.Slots, want)
			}
		})
	}
}

// Under a rule that gives the slot back at the merger's ready mark (legion-v19.57.3), an issue
// whose carried phase keeps a slot at the reach and that no slot line names holds the slot the
// reader infers from the reach. The reach opens before the first part's boot at 09:00:05, so the
// release record names the build in force there (9542c6fb, legion-v19.57.3's tag): the first part
// is never extended back. From the window's start that rule is known to be in force, so the
// merger's ready mark after the start, in the visit to merging its run of phases reached before the
// start, ends that slot.
func TestASlotInferredInTheReachEndsAtALaterReadyMarkItsRuleReads(t *testing.T) {
	t.Parallel()
	manifest := shortWindow(t)
	manifest.Parts[0].Release, manifest.Parts[0].Rule = "legion-v19.57.3", "legion-v19.57.3"
	dir := writeRawDir(t, manifest, map[string]string{
		RawLogFile: jsonLines(
			bootLine,
			`{"time":"2001-03-05T09:10:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"testing","to":"reviewing","trigger":"tester_passed","status":"in_progress"}`,
			`{"time":"2001-03-05T09:20:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"reviewing","to":"accepting","trigger":"review_approved","status":"in_progress"}`,
			`{"time":"2001-03-05T09:30:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"accepting","to":"retro","trigger":"sign_off","status":"in_progress"}`,
			`{"time":"2001-03-05T09:40:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"retro","to":"merging","trigger":"retro_completed","status":"in_progress"}`,
			`{"time":"2001-03-05T10:30:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"merging","to":"awaiting_merge","trigger":"ready","status":"in_progress"}`,
		),
		RawEventsDir + "/ACME-1.jsonl": stateEvent("ACME-1", 1, "07:00:00", "todo", "", nil),
		phaseCarryTestFile:             jsonLines(phaseCarryRecord(`{"time":"2001-03-05T08:40:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"implementing","to":"testing","trigger":"implementation_ready","status":"in_progress"}`)),
	})

	w, err := Build(dir, recordOf(t, []string{"09:00:00", "09:00:05", reentryCommits["legion-v19.57.3"]}))
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	in := w.Issues["ACME-1"].Timeline
	mark := mustAt(t, "2001-03-05T10:30:00Z")
	if !reflect.DeepEqual(in.Ready, []time.Time{mark}) {
		t.Fatalf("the fixture lost its one ready mark at %s: ready marks %v", mark, in.Ready)
	}
	want := []window.SlotSpan{{Start: mustAt(t, "2001-03-05T09:00:00Z"), End: mark, Before: true, Inferred: true}}
	if !reflect.DeepEqual(in.Slots, want) {
		t.Errorf("Slots =\n  %+v\nwant\n  %+v", in.Slots, want)
	}
}

// A visit that a pass move ends — here the design gate opening on an issue at admitted — ends its
// work segment at that move where no turn of its worker ended inside it: the segment of a visit
// the record shows leaving its phase is no segment the window's end cut, which a run would read
// as work that runs on to the end of the window's reach.
func TestAVisitAPassMoveEndsWithNoTurnEndsAtTheMove(t *testing.T) {
	t.Parallel()
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile: jsonLines(
			bootLine,
			`{"time":"2001-03-05T10:00:00Z","level":"INFO","msg":"admission: a pass moved slots","slots":1,"cap":4,"given":[{"issue":"ACME-1","kind":"queued_root"}],"taken":null,"passed":null}`,
			`{"time":"2001-03-05T10:00:10Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"admitted","to":"planning","trigger":"gate_opened","status":"in_progress"}`,
			`{"time":"2001-03-05T10:05:00Z","level":"INFO","msg":"supervise: a turn started","claim":"legion-acme-acme-1-planner","generation":1}`,
			`{"time":"2001-03-05T10:30:00Z","level":"INFO","msg":"supervise: a turn ended","claim":"legion-acme-acme-1-planner","generation":1}`,
			`{"time":"2001-03-05T10:31:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`,
		),
		RawEventsDir + "/ACME-1.jsonl": jsonLines(
			`{"id":101,"seq":1,"issue_key":"ACME-1","project":"ACME","type":"issue.created","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T09:30:00Z","payload":{"key":"ACME-1","project":"ACME","status":"todo","rank":"a0","priority":1,"labels":["legion"],"parent":null,"blocked_by":[],"changed":["status"]}}`,
		),
	})

	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	iss := w.Issues["ACME-1"]
	if iss == nil {
		t.Fatal("missing ACME-1")
	}
	got := segmentOf(iss, "admitted")
	if got == nil {
		t.Fatalf("no admitted segment in %+v", iss.Timeline.Segments)
	}
	want := struct {
		start, end      time.Time
		endedBy, reason string
	}{mustAt(t, "2001-03-05T10:00:00Z"), mustAt(t, "2001-03-05T10:00:10Z"), "move", "gate_opened"}
	if !got.Start.Equal(want.start) || !got.End.Equal(want.end) || got.EndedBy != want.endedBy || got.Outcome != want.reason {
		t.Errorf("admitted segment runs %s to %s, ended by %q with outcome %q; want %s to %s, ended by %q with outcome %q",
			got.Start, got.End, got.EndedBy, got.Outcome, want.start, want.end, want.endedBy, want.reason)
	}
}

// The daemon tells an issue's wait on its children once for a generation of its tree, so a root
// whose last open child closed, and that its architect files another child under before its own
// phase starts, waits for that child with no line of its own: the reader gives it that second
// wait and ends the first one at the child that closed.
func TestARootThatFilesAnotherChildWaitsForItsChildrenAgain(t *testing.T) {
	t.Parallel()
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile: jsonLines(
			bootLine,
			`{"time":"2001-03-05T10:10:00Z","level":"INFO","msg":"admission: an issue waits for the Dispatch children under it","issue":"ACME-1","tree":"ACME-1","generation":1,"children":1}`,
		),
		RawEventsDir + "/ACME-1.jsonl": jsonLines(
			`{"id":101,"seq":1,"issue_key":"ACME-1","project":"ACME","type":"issue.created","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T10:00:00Z","payload":{"key":"ACME-1","project":"ACME","status":"todo","rank":"a0","priority":1,"labels":["legion"],"parent":null,"blocked_by":[],"changed":["status"]}}`,
		),
		RawEventsDir + "/ACME-2.jsonl": jsonLines(
			`{"id":201,"seq":1,"issue_key":"ACME-2","project":"ACME","type":"issue.created","actor":{"kind":"session","id":"legion-daemon:ACME"},"created_at":"2001-03-05T10:05:00Z","payload":{"key":"ACME-2","project":"ACME","status":"todo","rank":"b0","priority":1,"labels":["legion"],"parent":"ACME-1","blocked_by":[],"changed":["status"]}}`,
			`{"id":202,"seq":2,"issue_key":"ACME-2","project":"ACME","type":"issue.closed","actor":{"kind":"session","id":"legion-daemon:ACME"},"created_at":"2001-03-05T10:20:00Z","payload":{"key":"ACME-2","project":"ACME","status":"done","rank":"b0","priority":1,"labels":["legion"],"parent":"ACME-1","blocked_by":[],"changed":["status"]}}`,
		),
		RawEventsDir + "/ACME-3.jsonl": jsonLines(
			`{"id":301,"seq":1,"issue_key":"ACME-3","project":"ACME","type":"issue.created","actor":{"kind":"session","id":"legion-daemon:ACME"},"created_at":"2001-03-05T10:30:00Z","payload":{"key":"ACME-3","project":"ACME","status":"todo","rank":"c0","priority":1,"labels":["legion"],"parent":"ACME-1","blocked_by":[],"changed":["status"]}}`,
		),
	})

	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	want := []window.Wait{
		{
			Kind: "children", Start: mustAt(t, "2001-03-05T10:10:00Z"), End: mustAt(t, "2001-03-05T10:20:00Z"),
			EndedBy: "child_done", On: []string{"ACME-2"}, Told: true,
		},
		{Kind: "children", Start: mustAt(t, "2001-03-05T10:30:00Z"), EndedBy: "open", On: []string{"ACME-3"}},
	}
	if got := w.Issues["ACME-1"].Timeline.Waits; !reflect.DeepEqual(got, want) {
		t.Errorf("Waits =\n  %+v\nwant\n  %+v", got, want)
	}
}

// The daemon's notice of a wait on children proves the tree's gate open at that moment, and the
// gate lines after it still close and open it: a gate that closes ends the wait, and the same gate
// opening again starts the next one.
func TestAfterANoticeTheChildrenWaitFollowsTheGateClosingAndOpeningAgain(t *testing.T) {
	t.Parallel()
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile: jsonLines(
			bootLine,
			`{"time":"2001-03-05T10:10:00Z","level":"INFO","msg":"admission: an issue waits for the Dispatch children under it","issue":"ACME-1","tree":"ACME-1","generation":1,"children":1}`,
			`{"time":"2001-03-05T10:30:00Z","level":"INFO","msg":"workflow: design gate closed","issue":"ACME-1","artifact":"art-1","version":2,"event":"version"}`,
			`{"time":"2001-03-05T10:50:00Z","level":"INFO","msg":"workflow: design gate opened","issue":"ACME-1","artifact":"art-1","version":2,"event":"approved"}`,
		),
		RawEventsDir + "/ACME-1.jsonl": jsonLines(
			`{"id":101,"seq":1,"issue_key":"ACME-1","project":"ACME","type":"issue.created","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T10:00:00Z","payload":{"key":"ACME-1","project":"ACME","status":"todo","rank":"a0","priority":1,"labels":["legion"],"parent":null,"blocked_by":[],"changed":["status"]}}`,
		),
		RawEventsDir + "/ACME-2.jsonl": jsonLines(
			`{"id":201,"seq":1,"issue_key":"ACME-2","project":"ACME","type":"issue.created","actor":{"kind":"session","id":"legion-daemon:ACME"},"created_at":"2001-03-05T10:05:00Z","payload":{"key":"ACME-2","project":"ACME","status":"todo","rank":"b0","priority":1,"labels":["legion"],"parent":"ACME-1","blocked_by":[],"changed":["status"]}}`,
		),
	})

	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	want := []window.Wait{
		{
			Kind: "children", Start: mustAt(t, "2001-03-05T10:10:00Z"), End: mustAt(t, "2001-03-05T10:30:00Z"),
			EndedBy: "gate_closed", On: []string{"ACME-2"}, Told: true,
		},
		{Kind: "children", Start: mustAt(t, "2001-03-05T10:50:00Z"), EndedBy: "open", On: []string{"ACME-2"}},
	}
	if got := w.Issues["ACME-1"].Timeline.Waits; !reflect.DeepEqual(got, want) {
		t.Errorf("Waits =\n  %+v\nwant\n  %+v", got, want)
	}
}

// The recorded releases' readmit of a root reopened while its tree lingers clears the linger and
// writes no `workflow: linger closed the tree`: the root's new entry ends the linger, so the
// children the root files in its new generation, under the gate it registered open, hold it in a
// wait.
func TestARootReopenedInsideItsLingerWaitsForItsChildrenAfterwards(t *testing.T) {
	t.Parallel()
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile: jsonLines(
			bootLine,
			`{"time":"2001-03-05T10:05:00Z","level":"INFO","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"done"}`,
			`{"time":"2001-03-05T10:05:00Z","level":"INFO","msg":"workflow: tree lingers","tree":"ACME-1","generation":1,"until":"2001-03-05T13:05:00Z"}`,
			`{"time":"2001-03-05T10:35:00Z","level":"INFO","msg":"workflow: design gate registered","issue":"ACME-1","artifact":"art-1","version":1,"open":true,"changes_requested":false,"step":"spec","gated_steps":["spec"]}`,
		),
		RawEventsDir + "/ACME-1.jsonl": jsonLines(
			`{"id":101,"seq":1,"issue_key":"ACME-1","project":"ACME","type":"issue.created","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T10:00:00Z","payload":{"key":"ACME-1","project":"ACME","status":"todo","rank":"a0","priority":1,"labels":["legion"],"parent":null,"blocked_by":[],"changed":["status"]}}`,
			`{"id":102,"seq":2,"issue_key":"ACME-1","project":"ACME","type":"issue.closed","actor":{"kind":"session","id":"legion-daemon:ACME"},"created_at":"2001-03-05T10:05:00Z","payload":{"key":"ACME-1","project":"ACME","status":"done","rank":"a0","priority":1,"labels":["legion"],"parent":null,"blocked_by":[],"changed":["status"]}}`,
			`{"id":103,"seq":3,"issue_key":"ACME-1","project":"ACME","type":"issue.updated","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T10:30:00Z","payload":{"key":"ACME-1","project":"ACME","status":"todo","rank":"a0","priority":1,"labels":["legion"],"parent":null,"blocked_by":[],"changed":["status"]}}`,
		),
		RawEventsDir + "/ACME-2.jsonl": jsonLines(
			`{"id":201,"seq":1,"issue_key":"ACME-2","project":"ACME","type":"issue.created","actor":{"kind":"session","id":"legion-daemon:ACME"},"created_at":"2001-03-05T10:40:00Z","payload":{"key":"ACME-2","project":"ACME","status":"todo","rank":"b0","priority":1,"labels":["legion"],"parent":"ACME-1","blocked_by":[],"changed":["status"]}}`,
		),
	})

	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	root := w.Issues["ACME-1"].Timeline
	wantLingers := []window.Linger{{At: mustAt(t, "2001-03-05T10:05:00Z"), Until: mustAt(t, "2001-03-05T13:05:00Z"), Closed: mustAt(t, "2001-03-05T10:30:00Z")}}
	if !reflect.DeepEqual(root.Lingers, wantLingers) {
		t.Errorf("Lingers =\n  %+v\nwant\n  %+v", root.Lingers, wantLingers)
	}
	wantWaits := []window.Wait{{Kind: "children", Start: mustAt(t, "2001-03-05T10:40:00Z"), EndedBy: "open", On: []string{"ACME-2"}}}
	if !reflect.DeepEqual(root.Waits, wantWaits) {
		t.Errorf("Waits =\n  %+v\nwant\n  %+v", root.Waits, wantWaits)
	}
}

// A child of a tree reads the tree's gate from the root's facts in time order, whatever order its
// key and the root's sort in: the root's carried registration, which the reader takes before any
// other line, opened the gate after the older verdict that asked for changes, so the child that
// files a child of its own under that open gate waits for it.
func TestAChildReadsItsRootsGateInTimeOrderPastACarriedRegistration(t *testing.T) {
	t.Parallel()
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile: jsonLines(bootLine),
		RawCarriedGatesFile: jsonLines(
			`{"sourceSha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","line":{"time":"2001-03-05T08:40:00Z","level":"INFO","msg":"workflow: design gate registered","issue":"ACME-9","artifact":"art-1","version":1,"open":true,"changes_requested":false,"step":"spec","gated_steps":["spec"]}}`,
		),
		RawEventsDir + "/ACME-9.jsonl": jsonLines(
			`{"id":901,"seq":1,"issue_key":"ACME-9","project":"ACME","type":"issue.created","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T08:00:00Z","payload":{"key":"ACME-9","project":"ACME","status":"todo","rank":"a0","priority":1,"labels":["legion"],"parent":null,"blocked_by":[],"changed":["status"]}}`,
			`{"id":902,"seq":2,"issue_key":"ACME-9","project":"ACME","type":"artifact.changes_requested","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T08:30:00Z","payload":{"artifact_id":"art-1","name":"spec.md","version":1,"reason":"another reading"}}`,
		),
		RawEventsDir + "/ACME-10.jsonl": jsonLines(
			`{"id":1001,"seq":1,"issue_key":"ACME-10","project":"ACME","type":"issue.created","actor":{"kind":"session","id":"legion-daemon:ACME"},"created_at":"2001-03-05T10:05:00Z","payload":{"key":"ACME-10","project":"ACME","status":"todo","rank":"b0","priority":1,"labels":["legion"],"parent":"ACME-9","blocked_by":[],"changed":["status"]}}`,
		),
		RawEventsDir + "/ACME-11.jsonl": jsonLines(
			`{"id":1101,"seq":1,"issue_key":"ACME-11","project":"ACME","type":"issue.created","actor":{"kind":"session","id":"legion-daemon:ACME"},"created_at":"2001-03-05T10:10:00Z","payload":{"key":"ACME-11","project":"ACME","status":"todo","rank":"c0","priority":1,"labels":["legion"],"parent":"ACME-10","blocked_by":[],"changed":["status"]}}`,
		),
	})

	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	want := []window.Wait{{Kind: "children", Start: mustAt(t, "2001-03-05T10:10:00Z"), EndedBy: "open", On: []string{"ACME-11"}}}
	if got := w.Issues["ACME-10"].Timeline.Waits; !reflect.DeepEqual(got, want) {
		t.Errorf("Waits =\n  %+v\nwant\n  %+v", got, want)
	}
}

// A merger's move back out of merging reads as a conflict from the post that names one only where
// the project's daemon wrote the post: the same words from a person leave the move the send-back
// the line gives.
func TestAConflictPostCountsOnlyFromTheDaemonsSession(t *testing.T) {
	t.Parallel()
	post := func(id int, key, actorKind, actorID string) string {
		return fmt.Sprintf(`{"id":%d,"seq":2,"issue_key":%q,"project":"ACME","type":"message.created",`+
			`"actor":{"kind":%q,"id":%q},"created_at":"2001-03-05T10:15:00Z",`+
			`"payload":{"body":"Legion moved this issue from merging back to implementing at the merger's request: `+
			`the base moved and the merge now conflicts."}}`, id, key, actorKind, actorID)
	}
	created := func(id int, key string) string {
		return fmt.Sprintf(`{"id":%d,"seq":1,"issue_key":%q,"project":"ACME","type":"issue.created",`+
			`"actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T08:30:00Z",`+
			`"payload":{"key":%q,"project":"ACME","status":"in_progress","rank":"a0","priority":1,`+
			`"labels":["legion"],"parent":null,"blocked_by":[],"changed":["status"]}}`, id, key, key)
	}
	movedBack := func(key string) string {
		return fmt.Sprintf(`{"time":"2001-03-05T10:10:00Z","level":"INFO","msg":"workflow: phase changed",`+
			`"issue":%q,"tree":%q,"from":"merging","to":"implementing","trigger":"backward","status":"in_progress"}`, key, key)
	}
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile:                     jsonLines(bootLine, movedBack("ACME-1"), movedBack("ACME-2")),
		RawEventsDir + "/ACME-1.jsonl": jsonLines(created(101, "ACME-1"), post(102, "ACME-1", "session", "legion-daemon:ACME")),
		RawEventsDir + "/ACME-2.jsonl": jsonLines(created(201, "ACME-2"), post(202, "ACME-2", "user", "person-2")),
	})

	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	for _, row := range []struct {
		key   string
		cause string
	}{
		{key: "ACME-1", cause: "conflict"},
		{key: "ACME-2", cause: "send_back"},
	} {
		moves := w.Issues[row.key].Timeline.Moves
		if len(moves) != 1 {
			t.Fatalf("%s Moves = %+v, want one move", row.key, moves)
		}
		if moves[0].Cause != row.cause {
			t.Errorf("%s move cause = %q, want %q", row.key, moves[0].Cause, row.cause)
		}
	}
}

// Dispatch keeps a label's case as it was typed and holds labels differing only in case as one
// label, so an issue handed to Legion under the label in another case enters the workflow as the
// root of its own tree, as the daemon reads the label (dispatch.CarriesLegionLabel).
func TestTheLegionLabelIsReadWithoutCase(t *testing.T) {
	t.Parallel()
	dir := writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile: jsonLines(bootLine),
		RawEventsDir + "/ACME-1.jsonl": jsonLines(
			`{"id":101,"seq":1,"issue_key":"ACME-1","project":"ACME","type":"issue.created","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T10:05:00Z","payload":{"key":"ACME-1","project":"ACME","status":"todo","rank":"a0","priority":1,"labels":["Legion"],"parent":null,"blocked_by":[],"changed":["status","labels"]}}`,
		),
	})

	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	want := []window.Entry{{At: mustAt(t, "2001-03-05T10:05:00Z"), Tree: "ACME-1", Generation: 1}}
	if got := w.Issues["ACME-1"].Timeline.Entries; !reflect.DeepEqual(got, want) {
		t.Errorf("Entries = %+v, want %+v", got, want)
	}
}

// A workflow leave is a real end, not a cut at the window's edge. Keeping that end lets the
// next arrival reach its own work instead of running the first visit through the reopen.
func TestALeaveEndsItsBuiltSegmentBeforeReopenedWork(t *testing.T) {
	t.Parallel()
	manifest := shortWindow(t)
	manifest.To = mustAt(t, "2001-03-05T14:00:00Z")
	dir := writeRawDir(t, manifest, map[string]string{
		RawLogFile: jsonLines(
			bootLine,
			`{"time":"2001-03-05T10:00:00Z","level":"INFO","msg":"admission: a pass moved slots","slots":1,"cap":4,"given":[{"issue":"ACME-1","kind":"queued_root"}],"taken":null,"passed":null}`,
			`{"time":"2001-03-05T10:00:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"admitted","to":"implementing","trigger":"gate_opened","status":"in_progress"}`,
			`{"time":"2001-03-05T10:01:00Z","level":"INFO","msg":"supervise: a turn started","claim":"legion-acme-acme-1-implementer","generation":1}`,
			`{"time":"2001-03-05T11:00:00Z","level":"INFO","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"backlog"}`,
			`{"time":"2001-03-05T12:00:00Z","level":"INFO","msg":"admission: a pass moved slots","slots":1,"cap":4,"given":[{"issue":"ACME-1","kind":"queued_root"}],"taken":null,"passed":null}`,
			`{"time":"2001-03-05T12:00:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"admitted","to":"implementing","trigger":"gate_opened","status":"in_progress"}`,
			`{"time":"2001-03-05T12:01:00Z","level":"INFO","msg":"supervise: a turn started","claim":"legion-acme-acme-1-implementer","generation":2}`,
			`{"time":"2001-03-05T12:30:00Z","level":"INFO","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"done"}`,
		),
		RawEventsDir + "/ACME-1.jsonl": jsonLines(
			`{"id":101,"seq":1,"issue_key":"ACME-1","project":"ACME","type":"issue.created","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T09:30:00Z","payload":{"key":"ACME-1","project":"ACME","status":"todo","rank":"a0","priority":1,"labels":["legion"],"parent":null,"blocked_by":[],"changed":["status"]}}`,
			`{"id":102,"seq":2,"issue_key":"ACME-1","project":"ACME","type":"issue.updated","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T11:00:00Z","payload":{"key":"ACME-1","project":"ACME","status":"backlog","rank":"a0","priority":1,"labels":["legion"],"parent":null,"blocked_by":[],"changed":["status"]}}`,
			`{"id":103,"seq":3,"issue_key":"ACME-1","project":"ACME","type":"issue.updated","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T12:00:00Z","payload":{"key":"ACME-1","project":"ACME","status":"todo","rank":"a0","priority":1,"labels":["legion"],"parent":null,"blocked_by":[],"changed":["status"]}}`,
		),
	})
	w, err := Build(dir, BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	issue := w.Issues["ACME-1"]
	var worked []window.WorkSegment
	for _, segment := range issue.Timeline.Segments {
		if segment.Phase == "implementing" {
			worked = append(worked, segment)
		}
	}
	if len(worked) != 2 {
		t.Fatalf("implementing segments = %+v; want two visits", worked)
	}
	for i, end := range []string{"2001-03-05T11:00:00Z", "2001-03-05T12:30:00Z"} {
		if !worked[i].End.Equal(mustAt(t, end)) || worked[i].EndedBy != "left" {
			t.Errorf("visit %d ends at %s by %q; want %s by left", i+1, worked[i].End, worked[i].EndedBy, end)
		}
	}
	if len(issue.Timeline.Entries) != 2 || !issue.Timeline.Entries[1].Reopen {
		t.Errorf("entries = %+v; want the arrival and the 12:00 reopen", issue.Timeline.Entries)
	}
}
