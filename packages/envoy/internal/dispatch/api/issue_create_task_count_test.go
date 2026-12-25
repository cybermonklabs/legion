package api

import "testing"

func TestACreatedIssueCountsItsSpecsTasks(t *testing.T) {
	t.Parallel()
	handler, _, _, _ := newRegisteredTestServer(t, testServerOptions{})
	const spec = ":::ask{#plan urgency=\"med\" multiple=\"false\" state=\"answered\" answered_by=\"alice\"}\n" +
		"Which of the two ships first?\n" +
		"\n" +
		"- [x] The release note, which ships\n" +
		":::\n" +
		"\n" +
		"- [ ] The migration, which waits\n"
	issue := createInteractionIssue(t, handler, "TASKS", "Counted at creation", spec)
	wantCount(t, "tasks", progressOf(t, handler, issue.Key).Tasks, 1, 2)
}
