package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func (w *workflowRuntime) rootTask(ctx context.Context, c supervise.Claim, d supervise.Delivery) (string, []byte, []byte, error) {
	if len(d.Resume) > 0 {
		task, err := w.resumeTaskNow(ctx, c, d)
		if err != nil {
			return "", nil, nil, err
		}
		task, news, err := w.narrowedNews(ctx, c, d, task)
		if err != nil {
			return "", nil, nil, err
		}
		return task, d.Kept, news, nil
	}
	if len(d.Kept) == 0 {
		return d.Task, d.Kept, d.News, nil
	}
	var named record.KeptDecisions
	if err := json.Unmarshal(d.Kept, &named); err != nil {
		return "", nil, nil, fmt.Errorf("decode what the task held for %s names: %w", c.Token, err)
	}
	var stays record.KeptDecisions
	var decided string
	var narrowed bool
	var root *record.Issue
	var start workflow.ArchitectStart
	var left []record.DecisionMark
	if err := store.TransactScoped(ctx, w.pool, "narrow a root", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		holds, err := w.records.HeldKeptRefs(ctx, tx, c.Token, d.ID)
		if err != nil {
			return err
		}
		stays, left, root = record.KeptDecisions{KeptApproval: named.KeptApproval}, nil, nil
		// A pair a task of an earlier release kept of its `decisions` step names a document no step
		// of this release records, so the rewrite names no approval, as the record's read of the pair
		// leaves it (record.Store.UnclaimedKept).
		// kept for one release: design-gate-rows
		if stays.Step != "" && !stays.Step.Valid() {
			stays.KeptApproval = record.KeptApproval{}
		}
		for _, mark := range named.Decisions {
			if !slices.Contains(holds, mark.Ref) {
				// The row this mark named is not this delivery's any more, and only these take a
				// row a delivery holds: a newer decision on the same reference replaced it, an
				// earlier send released it to the tree its issue moved to, or that tree's start or
				// catch-up claimed or told it once its issue left (this delivery's hold is void
				// there). Either way something else answers the person, and this task names it no
				// longer. What keeps the claim store's put-back (putBackARetakenConfirmation) to
				// its one case is that write's own reading — it puts a row back only where this
				// claim's confirmation told it and the machine is taking that confirmation back —
				// and not this narrowing, which runs at a send and so never at all for a task the
				// root cannot hear yet.
				continue
			}
			issue, err := w.records.Issue(ctx, tx, mark.Issue)
			if err != nil {
				return err
			}
			if issue != nil && issue.Tree != c.Tree {
				left = append(left, mark)
				continue
			}
			stays.Decisions = append(stays.Decisions, mark)
		}
		gates, err := workflow.ForgetSuperseded(ctx, tx, w.records, w.gatedSteps, c.Tree, stays)
		if err != nil {
			return err
		}
		decided, stays = workflow.KeptDecisionsTask(gates, w.gatedSteps, c.Tree, stays)
		// The told standing alone withholds the kept approval from this send, and nothing has ended
		// its row, so this delivery lets go of it: held on, the confirmation would delete a row
		// whose approval the task sent did not name.
		if workflow.KeptApprovalWithheld(gates, w.gatedSteps, c.Tree, named.KeptApproval) {
			if err := w.records.ReleaseHeldApproval(ctx, tx, c.Token, d.ID, c.Tree, named.KeptApproval); err != nil {
				return err
			}
		}
		narrowed = len(stays.Decisions) != len(named.Decisions) || stays.KeptApproval != named.KeptApproval ||
			!strings.Contains(d.Task, decided)
		if narrowed {
			if root, err = w.records.Issue(ctx, tx, c.Tree); err != nil {
				return err
			}
			if root != nil {
				if start, err = workflow.ArchitectStartOf(ctx, tx, w.records, w.renames(), w.gatedSteps, *root); err != nil {
					return err
				}
			}
		}
		if len(left) == 0 {
			return nil
		}
		trees, err := w.records.ReleaseHeldDecisions(ctx, tx, c.Token, d.ID, left)
		if err != nil {
			return err
		}
		return w.engine.CatchUpTheTreesOwed(ctx, tx, trees, time.Now().UTC())
	}); err != nil {
		return "", nil, nil, fmt.Errorf("read what the task held for %s still names of %s's tree: %w", c.Token, c.Tree, err)
	}
	if !narrowed {
		return d.Task, d.Kept, d.News, nil
	}
	task := decided
	if root != nil {
		task = workflow.NarrowRootTask(start, d.Entry, decided)
	}
	if task == "" {
		return "", nil, nil, nil
	}
	// A task that names no decision now carries no kept record, which would have this delivery
	// hold what it no longer says: the write above forgot or released each row the task named and
	// this send dropped, but for the row of a kept approval that no longer stands.
	var kept []byte
	if len(stays.Decisions) > 0 || stays.Approved != 0 {
		var err error
		if kept, err = keptJSON(&stays); err != nil {
			return "", nil, nil, fmt.Errorf("encode what the task held for %s still names: %w", c.Token, err)
		}
	}
	task, news, err := w.narrowedNews(ctx, c, d, task)
	if err != nil {
		return "", nil, nil, err
	}
	return task, kept, news, nil
}

// narrowedNews is the narrowed text of d, a root architect's held task (rootTask), with the news
// d carries rendered after it: the news's own text (record.DeliveryNews.Task) becomes task, and the
// one render every task of news goes through (designNews) renders the two again, so the news it
// answers is exactly what the text it answers names. A task that carries no news is task alone.
func (w *workflowRuntime) narrowedNews(ctx context.Context, c supervise.Claim, d supervise.Delivery, task string) (string, []byte, error) {
	if len(d.News) == 0 {
		return task, nil, nil
	}
	carried, err := heldNews(c, d.News)
	if err != nil {
		return "", nil, err
	}
	carried.Task = task
	narrowed := d
	if narrowed.News, err = json.Marshal(carried); err != nil {
		return "", nil, fmt.Errorf("encode the news the narrowed task held for %s carries: %w", c.Token, err)
	}
	narrowed.Task = task
	return w.designNews(ctx, c, narrowed)
}

// resumeTaskNow is the resume task delivery d carries the wait of (supervise.Delivery.Resume),
// written from the record as it stands now: the root's gates and its ask mirror rows, read in one
// transaction, rendered by the one rule (workflow.ResumeAwaitedRootTask), which asks of every
// review it names, a changes request or an approval, whether it is still the person's word
// (workflow.SupersedingApproval), and of every approval request whether the gate's approval
// answered it. A read that fails returns its error, as the kept-decisions answer above does: the
// machine sends nothing then, and the next trigger asks again.
func (w *workflowRuntime) resumeTaskNow(ctx context.Context, c supervise.Claim, d supervise.Delivery) (string, error) {
	var waiting record.Awaiting
	if err := json.Unmarshal(d.Resume, &waiting); err != nil {
		return "", fmt.Errorf("decode the wait the resume task of %s answers: %w", c.Token, err)
	}
	var task string
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		task, err = workflow.ResumeAwaitedRootTask(ctx, tx, w.records, c.Tree, waiting, w.gatedSteps)
		return err
	}); err != nil {
		return "", fmt.Errorf("read how the gate of %s stands for its resume task: %w", c.Tree, err)
	}
	return task, nil
}

// resumeJSON encodes the wait a resume start answers for the delivery to carry and the claim
// store to persist (supervise.Delivery.Resume). A start that is no resume carries nothing.
func resumeJSON(waiting *record.Awaiting) ([]byte, error) {
	if waiting == nil {
		return nil, nil
	}
	encoded, err := json.Marshal(waiting)
	if err != nil {
		return nil, fmt.Errorf("encode the wait a resume task answers: %w", err)
	}
	return encoded, nil
}
