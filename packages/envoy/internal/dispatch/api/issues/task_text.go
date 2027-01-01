package issues

import (
	"context"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

const taskTextRequestBytes = 16 << 20

var (
	taskTextBodyLimit = core.BodyLimitOf(taskTextRequestBytes, core.Errorf(apicode.RequestTooLarge, "request body exceeds %d bytes", taskTextRequestBytes))
	errTaskTextStale  = core.Errorf(apicode.RunReportConflict, "the task text was written from a plan or from review inputs that this launch does not have now")
)

func bindTaskText(ctx context.Context, tx pgx.Tx, workflow *workflowstore.TaskWorkflow, attempt string, number int64,
	given *report.TaskText, confirmed report.Confirmation) (*report.SavedTaskText, error) {
	saved, err := workflowstore.ReadTaskText(ctx, tx, workflow.Issue, attempt, number)
	if err != nil {
		return nil, err
	}
	if saved.BoundAt != nil || given == nil {
		return &saved, nil
	}
	if strings.TrimSpace(given.Text) == "" {
		return nil, core.Errorf(apicode.RunReportInput, "task_text holds no text")
	}
	plan, version := workflow.SelectedPlanVersion()
	if given.PlanID != plan || given.PlanVersion != version || given.ReviewBase != confirmed.ReviewBase ||
		!report.SameReviewComparison(given.ReviewComparison, confirmed.ReviewComparison) {
		return nil, errTaskTextStale
	}
	saved, err = workflowstore.SaveTaskText(ctx, tx, workflow.Issue, attempt, number, *given)
	return &saved, err
}
