//go:build cgo

package sqlcheck

import "testing"

func TestSubmittedReviewLookupNeedsBothKeyParts(t *testing.T) {
	s := &schema{
		tables:          map[string]bool{"submitted_reviews": true},
		relationColumns: map[string][]string{"submitted_reviews": {"issue", "repo", "review_id"}},
	}
	for _, tc := range []struct {
		name, predicate string
		projectRead     bool
	}{
		{name: "all reviews", projectRead: true},
		{name: "review ID alone", predicate: " where review_id = $1", projectRead: true},
		{name: "repository alone", predicate: " where lower(repo) = lower($1)", projectRead: true},
		{name: "either repository or review ID", predicate: " where lower(repo) = lower($1) or review_id = $2", projectRead: true},
		{name: "repository and review ID", predicate: " where lower(repo) = lower($1) and review_id = $2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read, err := classify("select issue from submitted_reviews"+tc.predicate, nil, "", s, nil)
			if err != nil || read != tc.projectRead {
				t.Fatalf("project read = %t, err = %v; want %t and no error", read, err, tc.projectRead)
			}
		})
	}
}
