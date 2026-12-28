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
	var consume ReportCompleter
	h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard, func(o *Options) {
		o.Handlers = append([]intake.Handler{keptReviewHolds{}}, o.Handlers...)
		consume = NewReportCompleter(*o)
	})
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)
	launch := portALaunch(t, h, implementer)

	status, reason, err := consume(t.Context(), launch, portAReceipt(launch, "5d7f9b1c-4e6a-4c8b-a0d2-3f5b7d9f1c09",
		HandoffCompleteRequest{Summary: "implemented", Commit: headSHA, Report: implementer.report("implement", 1)}))
	var problem *completionProblem
	if status != "" || reason != "" || !errors.As(err, &problem) || !problem.tryAgain ||
		problem.refusal.Status != http.StatusInternalServerError || problem.refusal.Code != "FACT_APPLY_FAILED" {
		t.Fatalf("the report = %q, %q, %v; want a retrying 500 FACT_APPLY_FAILED", status, reason, err)
	}
	for _, want := range []string{"github/review-901", "acme/widgets#42", "GitHub answered 502 Bad Gateway", "this completion changed nothing"} {
		if !strings.Contains(problem.refusal.Message, want) {
			t.Fatalf("the refusal is %q, want it to name %q", problem.refusal.Message, want)
		}
	}
	if at, row, pr := handoffRecord(t, h, "LEGION-208"); at != phase.Implementing || row != nil || pr != nil {
		t.Fatalf("after the refusal LEGION-208 is in %s with implementer row %+v and pull request %+v, want implementing with neither", at, row, pr)
	}
}
