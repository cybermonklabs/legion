package record

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
)

type GoalCheck struct {
	Issue, Opening  string
	Generation      uint64
	OpenedAt, DueAt time.Time
}

const goalCheckColumns = `issue, opening, generation, opened_at, due_at`

func (s *Postgres) GoalCheckOf(ctx context.Context, tx pgx.Tx, issue string) (*GoalCheck, error) {
	var goal GoalCheck
	err := tx.QueryRow(ctx, `select `+goalCheckColumns+` from goal_checks where issue = $1
		and not exists (select 1 from project_pauses where project = goal_checks.project and ended_at is null)`, issue).
		Scan(&goal.Issue, &goal.Opening, &goal.Generation, &goal.OpenedAt, &goal.DueAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the goal of %s: %w", issue, err)
	}
	return &goal, nil
}

func (s *Postgres) GoalChecks(ctx context.Context, tx pgx.Tx, project string) (map[string]GoalCheck, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	return goalChecks(ctx, tx, "", project)
}

// GoalChecksOfIssue reads of one issue what GoalChecks reads of its project.
func (s *Postgres) GoalChecksOfIssue(ctx context.Context, tx pgx.Tx, project, issue string) (map[string]GoalCheck, error) {
	return goalChecks(ctx, tx, " and issue = $2", project, issue)
}

func goalChecks(ctx context.Context, tx pgx.Tx, of, project string, more ...any) (map[string]GoalCheck, error) {
	rows, err := tx.Query(ctx, `select `+goalCheckColumns+` from goal_checks where project = $1`+of, append([]any{project}, more...)...)
	if err != nil {
		return nil, fmt.Errorf("read the goals of %s: %w", project, err)
	}
	goals := make(map[string]GoalCheck)
	var goal GoalCheck
	if _, err := pgx.ForEachRow(rows, []any{&goal.Issue, &goal.Opening, &goal.Generation, &goal.OpenedAt, &goal.DueAt}, func() error {
		goals[goal.Issue] = goal
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the goals of %s: %w", project, err)
	}
	return goals, nil
}

func (s *Postgres) PutGoalCheck(ctx context.Context, tx pgx.Tx, goal GoalCheck) error {
	written, err := tx.Exec(ctx, `insert into goal_checks (issue, project, opening, generation, opened_at, due_at)
		select key, project, $2, $3, $4, $5 from issues where key = $1
		on conflict (issue) do update set due_at = excluded.due_at
		where (goal_checks.opening, goal_checks.generation, goal_checks.opened_at) =
			(excluded.opening, excluded.generation, excluded.opened_at)`, goal.Issue, goal.Opening, goal.Generation,
		goal.OpenedAt.Truncate(time.Microsecond), goal.DueAt.Truncate(time.Microsecond))
	if err != nil {
		return fmt.Errorf("put the goal of %s: %w", goal.Issue, err)
	}
	if written.RowsAffected() != 1 {
		return fmt.Errorf("put goal %s of %s: the issue is missing or has a different opening", goal.Opening, goal.Issue)
	}
	return nil
}

const GoalNoticeDroppedMessage = "goal check: a waiting goal-check notice was dropped because its goal ended"

type DroppedGoalNotice struct {
	Row            int64
	Issue, Opening string
}

func (s *Postgres) EndGoalCheck(ctx context.Context, tx pgx.Tx, issue string) ([]DroppedGoalNotice, error) {
	return endGoalChecks(ctx, tx, `issue = $1`, issue)
}

func (s *Postgres) EndGoalChecksOfProject(ctx context.Context, tx pgx.Tx, project string) ([]DroppedGoalNotice, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	return endGoalChecks(ctx, tx, `project = $1`, project)
}

func endGoalChecks(ctx context.Context, tx pgx.Tx, scope, key string) ([]DroppedGoalNotice, error) {
	rows, err := tx.Query(ctx, `with ended as (
		delete from goal_checks where `+scope+` returning issue, opening
	)
	delete from outbox using ended where outbox.issue = ended.issue
		and (outbox.lease_until is null or outbox.lease_until <= now())
		and ((outbox.kind = 'goal_check_due' and outbox.payload->>'opening' = ended.opening)
			or (`+goalCheckNoticeRow+` and outbox.payload->'goalCheck'->>'opening' = ended.opening))
	returning outbox.id, outbox.issue, ended.opening, outbox.kind = 'notice'`, key)
	if err != nil {
		return nil, fmt.Errorf("end the goals of %s: %w", key, err)
	}
	var dropped []DroppedGoalNotice
	var row DroppedGoalNotice
	var notice bool
	if _, err := pgx.ForEachRow(rows, []any{&row.Row, &row.Issue, &row.Opening, &notice}, func() error {
		if notice {
			dropped = append(dropped, row)
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("end the goals of %s: %w", key, err)
	}
	return dropped, nil
}

const goalCheckNoticeRow = `outbox.kind = 'notice' and outbox.payload->>'kind' = 'goal-check'`

func (s *Postgres) GoalCheckNoticePending(ctx context.Context, tx pgx.Tx, issue, opening string, except int64) (bool, error) {
	var pending bool
	err := tx.QueryRow(ctx, `select exists (
		select 1 from outbox where issue = $1 and `+goalCheckNoticeRow+` and payload->'goalCheck'->>'opening' = $2 and id <> $3
	)`, issue, opening, except).Scan(&pending)
	if err != nil {
		return false, fmt.Errorf("read pending goal check of %s: %w", issue, err)
	}
	return pending, nil
}
