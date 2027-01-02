//go:build testhooks

package issuelists_test

import (
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/issues/lists"
)

// A /api/v2 issue-list text key that the builder wrote no text for, such as the examined count of
// a set without changed_after, answers an error and no text, so the server fails rather than send
// Postgres an empty statement.
func TestAV2IssueListTextNobodyBuiltAnswersAnError(t *testing.T) {
	t.Parallel()
	unbuilt := *lists.NewV2IssueListTextKeyForTest(lists.V2IssueListTextKeyFieldsForTest{Filters: lists.V2IssueFilterSetForTest{Ancestor: true}, Examined: true})
	if _, built := lists.V2IssueListBuiltByKeyForTest[unbuilt]; built {
		t.Fatalf("the builder wrote a text for %+v, which this test needs unbuilt", unbuilt)
	}
	if text, err := lists.V2IssueListTextForTest(unbuilt); err == nil || text != "" {
		t.Fatalf("v2IssueListText(%+v) = %q, %v; want no text and an error", unbuilt, text, err)
	}
}
