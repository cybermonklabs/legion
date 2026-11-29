package prompts

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// composedText is role's system prompt as the daemon composes its role parts (Compose), joined as
// runtime.ComposePrompt joins them, with no addressing or deployment instructions.
func composedText(t *testing.T, role claim.Role, isRoot bool) string {
	t.Helper()
	composer, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	parts, err := composer.Compose(role, isRoot)
	if err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	for _, path := range parts.RolePromptPaths {
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		text.Write(body)
	}
	return text.String()
}

// mergeWindowRead is every line of the merger's composed prompt that reads the merge-window check
// run with gh.
func mergeWindowRead(t *testing.T) []string {
	t.Helper()
	var reads []string
	for _, line := range strings.Split(composedText(t, claim.RoleMerger, false), "\n") {
		if strings.Contains(line, "gh api") && strings.Contains(line, "merge-window") {
			reads = append(reads, strings.TrimSpace(line))
		}
	}
	return reads
}

// The merger reads the head's merge-window check run with a command gh runs. gh refuses `--slurp`
// beside `--jq` or `--template` before it sends any request ("the `--slurp` option is not supported
// with `--jq` or `--template`", exit 1, on gh 2.98.0, the worker image's pin, and on 2.106.0).
func TestTheMergersWindowReadIsACommandGhRuns(t *testing.T) {
	reads := mergeWindowRead(t)
	if len(reads) == 0 {
		t.Fatal("the merger's prompt has no gh read of the merge-window check run")
	}
	slurp := regexp.MustCompile(`(^|\s)--slurp(\s|=|$)`)
	format := regexp.MustCompile(`(^|\s)(--jq|-q|--template|-t)(\s|=|$)`)
	for _, read := range reads {
		if slurp.MatchString(read) && format.MatchString(read) {
			t.Errorf("gh refuses this read before it sends it (`--slurp` beside `--jq` or `--template`): %s", read)
		}
	}
}

// The window read says what a read that fails decides: a merger whose read errs (gh's flag refusal
// above, a 403, a network fault) merges nothing and enqueues nothing.
func TestTheMergersWindowReadSaysWhatAFailedReadDecides(t *testing.T) {
	text := composedText(t, claim.RoleMerger, false)
	start := strings.Index(text, "check_name=merge-window")
	if start < 0 {
		t.Fatal("the merger's prompt has no read of the merge-window check run")
	}
	end := strings.Index(text[start:], "Then read the project's merge holds")
	if stack := strings.Index(text[start:], "A pull request in one of GitHub's stacked pull requests"); end < 0 || (stack >= 0 && stack < end) {
		end = stack
	}
	if end < 0 {
		t.Fatal("the merger's window paragraph has no end this test can find")
	}
	window := text[start : start+end]
	failed := regexp.MustCompile(`(?i)\b(read|command|call)s? (that )?(fails|failed|errs|errors)\b|\bfailed read\b|\bfails? to read\b`)
	if !failed.MatchString(window) {
		t.Errorf("the merger's window paragraph says nothing of a read that fails:\n%s", window)
	}
}

// Every role a CI settlement reaches, and that reads a head's checks, is told that merge-window
// decides none of its work. The tester reads CI at the head it tests, and the daemon tells the tester
// of every settlement in testing ("decide whether to re-run the checks, wait for them, or fix the
// code", tellChecks). A head approved at an older commit still gets a window verdict, so a tester can
// be told `failed merge-window`.
func TestEveryRoleThatReadsChecksLeavesOutTheMergeWindow(t *testing.T) {
	for _, tc := range []struct {
		role   claim.Role
		isRoot bool
	}{
		{claim.RoleImplementer, false}, {claim.RoleTester, false}, {claim.RoleReviewer, false},
		{claim.RoleMerger, false}, {claim.RoleArchitect, false}, {claim.RoleArchitect, true},
	} {
		if !strings.Contains(composedText(t, tc.role, tc.isRoot), "`merge-window`") {
			t.Errorf("the %s's composed prompt (root %t) never names `merge-window`", tc.role, tc.isRoot)
		}
	}
}

// The architect's `review-stuck` paragraph names "one of three ways", and the paragraph after it
// begins "For the first two", which refers back to those three ways.
func TestTheReviewStuckWaysStayNextToTheirFirstTwo(t *testing.T) {
	body, err := goParts.ReadFile("go/architect-common.md")
	if err != nil {
		t.Fatal(err)
	}
	paragraphs := strings.Split(string(body), "\n\n")
	for i, paragraph := range paragraphs {
		if !strings.HasPrefix(paragraph, "For the first two the notice's `topic`") {
			continue
		}
		if i == 0 {
			t.Errorf("the paragraph that begins \"For the first two\" is the file's first: no review-stuck paragraph lists the three ways before it")
			return
		}
		if !strings.HasPrefix(paragraphs[i-1], "A `review-stuck` notice") {
			t.Errorf("the paragraph before \"For the first two\" is %.120q, not the review-stuck paragraph that lists the three ways", paragraphs[i-1])
		}
		return
	}
	t.Fatal("architect-common.md has no paragraph that begins \"For the first two the notice's `topic`\"")
}
