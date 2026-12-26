package record

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/treelock"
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
	rows, err := tx.Query(ctx, `select `+goalCheckColumns+` from goal_checks where project = $1`, project)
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

const GoalNoticeEndedMessage = "goal check: a waiting goal-check notice ended because its goal ended"

type EndedGoalNotice struct {
	Row            int64
	Issue, Opening string
}

func (s *Postgres) EndGoalCheck(ctx context.Context, tx pgx.Tx, issue string) ([]EndedGoalNotice, error) {
	return endGoalChecks(ctx, tx, `issue = $1`, issue)
}

func (s *Postgres) EndGoalChecksOfProject(ctx context.Context, tx pgx.Tx, project string) ([]EndedGoalNotice, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	return endGoalChecks(ctx, tx, `project = $1`, project)
}

func endGoalChecks(ctx context.Context, tx pgx.Tx, scope, key string) ([]EndedGoalNotice, error) {
	rows, err := tx.Query(ctx, `delete from goal_checks where `+scope+` returning issue, opening`, key)
	if err != nil {
		return nil, fmt.Errorf("end the goals of %s: %w", key, err)
	}
	var issues, openings []string
	var issue, opening string
	if _, err := pgx.ForEachRow(rows, []any{&issue, &opening}, func() error {
		issues = append(issues, issue)
		openings = append(openings, opening)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the ended goals of %s: %w", key, err)
	}
	if len(issues) == 0 {
		return nil, nil
	}
	readNotices := func(keys []int64) ([]EndedGoalNotice, error) {
		rows, err := tx.Query(ctx, `select outbox.id, outbox.issue, ended.opening
			from outbox, unnest($1::text[], $2::text[]) ended(issue, opening)
			where outbox.issue = ended.issue and `+goalCheckNoticeRow+`
				and outbox.payload->'goalCheck'->>'opening' = ended.opening
				and ($3::bigint[] is null or `+noticeLogicalID+` = any($3))
			order by outbox.id`, issues, openings, keys)
		if err != nil {
			return nil, fmt.Errorf("read the notices of the ended goals of %s: %w", key, err)
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (EndedGoalNotice, error) {
			var notice EndedGoalNotice
			err := row.Scan(&notice.Row, &notice.Issue, &notice.Opening)
			return notice, err
		})
	}
	notices, err := readNotices(nil)
	if err != nil {
		return nil, err
	}
	if len(notices) > 0 {
		ids := make([]int64, len(notices))
		for i, notice := range notices {
			ids[i] = notice.Row
		}
		keys, err := noticeKeysOfRows(ctx, tx, ids)
		if err != nil {
			return nil, err
		}
		for _, logical := range keys {
			if err := LockNoticeSend(ctx, tx, logical); err != nil {
				return nil, err
			}
		}
		notices, err = readNotices(keys)
		if err != nil {
			return nil, err
		}
		ids = make([]int64, len(notices))
		for i, notice := range notices {
			ids[i] = notice.Row
		}
		keys, err = noticeKeysOfRows(ctx, tx, ids)
		if err != nil {
			return nil, err
		}
		now := time.Now().UTC()
		for _, logical := range keys {
			if err := EndNoticeSend(ctx, tx, logical, now); err != nil {
				return nil, err
			}
		}
	}
	if _, err := tx.Exec(ctx, `delete from outbox using unnest($1::text[], $2::text[]) ended(issue, opening)
		where outbox.issue = ended.issue and outbox.kind = 'goal_check_due'
			and outbox.payload->>'opening' = ended.opening
			and (outbox.lease_until is null or outbox.lease_until <= now())`, issues, openings); err != nil {
		return nil, fmt.Errorf("drop the timers of the ended goals of %s: %w", key, err)
	}
	return notices, nil
}

const goalCheckNoticeRow = `outbox.kind = 'notice' and outbox.payload->>'kind' = 'goal-check'`

func (s *Postgres) GoalCheckNoticePending(ctx context.Context, tx pgx.Tx, issue, opening string, except int64) (bool, error) {
	var pending bool
	err := tx.QueryRow(ctx, `select exists (
		select 1 from outbox where issue = $1 and `+goalCheckNoticeRow+` and payload->'goalCheck'->>'opening' = $2 and id <> $3
			and not exists (select 1 from processed_events where source = $4
				and event_id = $5 || coalesce((outbox.payload->>'resend_of')::bigint, outbox.id))
	)`, issue, opening, except, NoticeEndedSource, outboxKeyPrefix).Scan(&pending)
	if err != nil {
		return false, fmt.Errorf("read pending goal check of %s: %w", issue, err)
	}
	return pending, nil
}
