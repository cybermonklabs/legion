package daemon

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (w *workflowRuntime) stepStands(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
	stands := d.OwnerStep == nil
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := w.records.Issue(ctx, tx, c.Issue)
		if err != nil || issue == nil {
			return err
		}
		if d.OwnerStep != nil {
			if record.OutOfWorkflow(issue.Status) || (d.Generation != 0 && d.Generation != issue.ArchitectGeneration()) {
				stands = false
				return nil
			}
			stands, err = ownerStepRunsIn(ctx, tx, w.records, *issue, record.NoticeStep(*d.OwnerStep))
			return err
		}
		generation := d.Generation
		switch {
		case generation == 0:
			generation = issue.Generation
		case generation != issue.Generation:
			stands = false
			return nil
		}
		entry := d.Entry
		if entry == 0 {
			entry = d.PhaseAssignmentEntry
		}
		if d.ID != "" && d.Phase != "" && d.PlanTask == "" {
			role := d.Role
			if role == "" {
				role = c.Role
			}
			task, bound, err := boundUnnamedTask(ctx, tx, w.records, c.Issue, generation, c.Token, role, d.Entry)
			if err != nil || !bound {
				stands = false
				return err
			}
			d.PlanTask = task
		}
		role := d.Role
		reportedJoin := d.ID == "" && d.ReportedJoin
		if d.ID == "" && role == "" && d.Task == "" && entry == 0 && !d.NewsOnly &&
			(c.Role == claim.RoleTester || c.Role == claim.RoleReviewer) {
			role, reportedJoin = c.Role, true
		}
		run, holds, err := stepStandsIn(ctx, tx, w.records, record.RunScope{Issue: c.Issue, Generation: generation,
			Claim: c.Token, Phase: d.Phase, PlanTask: d.PlanTask, Role: role, Entry: entry, ReportedJoin: reportedJoin})
		stands = holds
		if err == nil && stands && c.Role == claim.RoleMerger && d.Phase == phase.Merging && c.SignOffMarked() {
			stands = signOffRunHolds(run, c.SignOffMarkEntry)
		}
		return err
	}); err != nil {
		return false, fmt.Errorf("read %s for the step of its task: %w", c.Issue, err)
	}
	return stands, nil
}

func boundUnnamedTask(ctx context.Context, tx pgx.Tx, records record.Store, issue string, generation uint64, token claim.Token,
	role claim.Role, entry int64) (string, bool, error) {
	if entry > 0 {
		run, found, err := records.RunOfEntry(ctx, tx, issue, generation, token, role, entry)
		if err != nil || found {
			return run.Ref.Task().String(), found, err
		}
	}
	tasks, err := records.TasksOfClaim(ctx, tx, issue, generation, token)
	if err != nil || len(tasks) != 1 {
		return "", false, err
	}
	return tasks[0], true, nil
}

func stepStandsIn(ctx context.Context, tx pgx.Tx, records record.Store, scope record.RunScope) (record.Run, bool, error) {
	if scope.Phase == phase.Retro {
		stands, decided, err := records.RetainedRetroStands(ctx, tx, scope)
		if err != nil || decided {
			return record.Run{}, stands, err
		}
	}
	return records.StandingRun(ctx, tx, scope)
}

func signOffRunHolds(run record.Run, entry int64) bool {
	return entry != 0 && run.Entry.Entry == entry && run.Entry.Given != ""
}

func (w *workflowRuntime) lookHolds(ctx context.Context, key string, role claim.Role, look supervise.CheckLook, lookID string) (bool, error) {
	var holds bool
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		holds, err = record.ReadLookHolds(ctx, w.records, tx, key, role, look, lookID)
		return err
	}); err != nil {
		return false, fmt.Errorf("read %s for the production check look of its task: %w", key, err)
	}
	return holds, nil
}

func (w *workflowRuntime) retroWakeHolds(ctx context.Context, key string) (bool, error) {
	return w.readRetroWake(ctx, key, nil)
}

func (w *workflowRuntime) readRetroWake(ctx context.Context, key string, generation *uint64) (bool, error) {
	stands := false
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		root, err := w.records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if root == nil {
			stands = generation == nil
			return nil
		}
		if generation != nil && root.GenerationOf("start", claim.RoleArchitect) != *generation {
			return nil
		}
		why, err := workflow.RetroWakeStands(ctx, w.records, tx, *root, w.clockNow())
		stands = why == ""
		return err
	}); err != nil {
		return false, fmt.Errorf("read whether the tree of %s takes a retro's wake: %w", key, err)
	}
	return stands, nil
}

func (w *workflowRuntime) retroAfterCloseHolds(ctx context.Context, key string, run supervise.RetroRun) (bool, error) {
	return w.readRetroAfterClose(ctx, key, run, "")
}

func (w *workflowRuntime) readRetroAfterClose(ctx context.Context, key string, run supervise.RetroRun, agent claim.Token) (bool, error) {
	open := false
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := w.records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if issue == nil {
			open = agent == ""
			return nil
		}
		retro, err := w.records.RunRetro(ctx, tx, key, uint64(run))
		open = retro != nil && retro.Open() && record.RetroTaskHolds(*issue, uint64(run))
		if open && agent != "" {
			open = retro.AfterClose() && retro.Agent == agent
		}
		return err
	}); err != nil {
		return false, fmt.Errorf("read whether the retro of no phase, after the close or beside the merge, of run %d of %s is open: %w", run, key, err)
	}
	return open, nil
}

func (w *workflowRuntime) specialStartHolds(ctx context.Context, key string, token claim.Token, start supervise.StartWork) (bool, error) {
	switch fence := start.Fence; fence.Special {
	case supervise.StartRetro:
		return w.readRetroAfterClose(ctx, key, fence.RetroRun, token)
	case supervise.StartRetroWake:
		return w.readRetroWake(ctx, key, &start.Generation)
	case supervise.StartCheckWake:
		var holds bool
		err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			issue, err := w.records.Issue(ctx, tx, key)
			if err != nil || issue == nil {
				return err
			}
			check, err := workflow.CheckWakeOf(ctx, w.records, tx, *issue, token, fence.CheckLook.OpenedAt)
			holds = check != nil && check.Role == fence.Role
			return err
		})
		if err != nil {
			return false, fmt.Errorf("read the check between looks for claim %s: %w", token, err)
		}
		return holds, nil
	default:
		return false, nil
	}
}

func (w *workflowRuntime) rootHears(ctx context.Context, c supervise.Claim, _ supervise.Delivery) (bool, error) {
	var hears bool
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		root, err := w.records.Issue(ctx, tx, c.Tree)
		if err != nil || root == nil {
			hears = err == nil
			return err
		}
		hears, err = workflow.ArchitectHears(ctx, tx, w.records, *root, w.gatedSteps)
		return err
	}); err != nil {
		return false, fmt.Errorf("read whether the root of %s has an architect to hear its task: %w", c.Tree, err)
	}
	return hears, nil
}

func (w *workflowRuntime) rootRunHears(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
	var holds bool
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		holds = false
		root, err := w.records.Issue(ctx, tx, c.Tree)
		if err != nil || root == nil || root.ArchitectGeneration() != d.Generation {
			return err
		}
		holds, err = workflow.ArchitectHears(ctx, tx, w.records, *root, w.gatedSteps)
		return err
	}); err != nil {
		return false, fmt.Errorf("read whether the root of %s stands in run %d and has an architect to hear its task: %w", c.Tree, d.Generation, err)
	}
	return holds, nil
}

func (w *workflowRuntime) treeClosable(ctx context.Context, c supervise.Claim) (bool, error) {
	issue, err := w.recordedIssue(ctx, c.Tree)
	if err != nil {
		return false, fmt.Errorf("read whether a workflow issue backs tree %s: %w", c.Tree, err)
	}
	return issue == nil, nil
}

func (w *workflowRuntime) recordedIssue(ctx context.Context, key string) (*record.Issue, error) {
	var issue *record.Issue
	err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = w.records.Issue(ctx, tx, key)
		return err
	})
	return issue, err
}
