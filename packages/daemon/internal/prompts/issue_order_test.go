package prompts

import (
	"strings"
	"testing"
)

// dispatch://INFRA-6597's guidance (the in-repository half of its verification's c-guidance-now):
// an architect records each wait between issues by what it holds, and no weaker than main while no
// repository's merge window enforces merge order. A child that needs a sibling's finished work to
// start waits with --blocked-by. One that only has to merge after a sibling waits with
// --blocked-by too, as main's rule says, and with --merge-after only where the repository's merge
// window enforces merge order; after one 409 MERGE_ORDER_UNAVAILABLE the architect records the
// wait with --blocked-by and writes no other --merge-after. A listed order alone gets no link. The
// root architect's part and the child architect's part each teach all of it; no line of either
// teaches --merge-after without where it applies, and none turns a listed order into a
// --blocked-by link. A fold ends with `dispatch fold`, in the part every architect composes, which
// says what the fold carries: the child's `merge_after` targets go to the carrier, each open issue
// that waits on the child waits on the carrier instead, and the child's own `blocked_by` is not
// carried. The release check runs real architect turns on these parts; this test holds the parts
// themselves.
func TestArchitectPartsRecordEachWaitByWhatItHolds(t *testing.T) {
	for _, part := range []string{"architect-root.md", "architect.md"} {
		t.Run(part, func(t *testing.T) {
			body := rolePart(t, part)
			if !strings.Contains(body, "skill://legion-architect/references/waits.md") {
				t.Errorf("roles/%s does not point to skill://legion-architect/references/waits.md, which says how", part)
			}
			for _, rule := range []struct {
				what  string
				holds func(line string) bool
			}{
				{"holds a child's start with --blocked-by for a sibling's finished work", teachesStartWait},
				{"records a sibling's merge-only wait with --blocked-by, as main does", teachesMergeWaitAsBlocker},
				{"uses --merge-after only where the repository's merge window enforces merge order", teachesMergeAfterWhereEnforced},
				{"records the wait with --blocked-by after a 409 MERGE_ORDER_UNAVAILABLE, and writes no other --merge-after", teachesRefusalRule},
				{"says a listed order alone gets no link", teachesNoLinkForListOrder},
			} {
				if !anyLine(body, rule.holds) {
					t.Errorf("roles/%s has no line that %s", part, rule.what)
				}
			}
			for _, line := range strings.Split(body, "\n") {
				if mentionsListOrder(line) && strings.Contains(line, "--blocked-by") {
					t.Errorf("roles/%s ties a listed order to --blocked-by: %q", part, line)
				}
				if strings.Contains(line, "--merge-after") && !strings.Contains(line, "enforce") && !strings.Contains(line, "MERGE_ORDER_UNAVAILABLE") {
					t.Errorf("roles/%s teaches --merge-after without where it applies: %q", part, line)
				}
			}
		})
	}
	common, err := goParts.ReadFile("go/architect-common.md")
	if err != nil {
		t.Fatal(err)
	}
	for _, says := range []struct{ what, text string }{
		{"end a fold with `dispatch fold`", "dispatch fold --issue"},
		{"say the fold gives the carrier the child's `merge_after` targets", "gives the carrier the child's `merge_after` targets"},
		{"say the fold moves each open issue that waits on the child", "each open issue that waits on the child"},
		{"say the fold does not carry the child's own `blocked_by`", "does not carry the child's own `blocked_by`"},
	} {
		if !strings.Contains(string(common), says.text) {
			t.Errorf("go/architect-common.md does not %s: it has no %q", says.what, says.text)
		}
	}
}

// anyLine says whether holds is true of a line of body.
func anyLine(body string, holds func(line string) bool) bool {
	for _, line := range strings.Split(body, "\n") {
		if holds(line) {
			return true
		}
	}
	return false
}

// teachesStartWait says whether line holds a child's start on --blocked-by because it needs
// another issue's finished work.
func teachesStartWait(line string) bool {
	return strings.Contains(line, "--blocked-by") && strings.Contains(line, "finished work") && strings.Contains(line, "start")
}

// teachesMergeWaitAsBlocker says whether line records a wait that only has to merge after a
// sibling with --blocked-by, main's rule.
func teachesMergeWaitAsBlocker(line string) bool {
	return strings.Contains(line, "merge after") && strings.Contains(line, "--blocked-by") && !strings.Contains(line, "--merge-after")
}

// teachesMergeAfterWhereEnforced says whether line names --merge-after only for a repository
// whose merge window enforces merge order.
func teachesMergeAfterWhereEnforced(line string) bool {
	return strings.Contains(line, "--merge-after") && strings.Contains(line, "only where") && strings.Contains(line, "enforces merge order")
}

// teachesRefusalRule says whether line answers a 409 MERGE_ORDER_UNAVAILABLE with --blocked-by
// and no further --merge-after.
func teachesRefusalRule(line string) bool {
	return strings.Contains(line, "MERGE_ORDER_UNAVAILABLE") && strings.Contains(line, "--blocked-by") && strings.Contains(line, "no other `--merge-after`")
}

// teachesNoLinkForListOrder says whether line says a listed order alone records no link.
func teachesNoLinkForListOrder(line string) bool {
	return mentionsListOrder(line) && strings.Contains(strings.ToLower(line), "no link")
}

// mentionsListOrder says whether line speaks of a list order between siblings.
func mentionsListOrder(line string) bool {
	lower := strings.ToLower(line)
	return strings.Contains(lower, "list order") || strings.Contains(lower, "listed order")
}
