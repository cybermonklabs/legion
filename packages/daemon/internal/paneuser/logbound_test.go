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

	"github.com/sjawhar/legion/daemon/internal/redact"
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
//
//nolint:paralleltest // it sets beforeMake, a hook of the whole test binary.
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

// A value a pane wrote is logged cut to LineKept bytes at the start of a character, so what is
// kept is still valid UTF-8, and the record's CutBytesKey says how many bytes the cut took off; a
// value within the bound is logged whole, with no such key.
func TestAValueAPaneWroteIsCutAtACharacterWithinTheBound(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, value string
	}{
		{"within the bound", strings.Repeat("x", LineKept)},
		{"past the bound", strings.Repeat("x", LineKept+5)},
		{"past the bound within a character", strings.Repeat("x", LineKept-1) + strings.Repeat("é", 3)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			attrs := CutAttrs("value", tc.value)
			kept, _ := attrs[1].(string)
			cut := 0
			if len(attrs) == 4 && attrs[2] == CutBytesKey {
				cut, _ = attrs[3].(int)
			}
			if len(kept) > LineKept || !utf8.ValidString(kept) || !strings.HasPrefix(tc.value, kept) || len(kept)+cut != len(tc.value) {
				t.Errorf("CutAttrs of a value of %d bytes kept %d bytes (valid UTF-8 %t) and named %d cut, want at most %d bytes of valid UTF-8 from its start and the rest counted",
					len(tc.value), len(kept), utf8.ValidString(kept), cut, LineKept)
			}
			if len(tc.value) <= LineKept && len(attrs) != 2 {
				t.Errorf("CutAttrs of a value within the bound is %v, want the value alone and no %s", attrs[2:], CutBytesKey)
			}
		})
	}
}

// A value the URL rule makes longer, a URL's userinfo written as redact.URLWithCredentials, is
// cut and counted against what the rule left of it: a value of 4,091 bytes that ends in such a URL
// is past the bound once the rule has read it, so its record carries the first LineKept bytes of
// the rule's text and names the rest of that text as cut, a count above zero.
func TestAValueTheURLRuleMakesLongerIsCountedAgainstWhatTheRuleLeft(t *testing.T) {
	t.Parallel()
	const url = " https://a@b"
	value := strings.Repeat("x", 4091-len(url)) + url
	redacted := redact.URLCredentials(value)
	if len(value) > LineKept || len(redacted) <= LineKept {
		t.Fatalf("test setup: a value of %d bytes, %d once the URL rule read it, is no value the rule takes past the bound of %d", len(value), len(redacted), LineKept)
	}

	attrs := CutAttrs("value", value)

	kept, _ := attrs[1].(string)
	cut := 0
	if len(attrs) == 4 && attrs[2] == CutBytesKey {
		cut, _ = attrs[3].(int)
	}
	if cut <= 0 || len(kept) > LineKept || !strings.HasPrefix(redacted, kept) || len(kept)+cut != len(redacted) {
		t.Errorf("CutAttrs of a value of %d bytes, %d once the URL rule read it, kept %d bytes and named %d cut, want at most %d bytes from the start of the rule's text and the rest of it counted",
			len(value), len(redacted), len(kept), cut, LineKept)
	}
}

// A list a pane chose that a record carries — what a launch's session search skipped — names its
// first EntriesLogged entries, each cut as a value is, counts the rest, and names the bytes cut.
func TestAListAPaneChoseIsNamedWithinTheBound(t *testing.T) {
	t.Parallel()
	const over = 3
	entries := make([]string, EntriesLogged+over)
	for i := range entries {
		entries[i] = fmt.Sprintf("%d: %s", i, strings.Repeat("x", LineKept))
	}
	attrs := CutList("skipped", entries)
	named, _ := attrs[1].([]string)
	if len(attrs) != 6 || attrs[0] != "skipped" || len(named) != EntriesLogged || attrs[2] != UnnamedEntriesKey || attrs[3] != over || attrs[4] != CutBytesKey {
		t.Fatalf("CutList of %d entries is %d attributes (%v, …), want the first %d named, %s %d and %s", len(entries), len(attrs), attrs[0], EntriesLogged, UnnamedEntriesKey, over, CutBytesKey)
	}
	cut := 0
	for i, entry := range named {
		if len(entry) > LineKept || !strings.HasPrefix(entries[i], entry) {
			t.Errorf("CutList named entry %d as %d bytes, want at most %d from its start", i, len(entry), LineKept)
		}
		cut += len(entries[i]) - len(entry)
	}
	if attrs[5] != cut {
		t.Errorf("CutList names %v bytes cut, want the %d cut from the entries it named", attrs[5], cut)
	}
	if attrs := CutList("skipped", entries[:1]); len(attrs) != 4 || attrs[2] != CutBytesKey {
		t.Errorf("CutList of one long entry is %v, want it named, no count of the rest, and the bytes cut", attrs[2:])
	}
}

// The text the daemon reads into an error of what a pane-user process wrote (CutText), and the
// error it builds of it (CutError), is that text whole where it is within the bound, with no word
// of a cut, and otherwise both its ends with ` [<n> bytes cut] ` between them, at most LineKept
// bytes in all, the mark included: the start the first half of what the mark leaves of the bound
// and the end the rest, each cut where a character starts, so it is still valid UTF-8, the mark
// counting every byte left out.
func TestAnErrorAPaneWroteKeepsBothEndsAndNamesTheBytesCut(t *testing.T) {
	t.Parallel()
	// Every text past the bound below is 4,097 to 9,999 bytes long, so the mark the cut keeps
	// room for is as long for each, and so is the half of what is left that the start gets.
	half := (LineKept - len(redact.EndsMark(LineKept+1))) / 2
	for _, tc := range []struct {
		name, text string
		// head and tail are the two ends the cut keeps, and cut the bytes it leaves out between
		// them: none for a text within the bound, which is kept whole.
		head, tail string
		cut        int
	}{
		{name: "within the bound", text: strings.Repeat("x", LineKept), head: strings.Repeat("x", LineKept)},
		{name: "past the bound", text: strings.Repeat("a", LineKept) + strings.Repeat("z", LineKept),
			head: strings.Repeat("a", half), tail: strings.Repeat("z", half), cut: 2*LineKept - 2*half},
		// é is two bytes and € three, and a cut falls inside each: the start ends before é and
		// the end begins after €, and both are counted with the bytes cut.
		{name: "past the bound with a character across each cut", text: strings.Repeat("a", half-1) + "é" + strings.Repeat("m", 100) + "€" + strings.Repeat("z", half-1),
			head: strings.Repeat("a", half-1), tail: strings.Repeat("z", half-1), cut: 2 + 100 + 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			want := tc.head
			if tc.cut > 0 {
				want = tc.head + fmt.Sprintf(" [%d bytes cut] ", tc.cut) + tc.tail
			}
			if kept := len(tc.head) + len(tc.tail); len(want) > LineKept || kept+tc.cut != len(tc.text) || !strings.HasPrefix(tc.text, tc.head) || !strings.HasSuffix(tc.text, tc.tail) {
				t.Fatalf("test setup: the row keeps %d bytes in %d and cuts %d of a text of %d, want at most %d from its two ends and the rest cut", kept, len(want), tc.cut, len(tc.text), LineKept)
			}
			got := CutText(tc.text)
			if got != want || !utf8.ValidString(got) {
				t.Errorf("CutText of %d bytes is %d bytes whose middle reads %q (valid UTF-8 %t), want %d bytes whose middle reads %q",
					len(tc.text), len(got), got[max(0, len(got)/2-40):min(len(got), len(got)/2+40)], utf8.ValidString(got), len(want), want[max(0, len(want)/2-40):min(len(want), len(want)/2+40)])
			}
			if message := CutError(tc.text).Error(); message != got {
				t.Errorf("CutError of %d bytes says %d bytes, want CutText's %d", len(tc.text), len(message), len(got))
			}
		})
	}
}

// What the daemon reads of a text a pane-user process wrote holds at most LineKept bytes, the
// words that name the bytes cut among them, so a text cut once and read again is read as it was:
// a cut of a cut text is that text, and keeps the first cut's count of the bytes cut. Each cut
// starts and ends where a character does, so text of valid UTF-8 stays valid at both of them.
func TestACutOfACutTextIsThatText(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, text string }{
		{"one byte past the bound", strings.Repeat("a", LineKept+1)},
		{"far past the bound", "jj failed: " + strings.Repeat("x", 3*LineKept) + " Remove the lock."},
		{"two-byte characters", strings.Repeat("é", LineKept)},
		{"three-byte characters", strings.Repeat("€", LineKept)},
		{"four-byte characters", strings.Repeat("𝄞", LineKept)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			once := CutText(tc.text)
			if len(once) > LineKept || !utf8.ValidString(once) {
				t.Errorf("CutText of %d bytes is %d bytes (valid UTF-8 %t), want at most %d (LineKept), the words naming the bytes cut among them, all valid UTF-8",
					len(tc.text), len(once), utf8.ValidString(once), LineKept)
			}
			if twice := CutText(once); twice != once {
				t.Errorf("CutText of its own %d bytes is %d bytes ending %q, want those same bytes, ending %q",
					len(once), len(twice), twice[max(0, len(twice)-60):], once[max(0, len(once)-60):])
			}
		})
	}
}
