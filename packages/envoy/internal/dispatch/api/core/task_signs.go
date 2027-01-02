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
	SentBack          int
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

// ReadIssueTaskSigns returns one entry per task in input order, within the caller's read snapshot.
// A failed check read returns nil. After any later error, only SentBack is valid.
func ReadIssueTaskSigns(ctx context.Context, q store.Queryer, viewer model.Viewer, project, issue string, asOf time.Time, tasks []TaskForSigns) ([]TaskSigns, error) {
	facts, err := ReadIssueTaskSignFacts(ctx, q, issue, tasks)
	if err != nil {
		return nil, err
	}
	return ReadIssueTaskSignModels(ctx, q, viewer, project, asOf, tasks, facts)
}

// ReadIssueTaskSignModels compares tasks against repository and project history using their check facts.
func ReadIssueTaskSignModels(ctx context.Context, q store.Queryer, viewer model.Viewer, project string, asOf time.Time, tasks []TaskForSigns, facts TaskSignFacts) ([]TaskSigns, error) {
	signs := make([]TaskSigns, len(tasks))
	firstHours := make([]float64, len(tasks))
	var hasImplement bool
	owners := make(map[delivery.PullRequestKey][]int)
	for i, task := range tasks {
		signs[i].SentBack = facts.SentBack(i)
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
	repos, numbers, visibleRepos, err := signPullsOf(ctx, q, viewer, pulls)
	if err != nil || len(visibleRepos) == 0 {
		return signs, err
	}
	rows, err := q.Query(ctx, largePullSignsSQL, repos, numbers, visibleRepos,
		delivery.PullSizeHistory, minimumPullSizeSamples, largePullRatio)
	if err != nil {
		return signs, fmt.Errorf("read large pull requests: %w", err)
	}
	var large LargePullSign
	if _, err := pgx.ForEachRow(rows, []any{&large.Repo, &large.Number, &large.Ratio}, func() error {
		for _, i := range owners[delivery.PullRequestKey{Repo: large.Repo, Number: large.Number}] {
			signs[i].LargePulls = append(signs[i].LargePulls, large)
		}
		return nil
	}); err != nil {
		return signs, fmt.Errorf("read large pull requests: %w", err)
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

func signPullsOf(ctx context.Context, q store.Queryer, viewer model.Viewer, pulls []delivery.PullRequestKey) (repos []string, numbers []int, visible []string, err error) {
	all := access.SeesEveryRow(viewer)
	read := func(q store.Queryer) error {
		sights, err := PullRequestSights(ctx, q, viewer, pulls)
		if err != nil {
			return err
		}
		for _, pull := range pulls {
			if !sights[pull].Hidden {
				repos, numbers = append(repos, pull.Repo), append(numbers, pull.Number)
			}
		}
		if all || len(repos) == 0 {
			visible = repos
			return nil
		}
		rows, err := q.Query(ctx, visibleSignRepositoriesSQL, repos, access.VisibilityArgument(viewer))
		if err != nil {
			return err
		}
		visible, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}
	if all {
		err = read(q)
	} else {
		err = store.AsOwnerIn(ctx, q, store.OwnerFiltersTimelinePulls, read)
	}
	if err != nil {
		return nil, nil, nil, fmt.Errorf("read pull request visibility for issue timeline: %w", err)
	}
	return repos, numbers, visible, nil
}

const signRepositoryProjects = `
	select key from projects where default_repo = w.repo
	union all
	select project_key from issues where repo is not null and lower(repo) = w.repo and project_key is not null`

var visibleSignRepositoriesSQL = `
	select w.repo from (select distinct unnest($1::text[]) as repo) w
	where not exists (` + signRepositoryProjects + `)
		or exists (select from (` + signRepositoryProjects + `) p
			where not ` + access.HiddenProjectClause("p.key", "$2") + `)`

var largePullSignsSQL = `
	with wanted as materialized (
		select * from unnest($1::text[], $2::integer[]) as k(repo, number) where repo = any($3::text[])
	), sized as materialized (
		select w.repo, w.number, recent.product, coalesce(h.pull_repository_id, 0) as repository_id
		from wanted w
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
			limit 1) is not true
	), models as materialized (
		select s.repo, s.repository_id, percentile_cont(0.5) within group (order by product) as median,
			regr_slope(ln(hours), ln(product)) as slope
		from (select distinct repo, repository_id from sized where product > 0) s
		cross join lateral (
			select (d.additions::double precision + d.deletions) * d.changed_files as product,
				greatest(0.1, extract(epoch from d.merged_at - d.created_at) / 3600)::double precision as hours
		from (` + delivery.PullSizeWindowSQL("s.repo", "s.repository_id", "$4") + `) d
		) history
		group by s.repo, s.repository_id having count(*) >= $5
	), ratios as (
		select s.repo, s.number, m.slope * ln(case when s.product > 0 then s.product / m.median end) as log_ratio
		from sized s join models m using (repo, repository_id) where s.product > 0 and m.slope > 0
	)
	select repo, number, exp(least(log_ratio, 700)) from ratios
	where log_ratio >= ln($6::double precision) order by repo, number`

func firstRunLimit(ctx context.Context, q store.Queryer, viewer model.Viewer, project string, asOf time.Time) (*float64, error) {
	rows, err := q.Query(ctx, firstRunHistorySQL, finishedTaskWindowArgs(ctx, viewer, project, asOf)...)
	if err != nil {
		return nil, fmt.Errorf("read first implement history: %w", err)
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
	var issue, task, id, kind, role, roleType string
	var finished bool
	var start, end *time.Time
	var inputs []string
	if _, err := pgx.ForEachRow(rows, []any{&issue, &task, &kind, &role, &roleType, &start, &end, &finished, &id, &inputs}, func() error {
		var sample *comparison
		if finished {
			key := [2]string{issue, task}
			sample = tasks[key]
			if sample == nil {
				sample = &comparison{}
				tasks[key] = sample
			}
			if id != "" {
				attempts[[2]string{issue, id}] = sample
			}
		}
		switch workflowstore.StepPhase(kind, role, roleType) {
		case "implement":
			if sample != nil && start != nil {
				sample.runs = append(sample.runs, TaskSignRun{Role: "implement", StartedAt: start, EndedAt: end})
			}
		case "test", "review":
			if len(inputs) != 0 {
				linked = append(linked, linkedCheck{issue, start, inputs})
			} else if sample != nil {
				sample.check.noteStart(start)
			}
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read first implement history: %w", err)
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
			p.started, p.ended, true, p.id, array[]::text[]
		from selected c
		cross join lateral (
			select o.id, n.attributes->>'kind' as kind, n.attributes->>'role' as role, n.attributes->>'type' as role_type,
				nullif(n.attributes->>'started_at', '')::timestamptz as started,
				nullif(n.attributes->>'ended_at', '')::timestamptz as ended
			from workflow_step_order o ` + finishedTaskPositionalSight + `
				and (o.issue, o.task) = (c.issue, c.task) and split_part(o.issue, '-', 1) = $1
			offset 0
		) p
		union all
		select k.issue, c.task, c.kind, c.role, c.role_type, c.started, c.ended, k.finished, k.id::text,
			array(select link.input_attempt::text from workflow_task_attempt_inputs link
				where link.issue_key = k.issue and link.attempt = k.id and link.attests)
		from native_keys k
		cross join lateral (
			select a.task_id as task, l.kind, coalesce(a.task->>'role', '') as role,
				coalesce(nullif(a.task->'launch_role_types'->>(l.launch::text), ''), a.task->>'type', '') as role_type,
				a.started_at as started, coalesce(accepted.at, l.ended_at) as ended
			from workflow_task_attempts a
			` + finishedTaskNativeLaunch + `
			left join lateral (
				select min(e.created_at) as at from events e
				where r.id is not null and e.issue_key = a.issue_key and e.type = 'workflow.report.accepted'
					and e.payload->>'receipt' = r.id::text and e.payload->>'run' = a.id::text
			) accepted on true
			where (a.issue_key, a.id) = (k.issue, k.id) and split_part(a.issue_key, '-', 1) = $1
				and ` + finishedTaskNativeSight + `
				and exists (select from workflow_task_slots s
					where (s.issue_key, s.task_key) = (a.issue_key, a.task_key)
						and split_part(s.issue_key, '-', 1) = $1 and not s.cancelled)
			offset 0
		) c`
