package issues

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const taskTextRequestBytes = 16 << 20

var (
	taskTextBodyLimit = core.BodyLimitOf(taskTextRequestBytes, core.Errorf(apicode.RequestTooLarge, "request body exceeds %d bytes", taskTextRequestBytes))

	errTaskTextMissing = core.Errorf(apicode.TaskTextMissing, "the launch has no saved task text: its daemon sends the worker the text itself")
	errTaskTextStale   = core.Errorf(apicode.RunReportConflict, "the task text was written from a plan or from review inputs that this launch does not have now")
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

func (s *Server) readTaskText(w http.ResponseWriter, r *http.Request) {
	s.mutateRunReport(w, r, false, func(write *runReportWrite) (any, error) {
		number, err := runReportLaunchNumber(r)
		if err != nil {
			return nil, err
		}
		ctx := legionkit.TaskDependencyContext(r.Context(), write.writer.CallerProject)
		workflow, err := workflowstore.ReadTaskWorkflow(ctx, write.tx, write.Issue)
		if err != nil {
			return nil, err
		}
		attempt := workflow.Attempt(write.Run)
		if attempt == nil {
			return nil, legionkit.ErrReportMissing
		}
		launch, launchErr := workflowstore.ReadRunLaunch(ctx, write.tx, write.Issue, write.Run, number)
		keyErr := core.AuthorizeTaskWorkerKey(write.writer, launch.WorkerKey)
		if launchErr == nil && keyErr != nil && launch.Session != "" && launch.Session == write.writer.Caller.ID &&
			(attempt.TeamIssue == "" || write.writer.CallerProject.Is(attempt.TeamProject)) {
			return nil, keyErr
		}
		ready, err := authorizeCurrentTaskLaunch(ctx, write.tx, workflow, write.RunReportTarget, number, attempt.TaskKey, write.writer, http.Header{})
		if err != nil {
			return nil, err
		}
		if launchErr != nil {
			return nil, launchErr
		}
		if keyErr != nil {
			return nil, keyErr
		}
		if !ready {
			return nil, core.ErrReportStale
		}
		read, err := workflowstore.RecordTaskTextRead(ctx, write.tx, write.Issue, write.Run, number)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, errTaskTextMissing
		}
		return read, err
	})
}
