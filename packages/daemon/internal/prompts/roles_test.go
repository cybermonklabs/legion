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
// its deadline belong to the architect of the issue that owns it (dispatch://INFRA-3570/spec#b-w-controller). The
// test names the wait fields, and compares no sentence of the role text (R8).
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
}
