package record

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// TaskRetroKey identifies one task's retro, independent of how often the task reaches its merge.
// A run without plan rows uses plan.DefaultTask. Empty is reserved for unattributed legacy rows.
type TaskRetroKey struct {
	Issue      string
	Generation uint64
	Task       string
}

func (r RunRetro) Key() TaskRetroKey {
	return TaskRetroKey{Issue: r.Issue, Generation: r.Generation, Task: r.Task}
}

func (s *Postgres) MarkTaskRetroStarted(ctx context.Context, tx pgx.Tx, key TaskRetroKey, at time.Time) error {
	if key.Task == "" {
		return fmt.Errorf("mark retro of run %d of %s started: no task", key.Generation, key.Issue)
	}
	tag, err := tx.Exec(ctx, `insert into task_retros (issue, generation, task, tree, retro_started_at)
		select issue, generation, $3, tree, $4 from run_retros where issue = $1 and generation = $2
		on conflict (issue, generation, task) do update set retro_started_at = least(task_retros.retro_started_at, excluded.retro_started_at)`,
		key.Issue, int64(key.Generation), key.Task, at)
	if err != nil {
		return fmt.Errorf("mark the retro of task %s of %s run %d started: %w", key.Task, key.Issue, key.Generation, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("mark the retro of task %s of %s run %d started: the record holds no row of that run", key.Task, key.Issue, key.Generation)
	}
	return nil
}

func (s *Postgres) OpenTaskRetro(ctx context.Context, tx pgx.Tx, key TaskRetroKey, tree string,
	openedAt, boundAt time.Time, agent claim.Token, entry int64) error {
	tag, err := tx.Exec(ctx, `update task_retros set tree = $4, opened_at = $5, bound_at = $6, agent = $7, entry = $8
		where issue = $1 and generation = $2 and task = $3 and opened_at is null`,
		key.Issue, int64(key.Generation), key.Task, tree, openedAt, boundAt, string(agent), entry)
	if err != nil {
		return fmt.Errorf("open the retro of task %s of %s run %d: %w", key.Task, key.Issue, key.Generation, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("open the retro of task %s of %s run %d: the record holds no start, or the retro opened already", key.Task, key.Issue, key.Generation)
	}
	return nil
}

func (s *Postgres) EndTaskRetro(ctx context.Context, tx pgx.Tx, key TaskRetroKey,
	endedAt time.Time, outcome RetroOutcome, cause RetroEndCause) (RunRetro, bool, error) {
	row, err := scanTaskRetro(tx.QueryRow(ctx, `update task_retros set ended_at = $4, outcome = $5, ended_by = $6
		where issue = $1 and generation = $2 and task = $3 and opened_at is not null and ended_at is null returning `+taskRetroColumns,
		key.Issue, int64(key.Generation), key.Task, endedAt, string(outcome), string(cause)))
	if errors.Is(err, pgx.ErrNoRows) {
		return RunRetro{}, false, nil
	}
	if err != nil {
		return RunRetro{}, false, fmt.Errorf("end the retro of task %s of %s run %d: %w", key.Task, key.Issue, key.Generation, err)
	}
	return row, true, nil
}

func (s *Postgres) DropTaskRetroQueued(ctx context.Context, tx pgx.Tx, key TaskRetroKey) error {
	if _, err := tx.Exec(ctx, `delete from outbox where issue = $1 and (
		(kind = 'retro_bound' and payload->>'generation' = $2 and coalesce(payload->>'task', '') = $3)
		or (kind = 'supervise' and payload->>'op' = 'start' and payload->>'retroRun' = $2
		    and (payload->>'planTask' = $3 or ($3 = $4 and coalesce(payload->>'planTask', '') = '')))
	)`, key.Issue, fmt.Sprintf("%d", key.Generation), key.Task, plan.DefaultTask); err != nil {
		return fmt.Errorf("drop queued retro rows of task %s of %s run %d: %w", key.Task, key.Issue, key.Generation, err)
	}
	return nil
}

func (s *Postgres) RetroOfTask(ctx context.Context, tx pgx.Tx, key TaskRetroKey) (*RunRetro, error) {
	return oneTaskRetro(tx.QueryRow(ctx, `select `+taskRetroColumns+` from task_retros where issue = $1 and generation = $2 and task = $3`,
		key.Issue, int64(key.Generation), key.Task), fmt.Sprintf("read the retro of task %s of %s run %d", key.Task, key.Issue, key.Generation))
}

func (s *Postgres) RetrosOfRun(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]RunRetro, error) {
	return queryTaskRetros(ctx, tx, fmt.Sprintf("read the retros of %s run %d", issue, generation),
		`select `+taskRetroColumns+` from task_retros where issue = $1 and generation = $2 order by task`, issue, int64(generation))
}

func (s *Postgres) OpenTaskRetrosOfIssue(ctx context.Context, tx pgx.Tx, issue string) ([]RunRetro, error) {
	return queryTaskRetros(ctx, tx, fmt.Sprintf("read the open retros of %s", issue),
		`select `+taskRetroColumns+` from task_retros where issue = $1 and opened_at is not null and ended_at is null
		order by bound_at, generation, task`, issue)
}

// RetroOfAgent resolves a legacy serving marker only when one retro in that generation
// names the claim. Once the serving mark names a task, RetroOfTask is authoritative.
func (s *Postgres) RetroOfAgent(ctx context.Context, tx pgx.Tx, issue string, generation uint64, agent claim.Token) (*RunRetro, error) {
	if agent == "" {
		return nil, nil
	}
	return oneTaskRetro(tx.QueryRow(ctx, `with candidate as (
			select `+taskRetroColumns+` from task_retros where issue = $1 and generation = $2 and agent = $3
		)
		select `+taskRetroColumns+` from candidate where (select count(*) from candidate) = 1`,
		issue, int64(generation), string(agent)), fmt.Sprintf("read the retro served by %s of %s run %d", agent, issue, generation))
}

// TaskRetroHolds uses the retro's task standing, not the phase of a sibling.
func TaskRetroHolds(issue Issue, stored *StoredPlan, retro RunRetro) bool {
	if !InWorkflow(issue) {
		return true
	}
	if issue.Generation != retro.Generation {
		return false
	}
	if stored == nil {
		return retro.Task == plan.DefaultTask && RetroTaskHolds(issue, retro.Generation)
	}
	task, ok := stored.TaskOf(retro.Task)
	return ok && task.Place.Kind == PlaceMerge && (task.State.RunningOrHeld() || task.State == TaskDone)
}

// LatestRetroOfAgent reads the newest generation in which the claim worked a retro. An ambiguous
// generation returns no row; a caller that holds a precise task reads RetroOfTask instead.
func (s *Postgres) LatestRetroOfAgent(ctx context.Context, tx pgx.Tx, issue string, agent claim.Token) (*RunRetro, error) {
	return oneTaskRetro(tx.QueryRow(ctx, `with candidate as (
			select `+taskRetroColumns+` from task_retros where issue = $1 and agent = $2 and opened_at is not null
			and generation = (select max(generation) from task_retros where issue = $1 and agent = $2 and opened_at is not null)
		)
		select `+taskRetroColumns+` from candidate where (select count(*) from candidate) = 1`, issue, string(agent)),
		fmt.Sprintf("read the newest retro served by %s of %s", agent, issue))
}

const taskRetroColumns = `issue, generation, task, tree, retro_started_at, opened_at, bound_at, agent, entry, ended_at, outcome, ended_by`

func oneTaskRetro(row pgx.Row, describe string) (*RunRetro, error) {
	r, err := scanTaskRetro(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	return &r, nil
}

func queryTaskRetros(ctx context.Context, tx pgx.Tx, describe, query string, args ...any) ([]RunRetro, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (RunRetro, error) { return scanTaskRetro(row) })
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	return out, nil
}

func scanTaskRetro(row scanner) (RunRetro, error) {
	var r RunRetro
	var generation int64
	if err := row.Scan(&r.Issue, &generation, &r.Task, &r.Tree, &r.RetroStartedAt, &r.OpenedAt, &r.BoundAt,
		&r.Agent, &r.Entry, &r.EndedAt, &r.Outcome, &r.EndedBy); err != nil {
		return RunRetro{}, err
	}
	r.Generation = uint64(generation)
	inUTC(r.RetroStartedAt)
	inUTC(r.OpenedAt)
	inUTC(r.BoundAt)
	inUTC(r.EndedAt)
	return r, nil
}
