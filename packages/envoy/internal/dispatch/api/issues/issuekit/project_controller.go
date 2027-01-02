package issuekit

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func lockProjectStatusControllerMatch(ctx context.Context, q core.Queryer, writer core.IssueWriter, project string) (bool, error) {
	return core.ProjectControllerMatches(ctx, q, writer, project, core.ControllerStatusSessionSelect+` for share`)
}

func refuseControllerTodoOnStoppedRoot(
	ctx context.Context, q core.Queryer, matches func(context.Context, core.Queryer, core.IssueWriter, string) (bool, error),
	writer core.IssueWriter, key, project string, before, after *string,
) error {
	if core.PersonOrStatusRepair(writer) || writer.ProvesProjectDaemon(project) ||
		hasProjectParent(before, project) && hasProjectParent(after, project) {
		return nil
	}
	controller, err := matches(ctx, q, writer, project)
	if err != nil || !controller {
		return err
	}
	var held bool
	err = q.QueryRow(ctx, `
		with lifecycle_input(issue, cancelled_after) as (values ($1::text, 0)),
		lifecycle as (`+workflowstore.TaskLaunchLifecycleSQL+`)
		select coalesce((
			select l.stops_work
			from lifecycle l join events e on e.id = l.id
			where l.stops_work
				or (e.actor->>'kind' = 'user' and e.actor->>'id' <> '')
				or e.payload->>'status_role' = 'person'
				or split_part(e.payload->>'parent', '-', 1) = $2
			order by l.seq desc limit 1
		), false)`, key, project).Scan(&held)
	if err != nil {
		return fmt.Errorf("read the stop of %s: %w", key, err)
	}
	if held {
		return core.Errorf(apicode.RootStopped, "A stop holds this root. Only a person can move it to todo.")
	}
	return nil
}

func hasProjectParent(parent *string, project string) bool {
	return parent != nil && core.LegionProjectOf(*parent) == project
}
