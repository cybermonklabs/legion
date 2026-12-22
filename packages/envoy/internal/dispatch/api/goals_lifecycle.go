package api

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *server) maybeEndItemGoal(ctx context.Context, tx pgx.Tx, issue string, managed bool, items []docs.OwnerItem) (*model.Event, error) {
	if managed {
		return nil, nil
	}
	goal, err := readActiveGoal(ctx, tx, issue)
	if err != nil || goal == nil {
		return nil, err
	}
	return s.endGoalIfItemsClosed(ctx, tx, goal, items)
}

func (s *server) endGoalIfItemsClosed(ctx context.Context, tx pgx.Tx, goal *model.Goal, items []docs.OwnerItem) (*model.Event, error) {
	if len(items) == 0 {
		return nil, nil
	}
	for _, item := range items {
		if item.State != docs.OwnerItemDone && item.State != docs.OwnerItemDropped {
			return nil, nil
		}
	}
	at, open := goalTime(s), []string{}
	if err := endGoalRow(ctx, tx, goal, goalItemsClosed, at, open); err != nil {
		return nil, err
	}
	appended, err := s.appendEvent(ctx, tx, endedGoalEvent(goal, at, goalItemsClosed, open))
	return &appended, err
}

func (s *server) prepareArchitectGoal(ctx context.Context, tx pgx.Tx, issue string, by model.Actor, regrant bool) (*model.Event, error) {
	managed, err := store.IsLegionManaged(ctx, tx, issue)
	if err != nil || !managed {
		return nil, err
	}
	var status string
	if err := tx.QueryRow(ctx, `select status from issues where key = $1`, issue).Scan(&status); err != nil {
		return nil, err
	}
	if status == "done" {
		return nil, nil
	}
	architect, err := goalArchitect(ctx, tx, issue)
	if err != nil || (architect == nil && !regrant) {
		return nil, err
	}
	last, err := readLatestGoal(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	if architect == nil && last == nil {
		return nil, nil
	}
	holder := model.GoalHolder{Kind: goalArchitectHolder, SessionID: architect}
	if !regrant && last != nil && last.EndedAt == nil && last.Holder.Kind == goalSessionHolder {
		ev, err := s.moveGoal(ctx, tx, last, holder, by)
		return &ev, err
	}
	// A reopen can grant the role before the daemon publishes its next holder. An ordinary
	// publication cannot revive a goal that a person explicitly stopped.
	if last != nil && (last.EndedAt == nil || (!regrant && deref(last.EndReason) == goalPersonStopped)) {
		return nil, nil
	}
	at := goalTime(s)
	goal, err := createGoalRow(ctx, tx, issue, holder, by, at)
	if err != nil {
		return nil, err
	}
	ev := startedGoalEvent(goal, at)
	return &ev, nil
}

func (s *server) grantArchitectGoalOnRepeatedSet(ctx context.Context, issue string, actor model.Actor) error {
	var mayNeedGoal bool
	if err := s.deps.Store.Pool.QueryRow(ctx, `
		select coalesce(
			(select holder_kind = 'session' from dispatch_goals where issue_key = $1 and ended_at is null),
			coalesce((select end_reason <> '`+goalPersonStopped+`' from dispatch_goals where issue_key = $1
				order by started_at desc, goal_id desc limit 1), true)
		)
	`, issue).Scan(&mayNeedGoal); err != nil || !mayNeedGoal {
		return err
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err := s.lockIssue(ctx, tx, issue); err != nil {
		return err
	}
	event, err := s.prepareArchitectGoal(ctx, tx, issue, actor, false)
	if err != nil || event == nil {
		return err
	}
	appended, err := s.appendEvent(ctx, tx, *event)
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.publish(ctx, appended)
	return nil
}

func (s *server) queueIssueGoalChange(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, before, after model.Issue, actor model.Actor) (*model.Event, error) {
	if before.Status == after.Status {
		return nil, nil
	}
	if before.Status == "done" {
		grant, err := s.prepareArchitectGoal(ctx, tx, after.Key, actor, true)
		if err != nil || grant == nil {
			return nil, err
		}
		return s.queueEvent(ledger, *grant)
	}
	if after.Status != "done" {
		return nil, nil
	}
	goal, err := readActiveGoal(ctx, tx, after.Key)
	if err != nil || goal == nil {
		return nil, err
	}
	items, err := goalItems(ctx, tx, after.Key)
	if err != nil {
		return nil, err
	}
	at, open := goalTime(s), openGoalItemIDs(items)
	if actor.Kind == "user" {
		if err := endGoalRow(ctx, tx, goal, goalPersonClosed, at, open); err != nil {
			return nil, err
		}
		return s.queueEvent(ledger, stoppedGoalEvent(goal, at, actor, open))
	}
	managed, err := store.IsLegionManaged(ctx, tx, after.Key)
	if err != nil || !managed {
		return nil, err
	}
	if err := endGoalRow(ctx, tx, goal, goalIssueDone, at, open); err != nil {
		return nil, err
	}
	return s.queueEvent(ledger, endedGoalEvent(goal, at, goalIssueDone, open))
}
