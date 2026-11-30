package prompts

import (
	"strings"
	"testing"
)

// dispatch://INFRA-6597's guidance (the in-repository half of its verification's c-guidance-now):
// an architect records each wait between issues by what it holds. A child that needs a sibling's
// finished work to start waits with --blocked-by; one that only has to merge after a sibling
// waits with --merge-after, which holds its merge and not its start; a listed order alone gets no
// link. The root architect's part and the child architect's part each teach all three, and no line
// of either tells an architect to turn a listed order into a --blocked-by link. A fold ends with
// `dispatch fold`, which keeps both kinds of wait, in the part every architect composes. The release
// check runs real architect turns on these parts; this test holds the parts themselves.
func TestArchitectPartsRecordEachWaitByWhatItHolds(t *testing.T) {
	for _, part := range []string{"architect-root.md", "architect.md"} {
		t.Run(part, func(t *testing.T) {
			body := rolePart(t, part)
			for _, rule := range []struct{ what, needs string }{
				{"start prerequisite", "--blocked-by"},
				{"merge order", "--merge-after"},
				{"pointer to the reference that says how", "skill://legion-architect/references/waits.md"},
			} {
				if !strings.Contains(body, rule.needs) {
					t.Errorf("roles/%s teaches no %s: it names no %s", part, rule.what, rule.needs)
				}
			}
			if !teachesStartWait(body) {
				t.Errorf("roles/%s has no line that holds a child's start with --blocked-by for a sibling's finished work", part)
			}
			if !teachesNoLinkForListOrder(body) {
				t.Errorf("roles/%s has no line that says a listed order alone gets no link", part)
			}
			for _, line := range strings.Split(body, "\n") {
				if mentionsListOrder(line) && strings.Contains(line, "--blocked-by") {
					t.Errorf("roles/%s ties a listed order to --blocked-by: %q", part, line)
				}
			}
		})
	}
	common, err := goParts.ReadFile("go/architect-common.md")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(common), "dispatch fold --issue") {
		t.Errorf("go/architect-common.md does not end a fold with `dispatch fold`, which keeps the child's waits")
	}
}

// teachesStartWait says whether a line of body holds a child's start on --blocked-by because it
// needs another issue's finished work.
func teachesStartWait(body string) bool {
	for _, line := range strings.Split(body, "\n") {
		if strings.Contains(line, "--blocked-by") && strings.Contains(line, "finished work") && strings.Contains(line, "start") {
			return true
		}
	}
	return false
}

// teachesNoLinkForListOrder says whether a line of body says a listed order alone records no link.
func teachesNoLinkForListOrder(body string) bool {
	for _, line := range strings.Split(body, "\n") {
		if mentionsListOrder(line) && strings.Contains(strings.ToLower(line), "no link") {
			return true
		}
	}
	return false
}

// mentionsListOrder says whether line speaks of a list order between siblings.
func mentionsListOrder(line string) bool {
	lower := strings.ToLower(line)
	return strings.Contains(lower, "list order") || strings.Contains(lower, "listed order")
}
