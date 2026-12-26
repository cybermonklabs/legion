package api

import "testing"

// A /api/v2 issue-list text key that the builder wrote no text for, such as the examined count of
// a set without changed_after, answers an error and no text, so the server fails rather than send
// Postgres an empty statement.
func TestAV2IssueListTextNobodyBuiltAnswersAnError(t *testing.T) {
	t.Parallel()
	unbuilt := v2IssueListTextKey{filters: v2IssueFilterSet{Ancestor: true}, examined: true}
	if _, built := v2IssueListBuiltByKey[unbuilt]; built {
		t.Fatalf("the builder wrote a text for %+v, which this test needs unbuilt", unbuilt)
	}
	if text, err := v2IssueListText(unbuilt); err == nil || text != "" {
		t.Fatalf("v2IssueListText(%+v) = %q, %v; want no text and an error", unbuilt, text, err)
	}
}
