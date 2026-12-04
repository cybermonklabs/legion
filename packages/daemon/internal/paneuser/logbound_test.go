package paneuser

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// paneLeftMark is in the name of every entry these rows leave as a pane would, so a row picks out
// the boot's lines that name one.
const paneLeftMark = "pane-left-entry-"

// jsonRecords is every record of logs, a JSON handler's output, that holds text, decoded.
func jsonRecords(t *testing.T, logs, text string) []map[string]any {
	t.Helper()
	var records []map[string]any
	for line := range strings.SplitSeq(strings.TrimSpace(logs), "\n") {
		if !strings.Contains(line, text) {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("decode the log line %q: %v", line, err)
		}
		records = append(records, record)
	}
	return records
}

// oneCount fails t unless logs holds exactly one record that counts entries it named no line
// for, and that count is want.
func oneCount(t *testing.T, logs string, want int) {
	t.Helper()
	counted := jsonRecords(t, logs, `"`+UnnamedEntriesKey+`"`)
	if len(counted) != 1 || counted[0][UnnamedEntriesKey] != float64(want) {
		t.Errorf("the boot logged %d lines that count the entries it named no line for (%v), want one counting %d; the log reads:\n%s", len(counted), counted, want, logs)
	}
}

// A pane that fills a row the earlier-clone read walks with entries of its own adds a bounded
// number of lines to every boot's log: the read names the first EntriesLogged with a line each and
// counts the rest in one line, and it still passes every one of them, so the count and the lines
// together are every entry the pane left.
func TestTheEarlierCloneReadNamesTheFirstEntriesAPaneLeftAndCountsTheRest(t *testing.T) {
	t.Parallel()
	const over = 3
	root := t.TempDir()
	for i := range EntriesLogged + over {
		if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("%s%d", paneLeftMark, i)), []byte("what the pane wrote"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	account := Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"}
	var logs bytes.Buffer

	clone, _ := EarlierClone(root, 2, account, slog.New(slog.NewJSONHandler(&logs, nil)))

	if clone != "" {
		t.Errorf("the read took %s for an earlier daemon's clone, want none: the row holds files alone", clone)
	}
	if named := jsonRecords(t, logs.String(), paneLeftMark); len(named) != EntriesLogged {
		t.Errorf("the read named %d of the %d entries a pane left with a line each, want %d; the log reads:\n%s", len(named), EntriesLogged+over, EntriesLogged, logs.String())
	}
	oneCount(t, logs.String(), over)
}

// A pane whose loop puts an entry back at both of the names the boot makes a directory of its own
// at, at every one of the boot's attempts, has the boot rename aside more entries than it names:
// the boot names the first EntriesLogged with a line each and counts the rest in one line, and it
// still renames aside every one of them.
//
// Not parallel: it moves the hook the boot calls (beforeMake).
func TestABootNamesTheFirstEntriesItRenamesAsideAndCountsTheRest(t *testing.T) {
	modes := ModesFor(Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"})
	stateDir := filepath.Join(t.TempDir(), "state")
	if err := PrepareStateDir(stateDir, modes, testLayout(stateDir), quietBoot()); err != nil {
		t.Fatalf("the first boot's PrepareStateDir: %v", err)
	}
	var swapped []string
	for _, below := range paneWritableRows {
		path := filepath.Join(stateDir, below)
		if err := os.Remove(path); err != nil {
			t.Fatalf("remove %s as the pane user may: %v", path, err)
		}
		swapped = append(swapped, path)
	}
	put := map[string]int{}
	beforeMake = func(made string) {
		if slices.Contains(swapped, made) && put[made] < makeDirAttempts {
			put[made]++
			paneEntryKinds[0].put(t, made)
		}
	}
	t.Cleanup(func() { beforeMake = nil })
	var logs bytes.Buffer

	err := PrepareStateDir(stateDir, modes, testLayout(stateDir), slog.New(slog.NewJSONHandler(&logs, nil)))

	if err != nil {
		t.Fatalf("the boot refused, with a pane's loop winning every attempt: %v; a pane cannot stop a boot", err)
	}
	renamed := 0
	for _, path := range swapped {
		renamed += len(asidesBeside(t, path))
	}
	if renamed != len(swapped)*(makeDirAttempts-1) || renamed <= EntriesLogged {
		t.Fatalf("the boot renamed aside %d entries, want %d, each the pane put back, and more than the %d it names: the row proves nothing", renamed, len(swapped)*(makeDirAttempts-1), EntriesLogged)
	}
	if named := jsonRecords(t, logs.String(), `"aside":`); len(named) != EntriesLogged {
		t.Errorf("the boot named %d of the %d entries it renamed aside with a line each, want %d; the log reads:\n%s", len(named), renamed, EntriesLogged, logs.String())
	}
	oneCount(t, logs.String(), renamed-EntriesLogged)
}

// A line a pane wrote is logged cut to LineKept bytes at the start of a character, so what is
// kept is still valid UTF-8, and the cut says how many bytes it took off; a line within the bound
// is logged whole.
func TestALineAPaneWroteIsCutAtACharacterWithinTheBound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, line string
	}{
		{"within the bound", strings.Repeat("x", LineKept)},
		{"past the bound", strings.Repeat("x", LineKept+5)},
		{"past the bound within a character", strings.Repeat("x", LineKept-1) + strings.Repeat("é", 3)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			kept, cut := Cut(tc.line)
			if len(kept) > LineKept || !utf8.ValidString(kept) || !strings.HasPrefix(tc.line, kept) || len(kept)+cut != len(tc.line) {
				t.Errorf("Cut of a line of %d bytes kept %d bytes (valid UTF-8 %t) and cut %d, want at most %d bytes of valid UTF-8 from its start and the rest counted", len(tc.line), len(kept), utf8.ValidString(kept), cut, LineKept)
			}
			if len(tc.line) <= LineKept && cut != 0 {
				t.Errorf("Cut of a line within the bound cut %d bytes, want none", cut)
			}
		})
	}
}

// The text the daemon reads into an error of what a pane-user process wrote (CutText), and the
// error it builds of it (CutError), is that text whole where it is within the bound, with no word
// of a cut, and otherwise both its ends: its first LineKept/2 bytes and its last LineKept/2, at
// most LineKept in all, each cut where a character starts, so it is still valid UTF-8, with how
// many bytes were cut between them.
func TestAnErrorAPaneWroteKeepsBothEndsAndNamesTheBytesCut(t *testing.T) {
	t.Parallel()
	half := LineKept / 2
	for _, tc := range []struct {
		name, text string
		// head and tail are the two ends the cut keeps, and cut the bytes it leaves out between
		// them: none for a text within the bound, which is kept whole.
		head, tail string
		cut        int
	}{
		{name: "within the bound", text: strings.Repeat("x", LineKept), head: strings.Repeat("x", LineKept)},
		{name: "past the bound", text: strings.Repeat("a", half) + "mmmmm" + strings.Repeat("z", half),
			head: strings.Repeat("a", half), tail: strings.Repeat("z", half), cut: 5},
		// é is two bytes and € three, and the half of the bound falls inside each: the head ends
		// before é and the tail begins after €, and both are counted with the bytes cut.
		{name: "past the bound with a character across each cut", text: strings.Repeat("a", half-1) + "é" + "mmm" + "€" + strings.Repeat("z", half-2),
			head: strings.Repeat("a", half-1), tail: strings.Repeat("z", half-2), cut: 2 + 3 + 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			want := tc.head
			if tc.cut > 0 {
				want = tc.head + fmt.Sprintf(" [%d bytes cut] ", tc.cut) + tc.tail
			}
			if kept := len(tc.head) + len(tc.tail); kept > LineKept || kept+tc.cut != len(tc.text) || !strings.HasPrefix(tc.text, tc.head) || !strings.HasSuffix(tc.text, tc.tail) {
				t.Fatalf("test setup: the row keeps %d bytes and cuts %d of a text of %d, want at most %d kept from its two ends and the rest cut", kept, tc.cut, len(tc.text), LineKept)
			}
			got := CutText(tc.text)
			if got != want || !utf8.ValidString(got) {
				t.Errorf("CutText of %d bytes is %d bytes starting %q and ending %q (valid UTF-8 %t), want %d bytes starting %q and ending %q",
					len(tc.text), len(got), got[:min(40, len(got))], got[max(0, len(got)-40):], utf8.ValidString(got), len(want), want[:min(40, len(want))], want[max(0, len(want)-40):])
			}
			if message := CutError(tc.text).Error(); message != got {
				t.Errorf("CutError of %d bytes says %d bytes, want CutText's %d", len(tc.text), len(message), len(got))
			}
		})
	}
}
