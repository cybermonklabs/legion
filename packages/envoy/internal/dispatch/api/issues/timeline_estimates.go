package issues

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const timelineEstimateMinimum = 5

type timelineEstimateRatio struct {
	Project string  `json:"project"`
	Tasks   int     `json:"tasks"`
	Median  float64 `json:"median"`
	Q25     float64 `json:"q25"`
	Q75     float64 `json:"q75"`
}

type estimateTask struct {
	Issue string `json:"issue"`
	Task  string `json:"task"`
}

type estimateStart struct {
	estimateTask
	Started time.Time `json:"started"`
}

type estimateInterval struct{ start, end time.Time }

type estimateTaskClocks struct {
	first time.Time
	ended []estimateInterval
}

func readEstimateRatio(ctx context.Context, q store.Queryer, project string, viewer model.Viewer, asOf time.Time) (*timelineEstimateRatio, error) {
	window, err := core.ReadFinishedTaskWindow(ctx, q, viewer, project, asOf)
	if err != nil || len(window) < timelineEstimateMinimum {
		return nil, err
	}
	keys := make([]estimateTask, 0, len(window))
	for _, candidate := range window {
		keys = append(keys, estimateTask{Issue: candidate.IssueKey, Task: candidate.TaskKey})
	}
	clocks, err := readEstimateClocks(ctx, q, project, viewer, keys, asOf)
	if err != nil {
		return nil, err
	}
	starts := make([]estimateStart, 0, len(clocks))
	used := make(map[estimateTask]float64, len(clocks))
	for key, clock := range clocks {
		if len(clock.ended) == 0 {
			continue
		}
		starts = append(starts, estimateStart{estimateTask: key, Started: clock.first})
		used[key] = estimateUnionMinutes(clock.ended)
	}
	if len(starts) < timelineEstimateMinimum {
		return nil, nil
	}
	estimates, err := readEstimatesAtStart(ctx, q, viewer, starts)
	if err != nil || len(estimates) < timelineEstimateMinimum {
		return nil, err
	}
	samples := make([]float64, 0, len(estimates))
	for key, estimate := range estimates {
		samples = append(samples, used[key]/float64(estimate))
	}
	slices.Sort(samples)
	return &timelineEstimateRatio{
		Project: project, Tasks: len(samples), Median: estimateQuantile(samples, 0.5),
		Q25: estimateQuantile(samples, 0.25), Q75: estimateQuantile(samples, 0.75),
	}, nil
}

const estimatePositionVisible = `($3 or coalesce(o.writer_projects, public.unfilled_step_writer_projects(o.id))
	<@ array_append(coalesce($4::text[], array[]::text[]), $2))`

const estimateNativeVisible = `($3 or k.team_project in ('', $2) or k.team_project = any($4::text[]))`

const estimateAttempt = `
			select k.id, k.task_key, k.task as definition, k.started_at from workflow_task_attempts k
			where k.issue_key = w.issue and ` + estimateNativeVisible + ` and k.started_at <= $5`

var estimateClockSQL = `
	with wanted as materialized (
		select issue, task from jsonb_to_recordset($1::jsonb) as w(issue text, task text)
	), nodes as materialized (
		select w.issue, w.task, s.* from wanted w cross join lateral (
			select o.id, coalesce(n.attributes->>'kind', '') as kind, coalesce(n.attributes->>'role', '') as role,
				coalesce(n.attributes->>'type', '') as role_type,
				case when pg_input_is_valid(n.attributes->>'started_at', 'timestamptz')
					then (n.attributes->>'started_at')::timestamptz end as started,
				case when pg_input_is_valid(n.attributes->>'ended_at', 'timestamptz')
					then (n.attributes->>'ended_at')::timestamptz end as ended
			from workflow_step_order o join workflow_nodes n on n.kind = 'step' and n.id = o.id collate "default"
			where (o.issue, o.task) = (w.issue, w.task) and ` + estimatePositionVisible + `
			offset 0
		) s
	), attempts as materialized (
		select w.issue, w.task, k.* from nodes w cross join lateral (` + estimateAttempt + `
				and k.id = ` + store.CastableUUID("w.id") + `
			offset 0
		) k
		union all
		select w.issue, w.task, k.* from wanted w cross join lateral (` + estimateAttempt + `
				and k.task_id = w.task and not exists (
					select from workflow_step_order o where o.id = k.id::text collate "C" and o.issue = k.issue_key
						and ` + estimatePositionVisible + `
				)
			offset 0
		) k
	)
	select issue, task, id, kind, role, role_type, started, ended, '' as result, false as native, '' as task_key, null::text as receipt
	from nodes
	union all
	select k.issue, k.task, k.id::text, shown.kind, coalesce(k.definition->>'role', ''),
		coalesce(nullif(k.definition->'launch_role_types'->>(shown.launch::text), ''), k.definition->>'type', ''),
		k.started_at, shown.ended_at,
		case when r.task_decision in ('pass', 'fail') then r.task_decision when r.id is null and shown.retired then 'stopped' else '' end,
		true, k.task_key, r.id::text
	from attempts k
	left join lateral (
		select r.id, r.launch, r.task_decision from workflow_run_reports r
		where (r.issue_key, r.run_id) = (k.issue, k.id) and r.state in ('accepted', 'applied')
		order by r.seq desc limit 1
	) r on true
	cross join lateral (
		select l.kind, l.launch, l.ended_at, l.retired from workflow_run_launches l
		where (l.issue_key, l.run_id) = (k.issue, k.id) and l.session <> ''
		order by l.launch = r.launch desc nulls last, l.launch desc limit 1
	) shown`

func readEstimateClocks(ctx context.Context, q store.Queryer, project string, viewer model.Viewer, keys []estimateTask, asOf time.Time) (map[estimateTask]estimateTaskClocks, error) {
	rows, err := q.Query(ctx, estimateClockSQL, keys, project, access.SeesEveryRow(viewer), viewer.Sees, asOf)
	if err != nil {
		return nil, fmt.Errorf("read runs of finished estimate tasks: %w", err)
	}
	defer rows.Close()
	var receipts []core.WorkflowReportClockKey
	receiptOf := make(map[string]string)
	nodes, attempts := make(map[estimateTask][]workflowstore.StepRead), make(map[estimateTask][]workflowstore.StepRead)
	for rows.Next() {
		var key estimateTask
		var run workflowstore.StepRead
		var native bool
		var taskKey string
		var receipt *string
		if err := rows.Scan(&key.Issue, &key.Task, &run.ID, &run.Kind, &run.Role, &run.Type, &run.StartedAt, &run.EndedAt, &run.Result, &native, &taskKey, &receipt); err != nil {
			return nil, fmt.Errorf("read runs of finished estimate tasks: %w", err)
		}
		if workflowstore.GeneratedRetro(taskKey) {
			run.Kind = workflowstore.StepKindRetro
		}
		if receipt != nil {
			receipts = append(receipts, core.WorkflowReportClockKey{Issue: key.Issue, Run: run.ID, Receipt: *receipt})
			receiptOf[run.ID] = *receipt
		}
		if native {
			attempts[key] = append(attempts[key], run)
		} else {
			nodes[key] = append(nodes[key], run)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read runs of finished estimate tasks: %w", err)
	}
	accepted, err := core.ReadWorkflowReportAcceptanceTimes(ctx, q, receipts)
	if err != nil {
		return nil, fmt.Errorf("read visible estimate receipt times: %w", err)
	}
	for _, runs := range attempts {
		for i := range runs {
			if at, known := accepted[receiptOf[runs[i].ID]]; known {
				runs[i].EndedAt = &at
			}
		}
	}
	clocks := make(map[estimateTask]estimateTaskClocks, len(keys))
	for _, key := range keys {
		runs, native := workflowstore.OverNodes(nodes[key], attempts[key])
		for _, run := range append(runs, native...) {
			start, end := run.StartedAt, run.EndedAt
			if start == nil || start.After(asOf) {
				continue
			}
			phase := workflowstore.StepPhase(run.Kind, run.Role, run.Type)
			if run.Kind == workflowstore.StepKindRetro || phase == "" {
				continue
			}
			clock := clocks[key]
			if clock.first.IsZero() || start.Before(clock.first) {
				clock.first = *start
			}
			if phase != "plan" && end != nil && end.After(*start) && !end.After(asOf) {
				clock.ended = append(clock.ended, estimateInterval{start: *start, end: *end})
			}
			clocks[key] = clock
		}
	}
	return clocks, nil
}

var estimateAtStartSQL = `
	with started as materialized (
		select issue, task, started from jsonb_to_recordset($1::jsonb) as w(issue text, task text, started timestamptz)
	), cuts as (
		select distinct issue, started from started
	), documents as materialized (
		select c.issue, c.started, coalesce(selected.id, role_document.id) as id
		from cuts c
		left join lateral (
			select ` + store.CastableUUID(`coalesce(recorded.to_id, n.attributes->>'artifact_id')`) + ` as id
			from workflow_tuples edge join workflow_nodes n on (n.kind, n.id) = (edge.from_kind, edge.from_id)
			left join lateral (
				select t.to_id from workflow_tuples t
				where t.from_kind = 'plan' and t.from_id = n.id and t.kind = 'artifact_id' and t.to_kind = 'value'
					and t.asserted and t.at <= c.started
				order by t.seq desc limit 1
			) recorded on true
			where edge.to_kind = 'issue' and edge.to_id = c.issue and edge.kind = 'part_of' and edge.from_kind = 'plan'
				and edge.asserted and n.made_at <= c.started
			order by coalesce((n.attributes->>'generation')::bigint, 0) desc, n.made_at desc, n.id desc limit 1
		) selected on true
		left join lateral (
			select artifacts.id` + documentkit.RoleDocumentFrom("artifacts", docs.ArtifactDeletionJoin, "c.issue", model.ArtifactRolePlan) + `
				and selected.id is null and artifacts.kind = 'doc' and artifacts.created_at <= c.started
				and artifact_deletions.deleted_at is null
				and not exists (select from artifact_retirements r where r.artifact_id = artifacts.id)` + documentkit.RoleHolderFirst + `
		) role_document on true
	), picked as materialized (
		select d.issue, d.started, a.id, a.ref_key, chosen.number
		from documents d join artifacts a on a.id = d.id and a.issue_key = d.issue and a.kind = 'doc'
		left join artifact_deletions deleted on deleted.artifact_id = a.id
		cross join lateral (
			select v.number from artifact_versions v
			where v.artifact_id = a.id and v.created_at <= d.started
			order by v.number desc limit 1
		) chosen
		where deleted.deleted_at is null and ` + access.DocumentClause("a", "$2") + `
			and ` + refs.VisibleKind("artifact", "a.ref_key", "$3") + `
	), matched as (
		select p.issue, p.id, p.number, array_agg(s.task) as tasks
		from picked p join started s using (issue, started)
		where ` + refs.VisibleKind(refs.BlockNodeKind, "p.ref_key || '#' || s.task", "$3") + `
		group by p.issue, p.id, p.number
	)
	select m.issue, m.tasks, m.id::text, ` + versions.TextOf("v") + `, coalesce(` + versions.SchemaVersionOf("v") + `, 0)
	from matched m join artifact_versions v on (v.artifact_id, v.number) = (m.id, m.number)
	where ` + versions.IsDocument("v")

func readEstimatesAtStart(ctx context.Context, q store.Queryer, viewer model.Viewer, starts []estimateStart) (map[estimateTask]int, error) {
	reader, _, _ := core.AdmittedCallerIn(ctx)
	rows, err := q.Query(ctx, estimateAtStartSQL, starts, access.VisibilityArgument(viewer), refs.VisibilityArg(reader))
	if err != nil {
		return nil, fmt.Errorf("read plan versions at first task start: %w", err)
	}
	defer rows.Close()
	estimates := make(map[estimateTask]int, len(starts))
	for rows.Next() {
		var issue, document string
		var tasks []string
		var stored versions.Stored
		if err := rows.Scan(&issue, &tasks, &document, &stored.Text, &stored.SchemaVersion); err != nil {
			return nil, fmt.Errorf("read plan versions at first task start: %w", err)
		}
		_, blocks, err := docs.VersionBlocks(document, stored)
		if err != nil {
			continue
		}
		for _, block := range blocks {
			if block.Type != "plan_task" || !slices.Contains(tasks, block.ID) {
				continue
			}
			for _, attr := range block.Attributes {
				if attr.Name != "size" {
					continue
				}
				minutes, err := strconv.Atoi(attr.Minutes)
				if err == nil && minutes >= 1 && minutes <= contracts.MinutesAttributeMax {
					estimates[estimateTask{Issue: issue, Task: block.ID}] = minutes
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read plan versions at first task start: %w", err)
	}
	return estimates, nil
}

func estimateUnionMinutes(intervals []estimateInterval) float64 {
	slices.SortFunc(intervals, func(a, b estimateInterval) int { return a.start.Compare(b.start) })
	current := intervals[0]
	var minutes float64
	for _, next := range intervals[1:] {
		if next.start.After(current.end) {
			minutes += current.end.Sub(current.start).Minutes()
			current = next
		} else if next.end.After(current.end) {
			current.end = next.end
		}
	}
	return minutes + current.end.Sub(current.start).Minutes()
}

func estimateQuantile(sorted []float64, fraction float64) float64 {
	rank := fraction * float64(len(sorted)-1)
	left := int(rank)
	return sorted[left] + (rank-float64(left))*(sorted[left+1]-sorted[left])
}
