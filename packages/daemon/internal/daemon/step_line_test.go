package daemon

import (
	"regexp"
	"strings"
	"testing"
)

// runLine is one run as `dispatch steps` prints it (envoy-client's steps.ts): its 16 words, then
// ` profile <profile>` where its record names the role profile its agent's launch ran, one word in
// the form Dispatch holds an agent's text to (steprecord.AgentTextHolds: printable ASCII with no
// space, at most 128 characters), then ` pr <owner>/<name>#<number>` where its record names the
// pull request its run worked on, the repository in the owner/name form Dispatch holds it to, then
// ` at <start>..<end>` where its record holds a commit, each the commit's first 10 hex digits or
// `-` for one not recorded yet, then ` fix of <check>` for a fix of a failed CI check, the rest of
// the line: a plain word, with no space, quotation mark, backslash or control character, or one
// JSON string. A record from a Dispatch that holds none of them, or of a run that names no profile
// or no pull request, ends at the 16 words or goes on with the next it holds.
var runLine = regexp.MustCompile(`^(\S+(?: \S+){15})(?: profile ([!-~]{1,128}))?(?: pr [A-Za-z0-9][A-Za-z0-9_-]{0,38}/[A-Za-z0-9._-]{1,100}#[1-9][0-9]*)?(?: at (?:-|[0-9a-f]{10})\.\.(?:-|[0-9a-f]{10}))?(?: fix of (?:[^\s"\\\p{Cc}]+|"(?:[^"\\\p{Cc}]|\\["\\/bfnrt]|\\u[0-9a-fA-F]{4})*"))?$`)

// runFields is the 16 words of text, and the profile it names ("" for none), where text is one run
// as `dispatch steps` prints it (runLine). It answers false where text is no run. A line of 12
// words, as the command printed before the set model, is no run. The e2e drivers parse each run by
// this rule.
func runFields(text string) ([]string, string, bool) {
	match := runLine.FindStringSubmatch(text)
	if match == nil {
		return strings.Fields(text), "", false
	}
	fields := strings.Split(match[1], " ")
	return fields, match[2], fields[5] == "attempt" && fields[12] == "set" && fields[14] == "answered"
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
		fields, _, ok := runFields(tc.text)
		if ok != tc.ok {
			t.Errorf("%s: runFields(%q) = %v with %d words, want %v", tc.name, tc.text, ok, len(fields), tc.ok)
		}
	}
}

// After its 16 words a run's line ends with ` profile <profile>` where its record names the role
// profile of its agent's launch, ` pr <owner>/<name>#<number>` where it names the pull request its
// run worked on, ` at <start>..<end>` where it holds a commit, each commit its first 10 hex digits
// or `-`, and then, for a fix, ` fix of <check>`, the rest of the line: a plain word, or one JSON
// string (envoy-client's steps.ts). runFields reads each such line as the run of its 16 words and
// the profile it names, and a line with no profile as one that names none, as a record of a daemon
// before the profile and a run that has not ended print it. Any other end of the line is no run: a
// word the command never prints there, a profile with no word or two words, or one after the
// commits or twice, a pull request with no number, a number of 0, a repository with no owner, one
// twice or one after the profile's place is passed, a commit of another length or case, a check of
// two words, a JSON string that is cut, followed by more or holding an escape JSON has not, the
// commits and the check in the other order, either one twice, or a second space before them.
func TestRunFieldsReadsTheCommitsAndTheCheckAfterTheWords(t *testing.T) {
	t.Parallel()
	const run = "default 2 step implementer implementation attempt 2 agent-implementer stand-in/model 2026-11-20T09:00:00Z 2026-11-20T09:40:00Z passed set stand-in/model answered stand-in/model=1(100%)"
	for _, tc := range []struct {
		tail, profile string
	}{
		{tail: ""},
		{tail: " at a1b2c3d4e5..b2c3d4e5f6"}, {tail: " at a1b2c3d4e5..-"}, {tail: " at -..b2c3d4e5f6"}, {tail: " fix of k-ci"},
		{tail: " at a1b2c3d4e5..b2c3d4e5f6 fix of k-ci"}, {tail: ` at a1b2c3d4e5..b2c3d4e5f6 fix of "ci / go test (1.27)"`},
		{tail: ` fix of "the check \"k-ci\""`}, {tail: ` fix of "k-ci\nforged"`}, {tail: ` fix of "k-ci\u2028default 9 step reviewer"`},
		{tail: ` fix of "k-ci##\u005bset-output]"`},
		{tail: " profile legacy", profile: "legacy"}, {tail: " profile rebuilt", profile: "rebuilt"},
		{tail: " profile rebuilt at a1b2c3d4e5..-", profile: "rebuilt"},
		{tail: " profile legacy at a1b2c3d4e5..b2c3d4e5f6 fix of k-ci", profile: "legacy"},
		{tail: ` profile rebuilt fix of "ci / go test (1.27)"`, profile: "rebuilt"},
		{tail: " pr acme/widgets#12"}, {tail: " pr Acme-Org/widgets.js#1 at a1b2c3d4e5..-"},
		{tail: " profile rebuilt pr acme/widgets#12 at a1b2c3d4e5..b2c3d4e5f6 fix of k-ci", profile: "rebuilt"},
	} {
		if fields, profile, ok := runFields(run + tc.tail); !ok || len(fields) != 16 || fields[15] != "stand-in/model=1(100%)" || profile != tc.profile {
			t.Errorf("runFields(%q) = %q, profile %q, %v; want the run's 16 words and the profile %q", run+tc.tail, fields, profile, ok, tc.profile)
		}
	}
	for _, tail := range []string{
		" more", " at", " at a1b2c3d4e5", " at a1b2c3d4e5..b2c3d4e5f6 again", " at a1b2c3..b2c3d4e5f6", " at A1B2C3D4E5..-", " at a1b2c3d4e5f6..-",
		" fix of", " fix of k ci", ` fix of k\ci`, ` fix of "k-ci`, ` fix of "k ci`, ` fix of "k-ci" more`, ` fix of "k\qci"`,
		" fix of k-ci at a1b2c3d4e5..-", " at a1b2c3d4e5..- at a1b2c3d4e5..-", " fix of k-ci fix of k-ci", "  at a1b2c3d4e5..-",
		" profile", " profile legacy rebuilt", " profile legacy profile rebuilt", " at a1b2c3d4e5..- profile rebuilt",
		" fix of k-ci profile rebuilt", "  profile legacy", " profile  legacy", " profile r\u00e9built", " profile " + strings.Repeat("r", 129),
		" pr", " pr acme/widgets", " pr widgets#12", " pr acme/widgets#0", " pr acme/widgets#12 pr acme/widgets#13",
		" pr acme/widgets#12 profile rebuilt", " at a1b2c3d4e5..- pr acme/widgets#12", " fix of k-ci pr acme/widgets#12",
	} {
		if fields, profile, ok := runFields(run + tail); ok {
			t.Errorf("runFields(%q) = %q, profile %q, true; want no run: the command prints no such end", run+tail, fields, profile)
		}
	}
}
