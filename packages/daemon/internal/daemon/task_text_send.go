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

// taskText answers supervise's Deps.TaskText: a worker's held task with the text of its task's
// block as the plan of its run gives it now, at the moment the task is about to be sent. A
// later version of the plan can change only the text of a running task (plan.RunningChange), and
// the claim of the step that runs then holds the start task it was given: waiting for its send, or
// taken back from a turn its process could not finish and sent again to the relaunched agent, a
// fresh session among them. That send carries the text the plan holds now, by the one rewrite of a
// start's task for a later text (workflow.WithTaskText), which keeps the daemon's line after the
// task's owner's part as it stands. The version writes no stored start task, and the send of a
// stored one (an owed entry's, record.PhaseRow.EntryTask) is a start the claim's machine sends
// through here as well.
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
	rewritten, err := withTextInForce(ctx, w.pool, w.records, c.Issue, d.Generation, run, own)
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

// withTextInForce is task, a task a send is about to send, with the text of the block of issue's
// task as the plan in force gives it now (record.PlanTask.BlockText) in its owners part
// (workflow.WithTaskText). It is the one read and rewrite of that text. A task that holds no
// owners part (workflow.HoldsTaskText) is answered as it is, with no read of the record, and so is
// a task the record holds no such text for: issue is not recorded, its generation is not
// generation, or it has no plan at run.
//
// generation is the generation of issue the caller holds the task to, as the caller read it: the
// text is taken only while issue still stands at it. run is the run whose plan holds the task's
// block: generation for a step's task, and the run a retro of no phase is of for the retro's
// (taskText).
//
// The issue and its plan are separate reads, so they are made in one read-only transaction that
// reads one snapshot (repeatable read): a version taken between them is read whole or not at all.
func withTextInForce(ctx context.Context, pool *store.Pool, records record.Store, issue string, generation, run uint64, task string) (string, error) {
	if !workflow.HoldsTaskText(task) {
		return task, nil
	}
	var text string
	var found bool
	if err := store.TransactWith(ctx, pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := records.Issue(ctx, tx, issue)
		if err != nil || stored == nil || stored.Generation != generation {
			return err
		}
		plan, err := records.Plan(ctx, tx, stored.Key, run)
		if err != nil || plan == nil {
			return err
		}
		planned, err := plan.Task()
		if err != nil {
			return err
		}
		text, found = planned.BlockText, true
		return nil
	}); err != nil {
		return "", err
	}
	if !found {
		return task, nil
	}
	return workflow.WithTaskText(task, text), nil
}
