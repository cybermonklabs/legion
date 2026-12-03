package daemon

import (
	"regexp"
	"strings"
	"testing"
)

// runLine is one run as `dispatch steps` prints it (envoy-client's steps.ts): its 16 words, then
// ` at <start>..<end>` where its record holds a commit, each the commit's first 10 hex digits or
// `-` for one not recorded yet, then ` fix of <check>` for a fix of a failed CI check, the rest of
// the line: a plain word, with no space, quotation mark, backslash or control character, or one
// JSON string. A record from a Dispatch that holds neither ends at the 16 words.
var runLine = regexp.MustCompile(`^(\S+(?: \S+){15})(?: at (?:-|[0-9a-f]{10})\.\.(?:-|[0-9a-f]{10}))?(?: fix of (?:[^\s"\\\p{Cc}]+|"(?:[^"\\\p{Cc}]|\\["\\/bfnrt]|\\u[0-9a-fA-F]{4})*"))?$`)

// runFields is the 16 words of text where text is one run as `dispatch steps` prints it (runLine).
// It answers false where text is no run. A line of 12 words, as the command printed before the set
// model, is no run. The e2e drivers parse each run by this rule.
func runFields(text string) ([]string, bool) {
	match := runLine.FindStringSubmatch(text)
	if match == nil {
		return strings.Fields(text), false
	}
	fields := strings.Split(match[1], " ")
	return fields, fields[5] == "attempt" && fields[12] == "set" && fields[14] == "answered"
}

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
		fields, ok := runFields(tc.text)
		if ok != tc.ok {
			t.Errorf("%s: runFields(%q) = %v with %d words, want %v", tc.name, tc.text, ok, len(fields), tc.ok)
		}
	}
}

// After its 16 words a run's line ends with ` at <start>..<end>` where its record holds a commit,
// each commit its first 10 hex digits or `-`, and then, for a fix, ` fix of <check>`, the rest of
// the line: a plain word, or one JSON string (envoy-client's steps.ts). runFields reads each such
// line as the run of its 16 words. Any other end of the line is no run: a word the command never
// prints there, a commit of another length or case, a check of two words, a JSON string that is
// cut, followed by more or holding an escape JSON has not, the two in the other order, either one
// twice, or a second space before them.
func TestRunFieldsReadsTheCommitsAndTheCheckAfterTheWords(t *testing.T) {
	t.Parallel()
	const run = "default 2 step implementer implementation attempt 2 agent-implementer stand-in/model 2026-11-20T09:00:00Z 2026-11-20T09:40:00Z passed set stand-in/model answered stand-in/model=1(100%)"
	for _, tail := range []string{
		" at a1b2c3d4e5..b2c3d4e5f6", " at a1b2c3d4e5..-", " at -..b2c3d4e5f6", " fix of k-ci", " at a1b2c3d4e5..b2c3d4e5f6 fix of k-ci",
		` at a1b2c3d4e5..b2c3d4e5f6 fix of "ci / go test (1.27)"`, ` fix of "the check \"k-ci\""`, ` fix of "k-ci\nforged"`, ` fix of "k-ci\u2028default 9 step reviewer"`,
		` fix of "k-ci##\u005bset-output]"`,
	} {
		if fields, ok := runFields(run + tail); !ok || len(fields) != 16 || fields[15] != "stand-in/model=1(100%)" {
			t.Errorf("runFields(%q) = %q, %v; want the run's 16 words", run+tail, fields, ok)
		}
	}
	for _, tail := range []string{
		" more", " at", " at a1b2c3d4e5", " at a1b2c3d4e5..b2c3d4e5f6 again", " at a1b2c3..b2c3d4e5f6", " at A1B2C3D4E5..-", " at a1b2c3d4e5f6..-",
		" fix of", " fix of k ci", ` fix of k\ci`, ` fix of "k-ci`, ` fix of "k ci`, ` fix of "k-ci" more`, ` fix of "k\qci"`,
		" fix of k-ci at a1b2c3d4e5..-", " at a1b2c3d4e5..- at a1b2c3d4e5..-", " fix of k-ci fix of k-ci", "  at a1b2c3d4e5..-",
	} {
		if fields, ok := runFields(run + tail); ok {
			t.Errorf("runFields(%q) = %q, true; want no run: the command prints no such end", run+tail, fields)
		}
	}
}
