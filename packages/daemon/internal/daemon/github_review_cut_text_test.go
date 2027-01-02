package daemon

import (
	"strings"
	"testing"
	"time"

	wireevents "github.com/sjawhar/envoy/dispatchwire/events"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestAReviewWhoseTextTheListenerCutSaysSoAndNamesTheReview gives the notice of a review whose
// stored text is only its first part (BodyTruncated): the text says that it is cut and names the
// review and its pull request, where the rest is. A review with its whole text says nothing of a cut.
func TestAReviewWhoseTextTheListenerCutSaysSoAndNamesTheReview(t *testing.T) {
	t.Parallel()
	const first = "The first part of a long review."
	review := record.GitHubReviewNotice{GitHubReviewSubmitted: wireevents.GitHubReviewSubmitted{
		Repo: "acme/widgets", Number: 7, ReviewID: 901, Author: "octocat", State: "COMMENTED", Body: first,
		SubmittedAt:    time.Date(2026, 9, 3, 12, 3, 0, 0, time.UTC),
		ReviewedCommit: strings.Repeat("c", 40), WebhookHead: strings.Repeat("c", 40),
	}}
	whole := gitHubReviewText(review, strings.Repeat("c", 40))
	if strings.Contains(whole, "cut") || !strings.HasSuffix(whole, "\n\nReview body supplied by GitHub:\n"+first) {
		t.Fatalf("the notice of a whole review reads %q, want its text after the plain heading", whole)
	}
	review.BodyTruncated = true
	cut := gitHubReviewText(review, strings.Repeat("c", 40))
	heading := "\n\nReview body supplied by GitHub, cut after its first part; read the rest of review 901 on acme/widgets#7 on GitHub:\n"
	if !strings.HasSuffix(cut, heading+first) {
		t.Fatalf("the notice of a cut review reads %q, want its first part after the heading %q", cut, heading)
	}
}
