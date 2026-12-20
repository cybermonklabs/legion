package record

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// LEGION-811 closed with its after_merge check c-after recorded not run, for no merge to check.
// The last version of close-wait.md says so under "Checks not run" before it says the close, and
// the daemon's own parser reads that version. The control is the same close with nothing recorded
// not run, which writes no such section. The faults it catches: a closed document that drops the
// checks not run, under which it reads as every check passed, and a section the parser refuses.
func TestTheLastVersionOfCloseWaitListsTheChecksNotRun(t *testing.T) {
	closed := time.Date(2026, 12, 20, 21, 0, 0, 0, time.UTC)
	for _, notRun := range []bool{true, false} {
		wait := StoredWait{Entered: closed.Add(-time.Hour), Closed: &closed}
		if notRun {
			wait.NotRun = []WaitCheck{{ID: "c-after", When: "after_merge", Answer: string(CheckStateNotRun), Reason: CheckNotRunNoMerge, Since: closed}}
		}
		raw, err := json.Marshal(wait)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := CloseWaitDocument(Issue{Key: "LEGION-811", CloseWait: raw})
		if err != nil {
			t.Fatal(err)
		}
		const line = "- `c-after` (`after_merge`): not run, no merge to check, since 2026-12-20 21:00:00 UTC\n"
		has := strings.Contains(doc, "## Checks not run\n") && strings.Contains(doc, line)
		if has != notRun || !strings.Contains(doc, "LEGION-811 closed at 2026-12-20 21:00:00 UTC.") {
			t.Fatalf("close-wait.md with checks not run %t =\n%s\nwant the section and its line %t, and the close", notRun, doc, notRun)
		}
		if _, err := ParseCloseWaitDocument(doc); err != nil {
			t.Fatalf("the parser refuses close-wait.md with checks not run %t: %v", notRun, err)
		}
	}
}
