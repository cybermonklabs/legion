package core

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/sightkit"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const (
	minimumPullSizeSamples = 50
	minimumFirstRunSamples = 50
	largePullRatio         = 1.5
)

// TaskForSigns carries the runs already visible on a task and its pull-request references.
type TaskForSigns struct {
	Runs  []TaskSignRun
	Pulls []delivery.PullRequestKey
}

// TaskSignRun is one visible timeline run.
type TaskSignRun struct {
	ID, Role, Result   string
	StartedAt, EndedAt *time.Time
	FailedTargets      []string
}

// TaskSigns contains the signs supported by the task's evidence.
type TaskSigns struct {
	LargePulls        []LargePullSign
	SlowFirstRunHours *float64
}

// LargePullSign compares an open pull request with its repository's median size.
type LargePullSign struct {
	Repo   string  `json:"repo"`
	Number int     `json:"number"`
	Ratio  float64 `json:"ratio"`
}

// TaskSignFacts holds the checks of each task in input order.
type TaskSignFacts struct {
	checks []taskChecks
}

// SentBack counts the failed checks of a task.
func (f TaskSignFacts) SentBack(task int) int { return f.checks[task].sentBack }

// ReadIssueTaskSignFacts reads the checks used for the required counts and first-run clocks.
func ReadIssueTaskSignFacts(ctx context.Context, q store.Queryer, issue string, tasks []TaskForSigns) (TaskSignFacts, error) {
	checks, err := readTaskSignChecks(ctx, q, issue, tasks)
	return TaskSignFacts{checks: checks}, err
}

// ReadIssueTaskSignModels compares tasks against repository and project history using their check facts.
func ReadIssueTaskSignModels(ctx context.Context, q store.Queryer, viewer model.Viewer, project string, asOf time.Time, tasks []TaskForSigns, facts TaskSignFacts) ([]TaskSigns, error) {
	signs := make([]TaskSigns, len(tasks))
	firstHours := make([]float64, len(tasks))
	var hasImplement bool
	owners := make(map[delivery.PullRequestKey][]int)
	for i, task := range tasks {
		firstHours[i] = firstImplementHours(asOf, facts.checks[i].first, task.Runs)
		hasImplement = hasImplement || firstHours[i] > 0
		for _, pull := range task.Pulls {
			pull.Repo = strings.ToLower(pull.Repo)
			if pull.Repo != "" && pull.Number > 0 && !slices.Contains(owners[pull], i) {
				owners[pull] = append(owners[pull], i)
			}
		}
	}
	if hasImplement {
		limit, err := firstRunLimit(ctx, q, viewer, project, asOf)
		if err != nil {
			return signs, err
		}
		for i, hours := range firstHours {
			if limit != nil && hours > *limit {
				signs[i].SlowFirstRunHours = &hours
			}
		}
	}
	if len(owners) == 0 {
		return signs, nil
	}
	pulls := make([]delivery.PullRequestKey, 0, len(owners))
	for key := range owners {
		pulls = append(pulls, key)
	}
	large, err := readLargePullSigns(ctx, q, viewer, asOf, pulls)
	if err != nil {
		return signs, fmt.Errorf("read large pull requests: %w", err)
	}
	for _, pull := range large {
		for _, i := range owners[delivery.PullRequestKey{Repo: pull.Repo, Number: pull.Number}] {
			signs[i].LargePulls = append(signs[i].LargePulls, pull)
		}
	}
	return signs, nil
}

func firstImplementHours(asOf time.Time, firstCheck *time.Time, runs []TaskSignRun) float64 {
	cutoff := asOf
	if firstCheck != nil && firstCheck.Before(cutoff) {
		cutoff = *firstCheck
	}
	var elapsed int64
	for _, run := range runs {
		if run.Role == "implement" && run.StartedAt != nil && (run.EndedAt != nil || run.Result == "") {
			end := min(cutoff.UnixMicro(), cmp.Or(run.EndedAt, &cutoff).UnixMicro())
			elapsed += max(0, end-run.StartedAt.UnixMicro())
		}
	}
	return float64(elapsed) / float64(time.Hour.Microseconds())
}

func readLargePullSigns(ctx context.Context, q store.Queryer, viewer model.Viewer, asOf time.Time, pulls []delivery.PullRequestKey) (signs []LargePullSign, err error) {
	repos, numbers := make([]string, len(pulls)), make([]int, len(pulls))
	for i, pull := range pulls {
		repos[i], numbers[i] = pull.Repo, pull.Number
	}
	all := access.SeesEveryRow(viewer)
	statement := largePullSignsSQL
	args := []any{repos, numbers, delivery.PullSizeHistory, minimumPullSizeSamples, largePullRatio, asOf.Add(-delivery.PullSizeHistoryAge), asOf}
	if !all {
		statement = visibleLargePullSignsSQL
		args = append(args, access.VisibilityArgument(viewer))
	}
	read := func(q store.Queryer) error {
		rows, err := q.Query(ctx, statement, args...)
		if err != nil {
			return err
		}
		signs, err = pgx.CollectRows(rows, pgx.RowToStructByPos[LargePullSign])
		return err
	}
	if all {
		err = read(q)
	} else {
		err = store.AsOwnerIn(ctx, q, store.OwnerFiltersTimelinePulls, read)
	}
	return signs, err
}

var pullSignProjectSightSQL = `
	, project_sight as materialized (
		select p.key, p.default_repo,
			` + access.ProjectClause("p.key", "$8") + ` as issue_visible,
			(` + access.ViewerFlag("$8", "open") + ` and p.visibility is not distinct from 'public') as open_repository
		from projects p
	), hidden_repositories as materialized (
		select w.repo from (select distinct repo from requested) w
		cross join lateral (
			select key from project_sight where default_repo = w.repo
			union all
			select project_key from issues where repo is not null and lower(repo) = w.repo and project_key is not null
		) placement
		left join project_sight p on p.key = placement.key
		group by w.repo having not bool_or(coalesce(p.issue_visible or p.open_repository, true))
	)`

var (
	largePullSignsSQL        = largePullSignsStatement(false)
	visibleLargePullSignsSQL = largePullSignsStatement(true)
)

const pullSizeMergeRange = `p.merged_at between $6::timestamptz and $7::timestamptz`

func largePullSignsStatement(restricted bool) string {
	history := delivery.PullSizeWindowSQL("s.repo", "s.repository_id", "$3", pullSizeMergeRange)
	var projects, repositories, hiddenOpen, openSight string
	if restricted {
		projects = pullSignProjectSightSQL
		repositories = ` and not exists (select from hidden_repositories r where r.repo = w.repo)`
		hiddenOpen = `, hidden_open as materialized (` + sightkit.PullHeadsHiddenSQL("open_heads") + `)`
		openSight = ` where not exists (select from hidden_open hidden where (hidden.repo, hidden.number) = (h.repo, h.number))`
		history = `
			with recent as materialized (` + delivery.PullSizeWindowSQL("s.repo", "s.repository_id", "", pullSizeMergeRange) + `),
			hidden_recent as materialized (` + sightkit.PullHeadsHiddenSQL("recent") + `)
			select p.* from recent p where not exists (select from hidden_recent hidden where (hidden.repo, hidden.number) = (p.repo, p.number))
			order by p.merged_at desc, p.number desc limit (select $3::bigint)`
	}
	return `
	with requested as materialized (
		select * from unnest($1::text[], $2::integer[]) as k(repo, number)
	)` + projects + `, open_heads as materialized (
		select w.repo, w.number, recent.product, coalesce(h.pull_repository_id, 0) as repository_id,
			h.issue_key, h.title, h.head_ref
		from requested w
		join lateral (
			select * from pull_request_heads
			where lower(repo) = w.repo and number = w.number
			limit 1
		) h on h.state = 'open'
		left join lateral (
			select product from (
				select (h.file_counts[1]::double precision + h.file_counts[2]) * h.file_counts[3] as product,
					h.file_counts_read_at as read_at
				where (h.file_counts_head_sha, h.file_counts_base_ref) = (h.head_sha, h.base_ref)
				union all
				select (f.additions::double precision + f.deletions) * f.changed_files, f.read_at
				from pull_request_window_files f where f.repo = w.repo and f.number = w.number
					and (f.head_sha, f.base_ref) = (h.head_sha, h.base_ref)
					and (h.pull_created_at is null or f.read_at >= h.pull_created_at)
			) observed where product is not null order by read_at desc nulls last limit 1
		) recent on true
		where (select true from pull_request_heads merged
			where merged.state = 'merged' and merged.pull_repository_id > 0 and merged.pull_request_id > 0
				and merged.pull_repository_id = h.pull_repository_id and merged.pull_request_id = h.pull_request_id
			limit 1) is not true` + repositories + `
	)` + hiddenOpen + `, sized as materialized (
		select h.* from open_heads h` + openSight + `
	), models as materialized (
		select s.repo, s.repository_id, percentile_cont(0.5) within group (order by product) as median,
			regr_slope(ln(hours), ln(product)) as slope
		from (select distinct repo, repository_id from sized where product > 0) s
		cross join lateral (
			select (d.additions::double precision + d.deletions) * d.changed_files as product,
				greatest(0.1, extract(epoch from d.merged_at - d.pull_created_at) / 3600)::double precision as hours
		from (` + history + `) d
		) history
		group by s.repo, s.repository_id having count(*) >= $4
	), ratios as (
		select s.repo, s.number, m.slope * ln(case when s.product > 0 then s.product / m.median end) as log_ratio
		from sized s join models m using (repo, repository_id) where s.product > 0 and m.slope > 0
	)
	select repo, number, exp(least(log_ratio, 700)) from ratios
	where log_ratio >= ln($5::double precision) order by repo, number`
}

type firstRunHistoryRow struct {
	Issue, Task, Kind, Role, RoleType string
	Started, Ended                    *time.Time
	Finished                          bool
	ID                                string
	Inputs                            []string
	Receipt                           *string
}

// WorkflowReportClockKey identifies a receipt of a run already admitted to timeline history.
type WorkflowReportClockKey struct {
	Issue, Run, Receipt string
}

// ReadWorkflowReportAcceptanceTimes reads the earliest visible acceptance of each matched receipt.
func ReadWorkflowReportAcceptanceTimes(ctx context.Context, q store.Queryer, keys []WorkflowReportClockKey) (map[string]time.Time, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	issues, runs, receipts := make([]string, len(keys)), make([]string, len(keys)), make([]string, len(keys))
	for i, key := range keys {
		issues[i], runs[i], receipts[i] = key.Issue, key.Run, key.Receipt
	}
	var ids []int64
	var matched []string
	err := store.AsOwnerIn(ctx, q, store.OwnerFindsTimelineReportEvents, func(owner store.Queryer) error {
		rows, err := owner.Query(ctx, firstRunAcceptanceEventsSQL, issues, runs, receipts)
		if err != nil {
			return err
		}
		var id int64
		var receipt string
		_, err = pgx.ForEachRow(rows, []any{&id, &receipt}, func() error {
			ids, matched = append(ids, id), append(matched, receipt)
			return nil
		})
		return err
	})
	if err != nil || len(ids) == 0 {
		return nil, err
	}
	rows, err := q.Query(ctx, firstRunAcceptanceTimesSQL, ids, matched)
	if err != nil {
		return nil, err
	}
	accepted := make(map[string]time.Time, len(ids))
	var date time.Time
	var receipt string
	_, err = pgx.ForEachRow(rows, []any{&receipt, &date}, func() error {
		accepted[receipt] = date
		return nil
	})
	return accepted, err
}

const firstRunAcceptanceEventsSQL = `
	select found.id, w.receipt
	from unnest($1::text[], $2::text[], $3::text[]) as w(issue, run, receipt)
	cross join lateral (
		select e.id from events e
		where e.issue_key = w.issue and e.type = 'workflow.report.accepted'
			and e.payload->>'receipt' = w.receipt and e.payload->>'run' = w.run
		offset 0
	) found`

const firstRunAcceptanceTimesSQL = `
	select w.receipt, min(visible.created_at)
	from unnest($1::bigint[], $2::text[]) as w(id, receipt)
	cross join lateral (
		select e.created_at from events e where e.id = w.id limit 1
	) visible
	group by w.receipt`

func firstRunLimit(ctx context.Context, q store.Queryer, viewer model.Viewer, project string, asOf time.Time) (*float64, error) {
	rows, err := q.Query(ctx, firstRunHistorySQL, finishedTaskWindowArgs(ctx, viewer, project, asOf)...)
	if err != nil {
		return nil, fmt.Errorf("read first implement history: %w", err)
	}
	history, err := pgx.CollectRows(rows, pgx.RowToStructByPos[firstRunHistoryRow])
	if err != nil {
		return nil, fmt.Errorf("read first implement history: %w", err)
	}
	var receipts []WorkflowReportClockKey
	for _, row := range history {
		if row.Receipt != nil && row.Finished && workflowstore.StepPhase(row.Kind, row.Role, row.RoleType) == "implement" {
			receipts = append(receipts, WorkflowReportClockKey{Issue: row.Issue, Run: row.ID, Receipt: *row.Receipt})
		}
	}
	accepted, err := ReadWorkflowReportAcceptanceTimes(ctx, q, receipts)
	if err != nil {
		return nil, fmt.Errorf("read visible comparison receipt times: %w", err)
	}
	type comparison struct {
		check taskChecks
		runs  []TaskSignRun
	}
	type linkedCheck struct {
		issue   string
		started *time.Time
		inputs  []string
	}
	tasks := make(map[[2]string]*comparison)
	attempts := make(map[[2]string]*comparison)
	var linked []linkedCheck
	for _, row := range history {
		var sample *comparison
		if row.Finished {
			key := [2]string{row.Issue, row.Task}
			sample = tasks[key]
			if sample == nil {
				sample = &comparison{}
				tasks[key] = sample
			}
			if row.ID != "" {
				attempts[[2]string{row.Issue, row.ID}] = sample
			}
		}
		switch workflowstore.StepPhase(row.Kind, row.Role, row.RoleType) {
		case "implement":
			if sample != nil && row.Started != nil {
				end := row.Ended
				if row.Receipt != nil {
					if date, exists := accepted[*row.Receipt]; exists {
						end = &date
					}
				}
				sample.runs = append(sample.runs, TaskSignRun{Role: "implement", StartedAt: row.Started, EndedAt: end})
			}
		case "test", "review":
			if len(row.Inputs) != 0 {
				linked = append(linked, linkedCheck{row.Issue, row.Started, row.Inputs})
			} else if sample != nil {
				sample.check.noteStart(row.Started)
			}
		}
	}
	for _, check := range linked {
		for _, input := range check.inputs {
			if sample := attempts[[2]string{check.issue, input}]; sample != nil {
				sample.check.noteStart(check.started)
			}
		}
	}
	var samples []float64
	for _, sample := range tasks {
		if sample.check.first == nil || slices.ContainsFunc(sample.runs, func(run TaskSignRun) bool {
			return run.StartedAt.Before(*sample.check.first) &&
				(run.EndedAt == nil || !run.EndedAt.After(*run.StartedAt) || run.EndedAt.After(asOf))
		}) {
			continue
		}
		if hours := firstImplementHours(asOf, sample.check.first, sample.runs); hours > 0 {
			samples = append(samples, hours)
		}
	}
	if len(samples) < minimumFirstRunSamples {
		return nil, nil
	}
	slices.Sort(samples)
	return &samples[(2*len(samples)+2)/3-1], nil
}

var firstRunHistorySQL = finishedTaskWindowSQL + `, selected_attempts as materialized (
		select c.issue, w.id
		from selected c
		cross join lateral (
			select a.id from workflow_task_attempts a
			where a.issue_key = c.issue and split_part(a.issue_key, '-', 1) = $1 and a.task_id = c.task
				and ` + finishedTaskNativeVisible + `
				and exists (select from workflow_task_slots s
					where (s.issue_key, s.task_key) = (a.issue_key, a.task_key)
						and split_part(s.issue_key, '-', 1) = $1 and not s.cancelled)
			offset 0
		) w
	), native_keys as (
		select issue, id, true as finished from selected_attempts
		union all
		select distinct w.issue, linked.attempt, false
		from selected_attempts w cross join lateral (
			select l.attempt from workflow_task_attempt_inputs l
			where l.issue_key = w.issue and l.input_attempt = w.id and l.attests
			offset 0
		) linked
		where not exists (select from selected_attempts work where (work.issue, work.id) = (w.issue, linked.attempt))
	)
		select c.issue, c.task, coalesce(p.kind, ''), coalesce(p.role, ''), coalesce(p.role_type, ''),
			p.started, coalesce(p.ended, native.ended), true, p.id, array[]::text[], native.receipt
		from selected c
		cross join lateral (
			select o.id, n.attributes->>'kind' as kind, n.attributes->>'role' as role, n.attributes->>'type' as role_type,
				nullif(n.attributes->>'started_at', '')::timestamptz as started,
				nullif(n.attributes->>'ended_at', '')::timestamptz as ended,
				coalesce(n.attributes->>'ended_at', '') = '' and coalesce(n.attributes->>'result', '') = '' as open
			from workflow_step_order o ` + finishedTaskPositionalSight + `
				and (o.issue, o.task) = (c.issue, c.task) and split_part(o.issue, '-', 1) = $1
			offset 0
		) p
		left join lateral (
			select l.ended_at as ended, r.id::text as receipt
			from workflow_task_attempts a
			` + finishedTaskNativeLaunch + `
			where p.open and a.issue_key = c.issue and a.id = ` + store.CastableUUID("p.id") + `
				and split_part(a.issue_key, '-', 1) = $1 and ` + finishedTaskNativeVisible + `
			offset 0
		) native on true
		union all
		select k.issue, c.task, c.kind, c.role, c.role_type, c.started, c.ended, k.finished, k.id::text,
			array(select link.input_attempt::text from workflow_task_attempt_inputs link
				where link.issue_key = k.issue and link.attempt = k.id and link.attests), c.receipt
		from native_keys k
		cross join lateral (
			select a.task_id as task, l.kind, coalesce(a.task->>'role', '') as role,
				coalesce(nullif(a.task->'launch_role_types'->>(l.launch::text), ''), a.task->>'type', '') as role_type,
				a.started_at as started, l.ended_at as ended, r.id::text as receipt
			from workflow_task_attempts a
			` + finishedTaskNativeLaunch + `
			where (a.issue_key, a.id) = (k.issue, k.id) and split_part(a.issue_key, '-', 1) = $1
				and ` + finishedTaskNativeSight + `
				and exists (select from workflow_task_slots s
					where (s.issue_key, s.task_key) = (a.issue_key, a.task_key)
						and split_part(s.issue_key, '-', 1) = $1 and not s.cancelled)
			offset 0
		) c`
