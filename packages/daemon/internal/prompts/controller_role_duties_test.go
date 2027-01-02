package prompts

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The three automatic feeds, as the role text names them under its "only automatic work feeds".
var controllerFeeds = []string{"New issue in this project", "Issue in this project closed", "Priority change that touches this project"}

// Words of work inside an issue: a worker's task, its branch and its pull request, its review and
// its tests, and passing work on to the issue's agents.
var issueWorkWords = []string{
	"dispatch task", "report-task", "dispatch report", "pull request", "git push", "git commit", "worktree",
	"implement", "review", "run the tests", "relay",
}

var dutyLabel = regexp.MustCompile(`(?m)^\s*(?:-|\d+\.)\s+\*\*([^*]+?)[:.]?\*\*`)

// TestTheControllerRoleTextGivesItsFeedsAndBoardWorkAndNoWorkInsideAnIssue: the role text that the
// daemon gives a headless and an interactive controller holds the controller's own part as it is
// written, names exactly the three automatic feeds, says that the architect owns the work of each
// issue and hands a person's issue work to that architect, and has none of the words of work inside
// an issue.
//
// Negative controls: a duty "- **Review fixes:** Fix the findings on each issue's pull request." in
// controller.md fails on its words; a fourth feed under the feeds fails the feed list; an "Issue work"
// line that has the controller do the work fails the architect check.
func TestTheControllerRoleTextGivesItsFeedsAndBoardWorkAndNoWorkInsideAnIssue(t *testing.T) {
	t.Parallel()
	own := rolePart(t, "controller.md")
	for _, options := range []Options{{Review: ReviewApprove}, {Review: ReviewApprove, TaskByCommand: true}} {
		composer, err := NewFor(t.TempDir(), options)
		if err != nil {
			t.Fatalf("compose the role prompts: %v", err)
		}
		written := strings.TrimSpace(string(keepLines([]byte(own), options.lines())))
		for _, headless := range []bool{true, false} {
			paths, err := composer.ControllerPromptPaths(headless)
			if err != nil || len(paths) != 1 {
				t.Fatalf("the controller's prompt (headless %t) is %q, %v; want one text", headless, paths, err)
			}
			composed, err := os.ReadFile(paths[0])
			if err != nil {
				t.Fatalf("read the controller's prompt: %v", err)
			}
			if !strings.Contains(string(composed), written) {
				t.Errorf("the controller's prompt (headless %t, by command %t) does not hold controller.md as written, so this test does not read what it gets", headless, options.TaskByCommand)
			}
		}
	}

	_, after, found := strings.Cut(own, "These are the only automatic work feeds.")
	if !found {
		t.Fatal("controller.md does not say which are the only automatic work feeds")
	}
	feeds, _, _ := strings.Cut(after, "\n3. ")
	var named []string
	for _, match := range dutyLabel.FindAllStringSubmatch(feeds, -1) {
		named = append(named, match[1])
	}
	if !slices.Equal(named, controllerFeeds) {
		t.Errorf("controller.md names the automatic feeds %q, want exactly %q", named, controllerFeeds)
	}

	for _, sentence := range []string{
		"The architect owns the work described in each issue.",
		"Do not fix issue defects or start your own worker recovery.",
		"**Issue work:** Comment on the issue. Mention its architect role in the comment.",
		"The architect owns the result and the reply about the issue work.",
		"act only on an operator's request or architect escalation",
		"No agent of that issue can act then, so this work is yours, and you need no order for it.",
	} {
		if !strings.Contains(own, sentence) {
			t.Errorf("controller.md does not hold %q, want the work of each issue left to its architect", sentence)
		}
	}

	for _, name := range []string{"controller.md", "controller-headless.md", "controller-interactive.md"} {
		body := rolePart(t, name)
		lower := strings.ToLower(body)
		for _, word := range issueWorkWords {
			if strings.Contains(lower, word) {
				t.Errorf("%s has %q, a word of work inside an issue", name, word)
			}
		}
		if fixes := strings.Count(lower, "fix"); fixes != strings.Count(body, "Do not fix issue defects") {
			t.Errorf("%s has %d uses of \"fix\", want only its \"Do not fix issue defects\"", name, fixes)
		}
	}
}
