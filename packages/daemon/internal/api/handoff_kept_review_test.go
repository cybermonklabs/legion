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

type openedFactFails struct{}

func (openedFactFails) Apply(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if opened, ok := fact.(intake.PullRequestOpened); ok && opened.Number == 42 {
		return intake.Result{}, errors.New("write the pull request: database unavailable")
	}
	return intake.Result{}, nil
}

func TestHandoffCompleteDoesNotRecordWorkWhenTheOpenedFactFails(t *testing.T) {
	h := newWorkflowHandoffHarness(t, newHandoffGitHub(t), io.Discard, func(o *Options) { o.Handlers = append([]intake.Handler{openedFactFails{}}, o.Handlers...) })
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)

	message := refused(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA,
		Report: implementer.report("implement", 1)}), http.StatusInternalServerError, "FACT_APPLY_FAILED")
	if !strings.Contains(message, "this completion changed nothing") {
		t.Fatalf("the refusal did not say the completion changed nothing: %q", message)
	}
	if at, row, pr := handoffRecord(t, h, "LEGION-208"); at != phase.Implementing || row != nil || pr != nil {
		t.Fatalf("after the refusal LEGION-208 is in %s with implementer row %+v and pull request %+v, want implementing with neither", at, row, pr)
	}
}
