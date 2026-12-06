package prompts

import (
	"strings"
	"testing"
)

// This presence/fact assertion is the approved check of an instruction obligation,
// not an authorship gate in the daemon.
func TestTheReviewerPromptHasItsSubagentReadItsOwnCommit(t *testing.T) {
	text := rolePart(t, "reviewer.md")
	for _, fact := range []string{
		"In `merging`, you may push a commit that changes no behavior.",
		"Before you approve that head, have your own subagent read your own commit.",
		"an agent that made no commit of the change",
		"Read its result with `wait`, then approve the exact head through your registered session.",
		"not a daemon approval gate",
	} {
		if !strings.Contains(text, fact) {
			t.Errorf("reviewer.md omits the obligation: %s", fact)
		}
	}
}
