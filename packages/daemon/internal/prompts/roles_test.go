package prompts

import (
	"strings"
	"testing"
)

func rolePart(t *testing.T, name string) string {
	t.Helper()
	body, err := roleParts.ReadFile("roles/" + name)
	if err != nil {
		t.Fatalf("read role prompt part %s: %v", name, err)
	}
	return string(body)
}

// v-controller-list: no automatic controller message or prompt lists or copies the wait of an issue. Each wait and
// its deadline belong to the architect of the issue that owns it (dispatch://INFRA-3570/spec#b-w-controller).
func TestTheControllerPromptListsNoIssueWait(t *testing.T) {
	t.Parallel()
	parts := []string{"controller.md", "controller-headless.md", "controller-interactive.md"}
	for _, name := range parts {
		body := rolePart(t, name)
		if strings.TrimSpace(body) == "" {
			t.Fatalf("role prompt part %s is empty, so it cannot show that it names no issue wait", name)
		}
		for _, wait := range []string{"close_waits", "awaiting_children", "stalledMerges", "StalledMerges"} {
			if strings.Contains(body, wait) {
				t.Errorf("role prompt part %s names the issue wait %s, want none: the architect of the issue owns that wait", name, wait)
			}
		}
	}
	controller := rolePart(t, "controller.md")
	for _, sentence := range []string{
		"A merged issue that waits for verification is not a candidate for admission.",
		"Its architect owns that wait and its deadline.",
	} {
		if !strings.Contains(controller, sentence) {
			t.Errorf("controller.md does not hold %q, want the controller told that the architect owns the verification wait", sentence)
		}
	}
}

// v-fix: during a CI fix only the fix agent pushes to the implementation's branch. Each checker role
// finishes its own work and sends its findings to the fix, and the implementer that holds the fix is
// the one agent that pushes there.
func TestOnlyTheFixAgentPushesToTheBranchDuringACIFix(t *testing.T) {
	t.Parallel()
	for name, sentence := range map[string]string{
		"implementer.md": "During an assigned CI fix, you alone push to the delivery branch.",
		"tester.md":      "If a CI fix is active, send those findings to its implementer and leave that branch's pushes to the fix agent.",
		"reviewer.md":    "Push nothing to the reviewed branch while that fix runs: only the fix agent pushes there until it reports.",
	} {
		if !strings.Contains(rolePart(t, name), sentence) {
			t.Errorf("%s does not hold %q, want its role told that only the fix agent pushes to the branch during a CI fix", name, sentence)
		}
	}
}
