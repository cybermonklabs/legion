package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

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
	var target *reworkDelivery
	if d.PlanTask != "" && d.RetroRun == 0 {
		if entry := cmp.Or(d.Entry, d.PhaseAssignmentEntry); entry > 0 {
			target = &reworkDelivery{claim: c.Token, role: cmp.Or(d.Role, c.Role), entry: entry}
		}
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

func withTextInForce(ctx context.Context, pool *store.Pool, records record.Store, issue string, generation, run uint64, planTask, task string, target *reworkDelivery) (string, error) {
	if !workflow.HoldsTaskText(task) {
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
		rewritten = workflow.SentTask(task, planTask, plan)
		if target != nil && plan.TaskAttestations {
			rewritten, err = withSharedReturnReports(ctx, tx, records, stored, plan, planTask, *target, rewritten)
			return err
		}
		return nil
	}); err != nil {
		return "", err
	}
	return rewritten, nil
}

type reworkDelivery struct {
	claim claim.Token
	role  claim.Role
	entry int64
}

func withSharedReturnReports(ctx context.Context, tx pgx.Tx, records record.Store, issue *record.Issue, plan *record.StoredPlan, taskID string, target reworkDelivery, task string) (string, error) {
	active, ok := plan.TaskOf(taskID)
	if !ok || !active.State.RunningOrHeld() ||
		active.Place.Kind != record.PlaceStep || active.Counts.Pass <= 0 || active.PassedHead == "" {
		return task, nil
	}
	lastImplementation, ok := record.StepOfPlace(plan.Steps[taskID], record.TaskPlace{Kind: record.PlaceRetro})
	if !ok || active.Place.Position != lastImplementation.Position {
		return task, nil
	}
	run, ok, err := records.RunOfEntry(ctx, tx, issue.Key, issue.Generation, target.claim, target.role, target.entry)
	if err != nil || !ok || run.Mark != record.RunOpen || run.Ref.Place() != active.Place.StepPlace(taskID) {
		return task, err
	}
	reports, err := records.SharedReturnReports(ctx, tx, run.Ref, active.PassedHead)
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
	return workflow.WithTaskPreface(task, issue.Key, prefix.String()), nil
}
