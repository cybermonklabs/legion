package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// keptReviewHolds fails the opened of acme/widgets#42 as a review kept for it whose read failed
// fails its recording (intake.KeptReviewHold), ahead of the workflow in the fact's transaction.
type keptReviewHolds struct{}

func (keptReviewHolds) Apply(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if opened, ok := fact.(intake.PullRequestOpened); ok && opened.Number == 42 {
		return intake.Result{}, &intake.KeptReviewHold{PullRequest: intake.PullRequestLink{Repo: "acme/widgets", Number: 42}, Source: "github",
			EventID: "review-901", Err: errors.New("GitHub answered 502 Bad Gateway")}
	}
	return intake.Result{}, nil
}

// An implementer's completion whose open pull request could not be recorded because a review kept
// for it could not be read is refused with FACT_APPLY_FAILED, and the refusal names the kept review
// and its read's error, so the implementer can tell it from a fault of the database. Nothing is
// recorded.
//
// Control: answer the old sentence ("could not apply the open pull request read from GitHub") for
// every failure, and the refusal names neither the review nor the error.
func TestHandoffCompleteNamesAKeptReviewThatHeldBackItsPullRequest(t *testing.T) {
	t.Parallel()
	h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard, func(o *Options) { o.Handlers = append([]intake.Handler{keptReviewHolds{}}, o.Handlers...) })
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)

	message := refused(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA,
		Report: implementer.report("implement", 1)}), http.StatusInternalServerError, "FACT_APPLY_FAILED")
	for _, want := range []string{"github/review-901", "acme/widgets#42", "GitHub answered 502 Bad Gateway", "this completion changed nothing"} {
		if !strings.Contains(message, want) {
			t.Fatalf("the refusal is %q, want it to name %q", message, want)
		}
	}
	if at, row, pr := handoffRecord(t, h, "LEGION-208"); at != phase.Implementing || row != nil || pr != nil {
		t.Fatalf("after the refusal LEGION-208 is in %s with implementer row %+v and pull request %+v, want implementing with neither", at, row, pr)
	}
}
