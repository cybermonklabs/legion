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
// takes it confirms (the claim store's putDelivery, 20261101163106_parked_decisions). An issue it
// names can have left this tree while the task waited — a child a person took out from under its
// parent and set back to todo, which admission re-admits as a root of its own (the orphan rule) —
// and the tree it stands in now is the one that owes the person an answer, not this one.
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
// It is the machine that asks, because the machine owns the pending delivery: the re-admission that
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
// Every kept decision and kept approval the task still names is asked again at this send, against
// the gates as the record holds them now (workflow.SupersedingApproval): one that is no longer the
// person's word — a changes request a later approval answered, or an approval a later approval
// replaced or a later changes request cleared — would tell or ask them what they have since
// decided otherwise, so the sentence is dropped (workflow.KeptDecisionsTask), and the row of such a
// decision is deleted in the same write (workflow.ForgetSuperseded). A kept approval the step's
// gate holds while the step stands open is dropped and its row deleted the same way, whichever
// approval opened the step: the person's own, or an ancestor's, beside which the gate keeps the
// person's apart (record.DesignGate.KeptPerson). Nothing is owed for an approval the gate held
// while the step stood open, so no later send asks the architect to request approval again.
//
// A kept approval that the told standing alone withholds (workflow.KeptApprovalWithheld: it still
// stands and the step's gate does not stand open, but the step was told open and a newer version
// owes its digest) is dropped from the task as well, and nothing has ended its row: no later
// decision superseded it, and workflow.ForgetSuperseded forgot nothing. So the same write clears
// this delivery's hold on that row (record.Store.ReleaseHeldApproval), which leaves it KEPT, as a
// start or a ready that composes in that window leaves it (workflow.ParkedDecisionTask). The
// delivery's confirmation deletes every row the delivery holds, so it then deletes no row whose
// approval this task did not name, and once the owed digest reports the approval not current and
// the step is told closed, the next start or ready names it at the version the gate records
// then. No catch-up is written for it: it is owed to this tree still, and a catch-up composed in
// the window would withhold it as this send does. A kept approval that no longer stands is
// dropped while this delivery keeps its hold on that row, which the confirmation deletes.
//
// What stays is written again from the gates as they stand at this send
// (workflow.KeptDecisionsTask), and the task is rewritten wherever the held task does not carry
// that text as this send writes it, not only where an item was dropped: the kept approval's
// sentence names as the latest version the higher of the pair's and the one the step's gate
// records now, so a task held while a newer version was written names that version when it is
// sent, where the step is told closed then. A task that carries the text as this send writes it,
// and drops nothing, is answered with the bytes it holds.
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
