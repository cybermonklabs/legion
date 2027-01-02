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

func (w *workflowRuntime) stepStands(ctx context.Context, c supervise.Claim, task supervise.StartTask) (bool, error) {
	stands := true
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := w.records.Issue(ctx, tx, c.Issue)
		if err != nil || issue == nil {
			return err
		}
		generation := task.Generation
		switch {
		case generation == 0:
			generation = issue.Generation
		case generation != issue.Generation:
			stands = false
			return nil
		}
		if stands, err = stepStandsIn(ctx, tx, w.records, c.Issue, generation, c.Token, task.Phase, task.PlanTask); err != nil {
			return err
		}
		if !stands && task.NewsOnly {
			stands, err = newsStepStandsIn(ctx, tx, w.records, c.Issue, generation, c.Token, task.Phase, task.PlanTask)
		}
		if err == nil && !stands && task.Row == 0 {
			stands, err = reportedJoinedStartStands(ctx, tx, w.records, *issue, generation, c, task)
		}
		if err != nil || !stands {
			return err
		}
		if task.Row != 0 && task.Phase != "" && task.Phase != phase.Retro && task.PlanTask == "" && task.OwnerStep == nil {
			named, bound, err := w.unnamedTaskOf(ctx, tx, c, task, generation)
			if err != nil || !bound {
				stands = false
				return err
			}
			task.PlanTask = named
		}
		if task.OwnerStep != nil {
			if stands, err = ownerStepRunsIn(ctx, tx, w.records, *issue, record.NoticeStep(*task.OwnerStep)); err != nil || !stands {
				return err
			}
		}
		if (task.Entry > 0 || task.PlanTask != "") && task.Phase != "" {
			run, found, err := w.records.RunOfClaim(ctx, tx, c.Issue, generation, c.Token)
			if err != nil {
				return err
			}
			if !found || run.Ref.Generation() != generation ||
				task.PlanTask != "" && run.Ref.Task().String() != task.PlanTask ||
				task.Role != "" && run.Role != task.Role {
				stands = false
				return nil
			}
			if task.Entry > 0 {
				stands = entryHolds(task.Entry, run.Entry.Entry)
			}
		}
		if stands && c.Role == claim.RoleMerger && task.Phase == phase.Merging && c.SignOffMarked() {
			stands, err = signOffEntryHolds(ctx, w.records, tx, *issue, c.SignOffMarkEntry)
		}
		return err
	}); err != nil {
		return false, fmt.Errorf("read %s for the step of its task: %w", c.Issue, err)
	}
	return stands, nil
}

func (w *workflowRuntime) unnamedTaskOf(ctx context.Context, tx pgx.Tx, c supervise.Claim, task supervise.StartTask, generation uint64) (string, bool, error) {
	if task.Entry > 0 {
		role := task.Role
		if role == "" {
			role = c.Role
		}
		run, found, err := w.records.RunOfEntry(ctx, tx, c.Issue, generation, c.Token, role, task.Entry)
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

func reportedJoinedStartStands(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, generation uint64, c supervise.Claim, task supervise.StartTask) (bool, error) {
	if c.Role != claim.RoleTester && c.Role != claim.RoleReviewer {
		return false, nil
	}
	run, found, err := records.RunOfClaim(ctx, tx, issue.Key, generation, c.Token)
	if err != nil || !found {
		return false, err
	}
	if run.Mark != record.RunOpen || run.Role != c.Role || run.Ref.Kind() != record.PlaceStep ||
		task.PlanTask != "" && task.PlanTask != run.Ref.Task().String() || task.Role != "" && task.Role != run.Role {
		return false, nil
	}
	stored, err := records.Plan(ctx, tx, issue.Key, generation)
	if err != nil || stored == nil {
		return false, err
	}
	planned, found := stored.TaskOf(run.Ref.Task().String())
	if !found || planned.State != record.TaskRunning || planned.Place.Kind != record.PlaceStep ||
		!slices.Contains(planned.JoinReported, run.Ref.Position()) {
		return false, nil
	}
	steps := stored.Steps[planned.Task]
	lead := slices.IndexFunc(steps, func(step record.PlanStep) bool { return step.Position == planned.Place.Position })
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
	leadRun, found, err := records.LatestRun(ctx, tx, issue.Key, planned.Place.StepPlace(planned.Task))
	if err != nil {
		return false, err
	}
	if found && leadRun.Ref.Generation() == generation &&
		(leadRun.Mark == record.RunOpen || slices.Contains(planned.JoinReported, planned.Place.Position)) {
		leadRole = leadRun.Role
	}
	at, ok := pods.RunPhase(record.PlaceStep, leadRole)
	return ok && at == task.Phase, nil
}

func stepStandsIn(ctx context.Context, tx pgx.Tx, records record.Store, issue string, generation uint64, token claim.Token, at phase.Phase, task string) (bool, error) {
	if at == phase.Retro {
		retro, err := readTaskRetro(ctx, tx, records, record.TaskRetroKey{Issue: issue, Generation: generation, Task: task}, token)
		if err != nil {
			return false, err
		}
		if retro != nil && retro.Open() {
			return retro.Entry > 0 && retro.Agent == token, nil
		}
	}
	return records.StepStands(ctx, tx, issue, generation, token, at, task)
}

func newsStepStandsIn(ctx context.Context, tx pgx.Tx, records record.Store, issue string, generation uint64, token claim.Token, at phase.Phase, task string) (bool, error) {
	if at == "" || at == phase.Retro {
		return false, nil
	}
	current, err := records.Issue(ctx, tx, issue)
	if err != nil || current == nil || current.Generation != generation || current.StoppedBy != "" {
		return false, err
	}
	root, err := records.Issue(ctx, tx, current.Tree)
	if err != nil || root == nil || root.Lingers() {
		return false, err
	}
	return record.NewNewsClaims(*root, nil).HoldsStep(ctx, tx, records, *current, token, at, task)
}

func retroStartTaskHolds(payload record.SuperviseRequest, run record.Run) bool {
	return payload.Phase != phase.Retro || payload.PlanTask == "" || run.Ref.Task().String() == payload.PlanTask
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
	stands := true
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		root, err := w.records.Issue(ctx, tx, key)
		if err != nil || root == nil {
			return err
		}
		why, err := workflow.RetroWakeStands(ctx, w.records, tx, *root, w.clockNow())
		stands = why == ""
		return err
	}); err != nil {
		return false, fmt.Errorf("read whether the tree of %s takes a retro's wake: %w", key, err)
	}
	return stands, nil
}

func (w *workflowRuntime) retroAfterCloseHolds(ctx context.Context, c supervise.Claim, task supervise.StartTask) (bool, error) {
	key := record.TaskRetroKey{Issue: c.Issue, Generation: uint64(task.RetroRun), Task: task.PlanTask}
	var open bool
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := w.records.Issue(ctx, tx, key.Issue)
		if err != nil || issue == nil {
			return err
		}
		retro, err := readTaskRetro(ctx, tx, w.records, key, c.Token)
		if err != nil || retro == nil || !retro.Open() || retro.Agent != c.Token {
			return err
		}
		plan, err := w.records.Plan(ctx, tx, key.Issue, key.Generation)
		open = err == nil && record.TaskRetroHolds(*issue, plan, *retro)
		return err
	}); err != nil {
		return false, fmt.Errorf("read whether the retro of %s run %d task %q is open: %w", key.Issue, key.Generation, key.Task, err)
	}
	return open, nil
}

func readTaskRetro(ctx context.Context, tx pgx.Tx, records record.Store, key record.TaskRetroKey, agent claim.Token) (*record.RunRetro, error) {
	if key.Task == "" {
		retro, err := records.RetroOfAgent(ctx, tx, key.Issue, key.Generation, agent)
		if err != nil || retro != nil {
			return retro, err
		}
		retros, err := records.RetrosOfRun(ctx, tx, key.Issue, key.Generation)
		if err != nil || len(retros) != 1 || !retros[0].Legacy {
			return nil, err
		}
		return &retros[0], nil
	}
	retro, err := records.RetroOfTask(ctx, tx, key)
	if err != nil || retro != nil {
		return retro, err
	}
	key.Task = ""
	return records.RetroOfTask(ctx, tx, key)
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
