package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// taskText answers supervise's Deps.TaskText: a worker's held task with the text of its own task's
// block as the plan of its run gives it now, at the moment the task is about to be sent. A
// later version of the plan can change only the text of a running task (plan.RunningChange), and
// the claim of the step that runs then holds the start task it was given: waiting for its send, or
// taken back from a turn its process could not finish and sent again to the relaunched agent, a
// fresh session among them. That send carries the text the plan holds now for the task the start
// named (supervise.Delivery.PlanTask, which the claim store keeps with the delivery), the task of
// the step it was made for, whatever the plan's count of tasks, by the one rewrite of a start's
// task for a later text (workflow.SentTask, through workflow.WithTaskText), which keeps the
// daemon's line after the task's owner's part as it stands: a version that changes another task's
// text gives it none of that text, and no word of the held task, its issue's title among them,
// says which task it is. The version writes no stored start task, and the send of a stored one (an
// owed entry's, record.PhaseRow.EntryTask) is a start the claim's machine sends through here as
// well.
//
// A queued start also gets current branch instructions when the recorded worker still runs
// its entry. The outbox and the phase entry keep the saved brief and its report.
//
// A task that carries news of the approved design is sent as its start's own text
// (record.DeliveryNews.Task) followed by the news, rendered again at each send (designNews), so the
// rewrite is made in that own text, and the news it carries is answered with it; the text the
// send renders then holds the new text. A task that withTextInForce answers as it is goes as it
// was queued.
//
// The task is a phase worker's start, or the task of a retro of no phase (supervise.Delivery's
// RetroRun), which ends with the owner's part as a step's start does (workflow's retroTask). The
// run it is held to is the one the issue stood at when its start was queued (d.Generation), and
// the plan read is the plan of the task's own run: a step's is that run, and a retro's is the run
// the retro is of (d.RetroRun), whose walk its task was composed from (workflow's handRetroTask,
// retroStood). Beside the merge the two runs are one, and the retro's task that waits for its send
// carries a later version taken meanwhile. A retro after a close is of the issue's newest run,
// which is behind the generation the issue stands at where a todo raised it and the close came
// before that run started: the plan of the generation is then another run's. Once the issue is
// closed, Legion takes no later version of the plan of the retro's run (a change of a task that is
// done or left the workflow is refused, workflow's versionRefusal), so the read gives the text the
// task was composed with, and WithTaskText answers the task as it is.
//
// It is the machine that asks, because the machine owns the pending delivery, in a short read-only
// transaction of its own (withTextInForce), as rootHears and designNews are asked.
func (w *workflowRuntime) taskText(ctx context.Context, c supervise.Claim, d supervise.Delivery) (string, []byte, error) {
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

// withTextInForce is task, a task a send is about to send, with the text of the block of its own
// plan task as the plan in force gives it now (record.PlanTask.BlockText) in its owners part
// (workflow.SentTask): planTask is the plan task the task was made for, and "" for one that names
// none, which reads as the plan's one task where the plan holds one.
// A task with no owner's part (workflow.HoldsTaskText) needs no record read unless it can carry
// branch instructions, as a merger's start can.
//
// generation is the generation of issue the caller holds the task to, as the caller read it: the
// text is taken only while issue still stands at it. run is the run whose plan holds the task's
// block: generation for a step's task, and the run a retro of no phase is of for the retro's
// (taskText).
//
// The issue and its plan are separate reads, so they are made in one read-only transaction that
// reads one snapshot (repeatable read): a version taken between them is read whole or not at all.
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

// withCurrentWorkerText refreshes branch instructions and adds reports for the entry that is
// still open at the recorded task place. A retro beside the merge has its own open-run fence:
// its task can stand at the merge while its brief names the retro.
func withCurrentWorkerText(ctx context.Context, tx pgx.Tx, records record.Store, issue *record.Issue, stored *record.StoredPlan, taskID string, target taskTextDelivery, hasOwnerText bool, task string) (string, error) {
	if target.retro {
		generation := stored.Version.Generation
		if taskID == "" {
			taskID, _ = stored.MergingTask()
		}
		if taskID == "" || !record.RetroTaskHolds(*issue, generation) {
			return task, nil
		}
		retro, err := records.RunRetro(ctx, tx, issue.Key, generation)
		if err != nil || retro == nil || !retro.AfterClose() || !retro.Open() || retro.Agent != target.claim {
			return task, err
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

// branchBriefPlace identifies the worker's place, not just the task's cursor. A joined
// reviewer is queued under the lead step's phase, but the brief names the reviewer's own.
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
