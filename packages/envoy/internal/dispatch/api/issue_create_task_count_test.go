package api

import "testing"

// TestACreatedIssueCountsItsSpecsTasks holds that issue creation records its spec's task count as
// every whole-text write of a document records it (docs.WriteDocumentText, which createIssueFrom
// writes the spec through): an issue created with a spec of two task items, one of them checked
// and inside an ask block whose answered state and answerer the seed takes off, reads 1 of 2.
// That the count reads the tree the seed stored, and no markdown again, is the docs test's
// (TestTheTaskCountOfACreationAndAnUploadComesFromTheWritesTree).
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
