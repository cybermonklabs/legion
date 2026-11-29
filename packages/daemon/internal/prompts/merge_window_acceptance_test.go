package prompts

import (
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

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
	return readJoined(t, parts.RolePromptPaths...)
}

// mergeWindowBlock is the ```bash block of the merger's composed prompt that reads the merge-window
// check run.
func mergeWindowBlock(t *testing.T) string {
	t.Helper()
	text := composedText(t, claim.RoleMerger, false)
	at := strings.Index(text, "check_name=merge-window")
	if at < 0 {
		t.Fatal("the merger's prompt has no read of the merge-window check run")
	}
	open := strings.LastIndex(text[:at], "```bash")
	end := strings.Index(text[at:], "```")
	if open < 0 || end < 0 {
		t.Fatal("the merger's merge-window read is in no ```bash block")
	}
	return text[open : at+end]
}

// A gh api command runs to the first pipe, `&&`, closing parenthesis or line end outside its quotes,
// and goes on past a backslash at a line's end.
var ghAPICommand = regexp.MustCompile(`gh api(?:'[^']*'|"[^"]*"|\\\n|[^'"|&)\n])*`)

// The merger reads the head's merge-window check run with a command gh runs. gh refuses `--slurp`
// beside `--jq` or `--template` before it sends any request ("the `--slurp` option is not supported
// with `--jq` or `--template`", exit 1, on gh 2.98.0, the worker image's pin, and on 2.106.0). Both
// reads of the block page with `--slurp`, so each whole command is judged, continuation lines and all.
func TestTheMergersWindowReadIsACommandGhRuns(t *testing.T) {
	commands := ghAPICommand.FindAllString(mergeWindowBlock(t), -1)
	if len(commands) < 2 {
		t.Fatalf("found %d gh api commands in the merger's merge-window read, want both reads: the base's rules and the head's check runs", len(commands))
	}
	slurp := regexp.MustCompile(`(^|\s)--slurp(\s|=|$)`)
	format := regexp.MustCompile(`(^|\s)(--jq|-q|--template|-t)(\s|=|$)`)
	for _, command := range commands {
		if slurp.MatchString(command) && format.MatchString(command) {
			t.Errorf("gh refuses this read before it sends it (`--slurp` beside `--jq` or `--template`): %s", command)
		}
	}
}

// The window read says what a read that fails decides: a merger whose read errs (gh's flag refusal
// above, a 403, a network fault) merges nothing, enqueues nothing and does not complete, so its
// release backstop still wakes it.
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
	var bullet string
	for _, item := range strings.Split(window, "\n   - ") {
		if failed.MatchString(item) {
			bullet = item
			break
		}
	}
	if bullet == "" {
		t.Fatalf("the merger's window paragraph has no answer for a read that fails:\n%s", window)
	}
	for _, want := range []string{"merge nothing", "enqueue nothing", "do not complete"} {
		if !strings.Contains(bullet, want) {
			t.Errorf("the merger's answer for a read that fails does not say %q:\n%s", want, bullet)
		}
	}
}

// markdownSection is the body of the section heading opens, up to the next heading of any level.
func markdownSection(t *testing.T, text, heading string) string {
	t.Helper()
	start := strings.Index(text, heading+"\n")
	if start < 0 {
		t.Fatalf("the prompt has no section %q", heading)
	}
	section := text[start+len(heading):]
	if next := strings.Index(section, "\n#"); next >= 0 {
		section = section[:next]
	}
	return section
}

// Every role a CI settlement reaches, and that reads a head's checks, is told that merge-window
// decides none of its work. The tester reads CI at the head it tests, and the daemon tells the tester
// of every settlement in testing ("decide whether to re-run the checks, wait for them, or fix the
// code", tellChecks). A head approved at an older commit still gets a window verdict, so a tester can
// be told `failed merge-window`. The merger's step 1 names the check in its read, so the merger is
// held to the section a refused merge sends it to: *A check that failed*.
func TestEveryRoleThatReadsChecksLeavesOutTheMergeWindow(t *testing.T) {
	for _, tc := range []struct {
		role    claim.Role
		isRoot  bool
		section string
	}{
		{role: claim.RoleImplementer}, {role: claim.RoleTester}, {role: claim.RoleReviewer},
		{role: claim.RoleMerger, section: "### A check that failed"},
		{role: claim.RoleArchitect}, {role: claim.RoleArchitect, isRoot: true},
	} {
		text, where := composedText(t, tc.role, tc.isRoot), "composed prompt"
		if tc.section != "" {
			text, where = markdownSection(t, text, tc.section), "section "+tc.section
		}
		if !strings.Contains(text, "`merge-window`") {
			t.Errorf("the %s's %s (root %t) never names `merge-window`", tc.role, where, tc.isRoot)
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
