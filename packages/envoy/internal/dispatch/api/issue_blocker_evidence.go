package api

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type issueBlockerEvidence struct {
	CreatedAt           time.Time                `json:"created_at"`
	ReopenedAt          []time.Time              `json:"reopened_at" nullable:"false"`
	GenerationObserved  bool                     `json:"generation_observed"`
	GenerationClearedAt *time.Time               `json:"generation_cleared_at"`
	Generations         []issueBlockerGeneration `json:"generations" nullable:"false"`
	Plans               []issueBlockerPlan       `json:"plans" nullable:"false"`
	Merges              []issueBlockerMerge      `json:"merges" nullable:"false"`
	PullRequests        []issueBlockerPull       `json:"pull_requests" nullable:"false"`
	Dependents          []issueBlockerDependent  `json:"dependents" nullable:"false"`
}

type issueBlockerGeneration struct {
	Generation int64     `json:"generation"`
	StartedAt  time.Time `json:"started_at"`
}

type issueBlockerPlan struct {
	Generation int64              `json:"generation"`
	MadeAt     time.Time          `json:"made_at"`
	Tasks      []issueBlockerTask `json:"tasks" nullable:"false"`
}

type issueBlockerTask struct {
	ID    string    `json:"id"`
	Needs *[]string `json:"needs"`
}

type issueBlockerMerge struct {
	Generation int64     `json:"generation"`
	Task       string    `json:"task"`
	Repo       string    `json:"repo"`
	Number     int       `json:"number"`
	StartedAt  time.Time `json:"started_at"`
}

type issueBlockerPull struct {
	Repo   string `json:"repo"`
	Number int    `json:"number"`
}

type issueBlockerDependent struct {
	Key      string    `json:"key"`
	LinkedAt time.Time `json:"linked_at"`
}

var issueBlockerReopens = `
	select created_at from (
		select seq, created_at, payload->>'status' as status,
			lag(payload->>'status') over (order by seq) as previous_status
		from events
		where issue_key = $1 and seq <= $2 and type in ` + asof.IssueStateList() + `
	) states
	where previous_status = 'done' and status <> 'done'
	order by seq`

func (s *server) readIssueBlockerEvidence(ctx context.Context, key string, lastSeq int, createdAt time.Time) (*issueBlockerEvidence, error) {
	ctx, pool, viewer, err := s.beginItemRead(ctx)
	if err != nil {
		return nil, err
	}
	defer pool.Rollback(ctx)
	rows, err := pool.Query(ctx, issueBlockerReopens, key, lastSeq)
	if err != nil {
		return nil, err
	}
	reopened, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
	if err != nil {
		return nil, err
	}

	plansByIssue, err := workflowstore.IssuesPlans(ctx, pool, []string{key})
	if err != nil {
		return nil, err
	}
	versions := plansByIssue[key].Versions
	plans := make([]issueBlockerPlan, len(versions))
	for i, version := range versions {
		tasks := make([]issueBlockerTask, len(version.Plan.Tasks))
		for j, task := range version.Plan.Tasks {
			tasks[j] = issueBlockerTask{ID: task.ID, Needs: task.Needs}
		}
		plans[i] = issueBlockerPlan{Generation: version.Plan.Generation, MadeAt: version.Made, Tasks: tasks}
	}

	steps, err := workflowstore.IssueSteps(ctx, pool, key)
	if err != nil {
		return nil, err
	}
	rows, err = pool.Query(ctx, `
		select observed.value::bigint, min(observed.observed_at),
			coalesce(newest.value = observed.value, false),
			case when newest.value = 'null'::jsonb then newest.observed_at end
		from issues i join legion_observations observed
			on observed.project = i.project_key and observed.issue_key = i.key
		left join legion_current newest
			on newest.project = i.project_key and newest.issue_key = i.key and newest.field = $2
		where i.key = $1 and observed.field = $2 and observed.value <> 'null'::jsonb
		group by observed.value, newest.value, newest.observed_at`, key, legion.FieldGeneration)
	if err != nil {
		return nil, err
	}
	byGeneration := make(map[int64]time.Time)
	var generationObserved, current bool
	var generation int64
	var startedAt time.Time
	var clearedAt pgtype.Timestamptz
	_, err = pgx.ForEachRow(rows, []any{&generation, &startedAt, &current, &clearedAt}, func() error {
		byGeneration[generation] = startedAt
		generationObserved = generationObserved || current
		return nil
	})
	if err != nil {
		return nil, err
	}
	var generationClearedAt *time.Time
	if clearedAt.Valid {
		at := clearedAt.Time.UTC()
		generationClearedAt = &at
	}
	merges := []issueBlockerMerge{}
	for _, step := range steps {
		if step.StartedAt == nil {
			continue
		}
		startedAt := step.StartedAt.UTC()
		if first, ok := byGeneration[step.Generation]; !ok || startedAt.Before(first) {
			byGeneration[step.Generation] = startedAt
		}
		if step.Kind == workflowstore.StepKindMerge && step.PullRequest != nil {
			merges = append(merges, issueBlockerMerge{
				Generation: step.Generation, Task: step.Task, Repo: step.PullRequest.Repo,
				Number: step.PullRequest.Number, StartedAt: startedAt,
			})
		}
	}
	generations := make([]issueBlockerGeneration, 0, len(byGeneration))
	for generation, startedAt := range byGeneration {
		generations = append(generations, issueBlockerGeneration{Generation: generation, StartedAt: startedAt.UTC()})
	}
	slices.SortFunc(generations, func(a, b issueBlockerGeneration) int {
		return cmp.Compare(a.Generation, b.Generation)
	})

	requests, err := s.deps.Attributor.BlockerEvidencePulls(ctx, pool, key)
	if err != nil {
		return nil, err
	}
	candidates := slices.Clone(requests)
	for _, merge := range merges {
		candidates = append(candidates, delivery.PullRequestKey{Repo: merge.Repo, Number: merge.Number})
	}
	uses, err := s.readPullRequestItemUses(ctx, pool, viewer, candidates)
	if err != nil {
		return nil, err
	}
	denied := make(map[delivery.PullRequestKey]bool, len(candidates))
	for i, candidate := range candidates {
		denied[delivery.PullRequestKey{Repo: refs.RepoKey(candidate.Repo), Number: candidate.Number}] = uses[i].Hidden || uses[i].UnobservedKind
	}
	pulls := make([]issueBlockerPull, 0, len(requests))
	for _, pull := range requests {
		if !denied[delivery.PullRequestKey{Repo: refs.RepoKey(pull.Repo), Number: pull.Number}] {
			pulls = append(pulls, issueBlockerPull(pull))
		}
	}
	merges = slices.DeleteFunc(merges, func(merge issueBlockerMerge) bool {
		return denied[delivery.PullRequestKey{Repo: refs.RepoKey(merge.Repo), Number: merge.Number}]
	})

	rows, err = pool.Query(ctx, `
		select issue_key, created_at from issue_links
		where kind = 'blocked_by' and target_key = $1 order by issue_key`, key)
	if err != nil {
		return nil, err
	}
	dependents, err := pgx.CollectRows(rows, pgx.RowToStructByPos[issueBlockerDependent])
	if err != nil {
		return nil, err
	}
	return &issueBlockerEvidence{
		CreatedAt: createdAt, ReopenedAt: reopened, GenerationObserved: generationObserved,
		GenerationClearedAt: generationClearedAt,
		Generations:         generations, Plans: plans, Merges: merges, PullRequests: pulls, Dependents: dependents,
	}, nil
}
