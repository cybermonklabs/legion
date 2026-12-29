package workflow

import (
	"fmt"
	"strings"
	"testing"
)

func cifwMalformed() []string {
	return []string{
		"", strings.Repeat("e", 39), strings.Repeat("e", 41), strings.Repeat("e", 63), strings.Repeat("e", 65),
		strings.Repeat("E", 40), strings.Repeat("E", 64), strings.Repeat("g", 64), strings.Repeat("e", 64) + "\n",
	}
}

func cifwReviewed(commit string) Row {
	entry := Run{Task: "review", Role: "reviewer", Claim: "c-review", Entry: 3, Given: true, ReviewType: true}
	return reviewedHead(Row{Task: "review"}, entry, Report{Role: "reviewer", Entry: 3, Commit: commit})
}

// A reviewer's report names its reviewed head whole at either width, an all-zero id included.
func TestCommitIDFormsReviewedHeadKeepsTheWholeHeadOfEitherWidth(t *testing.T) {
	t.Parallel()
	for _, width := range []int{40, 64} {
		t.Run(fmt.Sprintf("%d digits", width), func(t *testing.T) {
			for _, head := range []string{strings.Repeat("a", width), strings.Repeat("0", width)} {
				if !isHead(head) {
					t.Errorf("isHead(%q) = false, want true", head)
				}
				row := cifwReviewed(head)
				if row.ReviewedHead != head || len(row.Reviews) != 1 || row.Reviews[0].Head != head || row.Reviews[0].Claim != "c-review" {
					t.Errorf("the review at %s records head %q and reads %+v; want the whole head", head, row.ReviewedHead, row.Reviews)
				}
			}
		})
	}
	for _, bad := range cifwMalformed() {
		if isHead(bad) {
			t.Errorf("isHead(%q) = true, want false", bad)
		}
		if row := cifwReviewed(bad); row.ReviewedHead != "" || len(row.Reviews) != 0 {
			t.Errorf("the review at %q records head %q and reads %+v; want none", bad, row.ReviewedHead, row.Reviews)
		}
	}
}
