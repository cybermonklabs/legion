package issuekit

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TellRunsChanged appends, through append, the event that a run of each task of an issue began, changed
// or ended. It first owes the settlement of the checks that such a run's result decides without a CI job.
func TellRunsChanged[E any](ctx context.Context, tx pgx.Tx, issue string, tasks []string, append func(model.Event) (E, error)) ([]E, error) {
	if len(tasks) == 0 {
		return nil, nil
	}
	if err := checkkit.OweCIAttesters(ctx, tx, issue); err != nil {
		return nil, err
	}
	told := make([]E, len(tasks))
	for i, task := range tasks {
		event, err := append(model.WorkflowTaskChanged.New(core.IssueOwner(issue).Event(legionkit.LaunchExecutionActor), legionkit.LaunchExecutionActor, report.TaskChanged{Task: task}))
		if err != nil {
			return nil, err
		}
		told[i] = event
	}
	return told, nil
}
