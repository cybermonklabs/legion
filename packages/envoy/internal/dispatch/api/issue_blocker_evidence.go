package api

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type issueBlockerEvidence struct {
	// CreatedAt provides the lower time bound when the issue has never reopened.
	CreatedAt time.Time `json:"created_at"`
	// ReopenedAt lists the moves out of done in event sequence order.
	ReopenedAt []time.Time `json:"reopened_at" nullable:"false"`
	// Plans includes prior versions of a generation, not just its newest plan.
	Plans        []issueBlockerPlan      `json:"plans" nullable:"false"`
	Merges       []issueBlockerMerge     `json:"merges" nullable:"false"`
	PullRequests []issueBlockerPull      `json:"pull_requests" nullable:"false"`
	Dependents   []issueBlockerDependent `json:"dependents" nullable:"false"`
}

type issueBlockerPlan struct {
	Generation int64 `json:"generation"`
	// MadeAt is when this version was written, not when the run's first version was written.
	MadeAt time.Time          `json:"made_at"`
	Tasks  []issueBlockerTask `json:"tasks" nullable:"false"`
}

type issueBlockerTask struct {
	ID string `json:"id"`
	// Needs is null when the writer did not record dependencies.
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
	Key string `json:"key"`
	// LinkedAt is when the current blocked_by link was made.
	LinkedAt time.Time `json:"linked_at"`
}

// The literal state list lets the planner use events_issue_state. The sequence cut
// excludes writes that commit after the issue row was read.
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
	pool := s.deps.Store.Pool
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
	merges := []issueBlockerMerge{}
	for _, step := range steps {
		if step.Kind == workflowstore.StepKindMerge && step.StartedAt != nil && step.PullRequest != nil {
			merges = append(merges, issueBlockerMerge{
				Generation: step.Generation, Task: step.Task, Repo: step.PullRequest.Repo,
				Number: step.PullRequest.Number, StartedAt: step.StartedAt.UTC(),
			})
		}
	}

	heads, err := s.deps.Attributor.HeadsAttributedTo(ctx, pool, key, delivery.HeadAnswers{})
	if err != nil {
		return nil, err
	}
	pulls := make([]issueBlockerPull, len(heads))
	for i, head := range heads {
		pulls[i] = issueBlockerPull{Repo: head.Repo, Number: head.Number}
	}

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
		CreatedAt: createdAt, ReopenedAt: reopened, Plans: plans, Merges: merges,
		PullRequests: pulls, Dependents: dependents,
	}, nil
}
