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

func TestEachArchitectOpensItsOwnIssuesAskForAPersonsDecision(t *testing.T) {
	t.Parallel()
	if architect := rolePart(t, "architect.md"); !strings.Contains(architect,
		"For a decision only a person can make, open a Dispatch ask on your own issue yourself, also as a child's architect.") {
		t.Error("architect.md does not tell each architect to open the ask for a person's decision on its own issue")
	}
	child := rolePart(t, "architect-child.md")
	if !strings.Contains(child, "open a Dispatch ask on your own issue yourself") {
		t.Error("architect-child.md does not tell a child's architect to open the ask for a person's decision itself")
	}
	for _, upward := range []string{"Send each question that only the person can answer to the architect above you", "Send requests for the person to act there too", "You reach the person only through it"} {
		if strings.Contains(child, upward) {
			t.Errorf("architect-child.md still sends a person's decision up the tree: %q", upward)
		}
	}
	root := rolePart(t, "architect-root.md")
	if !strings.Contains(root, "a child's architect opens a Dispatch ask on its own issue") {
		t.Error("architect-root.md does not say that a child's architect opens its own ask for a person's decision")
	}
	for _, upward := range []string{"You alone ask the person for this tree", "sends you the questions that only the person can answer"} {
		if strings.Contains(root, upward) {
			t.Errorf("architect-root.md still takes a child's person questions: %q", upward)
		}
	}
}
