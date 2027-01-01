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
	finishedTaskWindowSize   = 200
	finishedTaskSearchSize   = 800
	finishedTaskRunsPerProbe = 200
)

// FinishedTask identifies a timeline task and the finish time used to rank it.
type FinishedTask struct {
	IssueKey   string
	TaskKey    string
	FinishedAt time.Time
}

// ReadFinishedTaskWindow reads up to 200 visible finished tasks, newest first.
// The caller checks access to the project before reading its task history.
// Native slots supply their closure time. Positional tasks and native tasks without a slot closure use issue closure.
// The bounded search may shorten that prefix when newer history cannot all be checked.
func ReadFinishedTaskWindow(ctx context.Context, q store.Queryer, viewer model.Viewer, project string, asOf time.Time) ([]FinishedTask, error) {
	rows, err := q.Query(ctx, finishedTaskWindowSQL+`
		select issue, task, finished_at from selected order by finished_at desc, issue, task`,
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
		workflowstore.StepKindRetro, finishedTaskSearchSize, finishedTaskRunsPerProbe, refs.VisibilityArg(reader)}
}

const finishedTaskNativeLaunch = `
	left join lateral (
		select r.id, r.launch from workflow_run_reports r
		where (r.issue_key, r.run_id) = (a.issue_key, a.id) and r.state in ('accepted', 'applied')
		limit 1
	) r on true
	join lateral (
		select l.kind, l.launch, l.ended_at, l.session from workflow_run_launches l
		where (l.issue_key, l.run_id) = (a.issue_key, a.id) and l.launch = coalesce(r.launch, (
			select newest.launch from workflow_run_launches newest
			where (newest.issue_key, newest.run_id) = (a.issue_key, a.id)
			order by newest.launch desc limit 1
		))
		limit 1
	) l on l.session <> '' and not (l.kind = $6 and a.task->>'role' is not distinct from $6)`

const finishedTaskNativeSight = `
	a.started_at <= $2
	and ($3 or a.team_project in ('', $1) or a.team_project = any($4::text[]))
	and not exists (select from workflow_nodes n where n.kind = 'step' and n.id = a.id::text)`

const finishedTaskPositionalSight = `
	join workflow_nodes n on n.kind = 'step' and n.id = o.id collate "default"
	where n.attributes->>'kind' = 'step'
		and ($3 or coalesce(o.writer_projects, public.unfilled_step_writer_projects(o.id))
			<@ array_append($4::text[], $1))`

var finishedTaskWindowSQL = `
	with slot_rows as materialized (
		select s.issue_key, s.task_key, s.closed_at, s.cancelled from workflow_task_slots s
		where split_part(s.issue_key, '-', 1) = $1 and not s.cancelled
		order by s.issue_key limit (select $7::bigint + 1)
	), step_rows as materialized (
		select o.issue, o.task, o.generation, o.started, o.id, o.writer_projects from workflow_step_order o
		where split_part(o.issue, '-', 1) = $1
		order by o.issue limit (select $7::bigint + 1)
	), small_sources as materialized (
		select (select count(*) <= $7 from slot_rows) as slots,
			(select count(*) <= $7 from step_rows) as steps
	), attempt_rows as materialized (
		select a.issue_key, a.id, a.task_key, a.task_id, a.team_project, a.task, a.started_at
		from workflow_task_attempts a
		where (select slots from small_sources) and split_part(a.issue_key, '-', 1) = $1
		order by a.issue_key limit (select $7::bigint + 1)
	), small_attempts as materialized (
		select (select slots from small_sources) and count(*) <= $7 as complete from attempt_rows
		-- Reuse a complete small source so each task does not repeat a scan of the same rows.
	), history_slots as not materialized (
		select * from slot_rows where (select slots from small_sources)
		union all
		select s.issue_key, s.task_key, s.closed_at, s.cancelled from workflow_task_slots s
		where not (select slots from small_sources) and split_part(s.issue_key, '-', 1) = $1
	), history_steps as not materialized (
		select * from step_rows where (select steps from small_sources)
		union all
		select o.issue, o.task, o.generation, o.started, o.id, o.writer_projects from workflow_step_order o
		where not (select steps from small_sources) and split_part(o.issue, '-', 1) = $1
	), history_attempts as not materialized (
		select * from attempt_rows where (select complete from small_attempts)
		union all
		select a.issue_key, a.id, a.task_key, a.task_id, a.team_project, a.task, a.started_at
		from workflow_task_attempts a
		where not (select complete from small_attempts) and split_part(a.issue_key, '-', 1) = $1
	), closed_slot_prefix as materialized (
		select issue_key, task_key, closed_at from workflow_task_slots s
		where split_part(s.issue_key, '-', 1) = $1 and s.closed_at <= $2 and not s.cancelled
		order by s.closed_at desc, s.issue_key, s.task_key limit (select $7::bigint + 1)
	), closed_slot_runs as materialized (
		select s.closed_at, a.*
		from (
			select * from closed_slot_prefix order by closed_at desc, issue_key, task_key limit $7
		) s
		cross join lateral (
			select a.issue_key, a.id, a.task_key, a.task_id, a.team_project, a.task, a.started_at
			from history_attempts a
			where (a.issue_key, a.task_key) = (s.issue_key, s.task_key) and a.started_at <= $2
			order by a.started_at desc, a.id desc limit $8
		) a
		where (select i.project_key = $1 and ` + refs.VisibleKind("issue", "i.key", "$9") + `
			from issues i where i.key = s.issue_key)
	), closed_slots as materialized (
		select a.issue_key as issue, a.task_id as task, max(a.closed_at) as finished_at
		from closed_slot_runs a ` + finishedTaskNativeLaunch + `
		where ` + finishedTaskNativeSight + `
		group by a.issue_key, a.task_id
		order by finished_at desc, issue, task limit $5
	), task_issue_keys as materialized (
		select issue_key as issue from slot_rows
		union all
		select issue from step_rows
	), oldest_slot as (
		-- A full slot window already outranks any older issue. Keep ties for the final sort.
		select coalesce((select min(finished_at) from closed_slots having count(*) = $5),
			'-infinity'::timestamptz) as at
	), recent_done_issue_prefix as materialized (
		select i.key, i.closed_at from issues i
		where not (select slots and steps from small_sources)
			and i.project_key = $1 and i.status = 'done' and i.closed_at <= $2
			and i.closed_at >= (select at from oldest_slot)
		order by i.closed_at desc, i.key limit (select $7::bigint + 1)
	), done_issue_keys as materialized (
		-- When the task rows fit in the search budget, only visit issues that have tasks.
		select key, closed_at from (
			select key, closed_at from recent_done_issue_prefix order by closed_at desc, key limit $7
		) recent
		union all
		select i.key, i.closed_at from (select distinct issue from task_issue_keys) k
		cross join lateral (
			select key, closed_at from issues i where i.key = k.issue and i.project_key = $1
				and i.status = 'done' and i.closed_at <= $2 and i.closed_at >= (select at from oldest_slot)
			limit 1
		) i
		where (select slots and steps from small_sources)
	), visible_done_issues as materialized (
		select key, closed_at from done_issue_keys i
		where ` + refs.VisibleKind("issue", "i.key", "$9") + `
	), done_issue_runs as materialized (
		select i.closed_at, a.*
		from visible_done_issues i cross join lateral (
			select a.issue_key, a.id, a.task_key, a.task_id, a.team_project, a.task, a.started_at
			from history_attempts a where a.issue_key = i.key and a.started_at <= $2
			order by a.task_id, a.started_at limit $8
		) a
	), done_issue_steps as materialized (
		select i.key as issue, i.closed_at, o.*
		from visible_done_issues i cross join lateral (
			select o.id, o.task, o.writer_projects from history_steps o where o.issue = i.key
			order by o.task, o.generation, o.started, o.id limit $8
		) o
	), done_issues as (
		select issue, task, finished_at from (
			select a.issue_key as issue, a.task_id as task, a.closed_at as finished_at
			from done_issue_runs a ` + finishedTaskNativeLaunch + `
			where (select not s.cancelled and (s.closed_at is null or s.closed_at > $2)
				from history_slots s where (s.issue_key, s.task_key) = (a.issue_key, a.task_key))
				and ` + finishedTaskNativeSight + `
			union
			select o.issue, o.task, o.closed_at from done_issue_steps o ` + finishedTaskPositionalSight + `
		) candidates
		order by finished_at desc, issue, task limit $5
	), first_unchecked as (
		-- An unfinished scan may hide work at its boundary. Keep only the portion known
		-- to rank earlier in both sources, using issue and task keys to break ties.
		select finished_at, issue, task from (
			(select closed_at as finished_at, issue_key as issue, ''::text as task
				from closed_slot_prefix order by closed_at desc, issue_key, task_key offset $7)
			union all
			(select closed_at, key, ''::text from recent_done_issue_prefix order by closed_at desc, key offset $7)
			union all
			select closed_at, issue_key, ''::text from closed_slot_runs
			group by closed_at, issue_key, task_key having count(*) = $8
			union all
			select closed_at, issue_key, max(task_id) from done_issue_runs
			group by closed_at, issue_key having count(*) = $8
			union all
			select closed_at, issue, max(task) from done_issue_steps
			group by closed_at, issue having count(*) = $8
		) boundaries order by finished_at desc, issue, task limit 1
	), selected as materialized (
		select c.*, (select i.status = 'done' and i.closed_at <= $2 from issues i where i.key = c.issue) as issue_done
		from (
			select issue, task, max(finished_at) as finished_at from (
				select * from closed_slots union all select * from done_issues
			) candidates
			where not exists (
				select from first_unchecked b
				where candidates.finished_at < b.finished_at
					or candidates.finished_at = b.finished_at and (candidates.issue, candidates.task) >= (b.issue, b.task)
			)
			group by issue, task order by finished_at desc, issue, task limit $5
		) c
	)`
