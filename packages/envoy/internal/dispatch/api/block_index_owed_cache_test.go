package api

import (
	"strings"
	"testing"
)

// A second references read of an owed version, of another of its blocks, parses that version no
// more: the server parses each owed version once for its process (refs.VersionTexts) and answers a
// later read of it from the block texts it holds.
func TestASecondReferencesReadOfAnOwedVersionParsesItNoMore(t *testing.T) {
	t.Parallel()
	rig := newOwedSpecRig(t)
	before := rig.served.owedVersionTexts.Parses()
	first := rig.readNode("?to= d1, the first read of the owed version", "d1", "alice")
	second := rig.readNode("?to= d0, the second read of the owed version", "d0", "alice")
	if parses := rig.served.owedVersionTexts.Parses() - before; parses != 1 {
		t.Fatalf("two references reads of version %d parsed it %d times, want once: the second answers from the texts the first parsed",
			rig.owed, parses)
	}
	if !strings.Contains(first.Text, "The heavy spec decides once.") || !strings.Contains(second.Text, "The spec keeps one decision.") {
		t.Fatalf("?to= d1 answers the text %q and ?to= d0 %q, want each decision's words", first.Text, second.Text)
	}
}
