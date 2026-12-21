package api

import (
	"fmt"
	"strings"
	"testing"
)

// A /api/v2 issue-list text key that the builder wrote no text for, such as the examined count of
// a set without changed_after, fails at the server with an error that names every field of the key,
// rather than send Postgres an empty statement; each key the builder wrote answers its text.
func TestAV2IssueListTextNobodyBuiltFailsAtTheServerNamingItsKey(t *testing.T) {
	t.Parallel()
	unbuilt := v2IssueListTextKey{filters: v2IssueFilterSet{Ancestor: true}, examined: true}
	if _, built := v2IssueListBuiltByKey[unbuilt]; built {
		t.Fatalf("the builder wrote a text for %+v, which this test needs unbuilt", unbuilt)
	}
	text, err := v2IssueListText(unbuilt)
	if err == nil || text != "" {
		t.Fatalf("v2IssueListText(%+v) = %q, %v; want no text and an error", unbuilt, text, err)
	}
	if key := fmt.Sprintf("%+v", unbuilt); !strings.Contains(err.Error(), key) {
		t.Fatalf("v2IssueListText(%+v) fails with %q, which does not name the key %s", unbuilt, err, key)
	}
	for key, want := range v2IssueListBuiltByKey {
		if got, err := v2IssueListText(key); err != nil || got != want {
			t.Fatalf("v2IssueListText(%+v) = %q, %v; want the text the builder wrote for it", key, got, err)
		}
	}
}
