package workflow

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

func clauseAfter(text, name string) string {
	_, rest, ok := strings.Cut(text, name)
	if !ok {
		return ""
	}
	before, clause, ok := strings.Cut(rest, "(")
	if !ok || strings.Contains(before, "#") {
		return ""
	}
	clause, _, _ = strings.Cut(clause, ")")
	return clause
}

func roundScopeEvents(t *testing.T, apply func(string, intake.Fact) intake.Result) func(int, string, string, string, bool) {
	t.Helper()
	sequence := 0
	return func(number int, head, branch, action string, draft bool) {
		t.Helper()
		sequence++
		updatedAt := linkedAt.Add(time.Duration(sequence) * time.Minute)
		var fact intake.Fact
		switch action {
		case "converted_to_draft", "ready_for_review":
			fact = intake.PullRequestDraft{Repo: deployLink.Repo, Number: number, HeadSHA: head, Draft: action == "converted_to_draft", UpdatedAt: updatedAt}
		case "synchronize":
			fact = intake.PullRequestSynchronized{Repo: deployLink.Repo, Number: number, Branch: branch, HeadSHA: head, Base: "main",
				UpdatedAt: updatedAt, Draft: new(draft)}
		default:
			t.Fatalf("no fact is GitHub's pull_request action %q", action)
		}
		apply(fmt.Sprintf("round-scope-%d-%s-%d", number, action, sequence), fact)
	}
}
