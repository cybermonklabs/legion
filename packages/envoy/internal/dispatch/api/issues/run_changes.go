package issues

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (s *Server) appendLaunchChanged(ctx context.Context, tx pgx.Tx, issue, task string) (model.Event, error) {
	if err := checkkit.OweCIAttesters(ctx, tx, issue); err != nil {
		return model.Event{}, err
	}
	actor := model.Actor{Kind: "system", ID: "legion-launch-execution"}
	return s.AppendEvent(ctx, tx, model.WorkflowTaskChanged.New(core.IssueOwner(issue).Event(actor), actor, report.TaskChanged{Task: task}))
}

func (s *Server) tellRunChanged(write *runReportWrite) error {
	ctx := write.request.Context()
	task, err := workflowstore.RunTask(ctx, write.tx, write.Issue, write.Run)
	if err != nil || task == "" {
		return err
	}
	event, err := s.appendLaunchChanged(ctx, write.tx, write.Issue, task)
	if err != nil {
		return err
	}
	write.events = append(write.events, event)
	return nil
}
