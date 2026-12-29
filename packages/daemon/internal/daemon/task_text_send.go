package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (w *workflowRuntime) taskText(ctx context.Context, c supervise.Claim, d supervise.Delivery) (string, []byte, error) {
	if d.TaskLaunch != nil {
		client := w.dispatch.(dispatch.TaskWorkflowClient)
		view, err := client.WorkflowSnapshot(ctx, d.TaskLaunch.Issue)
		if err != nil {
			return "", nil, err
		}
		attempt, found := taskAttemptOf(view, d.TaskLaunch.Attempt)
		if found {
			for _, launch := range attempt.Launches {
				if launch.Number != d.TaskLaunch.Launch || launch.Session != c.Session || launch.Retired ||
					launch.Placement == nil || launch.ReportWriteRoute != report.DurableWriteRoute {
					continue
				}
				saved := store.SavedTaskLaunch{TaskLaunch: *d.TaskLaunch, TaskLaunchProof: d.TaskLaunchProof}
				binding := report.Confirmation{Placement: launch.Placement, ReportWriteRoute: launch.ReportWriteRoute}
				return renderTaskLaunchBrief(view, attempt, saved, binding, false), d.News, nil
			}
		}
		return d.Task, d.News, nil
	}
	own := d.Task
	var carried record.DeliveryNews
	if len(d.News) > 0 {
		if err := json.Unmarshal(d.News, &carried); err != nil {
			return "", nil, fmt.Errorf("decode the news the task held for %s carries: %w", c.Token, err)
		}
		own = carried.Task
	}
	run := d.Generation
	if d.RetroRun > 0 {
		run = uint64(d.RetroRun)
	}
	entry := cmp.Or(d.Entry, d.PhaseAssignmentEntry)
	retro := d.RetroRun != 0
	phaseEntry := !retro && d.PlanTask != "" && entry > 0
	refreshCopy := !d.HasBranchStart(c.Role) && !d.NewsOnly && strings.HasPrefix(own, "Working copy: branch ") &&
		(retro || (phaseEntry && d.Phase != ""))
	var target *taskTextDelivery
	if phaseEntry || refreshCopy {
		target = &taskTextDelivery{claim: c.Token, role: cmp.Or(d.Role, c.Role), entry: entry,
			phase: d.Phase, retro: retro, refreshCopy: refreshCopy}
	}
	rewritten, err := withTextInForce(ctx, w.pool, w.records, c.Issue, d.Generation, run, d.PlanTask, own, target)
	if err != nil {
		return "", nil, fmt.Errorf("read the text of the task of %s's held task: %w", c.Token, err)
	}
	if len(d.News) == 0 {
		return rewritten, d.News, nil
	}
	if rewritten == carried.Task {
		return d.Task, d.News, nil
	}
	carried.Task = rewritten
	news, err := json.Marshal(carried)
	if err != nil {
		return "", nil, fmt.Errorf("encode the news the task held for %s carries: %w", c.Token, err)
	}
	return d.Task, news, nil
}

func withTextInForce(ctx context.Context, pool *store.Pool, records record.Store, issue string, generation, run uint64, planTask, task string, target *taskTextDelivery) (string, error) {
	hasOwnerText := workflow.HoldsTaskText(task)
	if !hasOwnerText && (target == nil || !target.refreshCopy) {
		return task, nil
	}
	rewritten := task
	if err := store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := records.Issue(ctx, tx, issue)
		if err != nil || stored == nil || stored.Generation != generation {
			return err
		}
		plan, err := records.Plan(ctx, tx, stored.Key, run)
		if err != nil || plan == nil {
			return err
		}
		if hasOwnerText {
			rewritten = workflow.SentTask(task, planTask, plan)
		}
		if target != nil {
			rewritten, err = withCurrentWorkerText(ctx, tx, records, stored, plan, planTask, *target, hasOwnerText, rewritten)
			return err
		}
		return nil
	}); err != nil {
		return "", err
	}
	return rewritten, nil
}

type taskTextDelivery struct {
	claim       claim.Token
	role        claim.Role
	entry       int64
	phase       phase.Phase
	retro       bool
	refreshCopy bool
}

func withCurrentWorkerText(ctx context.Context, tx pgx.Tx, records record.Store, issue *record.Issue, stored *record.StoredPlan, taskID string, target taskTextDelivery, hasOwnerText bool, task string) (string, error) {
	if target.retro {
		generation := stored.Version.Generation
		retro, err := readTaskRetro(ctx, tx, records, record.TaskRetroKey{Issue: issue.Key, Generation: generation, Task: taskID}, target.claim)
		if err != nil || retro == nil || !retro.Open() || retro.Agent != target.claim || !record.TaskRetroHolds(*issue, stored, *retro) {
			return task, err
		}
		if retro.Task != "" {
			taskID = retro.Task
		} else if taskID == "" {
			if merging := stored.MergingTasks(); len(merging) == 1 {
				taskID = merging[0]
			}
		}
		if taskID == "" {
			return task, nil
		}
		return workflow.UpgradeSavedBranchPreparation(*issue, stored, taskID, record.TaskPlace{Kind: record.PlaceRetro}, nil, task)
	}

	active, ok := stored.TaskOf(taskID)
	if !ok || !active.State.RunningOrHeld() {
		return task, nil
	}
	steps := stored.Steps[taskID]
	refreshCopy := target.refreshCopy && target.role != ""
	addReports := false
	if hasOwnerText && stored.TaskAttestations && active.Place.Kind == record.PlaceStep && active.Counts.Pass > 0 && active.PassedHead != "" {
		last, ok := record.StepOfPlace(steps, record.TaskPlace{Kind: record.PlaceRetro})
		addReports = ok && active.Place.Position == last.Position
	}
	if !refreshCopy && !addReports {
		return task, nil
	}
	run, ok, err := records.RunOfEntry(ctx, tx, issue.Key, issue.Generation, target.claim, target.role, target.entry)
	if err != nil || !ok || run.Mark != record.RunOpen {
		return task, err
	}
	if refreshCopy {
		if place, ok := branchBriefPlace(active, steps, run, target.phase); ok {
			var own *record.PullRequest
			branch := active.BranchOf(issue.Key)
			if step, ok := record.StepAt(steps, place); ok {
				ownMerge := step.Type == stepplan.TypeImplementation && branch == claim.IssueBranch(issue.Key) && !record.OnNextChange(*issue)
				unpreparedCheck := stepplan.RunsAs(step.Role) == phase.Step && step.Type != stepplan.TypeImplementation &&
					(place.Position <= slices.IndexFunc(steps, func(next record.PlanStep) bool {
						return next.Role == string(claim.RoleImplementer)
					}) || len(active.Needs) == 1 && !stored.Implements(taskID))
				switch {
				case ownMerge:
					own, err = records.PullRequestRowOnBranch(ctx, tx, issue.Key, branch)
				case unpreparedCheck:
					own, err = records.PullRequestRowOfTask(ctx, tx, active.ID)
				}
				if err != nil {
					return "", err
				}
			}
			task, err = workflow.UpgradeSavedBranchPreparation(*issue, stored, taskID, place, own, task)
			if err != nil {
				return "", err
			}
		}
	}
	if !addReports || run.Ref.Place() != active.Place.StepPlace(taskID) {
		return task, nil
	}
	return withSharedReturnReports(ctx, tx, records, issue.Key, run.Ref, active.PassedHead, task)
}

func branchBriefPlace(active record.PlanTask, steps []record.PlanStep, run record.Run, queued phase.Phase) (record.TaskPlace, bool) {
	ref := run.Ref.Place()
	place := record.TaskPlace{Kind: ref.Kind, Position: ref.Place}
	if ref.Task != active.Task || run.Role != record.PlaceRoleAt(steps, place) ||
		(place.Kind == record.PlaceStep && slices.Contains(active.JoinReported, place.Position)) {
		return record.TaskPlace{}, false
	}
	if place == active.Place {
		at, ok := run.Phase()
		return place, ok && at == queued
	}
	if active.Place.Kind != record.PlaceStep || place.Kind != record.PlaceStep ||
		active.Place.Position < 1 || place.Position <= active.Place.Position {
		return record.TaskPlace{}, false
	}
	last := stepplan.JoinEnd(len(steps), active.Place.Position, func(pos int) bool { return steps[pos-1].Together })
	lead := record.PlaceRoleAt(steps, active.Place)
	return place, place.Position <= last && queued == stepplan.RunsAs(string(lead))
}

func withSharedReturnReports(ctx context.Context, tx pgx.Tx, records record.Store, issue string, run record.StepRef, passedHead, task string) (string, error) {
	reports, err := records.SharedReturnReports(ctx, tx, run, passedHead)
	if err != nil {
		return "", err
	}
	var prefix strings.Builder
	for _, report := range reports {
		line := report + "\n\n"
		if !strings.Contains(task, line) {
			prefix.WriteString(line)
		}
	}
	return workflow.WithTaskPreface(task, issue, prefix.String()), nil
}
