package workflow

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func goalOpen(issue record.Issue, specApproved bool) bool {
	return claim.IsTreeRoot(issue.Key, issue.Tree) && record.InWorkflow(issue) && issue.HandedOver && issue.WorkStart != nil && specApproved
}

func openingID(issue record.Issue, openedAt time.Time) string {
	return fmt.Sprintf("%s:%d:%d", issue.Key, issue.Generation, openedAt.UnixMicro())
}

func GoalCheckReason(root, planLink string) string {
	if planLink == "" {
		planLink = "the default task (no plan document)"
	}
	return fmt.Sprintf("Run the goal check of %s with skill://legion-goal-check: spec dispatch://%s/spec, plan %s, goal-check document dispatch://%s/artifact/goal-check-md.", root, root, planLink, root)
}

// GoalReconciler sees the final issue lifecycle of the fact, including changes made by admission.
type GoalReconciler struct{ Engine *Engine }

func (GoalReconciler) Apply(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
	return intake.Result{}, nil
}

func (GoalReconciler) OpenFact(ctx context.Context) context.Context { return ctx }

func (r GoalReconciler) SettleFact(ctx context.Context, tx pgx.Tx) error {
	e := r.Engine
	approvals, err := e.store.StandingSpecApprovals(ctx, tx, e.cfg.Project)
	if err != nil {
		return err
	}
	goals, err := e.store.GoalChecks(ctx, tx, e.cfg.Project)
	if err != nil {
		return err
	}
	if len(approvals) == 0 && len(goals) == 0 {
		return nil
	}
	issues, err := e.store.LiveIssues(ctx, tx, e.cfg.Project)
	if err != nil {
		return err
	}
	now := e.now().Truncate(time.Microsecond)
	for _, issue := range issues {
		if !goalOpen(issue, approvals[issue.Key] > 0) {
			continue
		}
		if _, open := goals[issue.Key]; open {
			// A next change can advance the generation without ending the goal.
			delete(goals, issue.Key)
			continue
		}
		goal := record.GoalCheck{Issue: issue.Key, Opening: openingID(issue, now), Generation: issue.Generation,
			OpenedAt: now, DueAt: now.Add(e.cfg.GoalCheckInterval).Truncate(time.Microsecond)}
		if err := e.armGoalCheck(ctx, tx, goal); err != nil {
			return err
		}
	}
	for issue := range goals {
		if err := e.store.EndGoalCheck(ctx, tx, issue); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) armGoalCheck(ctx context.Context, tx pgx.Tx, goal record.GoalCheck) error {
	if err := e.store.PutGoalCheck(ctx, tx, goal); err != nil {
		return err
	}
	return e.enqueueAt(ctx, tx, goal.Issue, record.GoalCheckDue{Opening: goal.Opening, DueAt: goal.DueAt}, goal.DueAt)
}

func (e *Engine) goalCheckDue(ctx context.Context, tx pgx.Tx, fact intake.GoalCheckDue) (intake.Result, error) {
	goal, err := e.store.GoalCheckOf(ctx, tx, fact.Issue)
	if err != nil || goal == nil || goal.Opening != fact.Opening || goal.DueAt.UnixMicro() != fact.DueAt.UnixMicro() {
		return intake.Result{}, err
	}
	now := e.now().Truncate(time.Microsecond)
	if now.Before(goal.DueAt) {
		return intake.Result{}, fmt.Errorf("goal check for %s is not due until %s", fact.Issue, goal.DueAt)
	}
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil {
		return intake.Result{}, err
	}
	if issue == nil || issue.Project != e.cfg.Project {
		return intake.Result{}, nil
	}
	_, approved, err := e.store.StandingSpecApproval(ctx, tx, issue.Key)
	if err != nil {
		return intake.Result{}, err
	}
	if !goalOpen(*issue, approved) {
		return intake.Result{}, e.store.EndGoalCheck(ctx, tx, fact.Issue)
	}
	pending, err := e.store.GoalCheckNoticePending(ctx, tx, issue.Key, goal.Opening)
	if err != nil {
		return intake.Result{}, err
	}
	if !pending {
		if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: record.GoalCheckNotice, Role: claim.RoleArchitect,
			GoalCheck: &record.NoticeGoalCheck{Opening: goal.Opening}}); err != nil {
			return intake.Result{}, err
		}
	}
	goal.DueAt = goal.DueAt.Add(e.cfg.GoalCheckInterval).Truncate(time.Microsecond)
	if !goal.DueAt.After(now) {
		goal.DueAt = now.Add(e.cfg.GoalCheckInterval).Truncate(time.Microsecond)
	}
	return intake.Result{}, e.armGoalCheck(ctx, tx, *goal)
}
