package raw

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

func TestACarriedHistoryLineOfAnotherKindIsRefused(t *testing.T) {
	t.Parallel()
	allowed := []string{
		`{"time":"2001-03-05T08:00:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":4}`,
		`{"time":"2001-03-05T08:00:00Z","msg":"admission: a pass moved slots","slots":1,"cap":4,"given":null,"taken":null,"passed":[{"issue":"ACME-1","kind":"queued_root","place":1,"reason":"cap"}]}`,
		`{"time":"2001-03-05T08:00:00Z","msg":"admission: an earlier observation the trace does not read","issue":"ACME-1"}`,
		`{"time":"2001-03-05T08:00:00Z","level":"INFO","msg":"admission hand-over","issue":"ACME-1","tree":"ACME-9","linger":3}`,
		`{"time":"2001-03-05T08:00:00Z","level":"INFO","msg":"admission hand-over","issue":"ACME-1","tree":"ACME-9","linger":3,"via":"outbox"}`,
		`{"time":"2001-03-05T08:00:00Z","level":"INFO","msg":"admission orphan","issue":"ACME-1","parent":"ACME-9"}`,
		`{"time":"2001-03-05T08:00:00Z","level":"INFO","msg":"workflow: a queued root joined a live tree","issue":"ACME-1","tree":"ACME-9","generation":3}`,
		`{"time":"2001-03-05T08:00:00Z","level":"INFO","msg":"workflow: a closed tree's member joined a live tree","issue":"ACME-1","tree":"ACME-9","from":"ACME-8","generation":4}`,
		`{"time":"2001-03-05T08:00:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`,
		`{"time":"2001-03-05T08:00:00Z","msg":"workflow: design gate registered","issue":"ACME-1","artifact":"spec","version":1,"open":false}`,
		`{"time":"2001-03-05T08:00:00Z","msg":"workflow: design gate opened","issue":"ACME-1","artifact":"spec","version":1,"event":"opened"}`,
		`{"time":"2001-03-05T08:00:00Z","msg":"workflow: design gate closed","issue":"ACME-1","artifact":"spec","version":1,"event":"closed"}`,
		`{"time":"2001-03-05T08:00:00Z","msg":"workflow: issue left the workflow","issue":"ACME-1","tree":"ACME-1","status":"backlog"}`,
	}
	for _, payload := range allowed {
		held, parsed, err := ParseCarriedHistoryLine([]byte(historyRecord(payload)))
		if err != nil || parsed == nil || string(held.Line) != payload {
			t.Errorf("refused history payload %s: %v", payload, err)
		}
	}
	for _, payload := range []string{
		bootLine,
		`{"time":"2001-03-05T08:00:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-implementer","generation":1}`,
		`{"time":"2001-03-05T08:00:00Z","msg":"workflow: a parent waits on its open children","issue":"ACME-1","tree":"ACME-1","from":"planning"}`,
		`{"time":"2001-03-05T08:00:00Z","msg":"workflow: design gate changes requested","issue":"ACME-1","artifact":"spec","version":1}`,
		`{"time":"2001-03-05T08:00:00Z","msg":"admission: observation without a subject","tree":"ACME-1"}`,
		`{"time":"2001-03-05T08:00:00Z","msg":"workflow: a queued root joined a live tree","tree":"ACME-1","generation":2}`,
		`{"time":"2001-03-05T08:00:00Z","msg":"workflow: a closed tree's member joined a live tree","tree":"ACME-1","from":"ACME-8","generation":2}`,
		`{"time":"2001-03-05T08:00:00Z","msg":"workflow: a root that ran was re-parented under a live tree and stays its own tree","issue":"ACME-1","parent":"ACME-9","tree":"ACME-9","reason":"ran"}`,
	} {
		if _, _, err := ParseCarriedHistoryLine([]byte(historyRecord(payload))); err == nil {
			t.Errorf("accepted a carried line of another kind or without a subject: %s", payload)
		}
	}
	for _, digest := range []string{"", "bad", strings.Repeat("g", 64), strings.Repeat("a", 63)} {
		line := fmt.Sprintf(`{"sourceSha256":%q,"line":%s}`, digest, allowed[0])
		if _, _, err := ParseCarriedHistoryLine([]byte(line)); err == nil {
			t.Errorf("accepted source digest %q", digest)
		}
	}
	line := strings.Replace(historyRecord(allowed[0]), `"line":`, `"extra":true,"line":`, 1)
	if _, _, err := ParseCarriedHistoryLine([]byte(line)); err == nil {
		t.Error("accepted an unknown wrapper field")
	}
}

func TestAHistoryScopeRecordWithoutAdoptionCoverageIsRefused(t *testing.T) {
	t.Parallel()
	valid := func() HistoryScopeRecord {
		record := HistoryScopeRecord{
			ScopeSHA256: strings.Repeat("a", 64), Issues: []string{"ACME-1", "ACME-2"}, FilesRead: 1,
			MissingFiles: []string{}, Coverage: map[string]map[string]HistoryCoverage{}, CoverageLimit: HistoryCoverageLimit,
		}
		for _, kind := range []string{"admission", "adoption", "phase", "gate", "leave"} {
			record.Coverage[kind] = map[string]HistoryCoverage{"ACME-1": {}, "ACME-2": {}}
		}
		return record
	}
	encode := func(record HistoryScopeRecord) []byte {
		content, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		return content
	}
	if _, err := ParseHistoryScopeRecord(encode(valid())); err != nil {
		t.Errorf("refused a scope record covering every kind of each issue: %v", err)
	}
	for name, change := range map[string]func(HistoryScopeRecord){
		"without adoption":            func(r HistoryScopeRecord) { delete(r.Coverage, "adoption") },
		"adoption in place of leave":  func(r HistoryScopeRecord) { delete(r.Coverage, "leave") },
		"adoption lacking an issue":   func(r HistoryScopeRecord) { delete(r.Coverage["adoption"], "ACME-2") },
		"adoption lines and no times": func(r HistoryScopeRecord) { r.Coverage["adoption"]["ACME-1"] = HistoryCoverage{Lines: 1} },
	} {
		record := valid()
		change(record)
		_, err := ParseHistoryScopeRecord(encode(record))
		if err == nil {
			t.Errorf("accepted a scope record %s", name)
		} else if name == "without adoption" && !strings.Contains(err.Error(), "adoption") {
			t.Errorf("refusal %q does not name the adoption kind", err)
		}
	}
}

// A history carry is bounded by its scope record, so build refuses one without it, and one with a
// line that names no issue of its scope. A valid slot grant that is no first-phase grant is no
// worker-start observation: it is read, for an issue with saved events that the scope names, and
// replays nothing into the trace.
func TestBuildRefusesAMalformedHistoryCarry(t *testing.T) {
	t.Parallel()
	manifest := shortWindow(t)
	files := map[string]string{RawLogFile: jsonLines(bootLine), RawEventsDir + "/ACME-1.jsonl": reentryState(1, "07:00:00", "todo")}
	before, err := Build(writeRawDir(t, manifest, files), BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	valid := historyRecord(`{"time":"2001-03-05T08:00:00Z","msg":"admission: slot taken","issue":"ACME-1","slots":1,"cap":999}`)
	files[RawCarriedHistoryFile] = jsonLines(valid)
	files[RawHistoryScopeFile] = historyScope("ACME-1")
	after, err := Build(writeRawDir(t, manifest, files), BuildOptions{})
	if err != nil {
		t.Fatalf("Build refused valid history carry: %v", err)
	}
	delete(after.RawFiles, RawCarriedHistoryFile)
	delete(after.RawFiles, RawHistoryScopeFile)
	if !reflect.DeepEqual(before, after) {
		t.Error("validated history was replayed into the trace")
	}
	for name, invalid := range map[string]string{
		"another kind": historyRecord(bootLine),
		"bad digest":   strings.Replace(valid, strings.Repeat("a", 64), "bad", 1),
		"at reach":     strings.Replace(valid, "08:00:00Z", "09:00:00Z", 1),
		"out of order": jsonLines(strings.Replace(valid, "08:00:00Z", "08:10:00Z", 1), valid),
		"invalid JSON": "{",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bad := map[string]string{RawLogFile: jsonLines(bootLine), RawCarriedHistoryFile: jsonLines(invalid), RawHistoryScopeFile: historyScope("ACME-1")}
			if _, err := Build(writeRawDir(t, manifest, bad), BuildOptions{}); err == nil || !strings.Contains(err.Error(), RawCarriedHistoryFile) {
				t.Errorf("Build = %v, want malformed history refusal naming its file", err)
			}
		})
	}
	for name, scope := range map[string]string{"no scope record": "", "a line outside its scope": historyScope("ACME-2")} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			bad := map[string]string{RawLogFile: jsonLines(bootLine), RawCarriedHistoryFile: jsonLines(valid)}
			if scope != "" {
				bad[RawHistoryScopeFile] = scope
			}
			if _, err := Build(writeRawDir(t, manifest, bad), BuildOptions{}); err == nil || !strings.Contains(err.Error(), RawCarriedHistoryFile) {
				t.Errorf("Build = %v, want a history carry outside its scope refused", err)
			}
		})
	}
}

func historyRecord(payload string) string {
	return fmt.Sprintf(`{"sourceSha256":"%s","line":%s}`, strings.Repeat("a", 64), payload)
}

// historyScope is a scope record naming issues, with no retained line of any kind counted: its
// coverage marks no boundary, so no line's absence from the carry proves anything.
func historyScope(issues ...string) string {
	coverage := map[string]map[string]HistoryCoverage{}
	for _, kind := range HistoryKinds {
		coverage[kind] = map[string]HistoryCoverage{}
		for _, issue := range issues {
			coverage[kind][issue] = HistoryCoverage{}
		}
	}
	data, err := json.Marshal(HistoryScopeRecord{ScopeSHA256: strings.Repeat("b", 64), Issues: issues, FilesRead: 1,
		MissingFiles: []string{}, Coverage: coverage, CoverageLimit: HistoryCoverageLimit})
	if err != nil {
		panic(err)
	}
	return string(data)
}

// withHistory adds to files a history carry of lines, with the scope record naming issues.
func withHistory(files map[string]string, issues []string, lines ...string) map[string]string {
	records := make([]string, len(lines))
	for at, line := range lines {
		records[at] = historyRecord(line)
	}
	files[RawCarriedHistoryFile] = jsonLines(records...)
	files[RawHistoryScopeFile] = historyScope(issues...)
	return files
}

// historyLeave is a carried `workflow: issue left the workflow` line of key in tree at clock.
func historyLeave(clock, key, tree, status string) string {
	return fmt.Sprintf(`{"time":"2001-03-05T%sZ","msg":"workflow: issue left the workflow","issue":%q,"tree":%q,"status":%q}`, clock, key, tree, status)
}

// A carried leave before the reach is the native leave of the run it ends: its own time, the
// application time leave writes on commit (v20.42.5 workflow/linger.go:66), is the exit, not the
// earlier Dispatch write, and the next todo re-enters the issue.
func TestACarriedLeaveBeforeTheReachEndsTheRunAtItsOwnTime(t *testing.T) {
	t.Parallel()
	w := reentryFiles(t, withHistory(map[string]string{
		RawLogFile: jsonLines(bootLine),
		RawEventsDir + "/ACME-1.jsonl": reentryState(1, "07:00:00", "todo") + reentryState(2, "07:15:00", "in_progress") +
			reentryState(3, "07:30:00", "backlog") + reentryState(4, "08:00:00", "todo"),
	}, []string{"ACME-1"}, historyLeave("07:31:00", "ACME-1", "ACME-1", "backlog")))
	requireReentry(t, w, "ACME-1", "08:00:00")
	leaves := w.Issues["ACME-1"].Timeline.Leaves
	if len(leaves) != 1 || !leaves[0].At.Equal(mustAt(t, "2001-03-05T07:31:00Z")) || leaves[0].Status != "backlog" || leaves[0].Source != "carried" {
		t.Fatalf("leaves = %+v; want the carried leave at 07:31, not the Dispatch write at 07:30", leaves)
	}
}

// The daemon writes a leave for every out-of-workflow status that differs from the record's, the
// issue already out or not (v20.42.5 workflow/engine.go:411,419-421,426-433, linger.go:65-66), so
// each carried leave is the leave of the Dispatch exit of its own status inside that exit's fence.
// The first exit's leave ends the run at its own time; a later exit's leave is that exit's
// re-leave of an issue already out and changes nothing, so a run whose first exit has no carried
// leave exits at that Dispatch write. A leave of another status, one outside every exit's fence,
// or two leaves inside one exit's fence leave that run's end incomplete: none is a settled leave,
// and the reason names every carried leave and the exit. A carried leave in a run no Dispatch exit
// ends, such as an operator's leave that writes no status, is the native leave (a preservation
// control).
func TestACarriedLeaveAndADispatchExitOfOneRunAgreeOrStayIncomplete(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, events, reason string
		leaves               []string
		want                 []window.Leave
	}{
		{name: "a status mismatch",
			events: reentryState(1, "07:00:00", "todo") + reentryState(2, "07:15:00", "in_progress") + reentryState(3, "07:30:00", "backlog") + reentryState(4, "08:00:00", "todo"),
			leaves: []string{historyLeave("07:31:00", "ACME-1", "ACME-1", "icebox")},
			reason: "carried leave at 2001-03-05T07:31:00Z (icebox) and Dispatch exit at 2001-03-05T07:30:00Z (backlog)"},
		{name: "a leave outside the exit's fence",
			events: reentryState(1, "07:00:00", "todo") + reentryState(2, "07:15:00", "in_progress") + reentryState(3, "07:30:00", "backlog") + reentryState(4, "08:00:00", "todo"),
			leaves: []string{historyLeave("07:10:00", "ACME-1", "ACME-1", "backlog")},
			reason: "carried leave at 2001-03-05T07:10:00Z (backlog) and Dispatch exit at 2001-03-05T07:30:00Z (backlog)"},
		{name: "two carried leaves in one exit's fence",
			events: reentryState(1, "07:00:00", "todo") + reentryState(2, "07:15:00", "in_progress") + reentryState(3, "07:30:00", "backlog") + reentryState(4, "08:00:00", "todo"),
			leaves: []string{historyLeave("07:29:00", "ACME-1", "ACME-1", "backlog"), historyLeave("07:31:00", "ACME-1", "ACME-1", "backlog")},
			reason: "carried leave at 2001-03-05T07:29:00Z (backlog), carried leave at 2001-03-05T07:31:00Z (backlog) and Dispatch exit at 2001-03-05T07:30:00Z (backlog)"},
		{name: "one carried leave for each exit",
			events: reentryState(1, "07:00:00", "todo") + reentryState(2, "07:15:00", "in_progress") + reentryState(3, "07:30:00", "backlog") + reentryState(4, "07:40:00", "triage") + reentryState(5, "08:00:00", "todo"),
			leaves: []string{historyLeave("07:31:00", "ACME-1", "ACME-1", "backlog"), historyLeave("07:41:00", "ACME-1", "ACME-1", "triage")},
			want:   []window.Leave{{At: mustAt(t, "2001-03-05T07:31:00Z"), Status: "backlog", Source: "carried"}}},
		{name: "a carried leave of the run's later exit alone",
			events: reentryState(1, "07:00:00", "todo") + reentryState(2, "07:15:00", "in_progress") + reentryState(3, "07:30:00", "backlog") + reentryState(4, "07:40:00", "triage") + reentryState(5, "08:00:00", "todo"),
			leaves: []string{historyLeave("07:41:00", "ACME-1", "ACME-1", "triage")},
			want:   []window.Leave{{At: mustAt(t, "2001-03-05T07:30:00Z"), Status: "backlog", Source: "dispatch"}}},
		{name: "a leave no Dispatch exit matches",
			events: reentryState(1, "07:00:00", "todo") + reentryState(2, "07:15:00", "in_progress"),
			leaves: []string{historyLeave("07:30:00", "ACME-1", "ACME-1", "backlog")},
			want:   []window.Leave{{At: mustAt(t, "2001-03-05T07:30:00Z"), Status: "backlog", Source: "carried"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := reentryFiles(t, withHistory(map[string]string{
				RawLogFile:                     jsonLines(bootLine),
				RawEventsDir + "/ACME-1.jsonl": row.events,
			}, []string{"ACME-1"}, row.leaves...))
			leaves := w.Issues["ACME-1"].Timeline.Leaves
			if row.reason == "" {
				got := make([]window.Leave, len(leaves))
				for i, leave := range leaves {
					got[i] = window.Leave{At: leave.At, Status: leave.Status, Source: leave.Source}
				}
				if !reflect.DeepEqual(got, row.want) || reentryUnread(w, "ACME-1", "cannot be matched to one run transition") {
					t.Fatalf("leaves = %+v, unreadable = %+v; want %+v and no incomplete pairing", leaves, w.Unreadable, row.want)
				}
				return
			}
			if len(leaves) != 0 || !reentryUnread(w, "ACME-1", row.reason+" cannot be matched to one run transition") {
				t.Fatalf("leaves = %+v, unreadable = %+v; want neither applied and the run's end incomplete", leaves, w.Unreadable)
			}
		})
	}
}

// The tree a carried leave names is the daemon's record at that instant (leave, v22.14.1
// workflow/linger.go:70-71), so a later orphan takes it as its former tree under the orphan's fences:
// the run directly before the orphan's, handed over by the observation that brought it back. A
// re-entry between the leave and the orphan leaves the conflicting native tree incomplete.
func TestACarriedLeavesTreeResolvesALaterOrphansFormerTree(t *testing.T) {
	t.Parallel()
	orphan := func(clock string) string {
		return `{"time":"2001-03-05T` + clock + `Z","msg":"admission orphan","issue":"ACME-2","parent":"ACME-9"}`
	}
	for _, row := range []struct {
		name, events, line, from string
	}{
		{name: "the run directly before the orphan", events: reentryEvent("ACME-2", 3, "09:40:00", "todo", "ACME-9", reentryPerson, `["legion"]`),
			line: orphan("09:40:05"), from: "ACME-5"},
		{name: "a re-entry between the leave and the orphan", events: reentryEvent("ACME-2", 3, "09:40:00", "todo", "ACME-9", reentryPerson, `[]`) +
			reentryEvent("ACME-2", 4, "10:00:00", "todo", "ACME-9", reentryPerson, `["legion"]`), line: orphan("10:00:05")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := reentryFiles(t, withHistory(map[string]string{
				RawLogFile:                     jsonLines(bootLine, row.line),
				RawEventsDir + "/ACME-9.jsonl": reentryEvent("ACME-9", 1, "07:00:00", "todo", "", reentryPerson, `["legion"]`),
				RawEventsDir + "/ACME-2.jsonl": reentryEvent("ACME-2", 1, "07:10:00", "todo", "ACME-9", reentryPerson, `[]`) +
					reentryEvent("ACME-2", 2, "07:30:00", "backlog", "ACME-9", reentryPerson, `[]`) + row.events,
			}, []string{"ACME-2"}, historyLeave("07:30:05", "ACME-2", "ACME-5", "backlog")))
			got := projectHandovers(t, w.Issues["ACME-2"].Timeline)
			if row.from != "" {
				requireHandoverSource(t, w, "ACME-2", row.from, "native-leave")
				return
			}
			if len(got) != 0 || !orphanUnplaced(w) {
				t.Fatalf("handovers = %+v, unreadable = %+v; want the former tree incomplete", got, w.Unreadable)
			}
		})
	}
}

// A carried adoption line numbers the issue's run from the move (Adopt and AdoptMember write the
// issue's new generation, v20.42.5 workflow/adopt.go:231 and :341). The run before it is not counted
// back from it across history the saved events do not prove continuous: it stays unanchored.
func TestACarriedAdoptionNumbersTheRunAndNoCountCrossesMissingHistory(t *testing.T) {
	t.Parallel()
	w := reentryFiles(t, withHistory(map[string]string{
		RawLogFile: jsonLines(bootLine),
		RawEventsDir + "/ACME-1.jsonl": reentryState(11, "07:00:00", "todo") + reentryState(12, "07:30:00", "backlog") +
			reentryState(13, "08:00:00", "todo"),
	}, []string{"ACME-1"}, `{"time":"2001-03-05T08:10:00Z","msg":"workflow: a queued root joined a live tree","issue":"ACME-1","tree":"ACME-9","generation":6}`))
	requireReentry(t, w, "ACME-1", "08:00:00")
	entries := w.Issues["ACME-1"].Timeline.Entries
	moves := entries[1].Trees
	if len(moves) != 1 || moves[0].Tree != "ACME-9" || moves[0].Generation != 6 || moves[0].NativeLines != 1 ||
		!moves[0].At.Equal(mustAt(t, "2001-03-05T08:10:00Z")) || entries[0].Generation != 0 || entries[1].Generation != 0 {
		t.Fatalf("entries = %+v; want the adoption's generation 6 on its move and no earlier run counted back from it", entries)
	}
}

// An accepted hand-over line carries the generation of the lingering tree it was fenced on
// (`linger`, v20.42.5 admit/admit.go:1163-1164), not the new run's: it numbers nothing. The run the
// handing-over observation opened is the one it shows.
func TestACarriedHandOversLingerNumbersNoRun(t *testing.T) {
	t.Parallel()
	w := reentryFiles(t, withHistory(map[string]string{
		RawLogFile:                     jsonLines(bootLine, `{"time":"2001-03-05T07:30:00Z","msg":"workflow: linger closed the tree","tree":"ACME-9","generation":1,"issues":2}`),
		RawEventsDir + "/ACME-9.jsonl": reentryEvent("ACME-9", 1, "06:30:00", "todo", "", reentryPerson, `["legion"]`),
		RawEventsDir + "/ACME-1.jsonl": reentryEvent("ACME-1", 1, "07:00:00", "todo", "ACME-9", reentryPerson, `[]`) +
			reentryEvent("ACME-1", 2, "08:00:00", "todo", "ACME-9", reentryPerson, `["legion"]`),
	}, []string{"ACME-1"}, `{"time":"2001-03-05T08:00:05Z","msg":"admission hand-over","issue":"ACME-1","tree":"ACME-9","linger":4}`))
	requireReentry(t, w, "ACME-1", "08:00:00")
	if got := w.Issues["ACME-1"].Timeline.Entries[1]; got.Generation == 4 || reentryUnread(w, "ACME-1", "native admission hand-over") {
		t.Fatalf("new run = %+v, unreadable = %+v; want no number from the linger field", got, w.Unreadable)
	}
}

// The outbox's hand-over (v20.42.5 admit/admit.go:1205-1209) readmits with no Dispatch observation
// of its own. A carried one where no saved observation opened the run shows a readmission the saved
// events miss: it numbers nothing and leaves that transition undecided.
func TestACarriedHandOverNoSavedObservationOpensStaysUndecided(t *testing.T) {
	t.Parallel()
	w := reentryFiles(t, withHistory(map[string]string{
		RawLogFile:                     jsonLines(bootLine),
		RawEventsDir + "/ACME-9.jsonl": reentryEvent("ACME-9", 1, "06:30:00", "todo", "", reentryPerson, `["legion"]`),
		RawEventsDir + "/ACME-1.jsonl": reentryEvent("ACME-1", 1, "07:00:00", "todo", "ACME-9", reentryPerson, `[]`),
	}, []string{"ACME-1"}, `{"time":"2001-03-05T08:00:05Z","msg":"admission hand-over","issue":"ACME-1","tree":"ACME-9","linger":4,"via":"outbox"}`))
	entries := w.Issues["ACME-1"].Timeline.Entries
	if len(entries) != 1 || entries[0].Generation == 4 || !reentryUnread(w, "ACME-1", "native admission hand-over shows a readmission") {
		t.Fatalf("entries = %+v, unreadable = %+v; want the readmission undecided and no number from it", entries, w.Unreadable)
	}
}

// A carried line whose source defines its field as the issue's own run (runGenerationAttrs:
// issue.Generation of the released root, v19.57.3 admit/admit.go:1749) numbers that run.
func TestACarriedRunNumberLineNumbersItsIssuesRun(t *testing.T) {
	t.Parallel()
	w := reentryFiles(t, withHistory(map[string]string{
		RawLogFile:                     jsonLines(bootLine),
		RawEventsDir + "/ACME-1.jsonl": reentryState(11, "07:00:00", "todo"),
	}, []string{"ACME-1"}, `{"time":"2001-03-05T07:20:00Z","msg":"admission: released a root no tree of which runs and nothing would ever start","issue":"ACME-1","tree":"ACME-1","generation":5}`))
	if entries := w.Issues["ACME-1"].Timeline.Entries; len(entries) != 1 || entries[0].Generation != 5 {
		t.Fatalf("entries = %+v; want the run numbered 5 by the carried line", entries)
	}
}

// A carried line of the issue between a Dispatch exit and its next transition, with no carried
// leave, is retained native activity contrary to that exit: the run stays open and the exit
// undecided.
func TestACarriedLineAfterADispatchExitKeepsTheRunOpen(t *testing.T) {
	t.Parallel()
	w := reentryFiles(t, withHistory(map[string]string{
		RawLogFile: jsonLines(bootLine),
		RawEventsDir + "/ACME-1.jsonl": reentryState(1, "07:00:00", "todo") + reentryState(2, "07:15:00", "in_progress") +
			reentryState(3, "07:30:00", "backlog") + reentryState(4, "08:00:00", "todo"),
	}, []string{"ACME-1"}, `{"time":"2001-03-05T07:40:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"planning","to":"implementing","trigger":"planner_completed","status":"in_progress"}`))
	if in := w.Issues["ACME-1"].Timeline; len(in.Leaves) != 0 || !reentryUnread(w, "ACME-1", "contrary native activity") {
		t.Fatalf("leaves = %+v, unreadable = %+v; want the exit undecided against the carried move", in.Leaves, w.Unreadable)
	}
}

// A carried physical phase move, or a first-phase grant (StartFirstPhase from the line's
// LineFirstPhase, v20.42.5 workflow/engine.go:1761-1801, admit/admit.go:2021), shows physical work at
// its instant: the run started by then. It is no exact first-run anchor and replays no work, so the
// earlier start stays unknown. A queued root's grant is no worker-start observation.
func TestACarriedPhaseMoveOrFirstPhaseGrantBoundsTheStartWithoutAnAnchor(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, line string
		bound      bool
	}{
		{name: "a first-phase move", line: `{"time":"2001-03-05T07:30:00Z","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"admitted","to":"planning","trigger":"gate_opened","status":"in_progress"}`, bound: true},
		{name: "a first-phase grant", line: `{"time":"2001-03-05T07:30:00Z","msg":"admission: a pass moved slots","slots":1,"cap":4,"given":[{"issue":"ACME-1","kind":"first_phase"}],"taken":[],"passed":[]}`, bound: true},
		{name: "a queued root's grant", line: `{"time":"2001-03-05T07:30:00Z","msg":"admission: a pass moved slots","slots":1,"cap":4,"given":[{"issue":"ACME-1","kind":"queued_root"}],"taken":[],"passed":[]}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := reentryFiles(t, withHistory(map[string]string{
				RawLogFile:                     jsonLines(bootLine, `{"time":"2001-03-05T10:10:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-architect","generation":1}`),
				RawEventsDir + "/ACME-1.jsonl": reentryState(1, "07:00:00", "todo"),
			}, []string{"ACME-1"}, row.line))
			in := w.Issues["ACME-1"].Timeline
			if cut, anchor := startBoundAt(in, mustAt(t, "2001-03-05T07:30:00Z")); len(in.Segments) != 0 || len(in.Slots) != 0 || cut != row.bound || anchor != row.bound {
				t.Fatalf("timeline = %+v; want the start bounded at 07:30 %t, with no anchor and no replayed work", in, row.bound)
			}
		})
	}
}

// A carried move bounds the run's start only where the build in force at it proves that the run had
// started by then (startRule.provesStart): the move leaves a phase that build's run stands in only
// after its start, or it is that build's move out of admitted, which starts the run. Every read
// build writes its phase changed line in transition alone (v20.42.5 workflow/engine.go:1606), out of
// the phase a row of its table leaves (engine.go:1708-1709): its one row out of admitted goes to
// planning (table.go:66), and its other rows leave the working phases. No read build has
// awaiting_children, held or awaiting_person among them, so a move out of those, or out of admitted
// into anything but planning, proves nothing, while a move out of planning does. The builds differ
// in the rows they leave: awaiting_merge at v19.49.1 and not at v20.42.5, and production_check with
// no accepting at e614c109 (workflow/table.go:77-87). A move under no recorded build proves nothing.
func TestACarriedMoveBoundsTheStartWhereItsBuildProvesTheRunStarted(t *testing.T) {
	t.Parallel()
	span := func(commit string) string {
		return fmt.Sprintf(`[{"from":"2001-03-05T06:00:00Z","to":"2001-03-05T12:00:00Z","daemon":"running","builds":[{"commit":%q}],"evidence":["synthetic deployment record"]}]`, commit)
	}
	const (
		v19 = "e9be5bb3107353332a0e10aa504a1638e8be8448"
		v20 = "958173da0ea4cd03290a1964edf9eb92e6685200"
		v13 = "e614c109000b3bf0239611d341fa3a0d5175ced7"
	)
	unknown := `[{"from":"2001-03-05T06:00:00Z","to":"2001-03-05T07:20:00Z","daemon":"running","builds":[{"commit":"` + v20 + `"}],"evidence":["synthetic deployment record"]},` +
		`{"from":"2001-03-05T07:20:00Z","to":"2001-03-05T07:40:00Z","daemon":"unknown","builds":[{"commit":"` + v20 + `"}],"evidence":["synthetic deployment record"]},` +
		`{"from":"2001-03-05T07:40:00Z","to":"2001-03-05T12:00:00Z","daemon":"running","builds":[{"commit":"` + v20 + `"}],"evidence":["synthetic deployment record"]}]`
	for _, row := range []struct {
		name, spans, from, to, trigger string
		bound                          bool
	}{
		{name: "out of admitted into awaiting_children", spans: span(v20), from: "admitted", to: "awaiting_children", trigger: "children_open"},
		{name: "out of planning into awaiting_children", spans: span(v20), from: "planning", to: "awaiting_children", trigger: "children_open", bound: true},
		{name: "out of admitted into planning", spans: span(v20), from: "admitted", to: "planning", trigger: "gate_opened", bound: true},
		{name: "out of admitted into implementing", spans: span(v20), from: "admitted", to: "implementing", trigger: "gate_opened"},
		{name: "out of held", spans: span(v20), from: "held", to: "planning", trigger: "backward"},
		{name: "out of awaiting_person", spans: span(v20), from: "awaiting_person", to: "planning", trigger: "gate_opened"},
		{name: "v19.49.1: out of awaiting_merge", spans: span(v19), from: "awaiting_merge", to: "implementing", trigger: "conflict", bound: true},
		{name: "v20.42.5: out of awaiting_merge", spans: span(v20), from: "awaiting_merge", to: "implementing", trigger: "conflict"},
		{name: "e614c109: out of production_check", spans: span(v13), from: "production_check", to: "implementing", trigger: "backward", bound: true},
		{name: "v20.42.5: out of production_check", spans: span(v20), from: "production_check", to: "implementing", trigger: "backward"},
		{name: "e614c109: out of accepting", spans: span(v13), from: "accepting", to: "retro", trigger: "sign_off"},
		{name: "v20.42.5: out of accepting", spans: span(v20), from: "accepting", to: "retro", trigger: "sign_off", bound: true},
		{name: "under no recorded build", spans: unknown, from: "planning", to: "implementing", trigger: "planner_completed"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			line := moved("07:30:00", row.from, row.to, row.trigger)
			w := reentryFilesWith(t, reentryOptions(t, row.spans), withHistory(map[string]string{
				RawLogFile:                     jsonLines(bootLine, `{"time":"2001-03-05T10:10:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-1-architect","generation":1}`),
				RawEventsDir + "/ACME-1.jsonl": reentryState(1, "07:00:00", "todo"),
			}, []string{"ACME-1"}, line))
			in := w.Issues["ACME-1"].Timeline
			if cut, anchor := startBoundAt(in, mustAt(t, "2001-03-05T07:30:00Z")); len(in.Segments) != 0 || cut != row.bound || anchor != row.bound {
				t.Fatalf("workflow = %+v, segments = %+v; want the start bounded at 07:30 %t", in.Workflow, in.Segments, row.bound)
			}
		})
	}
}

// startBoundAt says whether in's unknown first workflow-run start ends at at (cut), and whether a
// first-run anchor span opens there (anchor).
func startBoundAt(in window.IssueTimeline, at time.Time) (cut, anchor bool) {
	cut = slices.ContainsFunc(in.Workflow, func(span window.WorkflowSpan) bool {
		return span.State == window.WorkflowUnknown && span.Field == "workflow-run start" && span.To.Equal(at)
	})
	anchor = slices.ContainsFunc(in.Workflow, func(span window.WorkflowSpan) bool {
		return span.State == window.WorkflowAnchorUnknown && span.From.Equal(at)
	})
	return cut, anchor
}

// A carried open registration establishes the native `ran` predicate: the root's gate history
// before the reach holds it. It establishes no lifecycle (lifecycle.OpenUnderWorkflow) and no
// first-run anchor, so the run's start stays unknown.
func TestACarriedRegistrationAloneSetsRanAndNoLifecycle(t *testing.T) {
	t.Parallel()
	w := reentryFiles(t, withHistory(map[string]string{
		RawLogFile:                     jsonLines(bootLine),
		RawEventsDir + "/ACME-1.jsonl": reentryState(1, "07:00:00", "todo"),
	}, []string{"ACME-1"}, `{"time":"2001-03-05T07:30:00Z","msg":"workflow: design gate registered","issue":"ACME-1","artifact":"art-1","version":1,"open":true,"changes_requested":false,"step":"spec","gated_steps":["spec"]}`))
	in := w.Issues["ACME-1"].Timeline
	registered := slices.ContainsFunc(w.Issues["ACME-1"].Gates, func(g window.GateEvent) bool {
		return g.Kind == "registered" && g.At.Equal(mustAt(t, "2001-03-05T07:30:00Z"))
	})
	missing := slices.ContainsFunc(w.Unreadable, func(u window.UnreadableInput) bool { return u.Kind == "gate-history" && u.Subject == "ACME-1" })
	lifecycle := slices.ContainsFunc(in.Workflow, func(span window.WorkflowSpan) bool {
		return span.State == window.WorkflowPreStart || span.Field == "lifecycle.OpenUnderWorkflow" || span.State == window.WorkflowAnchorUnknown
	})
	unknown := slices.ContainsFunc(in.Workflow, func(span window.WorkflowSpan) bool {
		return span.State == window.WorkflowUnknown && span.Field == "workflow-run start"
	})
	if !registered || missing || lifecycle || !unknown || len(in.Segments) != 0 {
		t.Fatalf("gates = %+v, workflow = %+v, unreadable = %+v; want ran from the registration and no lifecycle",
			w.Issues["ACME-1"].Gates, in.Workflow, w.Unreadable)
	}
}

// The scope record counts retained lines; it marks no boundary of complete coverage. So the carry's
// lack of a leave before a root's todo after active work proves nothing: whether the root lingered
// stays incomplete, though no carried line contradicts it.
func TestAFactTheCarryDoesNotHoldStaysIncomplete(t *testing.T) {
	t.Parallel()
	w := reentryFiles(t, withHistory(map[string]string{
		RawLogFile: jsonLines(bootLine),
		RawEventsDir + "/ACME-1.jsonl": reentryState(1, "07:00:00", "todo") + reentryState(2, "07:15:00", "in_progress") +
			reentryState(3, "08:00:00", "todo"),
	}, []string{"ACME-1"}, `{"time":"2001-03-05T06:50:00Z","msg":"workflow: design gate registered","issue":"ACME-1","artifact":"art-1","version":1,"open":true,"changes_requested":false,"step":"spec","gated_steps":["spec"]}`))
	if got := w.Issues["ACME-1"].Timeline.Entries; len(got) != 1 || !reentryUnread(w, "ACME-1", "missing linger/done state of the root") {
		t.Fatalf("entries = %+v, unreadable = %+v; want the root's linger state still incomplete", got, w.Unreadable)
	}
}

// One native line carried by both the gate carry and the history carry, the same source digest and
// payload, is read once.
func TestALineCarriedTwiceIsReadOnce(t *testing.T) {
	t.Parallel()
	gate := `{"time":"2001-03-05T07:30:00Z","msg":"workflow: design gate registered","issue":"ACME-1","artifact":"art-1","version":1,"open":true,"changes_requested":false,"step":"spec","gated_steps":["spec"]}`
	files := withHistory(map[string]string{
		RawLogFile:                     jsonLines(bootLine),
		RawEventsDir + "/ACME-1.jsonl": reentryState(1, "07:00:00", "todo"),
	}, []string{"ACME-1"}, gate)
	files[RawCarriedGatesFile] = jsonLines(historyRecord(gate))
	w := reentryFiles(t, files)
	if gates := w.Issues["ACME-1"].Gates; len(gates) != 1 {
		t.Fatalf("gates = %+v; want the one registration", gates)
	}
}

// An issue outside the scope reads as it would with no history carry, even where a carried pass
// names it beside a scoped issue. Its own serialized data is compared: the window's RawFiles records
// the added inputs.
func TestAnUnscopedIssueReadsAsWithoutTheHistoryCarry(t *testing.T) {
	t.Parallel()
	base := func() map[string]string {
		return map[string]string{
			RawLogFile:                     jsonLines(bootLine, `{"time":"2001-03-05T10:10:00Z","msg":"supervise: a turn started","claim":"legion-acme-acme-3-architect","generation":1}`),
			RawEventsDir + "/ACME-1.jsonl": reentryState(1, "07:00:00", "todo"),
			RawEventsDir + "/ACME-3.jsonl": reentryEvent("ACME-3", 1, "07:00:00", "todo", "", reentryPerson, `["legion"]`) +
				reentryEvent("ACME-3", 2, "07:30:00", "backlog", "", reentryPerson, `["legion"]`) +
				reentryEvent("ACME-3", 3, "08:00:00", "todo", "", reentryPerson, `["legion"]`),
		}
	}
	without := reentryFiles(t, base())
	with := reentryFiles(t, withHistory(base(), []string{"ACME-1"},
		`{"time":"2001-03-05T07:20:00Z","msg":"admission: a pass moved slots","slots":2,"cap":4,"given":[{"issue":"ACME-1","kind":"first_phase"},{"issue":"ACME-3","kind":"first_phase"}],"taken":[],"passed":[]}`))
	a, errA := json.Marshal(without.Issues["ACME-3"])
	b, errB := json.Marshal(with.Issues["ACME-3"])
	if errA != nil || errB != nil || string(a) != string(b) {
		t.Fatalf("ACME-3 = %s with the carry, %s without (%v, %v)", b, a, errA, errB)
	}
}

// A carried adoption of a scoped root moves only the scoped members of the root's tree: a member
// outside the scope reads as it would with no history carry, though the adoption line names the
// tree it stands in.
func TestACarriedAdoptionMovesNoUnscopedMember(t *testing.T) {
	t.Parallel()
	base := func() map[string]string {
		return map[string]string{
			RawLogFile:                     jsonLines(bootLine),
			RawEventsDir + "/ACME-1.jsonl": reentryEvent("ACME-1", 1, "07:00:00", "todo", "", reentryPerson, `["legion"]`),
			RawEventsDir + "/ACME-2.jsonl": reentryEvent("ACME-2", 1, "07:30:00", "todo", "ACME-1", reentryPerson, `[]`),
		}
	}
	without := reentryFiles(t, base())
	if entry := without.Issues["ACME-2"].Timeline.Entries; len(entry) != 1 || entry[0].Tree != "ACME-1" {
		t.Fatalf("ACME-2 entries = %+v; want one entry in ACME-1's tree", entry)
	}
	with := reentryFiles(t, withHistory(base(), []string{"ACME-1"},
		`{"time":"2001-03-05T08:10:00Z","msg":"workflow: a queued root joined a live tree","issue":"ACME-1","tree":"ACME-9","generation":6}`))
	if moves := with.Issues["ACME-1"].Timeline.Entries[0].Trees; len(moves) != 1 || moves[0].Tree != "ACME-9" {
		t.Fatalf("ACME-1 moves = %+v; want the carried adoption into ACME-9", moves)
	}
	a, errA := json.Marshal(without.Issues["ACME-2"])
	b, errB := json.Marshal(with.Issues["ACME-2"])
	if errA != nil || errB != nil || string(a) != string(b) {
		t.Fatalf("ACME-2 = %s with the carry, %s without (%v, %v)", b, a, errA, errB)
	}
}
