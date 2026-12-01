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

// taskText answers supervise's Deps.TaskText: a phase worker's held task with the text of its
// task's block as the plan in force gives it now, at the moment the task is about to be sent. A
// later version of the plan can change only the text of a running task (plan.RunningChange), and
// the claim of the step that runs then holds the start task it was given: waiting for its send, or
// taken back from a turn its process could not finish and sent again to the relaunched agent, a
// fresh session among them. That send carries the text the plan holds now, by the one rewrite of a
// start's task for a later text (workflow.WithTaskText), which finds the task's owner's part at its
// end or followed by the daemon's own sentences alone (the merged-children, base-merge and review
// round sentences). The version writes no stored start task, and the send of a stored one (an owed
// entry's, record.PhaseRow.EntryTask) is a start the claim's machine sends through here as well.
// The other send of a task that takes the text is the outbox's publish of an owner-step notice
// (deliverNotice), which reads it by the same read (textInForce).
//
// A task that carries news of the approved design is sent as its start's own text
// (record.DeliveryNews.Task) followed by the news, rendered again at each send (designNews), so the
// rewrite is made in that own text, and the news it carries is answered with it; the text the
// send renders then holds the new text. A task whose own text holds no owner's part is answered as
// it is, with no read of the record: the task of an issue with no plan rows, of the merge, and an
// operator's own. So is a task of a run the issue has left, whose generation
// (supervise.Delivery.Generation) is not the issue's, or of an issue the record does not hold.
//
// It is the machine that asks, because the machine owns the pending delivery, in a short read-only
// transaction of its own (textInForce), as rootHears and designNews are asked.
func (w *workflowRuntime) taskText(ctx context.Context, c supervise.Claim, d supervise.Delivery) (string, []byte, error) {
	own := d.Task
	var carried record.DeliveryNews
	if len(d.News) > 0 {
		if err := json.Unmarshal(d.News, &carried); err != nil {
			return "", nil, fmt.Errorf("decode the news the task held for %s carries: %w", c.Token, err)
		}
		own = carried.Task
	}
	if !workflow.HoldsTaskText(own) {
		return d.Task, d.News, nil
	}
	text, found, err := textInForce(ctx, w.pool, w.records, c.Issue, &d.Generation)
	if err != nil {
		return "", nil, fmt.Errorf("read the text of the task of %s's held task: %w", c.Token, err)
	}
	if !found {
		return d.Task, d.News, nil
	}
	rewritten := workflow.WithTaskText(own, text)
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

// textInForce is the text of the block of issue's task as the plan in force gives it now
// (record.PlanTask.BlockText), the text a send of a task puts into the task's owners part
// (workflow.WithTaskText). It is the one read of that text, for the two sends that take it:
// supervise's send of a held task (taskText) and the outbox's publish of an owner-step notice
// (deliverNotice). found is false where the record holds no such text: issue is not recorded, its
// generation is not generation, or it has no plan at its generation.
//
// generation is the generation the caller's task is of. A held task carries its issue's
// (supervise.Delivery.Generation), so a task of a generation the issue has left takes no text of a
// later one. An owner-step notice carries none (record.Notice), so its caller passes nil, which
// reads the plan at the issue's generation as this read finds it: the executor has judged the
// notice's run current already (ownerStepRuns).
//
// The issue and its plan are separate reads, so they are made in one read-only transaction that
// reads one snapshot (repeatable read): a version taken between them is read whole or not at all.
// The error is the transaction's, which each caller names with the task it reads for.
func textInForce(ctx context.Context, pool *store.Pool, records record.Store, issue string, generation *uint64) (string, bool, error) {
	var text string
	var found bool
	err := store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := records.Issue(ctx, tx, issue)
		if err != nil || stored == nil || generation != nil && stored.Generation != *generation {
			return err
		}
		plan, err := records.Plan(ctx, tx, stored.Key, stored.Generation)
		if err != nil || plan == nil {
			return err
		}
		task, err := plan.Task()
		if err != nil {
			return err
		}
		text, found = task.BlockText, true
		return nil
	})
	return text, found, err
}
