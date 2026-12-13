package collect

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// observedPass is a pass that gives ACME-1 a slot, written at clock under the observation id
// obs-1.
func observedPass(clock string) string {
	return `{"time":"2001-03-05T` + clock + `Z","msg":"admission: a pass moved slots","observation":"obs-1","slots":1,"cap":4,` +
		`"given":[{"issue":"ACME-1","kind":"queued_root"}],"taken":[],"passed":[]}`
}

// observedRelease is the release of ACME-1's slot at clock.
func observedRelease(clock string) string {
	return `{"time":"2001-03-05T` + clock + `Z","msg":"admission: slot released","issue":"ACME-1","slots":0,"cap":4}`
}

// observedRead is the read of the merge state of the fixture's pull request #10 that GitHub
// answered at readAt, written at clock under the observation id obs-2.
func observedRead(f *fixture, clock, readAt string) string {
	return fmt.Sprintf(`{"time":"2001-03-05T%sZ","level":"INFO","msg":"workflow: GitHub's merge state of a pull request was read",`+
		`"observation":"obs-2","issue":"ACME-1","repo":%q,"pullRequest":10,"head":%q,"recordedHead":%q,"base":"main","baseSha":%q,`+
		`"mergeable":"MERGEABLE","mergeState":"clean","readAt":"2001-03-05T%sZ"}`, clock, f.namedRepo(), f.head10, f.head10, f.base2, readAt)
}

// observedCollection collects the fixture's daemon lines without their slot lines and, after
// them, one gathered file for each group of lines that files gives, in that order. It answers the
// window Build gives the collection, without the digests of its inputs, which name the gathered
// files, and the collection's slot carry.
func observedCollection(t *testing.T, files func(f *fixture) [][]string) (window.Window, []byte) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	logs := []string{slotlessDaemonInput(t, fixture)}
	dir := t.TempDir()
	for i, lines := range files(fixture) {
		logs = append(logs, writeInput(t, dir, fmt.Sprintf("gathered-%d.jsonl", i), strings.Join(lines, "\n")+"\n"))
	}
	fixture.cfg.Logs = logs
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatal(err)
	}
	w, err := raw.Build(out, raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	w.RawFiles = nil
	return w, bytes.TrimSpace(rawFiles(t, out)[slotCarryPath])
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

// A pass the daemon wrote again after a stop, under the observation id of its first line, is that
// pass and no later grant: written after a release of the slot it gave, it does not carry the slot
// the release closed.
func TestAPreReachRepeatOfAPassCarriesNoSlot(t *testing.T) {
	t.Parallel()
	w, carried := observedCollection(t, func(*fixture) [][]string {
		return [][]string{{observedPass("08:40:00"), observedRelease("08:50:00"), observedPass("08:55:00")}}
	})
	if got := w.Issues["ACME-1"].Timeline.Slots; len(got) != 0 {
		t.Errorf("the repeat of the released pass carried a holding: %+v", got)
	}
	if len(carried) != 0 {
		t.Errorf("the slot carry holds %s; want no grant", carried)
	}
}

// No carry keeps a merge-state read before the reach, nor a pass whose slot was released before
// it, so the daemon's repeat of either after the reach is the one line of its observation that
// log.jsonl could hold. It is still a repeat: the window is the window without it, with no second
// read of the pull request and no second grant of the slot.
func TestARepeatAfterTheReachOfAnUncarriedObservationIsDropped(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		first, repeat func(f *fixture) []string
	}{
		{"merge-state read",
			func(f *fixture) []string { return []string{observedRead(f, "08:30:00", "08:30:00")} },
			func(f *fixture) []string { return []string{observedRead(f, "10:30:00", "08:30:00")} }},
		{"pass released before the reach",
			func(*fixture) []string { return []string{observedPass("08:40:00"), observedRelease("08:50:00")} },
			func(*fixture) []string { return []string{observedPass("10:30:00")} }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			without, _ := observedCollection(t, func(f *fixture) [][]string { return [][]string{row.first(f)} })
			with, _ := observedCollection(t, func(f *fixture) [][]string { return [][]string{append(row.first(f), row.repeat(f)...)} })
			if diff := windowDiff(t, with, without); diff != "" {
				t.Errorf("the repeat after the reach is read as a new observation: %s", diff)
			}
		})
	}
}

// The earliest-written line of an observation is the observation, whatever the order of the
// gathered files: a pass and its repeat after the release of its slot, in two files, give in
// either order the window of the pass and the release alone, before the reach and in it.
func TestTheOrderOfTheGatheredFilesChangesNoObservation(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		first, repeat []string
	}{
		{"before the reach", []string{observedPass("08:40:00"), observedRelease("08:50:00")}, []string{observedPass("08:55:00")}},
		{"in the reach", []string{observedPass("10:20:00"), observedRelease("10:25:00")}, []string{observedPass("10:40:00")}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			want, _ := observedCollection(t, func(*fixture) [][]string { return [][]string{row.first} })
			for _, order := range []struct {
				name  string
				files [][]string
			}{
				{"the first line's file first", [][]string{row.first, row.repeat}},
				{"the repeat's file first", [][]string{row.repeat, row.first}},
			} {
				got, _ := observedCollection(t, func(*fixture) [][]string { return order.files })
				if diff := windowDiff(t, got, want); diff != "" {
					t.Errorf("with %s, the window differs: %s", order.name, diff)
				}
			}
		})
	}
}

// tiedCollection collects the fixture's daemon lines without their slot lines and lines as the
// one retained file of a history scope of ACME-1. It answers the window Build gives the
// collection, the collection's slot carry and the msg of each line of its history carry, in the
// carry's order.
func tiedCollection(t *testing.T, lines []string) (window.Window, []byte, []string) {
	t.Helper()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixture(t, out)
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "logs"), 0o755); err != nil {
		t.Fatal(err)
	}
	fixture.cfg.Logs = []string{slotlessDaemonInput(t, fixture),
		writeInput(t, filepath.Join(root, "logs"), "tied.jsonl", strings.Join(lines, "\n")+"\n")}
	scope, err := json.Marshal(map[string]any{"retained_root": root, "issues": []string{"ACME-1"},
		"union": map[string]any{"file_list": []string{"logs/tied.jsonl"}}})
	if err != nil {
		t.Fatal(err)
	}
	fixture.cfg.HistoryScope, fixture.cfg.HistoryScopeSHA256 = writeInput(t, t.TempDir(), "scope.json", string(scope)), historySHA(scope)
	if _, err := Collect(context.Background(), fixture.cfg); err != nil {
		t.Fatal(err)
	}
	w, err := raw.Build(out, raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	files := rawFiles(t, out)
	var msgs []string
	for record := range bytes.SplitSeq(bytes.TrimSpace(files[raw.RawCarriedHistoryFile]), []byte("\n")) {
		var carried struct {
			Line struct {
				Msg string `json:"msg"`
			} `json:"line"`
		}
		decodeRaw(t, record, &carried)
		msgs = append(msgs, carried.Line.Msg)
	}
	return w, bytes.TrimSpace(files[slotCarryPath]), msgs
}

// A line that names an observation keeps its gathered place among the lines of its moment, though
// the collection hands it to the carries only once every file is read: a pass that grants ACME-1
// and a release of ACME-1 written at the same moment leave the slot as the later-gathered of the
// two leaves it, in the slot carry and the window, and the history carry keeps them in that order.
func TestAHeldObservationKeepsItsGatheredPlaceAmongTheLinesOfItsMoment(t *testing.T) {
	t.Parallel()
	const pass, release = "admission: a pass moved slots", "admission: slot released"
	for _, row := range []struct {
		name  string
		lines []string
		held  bool
		order []string
	}{
		{"the grant first", []string{observedPass("08:40:00"), observedRelease("08:40:00")}, false, []string{pass, release}},
		{"the release first", []string{observedRelease("08:40:00"), observedPass("08:40:00")}, true, []string{release, pass}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w, carried, history := tiedCollection(t, row.lines)
			if row.held {
				requireCarriedSlot(t, w, "ACME-1", "queued_root")
				if !bytes.Contains(carried, []byte(`"observation":"obs-1"`)) {
					t.Errorf("the slot carry holds %s; want the pass's grant", carried)
				}
			} else {
				if got := w.Issues["ACME-1"].Timeline.Slots; len(got) != 0 {
					t.Errorf("the slot the later release freed is carried as held: %+v", got)
				}
				if len(carried) != 0 {
					t.Errorf("the slot carry holds %s; want no grant", carried)
				}
			}
			if !slices.Equal(history, row.order) {
				t.Errorf("the history carry holds %q, want %q", history, row.order)
			}
		})
	}
}
