package daemon

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

// runFields is the 16 words of text where text is one run as `dispatch steps` prints it, and what
// the line prints after them (runTail). It answers false where text is no run. A line of 12 words,
// as the command printed before the set model, is no run, and neither is one whose rest is no tail
// the command prints (stepTailPattern). steps.ts joins the words with one space each, and a check
// id may hold a space, quoted, so the sixteenth space ends the words and the rest of the line is
// what follows the answers. The e2e drivers parse each run by this rule.
func runFields(text string) ([]string, runTail, bool) {
	fields := strings.SplitN(text, " ", 17)
	rest := ""
	if len(fields) == 17 {
		fields, rest = fields[:16], " "+fields[16]
	}
	after := stepTailPattern.FindStringSubmatch(rest)
	if len(fields) != 16 || slices.Contains(fields, "") || fields[5] != "attempt" || fields[12] != "set" || fields[14] != "answered" || after == nil {
		return fields, runTail{}, false
	}
	return fields, runTail{startCommit: after[1], endCommit: after[2], check: after[3]}, true
}

// runTail is what a run's line prints after its 16 words (runFields): where the record holds a
// commit, the commits its task's head was at when the run started and when it ended, as printed,
// ten characters or `-` each, and "" each on a line with no ` at`; and for a fix the check it
// fixes, as printed (stepCheckOf reads it back), "" for a run that fixes none.
type runTail struct{ startCommit, endCommit, check string }

// stepTailPattern reads what a run's line prints after its 16 words: nothing, or ` at
// <start>..<end>`, each commit its first ten characters or `-`, then, for a fix, ` fix of <check>`,
// the check the rest of the line.
var stepTailPattern = regexp.MustCompile(`^(?: at ([0-9a-f]{10}|-)\.\.([0-9a-f]{10}|-))?(?: fix of (.+))?$`)

func TestRunFieldsReadsTheWordsDispatchStepsPrints(t *testing.T) {
	t.Parallel()
	const run = "default 1 step planner planning attempt 1 agent-planner stand-in/model 2026-11-20T09:00:00Z running running set - answered running"
	for _, tc := range []struct {
		name string
		text string
		ok   bool
	}{
		{"a run line", run, true},
		{"the line before the set model", strings.Join(strings.Fields(run)[:12], " "), false},
		{"a different attempt word", strings.Replace(run, " attempt ", " tries ", 1), false},
		{"a different set word", strings.Replace(run, " set ", " with ", 1), false},
		{"a different answered word", strings.Replace(run, " answered ", " counts ", 1), false},
	} {
		fields, _, ok := runFields(tc.text)
		if ok != tc.ok {
			t.Errorf("%s: runFields(%q) = %v with %d words, want %v", tc.name, tc.text, ok, len(fields), tc.ok)
		}
	}
}
