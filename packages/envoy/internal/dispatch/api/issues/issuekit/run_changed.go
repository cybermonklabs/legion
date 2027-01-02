package issuekit

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// LaunchExecutionActor is the actor of an event that tells of a run. The daemon that runs it can be that
// of a private project, and the event does not name it.
var LaunchExecutionActor = model.Actor{Kind: "system", ID: "legion-launch-execution"}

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
		event, err := append(model.WorkflowTaskChanged.New(core.IssueOwner(issue).Event(LaunchExecutionActor), LaunchExecutionActor, report.TaskChanged{Task: task}))
		if err != nil {
			return nil, err
		}
		told[i] = event
	}
	return told, nil
}
