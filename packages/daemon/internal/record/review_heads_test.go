package record

import (
	"strings"
	"testing"
	"time"
)

func TestASubmittedReviewTakesAWholeHeadOfEitherObjectFormat(t *testing.T) {
	t.Parallel()
	sha1, sha256 := strings.Repeat("c0", 20), strings.Repeat("c0", 32)
	review := func(head string) SubmittedReview {
		return SubmittedReview{Request: strings.Repeat("a", 64), Issue: "LEGION-208", Repo: "acme/widgets", Number: 42, Head: head,
			Event: ReviewApprove, Claim: "legion-legion-legion-208-reviewer", RecordedAt: time.Date(2026, 12, 24, 0, 0, 0, 0, time.UTC)}
	}
	for _, head := range []string{sha1, sha256} {
		if err := review(head).check(); err != nil {
			t.Errorf("a submitted review at the %d-digit head %s: %v, want it taken", len(head), head, err)
		}
	}
	for _, head := range []string{sha256[:40] + "0", sha256[:63], strings.ToUpper(sha256), ""} {
		if err := review(head).check(); err == nil {
			t.Errorf("a submitted review at %q was taken, want it refused as no whole commit ID", head)
		}
	}
}
