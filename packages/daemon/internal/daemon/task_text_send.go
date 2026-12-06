package daemon

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// taskText answers supervise's Deps.TaskText: a phase worker's held task with the text of its own
// task's block as the plan in force gives it now, at the moment the task is about to be sent. A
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
// A task that carries news of the approved design is sent as its start's own text
// (record.DeliveryNews.Task) followed by the news, rendered again at each send (designNews), so the
// rewrite is made in that own text, and the news it carries is answered with it; the text the
// send renders then holds the new text. A task that withTextInForce answers as it is goes as it
// was queued.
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
	var rewritten string
	var err error
	if task, named := record.TaskOf(d.PlanTask); named {
		rewritten, err = withTextInForce(ctx, w.pool, w.records, c.Issue, d.Generation, task, own)
	} else {
		rewritten, err = withTextInForceNamingNoTask(ctx, w.pool, w.records, c.Issue, d.Generation, own)
	}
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
// (workflow.SentTask): planTask is the plan task the task was made for. It is the one read and
// rewrite of that text. A task that holds no owners part (workflow.HoldsTaskText) is answered as
// it is, with no read of the record, and so is a task the record holds no such text for: issue is
// not recorded, its generation is not generation, it has no plan at its generation, or that plan
// holds no such task.
//
// generation is the generation of issue the caller holds the task to, as the caller read it: the
// text is taken only while issue still stands at it.
//
// The issue and its plan are separate reads, so they are made in one read-only transaction that
// reads one snapshot (repeatable read): a version taken between them is read whole or not at all.
func withTextInForce(ctx context.Context, pool *store.Pool, records record.Store, issue string, generation uint64, planTask record.TaskID, task string) (string, error) {
	if !workflow.HoldsTaskText(task) {
		return task, nil
	}
	plan, err := planForTaskText(ctx, pool, records, issue, generation)
	if err != nil {
		return "", err
	}
	if plan == nil {
		return task, nil
	}
	return workflow.SentTask(task, planTask, plan), nil
}

// withTextInForceNamingNoTask is withTextInForce for a task that names no plan task: it reads as
// the plan's one task where the plan holds one (workflow.SentTaskNamingNoTask).
func withTextInForceNamingNoTask(ctx context.Context, pool *store.Pool, records record.Store, issue string, generation uint64, task string) (string, error) {
	if !workflow.HoldsTaskText(task) {
		return task, nil
	}
	plan, err := planForTaskText(ctx, pool, records, issue, generation)
	if err != nil {
		return "", err
	}
	if plan == nil {
		return task, nil
	}
	return workflow.SentTaskNamingNoTask(task, plan), nil
}

// planForTaskText reads the issue and its plan in one snapshot at the delivery's generation.
func planForTaskText(ctx context.Context, pool *store.Pool, records record.Store, issue string, generation uint64) (*record.StoredPlan, error) {
	var plan *record.StoredPlan
	if err := store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := records.Issue(ctx, tx, issue)
		if err != nil || stored == nil || stored.Generation != generation {
			return err
		}
		plan, err = records.Plan(ctx, tx, stored.Key, stored.Generation)
		return err
	}); err != nil {
		return nil, err
	}
	return plan, nil
}
