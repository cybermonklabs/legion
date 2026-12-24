package daemon

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (w *workflowRuntime) stepStands(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
	stands := true
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := w.records.Issue(ctx, tx, c.Issue)
		if err != nil || issue == nil {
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
		if stands, err = stepStandsIn(ctx, tx, w.records, c.Issue, generation, c.Token, d.Phase); err != nil {
			return err
		}
		if !stands && d.ID == "" {
			stands, err = reportedJoinedStartStands(ctx, tx, w.records, *issue, generation, c, d)
		}
		if err != nil || !stands {
			return err
		}
		if d.ID != "" && d.Phase != "" && d.PlanTask == "" && d.OwnerStep == nil {
			task, bound, err := w.unnamedTaskOf(ctx, tx, c, d, generation)
			if err != nil || !bound {
				stands = false
				return err
			}
			d.PlanTask = task
		}
		if d.OwnerStep != nil {
			if stands, err = ownerStepRunsIn(ctx, tx, w.records, *issue, record.NoticeStep(*d.OwnerStep)); err != nil || !stands {
				return err
			}
		}
		if (d.Entry > 0 || d.PlanTask != "") && d.Phase != "" {
			run, found, err := w.records.RunOfClaim(ctx, tx, c.Issue, generation, c.Token)
			if err != nil {
				return err
			}
			if !found || run.Ref.Generation() != generation ||
				d.PlanTask != "" && run.Ref.Task().String() != d.PlanTask ||
				d.Role != "" && run.Role != d.Role {
				stands = false
				return nil
			}
			if d.Entry > 0 {
				stands = entryHolds(d.Entry, run.Entry.Entry)
			}
		}
		if stands && c.Role == claim.RoleMerger && d.Phase == phase.Merging && c.SignOffMarked() {
			stands, err = signOffEntryHolds(ctx, w.records, tx, *issue, c.SignOffMarkEntry)
		}
		return err
	}); err != nil {
		return false, fmt.Errorf("read %s for the step of its task: %w", c.Issue, err)
	}
	return stands, nil
}

func (w *workflowRuntime) unnamedTaskOf(ctx context.Context, tx pgx.Tx, c supervise.Claim, d supervise.Delivery, generation uint64) (string, bool, error) {
	if d.Entry > 0 {
		role := d.Role
		if role == "" {
			role = c.Role
		}
		run, found, err := w.records.RunOfEntry(ctx, tx, c.Issue, generation, c.Token, role, d.Entry)
		if err != nil || found {
			return run.Ref.Task().String(), found, err
		}
	}
	tasks, err := w.records.TasksOfClaim(ctx, tx, c.Issue, generation, c.Token)
	if err != nil || len(tasks) != 1 {
		return "", false, err
	}
	return tasks[0], true, nil
}

func reportedJoinedStartStands(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, generation uint64, c supervise.Claim, d supervise.Delivery) (bool, error) {
	if c.Role != claim.RoleTester && c.Role != claim.RoleReviewer {
		return false, nil
	}
	run, found, err := records.RunOfClaim(ctx, tx, issue.Key, generation, c.Token)
	if err != nil || !found {
		return false, err
	}
	if run.Mark != record.RunOpen || run.Role != c.Role || run.Ref.Kind() != record.PlaceStep ||
		d.PlanTask != "" && d.PlanTask != run.Ref.Task().String() || d.Role != "" && d.Role != run.Role {
		return false, nil
	}
	stored, err := records.Plan(ctx, tx, issue.Key, generation)
	if err != nil || stored == nil {
		return false, err
	}
	task, found := stored.TaskOf(run.Ref.Task().String())
	if !found || task.State != record.TaskRunning || task.Place.Kind != record.PlaceStep ||
		!slices.Contains(task.JoinReported, run.Ref.Position()) {
		return false, nil
	}
	steps := stored.Steps[task.Task]
	lead := slices.IndexFunc(steps, func(step record.PlanStep) bool { return step.Position == task.Place.Position })
	if lead < 0 || lead+1 >= len(steps) || !steps[lead+1].Together {
		return false, nil
	}
	end := lead + 1
	for end+1 < len(steps) && steps[end+1].Together {
		end++
	}
	if run.Ref.Position() < steps[lead].Position || run.Ref.Position() > steps[end].Position {
		return false, nil
	}
	leadRole := claim.Role(steps[lead].Role)
	leadRun, found, err := records.LatestRun(ctx, tx, issue.Key, task.Place.StepPlace(task.Task))
	if err != nil {
		return false, err
	}
	if found && leadRun.Ref.Generation() == generation &&
		(leadRun.Mark == record.RunOpen || slices.Contains(task.JoinReported, task.Place.Position)) {
		leadRole = leadRun.Role
	}
	at, ok := pods.RunPhase(record.PlaceStep, leadRole)
	return ok && at == d.Phase, nil
}

func stepStandsIn(ctx context.Context, tx pgx.Tx, records record.Store, issue string, generation uint64, token claim.Token, at phase.Phase) (bool, error) {
	if at == phase.Retro {
		retro, err := records.RunRetro(ctx, tx, issue, generation)
		if err != nil {
			return false, err
		}
		if retro != nil && retro.Open() {
			return retro.Entry > 0, nil
		}
	}
	return records.StepStands(ctx, tx, issue, generation, token, at)
}

func signOffEntryHolds(ctx context.Context, records record.Store, tx pgx.Tx, issue record.Issue, entry int64) (bool, error) {
	now, merger, err := roleEntryTx(ctx, tx, records, issue.Key, claim.RoleMerger)
	if err != nil {
		return false, err
	}
	return entry != 0 && now == entry && merger.Entry.Given != "" && merger.Ref.Generation() == issue.Generation, nil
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
