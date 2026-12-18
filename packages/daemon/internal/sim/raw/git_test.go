package raw

import (
	"strings"
	"testing"
	"time"
)

// The collector writes what git says of a window's pull requests as lines of six kinds, and each
// is read back as its kind gives it: a base commit with the paths it changes, a pull request with
// its merge, base, base changes and count of heads, a head with where its time comes from, git's
// reading of a head with its tip, merge base, paths and verdicts, an input the collector could not
// get with why, a merge past the cap on each head's merges with that cap, and the end of a block.
// A line out of its form is refused, naming what is wrong: no kind the format holds, a member
// missing, null or of no line of its kind, a commit that is no whole commit id, paths out of
// order, a pull request numbered below one, a head of no source, a clean verdict that counts a
// conflicting path, a verdict that names its conflicting paths, a missing input of no reason the
// format names, a merge past the cap that names no cap, and a cap on an input of another reason.
func TestAGitLineIsReadByItsKindAndRefusedOutOfItsForm(t *testing.T) {
	t.Parallel()
	const (
		a = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		b = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		c = "cccccccccccccccccccccccccccccccccccccccc"
	)
	moment := func(stamp string) time.Time { return at(t, stamp) }
	for _, tc := range []struct {
		line    string
		want    GitLine
		refusal string
	}{
		{line: `{"kind":"commit","sha":"` + a + `","paths":["docs/a.md","go.mod"]}`,
			want: GitLine{Kind: GitCommitLine, Commit: GitCommit{SHA: a, Paths: []string{"docs/a.md", "go.mod"}}}},
		{line: `{"kind":"pull","pr":7,"merge":"` + b + `","base":"main","baseChanges":["2026-11-20T10:00:00Z"],"heads":2}`,
			want: GitLine{Kind: GitPullLine, PR: 7, Heads: 2,
				Pull: GitPull{Number: 7, Merge: b, Base: "main", BaseChanges: []time.Time{moment("2026-11-20T10:00:00Z")}}}},
		{line: `{"kind":"head","pr":7,"sha":"` + c + `","at":"2026-11-20T11:00:00Z","from":"force-push"}`,
			want: GitLine{Kind: GitHeadLine, PR: 7, Head: GitHead{SHA: c, At: moment("2026-11-20T11:00:00Z"), From: GitHeadForcePush}}},
		{line: `{"kind":"reading","pr":7,"sha":"` + c + `","tip":"` + b + `","mergeBase":"` + a + `","paths":["go.mod"],` +
			`"verdicts":[{"base":"` + b + `","conflict":true,"pathCount":1}]}`,
			want: GitLine{Kind: GitReadingLine, PR: 7, Head: GitHead{SHA: c, Tip: b, MergeBase: a, Paths: []string{"go.mod"},
				Verdicts: []GitVerdict{{Base: b, Conflict: true, PathCount: 1}}}}},
		{line: `{"kind":"missing","pr":7,"head":"` + c + `","base":"","reason":"head-unreachable","detail":"the clone holds no such commit"}`,
			want: GitLine{Kind: GitMissingLine, PR: 7, Missing: GitMissing{PR: 7, Head: c, Reason: GitHeadUnreachable, Detail: "the clone holds no such commit"}}},
		{line: `{"kind":"missing","pr":7,"head":"` + c + `","base":"` + b + `","reason":"merge-capped","detail":"past the cap","cap":2}`,
			want: GitLine{Kind: GitMissingLine, PR: 7, Missing: GitMissing{PR: 7, Head: c, Base: b, Reason: GitMergeCapped,
				Detail: "past the cap", Cap: 2}}},
		{line: `{"kind":"done","pr":0}`, want: GitLine{Kind: GitDoneLine}},
		{line: `{"kind":"pair","pr":7}`, refusal: `the kind "pair"`},
		{line: `{"kind":"done"}`, refusal: "has no pr"},
		{line: `{"kind":"done","pr":null}`, refusal: "a null pr"},
		{line: `{"kind":"done","pr":7,"sha":"` + a + `"}`, refusal: `holds "sha"`},
		{line: `{"kind":"commit","sha":"abc","paths":[]}`, refusal: "no whole commit id"},
		{line: `{"kind":"commit","sha":"` + a + `","paths":["go.mod","docs/a.md"]}`, refusal: "sorted"},
		{line: `{"kind":"pull","pr":0,"merge":"","base":"main","baseChanges":[],"heads":0}`, refusal: "numbers its pull request 0"},
		{line: `{"kind":"head","pr":7,"sha":"` + c + `","at":"2026-11-20T11:00:00Z","from":"guess"}`, refusal: `comes from "guess"`},
		{line: `{"kind":"reading","pr":7,"sha":"` + c + `","tip":"` + b + `","mergeBase":"` + a + `","paths":[],` +
			`"verdicts":[{"base":"` + b + `","conflict":false,"pathCount":2}]}`, refusal: "clean verdict"},
		{line: `{"kind":"reading","pr":7,"sha":"` + c + `","tip":"` + b + `","mergeBase":"` + a + `","paths":[],` +
			`"verdicts":[{"base":"` + b + `","conflict":true,"pathCount":1,"paths":["go.mod"]}]}`, refusal: `holds "paths", which no verdict holds`},
		{line: `{"kind":"missing","pr":7,"head":"","base":"","reason":"gone","detail":""}`, refusal: `the reason "gone"`},
		{line: `{"kind":"missing","pr":7,"head":"` + c + `","base":"` + b + `","reason":"merge-capped","detail":""}`,
			refusal: "names no cap"},
		{line: `{"kind":"missing","pr":7,"head":"` + c + `","base":"` + b + `","reason":"merge-capped","detail":"","cap":0}`,
			refusal: "names no cap"},
		{line: `{"kind":"missing","pr":7,"head":"` + c + `","base":"` + b + `","reason":"git-error","detail":"","cap":2}`,
			refusal: "names the cap 2"},
	} {
		got, err := ParseGitLine([]byte(tc.line))
		switch {
		case tc.refusal != "" && (err == nil || !strings.Contains(err.Error(), tc.refusal)):
			t.Errorf("%s reads as %s, %v; want a refusal naming %q", tc.line, describeReading(got), err, tc.refusal)
		case tc.refusal == "" && err != nil:
			t.Errorf("%s is refused: %v", tc.line, err)
		case tc.refusal == "" && !sameReading(got, tc.want):
			t.Errorf("%s reads as\n  %s\nwant\n  %s", tc.line, describeReading(got), describeReading(tc.want))
		}
	}
}
