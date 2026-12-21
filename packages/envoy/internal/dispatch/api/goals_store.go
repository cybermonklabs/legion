package api

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	goalSessionHolder   = "session"
	goalArchitectHolder = "architect_role"
	goalItemsClosed     = "items_closed"
	goalIssueDone       = "issue_done"
	goalPersonStopped   = "stopped"
	goalPersonClosed    = "issue_closed"
)

const goalColumns = `g.goal_id::text, g.issue_key, g.holder_kind,
	case when g.holder_kind = 'session' then g.holder_session else ar.session end,
	g.started_by, g.started_at, g.ended_at, g.end_reason, i.title,
	coalesce(plan.slug, 'plan-md'), approval.version`

var goalFrom = `from dispatch_goals g join issues i on i.key = g.issue_key
	left join issue_role_holders ar on ar.issue_key = g.issue_key and ar.role = 'architect'
	left join lateral (
		select a.slug from artifacts a where a.issue_key = g.issue_key and ` + aliasedPlanRole + `
		order by (a.role = 'plan') desc nulls last, a.created_at desc, a.id desc limit 1
	) plan on true
	left join lateral (
		select version from artifact_reviews
		where artifact_id = (select a.id from artifacts a where a.issue_key = g.issue_key and a.is_primary)
		and state = 'approved' order by ` + docs.ReviewOrder + ` limit 1
	) approval on true`

func scanGoal(row pgx.Row, extra ...any) (model.Goal, error) {
	var goal model.Goal
	var planSlug string
	fields := []any{&goal.ID, &goal.Issue, &goal.Holder.Kind, &goal.Holder.SessionID,
		&goal.StartedBy, &goal.StartedAt, &goal.EndedAt, &goal.EndReason, &goal.Objective.Title,
		&planSlug, &goal.Objective.Spec.Version}
	if err := row.Scan(append(fields, extra...)...); err != nil {
		return model.Goal{}, err
	}
	base := "dispatch://" + goal.Issue
	goal.Objective.Spec.Link = base + "/spec"
	if version := goal.Objective.Spec.Version; version != nil {
		goal.Objective.Spec.Link += "@v" + strconv.Itoa(*version)
	}
	goal.Objective.PlanLink = base + "/artifact/" + planSlug
	return goal, nil
}

func readActiveGoal(ctx context.Context, q store.Queryer, issue string) (*model.Goal, error) {
	return scanMaybeGoal(q.QueryRow(ctx, `select `+goalColumns+` `+goalFrom+` where g.issue_key = $1 and g.ended_at is null`, issue))
}

func readLatestGoal(ctx context.Context, q store.Queryer, issue string) (*model.Goal, error) {
	return scanMaybeGoal(q.QueryRow(ctx, `select `+goalColumns+` `+goalFrom+`
		where g.issue_key = $1 order by (g.ended_at is null) desc, g.started_at desc, g.goal_id desc limit 1`, issue))
}

func scanMaybeGoal(row pgx.Row) (*model.Goal, error) {
	goal, err := scanGoal(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the goal: %w", err)
	}
	return &goal, nil
}

func goalArchitect(ctx context.Context, q store.Queryer, issue string) (*string, error) {
	var session *string
	err := q.QueryRow(ctx, `select (select session from issue_role_holders where issue_key = $1 and role = 'architect')`, issue).Scan(&session)
	return session, err
}

func createGoalRow(ctx context.Context, tx pgx.Tx, issue string, holder model.GoalHolder, by model.Actor, at time.Time) (*model.Goal, error) {
	_, err := tx.Exec(ctx, `insert into dispatch_goals (issue_key, holder_kind, holder_session, started_by, started_at)
		values ($1, $2, $3, $4, $5)`, issue, holder.Kind, storedGoalSession(holder), by.Recorded(), at)
	if err != nil {
		return nil, goalAssignmentError(err)
	}
	return readActiveGoal(ctx, tx, issue)
}

func moveGoalRow(ctx context.Context, tx pgx.Tx, goal *model.Goal, to model.GoalHolder) error {
	_, err := tx.Exec(ctx, `update dispatch_goals set holder_kind = $2, holder_session = $3 where goal_id = $1`, goal.ID, to.Kind, storedGoalSession(to))
	if err != nil {
		return goalAssignmentError(err)
	}
	goal.Holder = to
	return nil
}

func storedGoalSession(holder model.GoalHolder) *string {
	if holder.Kind == goalSessionHolder {
		return holder.SessionID
	}
	return nil
}

func goalAssignmentError(err error) error {
	var conflict *pgconn.PgError
	if errors.As(err, &conflict) && conflict.ConstraintName == "dispatch_goals_active_session" {
		return errorf(apicode.GoalSessionBusy, "that session already holds a goal")
	}
	return fmt.Errorf("assign the goal: %w", err)
}

func openGoalItemIDs(items []docs.OwnerItem) []string {
	ids := []string{}
	for _, item := range items {
		if item.State == docs.OwnerItemOpen || item.State == docs.OwnerItemWaiting {
			ids = append(ids, item.ItemID)
		}
	}
	return ids
}

func goalItems(ctx context.Context, tx pgx.Tx, issue string) ([]docs.OwnerItem, error) {
	_, plans, err := selectedItemPlan(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	if _, err := docs.SyncOwnerItems(ctx, tx, issue, itemPlan(plans)); err != nil {
		return nil, err
	}
	return docs.ReadOwnerItems(ctx, tx, issue)
}

func endGoalRow(ctx context.Context, tx pgx.Tx, goal *model.Goal, reason string, at time.Time, open []string) error {
	_, err := tx.Exec(ctx, `update dispatch_goals set ended_at = $2, end_reason = $3, open_item_ids = $4 where goal_id = $1 and ended_at is null`, goal.ID, at, reason, open)
	if err != nil {
		return fmt.Errorf("end the goal: %w", err)
	}
	goal.EndedAt, goal.EndReason = &at, &reason
	return nil
}
