package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

type keptReviewHolds struct{}

func (keptReviewHolds) Apply(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if opened, ok := fact.(intake.PullRequestOpened); ok && opened.Number == 42 {
		return intake.Result{}, &intake.KeptReviewHold{PullRequest: intake.PullRequestLink{Repo: "acme/widgets", Number: 42}, Source: "github",
			EventID: "review-901", Err: errors.New("GitHub answered 502 Bad Gateway")}
	}
	return intake.Result{}, nil
}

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
