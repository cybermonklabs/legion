package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// rootTask answers supervise's Deps.RootTask: what a root architect's held task of a run says now,
// at the moment it is about to be sent. Such a task names the decisions a person made while nobody
// in the root's tree could hear them, and holds those rows on its own delivery until the turn that
// takes it confirms (the claim store's putDelivery, 20261101163106_parked_decisions). An issue it names can
// have left this tree while the task waited — a child a linger handed to Legion, a parked child a
// person's todo orphaned, a grandchild handed over beside its parent — and the tree it stands in
// now is the one that owes the person an answer, not this one.
//
// So this is where such a decision is dropped from the task, in one write: the rows whose issue
// has left the claim's tree lose this delivery's hold (record.Store.ReleaseHeldDecisions), which
// leaves each KEPT for its own tree to name, and the architect of each tree they are now owed to
// is written a fresh catch-up naming them at once, exactly as a hand-over writes one
// (workflow.Engine.CatchUpTheTreesOwed). The decisions whose issue the record still shows in this tree
// stay, in the order the task named them, and the text is written again from them by the wording
// the start that queued the task used (workflow.KeptDecisionsTask), behind the root's own first
// task where the task carried it (workflow.NarrowRootTask). An issue the record does not hold is
// kept rather than dropped: a person's decision is never lost, and this answer drops one only
// where the record says another tree is owed it. The start task names the roots that rest on the
// root's approval apart from its decisions (workflow.ArchitectStart.Resting),
// so a task written again names them again, as the record shows them now
// (workflow.ArchitectStartOf, workflow.NarrowRootTask), and a task left naming no decision still
// names them. A task left naming nothing at all is retired rather than sent, and its delivery's
// write releases whatever it still held.
//
// A task that also carries news of the approved design (supervise.Delivery.News: a root
// architect's entry start carries the kept decisions and the news it is owed) is narrowed in
// the start's own text, the one the news follows (record.DeliveryNews.Task), and the narrowed text
// and the news are rendered again by the one render every task of news goes through
// (narrowedNews, designNews, renderNews). So the news it carries is exactly what its text names,
// and no later send renders the text the start wrote, which still names the released decision.
//
// It is the machine that asks, because the machine owns the pending delivery: the hand-over that
// moved the issue commits in a transaction of its own, with no lock on this claim, and a task
// rewritten there would be overwritten by the machine's next write of what memory still held. The
// write here serializes with every fact (intake.SerializeFacts), since it writes the catch-up a
// ready would write, and takes no lock of the daemon's: the machine asks it holding its own.
//
// A resume task of a root a person answered (supervise.Delivery.Resume) is written here as well,
// and at every send of it, not where it was queued: the wait it answers is decoded from the
// delivery, and the gate and the ask mirror are read in this answer's own transaction, so the text
// says how the document stands at this send (resumeTaskNow). The news such a task carries follows
// that text, rendered again after it by the one render (narrowedNews), so its news is what the
// resume text the agent reads is sent with, and no send carries the news under the empty text the
// start queued. A held task a daemon of an earlier release queued carries no such mark, and is
// sent as the text it holds.
//
// Recheck the decisions at send time because an approval can replace a
// changes request while the delivery waits. A legacy approval receipt can
// also pick up a later draft version from its gate.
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
	// decided is the kept decisions' own text as this send writes it again
	// (workflow.KeptDecisionsTask). The record every rewrite of a recorded root reads
	// (workflow.NarrowRootTask): the tree's root as the record holds it at the narrowing, and what
	// its first task is derived from, read by the reader every start of a root architect reads it
	// through (workflow.ArchitectStartOf). Every such rewrite names the roots that rest on the
	// root's approval from it (its Resting), and one whose task is of an entry, and so carries the
	// first-task instruction, takes the first task's shape from it too. The reads are made only
	// where the task is rewritten (narrowed): a decision or the kept approval was dropped, or the
	// held task does not carry decided, as when the latest version the kept approval names moved.
	var decided string
	var narrowed bool
	var root *record.Issue
	var start workflow.ArchitectStart
	var left []record.DecisionMark
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := intake.SerializeFacts(ctx, tx); err != nil {
			return fmt.Errorf("serialize the narrowing with every fact: %w", err)
		}
		holds, err := w.records.HeldKeptRefs(ctx, tx, c.Token, d.ID)
		if err != nil {
			return err
		}
		stays, left, root = record.KeptDecisions{KeptApproval: named.KeptApproval}, nil, nil
		// A pair a task of an earlier release kept of its `decisions` step names a document no step
		// of this release records, so the rewrite names no approval, as the record's read of the pair
		// leaves it (record.Store.UnclaimedKept).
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
		gates, filtered, err := workflow.ForgetSuperseded(ctx, tx, w.records, w.gatedSteps, c.Tree, stays)
		if err != nil {
			return err
		}
		decided, stays = workflow.KeptDecisionsTask(gates, w.gatedSteps, c.Tree, filtered)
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
	// A task that carries the root's own first task keeps it: a decision leaving this tree, or one
	// that is no longer the person's word (workflow.SupersedingApproval), says nothing about whether
	// the tree has been taken up, and a rewrite from the decisions alone would hand a fresh
	// architect the empty task that instruction exists to replace. Which task carries it is the
	// entry the delivery is of, never the task's text (workflow.NarrowRootTask says why). A root
	// the record now shows past admitted under its own power is served no first task, so its
	// rewrite is the decisions' own and the resting roots; with no root recorded there is nothing
	// to write one from either, so the rewrite is the decisions' own alone there, as it always was.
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

// resumeTaskNow describes the recorded answer and the questions still open.
func (w *workflowRuntime) resumeTaskNow(ctx context.Context, c supervise.Claim, d supervise.Delivery) (string, error) {
	var waiting record.Awaiting
	if err := json.Unmarshal(d.Resume, &waiting); err != nil {
		return "", fmt.Errorf("decode the wait the resume task of %s answers: %w", c.Token, err)
	}
	var task string
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		task, err = workflow.ResumeAwaitedRootTask(ctx, tx, w.records, c.Tree, waiting)
		return err
	}); err != nil {
		return "", fmt.Errorf("read the questions of %s for its resume task: %w", c.Tree, err)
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
