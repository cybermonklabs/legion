package issues

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (s *Server) appendRunsChanged(ctx context.Context, tx pgx.Tx, issue string, tasks ...string) ([]model.Event, error) {
	if len(tasks) == 0 {
		return nil, nil
	}
	if err := checkkit.OweCIAttesters(ctx, tx, issue); err != nil {
		return nil, err
	}
	changed := make([]model.Event, len(tasks))
	for i, task := range tasks {
		event, err := s.AppendEvent(ctx, tx, issuekit.RunChanged(issue, task))
		if err != nil {
			return nil, err
		}
		changed[i] = event
	}
	return changed, nil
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
