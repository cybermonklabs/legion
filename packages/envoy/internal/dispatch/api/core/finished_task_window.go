package core

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const (
	finishedTaskWindowSize = 200
	finishedTaskSearchSize = 800
)

// FinishedTask identifies a comparison task and the time its work finished.
type FinishedTask struct {
	IssueKey   string
	TaskKey    string
	FinishedAt time.Time
}

// ReadFinishedTaskWindow reads up to 200 visible tasks of the project's newest done issues.
// The caller checks access to the project before reading its task history.
// Native slots closed by asOf supply their closure time. Other tasks use issue closure.
func ReadFinishedTaskWindow(ctx context.Context, q store.Queryer, viewer model.Viewer, project string, asOf time.Time) ([]FinishedTask, error) {
	rows, err := q.Query(ctx, finishedTaskWindowSQL+`
		select issue, task, finished_at from selected order by issue_closed_at desc, issue, task`,
		finishedTaskWindowArgs(ctx, viewer, project, asOf)...)
	if err != nil {
		return nil, fmt.Errorf("read finished task window: %w", err)
	}
	tasks, err := pgx.CollectRows(rows, pgx.RowToStructByPos[FinishedTask])
	if err != nil {
		return nil, fmt.Errorf("read finished task window: %w", err)
	}
	return tasks, nil
}

func finishedTaskWindowArgs(ctx context.Context, viewer model.Viewer, project string, asOf time.Time) []any {
	reader, _, _ := AdmittedCallerIn(ctx)
	return []any{project, asOf, access.SeesEveryRow(viewer), viewer.Sees, finishedTaskWindowSize,
		workflowstore.StepKindRetro, finishedTaskSearchSize, refs.VisibilityArg(reader)}
}

var finishedTaskNativeLaunch = `
	left join lateral (
		select r.id, r.launch from workflow_run_reports r
		where (r.issue_key, r.run_id) = (a.issue_key, a.id) and r.state in ('accepted', 'applied')
		limit 1
	) r on true
	join lateral (
		select l.kind, l.launch, l.ended_at, l.session from workflow_run_launches l
		where (l.issue_key, l.run_id, l.launch) = (a.issue_key, a.id, r.launch)
		union all
		(select newest.kind, newest.launch, newest.ended_at, newest.session
			from workflow_run_launches newest
			where r.launch is null and (newest.issue_key, newest.run_id) = (a.issue_key, a.id) and ` + workflowstore.LaunchStarted("newest") + `
			order by newest.launch desc limit 1)
		limit 1
	) l on l.session <> '' and not (l.kind = $6 and a.task->>'role' is not distinct from $6)`

const finishedTaskNativeVisible = `
	a.started_at <= $2
	and ($3 or a.team_project in ('', $1) or a.team_project = any($4::text[]))`

var finishedTaskNativeSight = finishedTaskNativeVisible + `
	and ` + workflowstore.AttemptStarted("a.issue_key", "a.id") + `
	and not (a.task->>'role' is not distinct from $6 and exists (
		select from workflow_run_launches l where (l.issue_key, l.run_id) = (a.issue_key, a.id) and l.kind = $6
	))
	and not exists (select from workflow_nodes n where n.kind = 'step' and n.id = a.id::text)`

const finishedTaskPositionalSight = `
	join workflow_nodes n on n.kind = 'step' and n.id = o.id collate "default"
	where n.attributes->>'kind' = 'step'
		and ($3 or coalesce(o.writer_projects, public.unfilled_step_writer_projects(o.id))
			<@ array_append($4::text[], $1))`

var finishedTaskWindowSQL = `
	with selected as materialized (
		select i.key as issue, c.task, c.finished_at, i.closed_at as issue_closed_at
		from (
			select i.key, i.closed_at
			from issues i
			where i.project_key = $1 and i.status = 'done' and i.closed_at <= $2
				and ` + refs.VisibleKind("issue", "i.key", "$8") + `
			order by i.closed_at desc, i.key limit $7
		) i
		cross join lateral (
			select task, max(finished_at) as finished_at
			from (
				select a.task_id as task, case when s.closed_at <= $2 then s.closed_at else i.closed_at end as finished_at
				from workflow_task_attempts a
				join workflow_task_slots s on (s.issue_key, s.task_key) = (a.issue_key, a.task_key)
					and not s.cancelled and split_part(s.issue_key, '-', 1) = $1
				where a.issue_key = i.key and split_part(a.issue_key, '-', 1) = $1
					and ` + finishedTaskNativeSight + `
				union all
				select o.task, i.closed_at
				from workflow_step_order o ` + finishedTaskPositionalSight + `
					and o.issue = i.key and split_part(o.issue, '-', 1) = $1
			) candidates
			group by task order by task
		) c
		order by i.closed_at desc, i.key, c.task limit $5
	)`
