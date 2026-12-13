package raw

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// observingLine is one of the seven lines that name an observation (Observations), as a function of
// the clock of the fixtures' day it is written at and of the key it carries, `"observation":<id>,`
// or "" for none: everything else it says, the moment it names included, is the same whenever it
// is written.
type observingLine struct {
	name, clock string
	line        func(written, key string) string
}

// rankDecisionJSON is a stored decision of priority first, read at 09:29:59, whose one band starts
// ACME-1.
const rankDecisionJSON = `{"project":"ACME","rank_order":"priority_first","bands":[{"band":"none","returned":[],"starting":["ACME-1"]}],` +
	`"first":"ACME-1","holders":[],"read_set":{"issues":{"ACME-1":3},"projects":{}},"hidden_inputs":false,` +
	`"read_at":"2001-03-05T09:29:59Z","requested_at":"2001-03-05T09:29:58Z","waiting":["ACME-1"],"returned":[]}`

// observedLines is a run of ACME-1's in which each of the seven lines is written once, at its
// clock: the rank decision is taken at 09:30, a pass gives ACME-1 a slot, ACME-1 enters planning
// at 10:00, when the rank goes unread, its pull request's merge state is read at 10:15 and the
// conflict rule evaluated at that read, and the process started at 10:30 finds the rank unread.
// That process stops, and the one started at 10:40 finds no rank state (observedLog).
var observedLines = []observingLine{
	{"rank taken", "09:30:00.000001", func(written, key string) string {
		return fmt.Sprintf(`{"time":"2001-03-05T%sZ","level":"INFO","msg":"admission: a delivery rank decision was taken",%s`+
			`"project":"ACME","askId":3,"takenAt":"2001-03-05T09:30:00Z","decision":%s}`, written, key, rankDecisionJSON)
	}},
	{"pass", "09:59:59", func(written, key string) string {
		return fmt.Sprintf(`{"time":"2001-03-05T%sZ","level":"INFO","msg":"admission: a pass moved slots",%s`+
			`"slots":1,"cap":4,"given":[{"issue":"ACME-1","kind":"queued_root"}],"taken":null,"passed":null}`, written, key)
	}},
	{"phase entry", "10:00:00", func(written, key string) string {
		return fmt.Sprintf(`{"time":"2001-03-05T%sZ","level":"INFO","msg":"workflow: the conflict state at a phase entry",%s`+
			`"project":"ACME","issue":"ACME-1","tree":"ACME-1","generation":1,"task":"b","phase":"planning","from":"admitted",`+
			`"heldForChildren":false,"line":["planning","implementing","merging"],"place":{"kind":"step","position":1},"treeLingers":false}`,
			written, key)
	}},
	{"rank unread", "10:00:00.000001", func(written, key string) string {
		return fmt.Sprintf(`{"time":"2001-03-05T%sZ","level":"INFO","msg":"admission: the delivery rank is unread",%s`+
			`"project":"ACME","askId":3,"at":"2001-03-05T10:00:00Z","reason":"The line changed since Dispatch read its delivery rank decision.",`+
			`"since":"2001-03-05T10:00:00Z","setAside":false,"written":true}`, written, key)
	}},
	{"merge-state read", "10:15:00", func(written, key string) string {
		return fmt.Sprintf(`{"time":"2001-03-05T%sZ","level":"INFO","msg":"workflow: GitHub's merge state of a pull request was read",%s`+
			`"issue":"ACME-1","repo":"acme/repo-1","pullRequest":10,"head":"h1","recordedHead":"h1","base":"main","baseSha":"c0",`+
			`"mergeable":"CONFLICTING","mergeState":"dirty","readAt":"2001-03-05T10:15:00Z"}`, written, key)
	}},
	{"conflict rule", "10:15:00.000001", func(written, key string) string {
		return fmt.Sprintf(`{"time":"2001-03-05T%sZ","level":"INFO","msg":"workflow: the conflict rule was evaluated",%s`+
			`"site":"merge-state-read","project":"ACME","issue":"ACME-1","tree":"ACME-1","generation":1,"phase":"planning",`+
			`"heldForChildren":false,"repo":"acme/repo-1","pullRequest":10,"state":"open","head":"h1","base":"main",`+
			`"read":{"head":"h1","base":"main","baseSha":"c0","readAt":"2001-03-05T10:15:00Z"},"rules":{"required":["ci"],"strict":false},`+
			`"headChecks":"concluded","checkRuns":[],"statuses":[],"green":[],"conflictingHead":"h1","stateReadAt":"2001-03-05T10:15:00Z",`+
			`"line":["planning","implementing","merging"],"place":{"kind":"step","position":1},"treeLingers":false,"why":"none"}`, written, key)
	}},
	{"rank at start", "10:30:01.000001", func(written, key string) string {
		return fmt.Sprintf(`{"time":"2001-03-05T%sZ","level":"INFO","msg":"admission: the delivery rank state at the daemon's start",%s`+
			`"project":"ACME","at":"2001-03-05T10:30:01Z","state":"unread","unread":{"reason":"The daemon started and has read no decision since."}}`,
			written, key)
	}},
}

// observedMove, observedStart and observedRestart are the lines of the run that name no
// observation: ACME-1's move into planning, at the commit moment of its phase entry's line, and the
// first lines of the processes that start at 10:30 and at 10:40.
const (
	observedMove    = `{"time":"2001-03-05T10:00:00Z","level":"INFO","msg":"workflow: phase changed","issue":"ACME-1","tree":"ACME-1","from":"admitted","to":"planning","trigger":"gate_opened","status":"in_progress"}`
	observedStart   = `{"time":"2001-03-05T10:30:00Z","level":"INFO","msg":"daemon: opening the store; a connection error that the next attempt can clear is tried again"}`
	observedRestart = `{"time":"2001-03-05T10:40:00Z","level":"INFO","msg":"daemon: opening the store; a connection error that the next attempt can clear is tried again"}`
)

// observationKeyOf is the key of the observation id, "" for none.
func observationKeyOf(id string) string {
	if id == "" {
		return ""
	}
	return fmt.Sprintf(`"observation":%q,`, id)
}

// observedLog is the run's log in time order, each of the seven lines under the id ids gives it
// (none where ids gives none), the process started at 10:40 with the rank state it finds, a line
// of an observation of its own, and extra, lines written after that start, after them.
func observedLog(ids func(name string) string, extra ...string) []string {
	log := []string{bootLine}
	for _, l := range observedLines {
		log = append(log, l.line(l.clock, observationKeyOf(ids(l.name))))
		switch l.name {
		case "pass":
			log = append(log, observedMove)
		case "conflict rule":
			log = append(log, observedStart)
		}
	}
	log = append(log, observedRestart, fmt.Sprintf(`{"time":"2001-03-05T10:40:01.000001Z","level":"INFO",`+
		`"msg":"admission: the delivery rank state at the daemon's start",%s"project":"ACME","at":"2001-03-05T10:40:01Z","state":"none"}`,
		observationKeyOf(ids("rank at the restart"))))
	return append(log, extra...)
}

// ownIDs gives each of the seven lines an id of its own, and noIDs none.
func ownIDs(name string) string { return "obs-" + strings.ReplaceAll(name, " ", "-") }
func noIDs(string) string       { return "" }

// observedWindow is the window Build gives log with ACME-1 created in todo, without the digests of
// its inputs, the one part of a window two logs of the same lines in other bytes differ in.
func observedWindow(t *testing.T, log []string) window.Window {
	t.Helper()
	w, err := Build(writeRawDir(t, shortWindow(t), map[string]string{
		RawLogFile:                     jsonLines(log...),
		RawEventsDir + "/ACME-1.jsonl": jsonLines(createdLine),
	}), BuildOptions{})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	w.RawFiles = nil
	return w
}

// windowDiff is the first lines of the JSON of got and want that differ, "" where none does.
func windowDiff(t *testing.T, got, want window.Window) string {
	t.Helper()
	g, err := json.MarshalIndent(got, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	w, err := json.MarshalIndent(want, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	gl, wl := strings.Split(string(g), "\n"), strings.Split(string(w), "\n")
	for i := range max(len(gl), len(wl)) {
		if i < len(gl) && i < len(wl) && gl[i] == wl[i] {
			continue
		}
		at := func(lines []string) string { return strings.Join(lines[min(i, len(lines)):min(i+6, len(lines))], "\n") }
		return fmt.Sprintf("at JSON line %d the window holds\n%s\nwhere the window without the repeat holds\n%s", i+1, at(gl), at(wl))
	}
	return ""
}

// The daemon writes a line again after a stop between the commit of its observation and the end of
// the line, under the same id, message and meaning, at a later write time, or at the commit moment
// it stamps on the lines of a commit. Each of the seven lines' repeat, written after the 10:40
// start, is read once: the window is the window of the same log without it. Read again, it would be
// a second read of the merge state, a second grant of the pass's slot, a second line naming the
// read its first line fills the conflict input of, or a rank state started again. A phase entry's
// line is paired with its move by the commit moment it carries, so the later one names no move; the
// one at the commit moment would name the move a second time.
func TestRepeatedObservationIsReadOnce(t *testing.T) {
	t.Parallel()
	want := observedWindow(t, observedLog(ownIDs))
	for i, l := range observedLines {
		t.Run(l.name, func(t *testing.T) {
			t.Parallel()
			repeat := l.line(fmt.Sprintf("10:5%d:00", i), observationKeyOf(ownIDs(l.name)))
			if diff := windowDiff(t, observedWindow(t, observedLog(ownIDs, repeat)), want); diff != "" {
				t.Errorf("the repeat %s is read again: %s", repeat, diff)
			}
		})
	}
	t.Run("phase entry at its commit moment", func(t *testing.T) {
		t.Parallel()
		log := observedLog(ownIDs)
		entry := slices.Index(log, observedLines[2].line("10:00:00", observationKeyOf(ownIDs("phase entry"))))
		repeat := log[entry]
		if diff := windowDiff(t, observedWindow(t, slices.Insert(slices.Clone(log), entry+1, repeat)), want); diff != "" {
			t.Errorf("the repeat %s is read again: %s", repeat, diff)
		}
	})
}

// Two committed reads of one pull request's merge state are two observations, with two ids, even
// where GitHub answered both for the same head against the same base commit at the same moment.
func TestDistinctObservationIDsStayDistinct(t *testing.T) {
	t.Parallel()
	read := observedLines[4].line
	w := observedWindow(t, []string{bootLine, read("10:15:00", observationKeyOf("obs-a")), read("10:15:00", observationKeyOf("obs-b"))})
	if reads := w.Issues["ACME-1"].Timeline.MergeStateReads; len(reads) != 2 {
		t.Errorf("the reader read %d reads of ACME-1's pull request, want the two observations: %+v", len(reads), reads)
	}
}

// An id on two messages, or on two lines that say two things, is no repeat of one observation:
// the window is refused, and the refusal names both lines.
func TestConflictingObservationIDIsRefused(t *testing.T) {
	t.Parallel()
	read, taken := observedLines[4].line, observedLines[0].line
	key := observationKeyOf("obs-1")
	for _, row := range []struct{ name, first, second, says string }{
		{"two messages", taken("09:30:00.000001", key), read("10:15:00", key), "two messages"},
		{"two meanings", read("10:15:00", key), strings.Replace(read("10:45:00", key), `"head":"h1"`, `"head":"h2"`, 1), "two meanings"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, err := Build(writeRawDir(t, shortWindow(t), map[string]string{
				RawLogFile:                     jsonLines(bootLine, row.first, row.second),
				RawEventsDir + "/ACME-1.jsonl": jsonLines(createdLine),
			}), BuildOptions{})
			if err == nil {
				t.Fatal("Build read the window")
			}
			for _, part := range []string{row.says, RawLogFile + " line 2", RawLogFile + " line 3"} {
				if !strings.Contains(err.Error(), part) {
					t.Errorf("Build refused the window with %q, which does not name %q", err, part)
				}
			}
		})
	}
}

// A line with no id is one observation of its own, as before any release wrote the key: the run's
// lines read as the same lines with ids, an unkeyed read written again is a second read, and a
// keyed line is never the repeat of an unkeyed one, nor an unkeyed line of a keyed one.
func TestUnkeyedObservationLinesKeepLegacyIngestion(t *testing.T) {
	t.Parallel()
	if diff := windowDiff(t, observedWindow(t, observedLog(noIDs)), observedWindow(t, observedLog(ownIDs))); diff != "" {
		t.Errorf("the run without ids reads otherwise than with them: %s", diff)
	}
	read := observedLines[4].line
	key := observationKeyOf("obs-1")
	for _, row := range []struct{ name, first, second string }{
		{"neither keyed", read("10:15:00", ""), read("10:45:00", "")},
		{"the first keyed", read("10:15:00", key), read("10:45:00", "")},
		{"the second keyed", read("10:15:00", ""), read("10:45:00", key)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := observedWindow(t, []string{bootLine, row.first, row.second})
			if reads := w.Issues["ACME-1"].Timeline.MergeStateReads; len(reads) != 2 {
				t.Errorf("the reader read %d reads of ACME-1's pull request, want both lines: %+v", len(reads), reads)
			}
		})
	}
}

// Only the seven lines name an observation: another line's attribute of that name, such as the one
// the wake line writes for what it failed to stamp, is no id, so two such lines of two issues are
// two lines and not one id on two meanings.
func TestAnotherLinesObservationAttributeIsNoID(t *testing.T) {
	t.Parallel()
	stamp := func(clock, issue string) string {
		return `{"time":"2001-03-05T` + clock + `Z","level":"WARN","msg":"wake: could not stamp a resume","issue":"` + issue +
			`","role":"implementer","observation":"ready","error":"the store is closed"}`
	}
	observedWindow(t, []string{bootLine, stamp("10:15:00", "ACME-1"), stamp("10:20:00", "ACME-2")})
}
