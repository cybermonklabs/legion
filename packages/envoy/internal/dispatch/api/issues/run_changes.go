package issues

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (s *Server) appendRunsChanged(ctx context.Context, tx pgx.Tx, issue string, tasks ...string) ([]model.Event, error) {
	return issuekit.TellRunsChanged(ctx, tx, issue, tasks, func(event model.Event) (model.Event, error) { return s.AppendEvent(ctx, tx, event) })
}

func (s *Server) tellRunChanged(write *runReportWrite) error {
	ctx := write.request.Context()
	task, err := workflowstore.RunTask(ctx, write.tx, write.Issue, write.Run)
	if err != nil || task == "" {
		return err
	}
	changed, err := s.appendRunsChanged(ctx, write.tx, write.Issue, task)
	write.events = append(write.events, changed...)
	return err
}
