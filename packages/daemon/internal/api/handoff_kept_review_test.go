package api

import (
	"context"
	"errors"
	"io"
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

// A kept review can make an opened event retry, but it cannot make the implementation report
// fail. The report is held until the same opened event can be recorded.
func TestHandoffCompleteIsHeldWhileAnOpenedEventRetriesItsKeptReview(t *testing.T) {
	const key = "LEGION-208"
	github := newHandoffGitHub(t)
	h := newWorkflowHandoffHarness(t, github, io.Discard, func(o *Options) {
		o.Handlers = append([]intake.Handler{keptReviewHolds{}}, o.Handlers...)
	})
	seedIssueAt(t, h, key, phase.Implementing)
	implementer := newLiveClaim(t, h, key, claim.RoleImplementer)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented",
		Commit: headSHA, Report: implementer.report("implement", 1)}))

	opened := intake.PullRequestOpened{Repo: "acme/widgets", Number: 42, Branch: "legion/" + key, Base: "main",
		HeadSHA: headSHA, UpdatedAt: github.pullUpdatedAt}
	engine := handoffEngine()
	_, err := intake.ApplyFact(t.Context(), h.store.Pool(), "github", "opened-42", opened, keptReviewHolds{}, engine)
	var held *intake.KeptReviewHold
	if !errors.As(err, &held) {
		t.Fatalf("apply opened = %v, want KeptReviewHold", err)
	}
	for _, want := range []string{"github/review-901", "acme/widgets#42", "GitHub answered 502 Bad Gateway"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the opened event error is %q, want it to name %q", err, want)
		}
	}
	if at, row, pr := handoffRecord(t, h, key); at != phase.Implementing || row == nil || row.HandoffCommit != headSHA || pr != nil {
		t.Fatalf("after the failed opened event %s is in %s with implementer row %+v and pull request %+v, want the report held without a pull request", key, at, row, pr)
	}
	result, err := intake.ApplyFact(t.Context(), h.store.Pool(), "github", "opened-42", opened, engine)
	if err != nil || result.Duplicate || result.Refusal != nil {
		t.Fatalf("retry the opened event = %+v, %v; want a newly applied event", result, err)
	}
	assertIssuePhase(t, h, phase.Testing)
}
