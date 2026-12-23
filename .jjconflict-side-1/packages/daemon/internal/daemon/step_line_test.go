//go:build e2e

package daemon

import (
	"regexp"
	"strings"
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
