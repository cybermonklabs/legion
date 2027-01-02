package prompts

import (
	"os"
	"strings"
	"testing"
)

// Words of work inside an issue: a worker's task, its branch and its pull request, its review and
// its tests, and passing work on to the issue's agents.
var issueWorkWords = []string{
	"dispatch task", "report-task", "dispatch report", "pull request", "git push", "git commit", "worktree",
	"implement", "review", "run the tests", "relay",
}

// TestTheControllerRoleTextHoldsNoWorkInsideAnIssue: the role text that the daemon gives a headless
// and an interactive controller holds the controller's own part as it is written, and no controller
// part has a word of work inside an issue. The test compares no sentence of the role text (R8).
//
// Negative control: a duty "- **Review fixes:** Fix the findings on each issue's pull request." in
// controller.md fails on its words.
func TestTheControllerRoleTextHoldsNoWorkInsideAnIssue(t *testing.T) {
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

	for _, name := range []string{"controller.md", "controller-headless.md", "controller-interactive.md"} {
		body := rolePart(t, name)
		lower := strings.ToLower(body)
		for _, word := range issueWorkWords {
			if strings.Contains(lower, word) {
				t.Errorf("%s has %q, a word of work inside an issue", name, word)
			}
		}
	}
}
