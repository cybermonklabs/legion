package daemon

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// phaseHolds answers supervise's Deps.PhaseHolds from the issue record: a task carries the phase
// and the run (generation) it was queued for, so once the issue is in another phase, or on another
// run, a delivery still queued for that one is finished work and is dropped rather than sent. The
// phase is compared, not the role that works it: one role runs several phases — the implementer
// runs implementing and retro, and the role the project's `production_check` named at the open
// (record.ProductionCheck.Role) runs each look of the check — and a task written for the first is
// not the work of the third. The run is compared because a re-admission can restart the issue in the phase
// it stood in: an operator suspension keeps a claim's queued task (supervise's settle), so without
// it the operator's resume would send the run that is over's task into the new run, ahead of the
// new run's own. A task of no run (generation 0) is held to its phase alone. A task that carries a
// phase entry (Delivery.Entry) is held to it as well: one of an entry below the one its role's
// phases row stands at now is work a later entry has superseded, so it is dropped, which closes the
// window between the outbox's start fence and the delivery.
//
// A delivery of no phase holds here. Only the workflow names one, so an operator's delivery made
// by hand through the API is not dropped for the phase its issue is in: the operator asked for
// it, was answered 200, and dropping it would make the work silently not happen. An architect's
// task belongs to no phase and names none for the same reason. This predicate is not the only
// way a delivery ends: a suspension retires an unconfirmed one that names a phase, the phase it
// is ending (supervise's settle).
//
// Nothing else on the delivery would answer this: the id is rotated by a prompt retry, and the
// task text is the workflow's prose. The phase is typed data, persisted with the delivery, and no
// path rewrites it.
//
// A claim on an issue the daemon does not record holds too. The workflow never deletes an issue,
// so there is no record only for a claim the workflow never made — the operator's own spawn, whose
// issue key need not be an issue key at all. The comparison itself is record.PhaseHolds, which a
// test that wires this answer without a daemon calls too.
//
// One task holds although its issue has left its phase: a task of the retro phase of run g while
// the retro after the close of run g that was running at the close is open (record.RunRetro, its
// Entry set), read with the issue in the same read. The close keeps that retro's turn and sends it
// no task of its own (workflow's retroAtClose), so this task is the
// retro's whole work: one the claim holds and no turn has taken yet, its claim booting after a
// resume, queued behind a turn of the agent's own or in a send's backoff, and one a provider error
// took back from the turn that had it, which goes again on the ladder. Dropped, it would leave the
// retro to end at its bound with no rating; held, its turn's completion is the retro's report
// (api's servedRetroRun, on the record's entry). A retro the close started instead (Entry 0) is
// sent its own task of no phase, and the retro phase's task stays dropped, so the agent is not
// handed the retro twice.
//
// A marked merger (supervise.Claim.SignOffMarked) is held to its work's entry too, read in the same
// transaction (signOffEntryHolds): a task or a launch of merging it holds while the issue has moved
// back out of merging and entered it again, signed off or not, is of no work its mark was written
// for, so it is judged left at its admission and at the release of a parked launch.
func (w *workflowRuntime) phaseHolds(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
	var issue *record.Issue
	var retro *record.RunRetro
	var rows []record.PhaseRow
	signOffHolds := true
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if issue, err = w.records.Issue(ctx, tx, c.Issue); err != nil || issue == nil {
			return err
		}
		if d.Phase == phase.Retro && d.Generation > 0 && !record.PhaseHolds(issue, d.Phase, d.Generation) {
			if retro, err = w.records.RunRetro(ctx, tx, c.Issue, d.Generation); err != nil {
				return err
			}
		}
		if d.Entry > 0 && d.Phase != "" {
			rows, err = w.records.Phases(ctx, tx, c.Issue)
		}
		if err == nil && c.Role == claim.RoleMerger && d.Phase == phase.Merging && c.SignOffMarked() {
			signOffHolds, err = signOffEntryHolds(ctx, w.records, tx, *issue, c.SignOffMarkEntry)
		}
		return err
	}); err != nil {
		return false, fmt.Errorf("read %s for the phase of its task: %w", c.Issue, err)
	}
	if retro != nil && retro.Open() && retro.Entry > 0 {
		return true, nil
	}
	if !record.PhaseHolds(issue, d.Phase, d.Generation) || !signOffHolds {
		return false, nil
	}
	// A task of an entry its role has left is dropped rather than sent, the rule the outbox's start
	// fence judges a start of that entry by (entryHolds), under the same guard the fence reads it at
	// (the outbox's start): only a task that carries an entry and names a phase is held to it, where
	// the phases rows read above name the role's entry now. It closes the window between that fence's
	// read and the delivery: a move that raises the entry between them leaves the task dropped.
	if d.Entry > 0 && d.Phase != "" && !entryHolds(d.Entry, record.PhaseRowOf(rows, c.Role).Entry) {
		return false, nil
	}
	return true, nil
}

// signOffEntryHolds is whether the merger of issue, read in tx, still stands on entry, given in the
// issue's generation: the entry of the merger's start a sign-off mark was written for
// (supervise.Claim.SignOffMarkEntry). A move back out of merging and each later entry into it
// leave it.
func signOffEntryHolds(ctx context.Context, records record.Store, tx pgx.Tx, issue record.Issue, entry int64) (bool, error) {
	rows, err := records.Phases(ctx, tx, issue.Key)
	if err != nil {
		return false, err
	}
	merger := record.PhaseRowOf(rows, claim.RoleMerger)
	return entry != 0 && merger.Entry == entry && merger.Given.Entry == entry && merger.Given.Generation == issue.Generation, nil
}

// lookHolds answers supervise's Deps.LookHolds from the issue and production check records in one
// read-only transaction: a look's task holds only while the check is open, it is the check look
// names, look is its current look and is open, the issue is out of the workflow, and lookID is
// non-empty and matches the check's current look id (record.ReadLookHolds, record.LookHolds).
func (w *workflowRuntime) lookHolds(ctx context.Context, key string, look supervise.CheckLook, lookID string) (bool, error) {
	var holds bool
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		holds, err = record.ReadLookHolds(ctx, w.records, tx, key, look, lookID)
		return err
	}); err != nil {
		return false, fmt.Errorf("read %s for the production check look of its task: %w", key, err)
	}
	return holds, nil
}

// retroWakeHolds answers supervise's Deps.RetroWakeHolds from the record: whether the tree root
// key, whose architect's claim holds the task of a retro's wake, still takes that wake
// (workflow.RetroWakeStands, the rule the outbox's start of the wake is fenced on too), at this
// daemon's clock. A root the record does not hold holds the task, as phaseHolds holds a task of an
// issue it does not record.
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

// retroAfterCloseHolds answers supervise's Deps.RetroAfterCloseHolds from the record, in one
// read-only transaction: whether the retro Legion runs as a task of no phase, after the close of
// key or beside its merge, on the run the claim's held task names, is still open
// (record.RunRetro.Open), and the issue takes its task (record.RetroTaskHolds). A todo that takes
// the issue into a new run and a next change's start (workflow's EndOpenRetro, with its cause) and
// the merger's return out of merging (workflow's endRetroAtReturn) each end the retro as stopped
// and stop no claim of the issue, so a
// retro task still waiting on the retro's agent is dropped here rather than sent; a retro its
// report or its bound ended has nothing left to ask either. A run of which the record holds no
// retro is none open, as the outbox's fence of the retro's start reads it (retroHolds). An issue
// the record does not hold holds the task, as phaseHolds holds a task of an issue it does not
// record.
func (w *workflowRuntime) retroAfterCloseHolds(ctx context.Context, key string, run supervise.RetroRun) (bool, error) {
	open := true
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := w.records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return err
		}
		retro, err := w.records.RunRetro(ctx, tx, key, uint64(run))
		open = retro != nil && retro.Open() && record.RetroTaskHolds(*issue, uint64(run))
		return err
	}); err != nil {
		return false, fmt.Errorf("read whether the retro of no phase, after the close or beside the merge, of run %d of %s is open: %w", run, key, err)
	}
	return open, nil
}

// rootHears answers supervise's Deps.RootHears from the issue record: a root architect's task of a
// run names no phase, so no phase ever drops it, and it waits on the claim until that claim next
// runs — which a park, a hand back to `todo` or a linger can put generations later. The decisions
// such a task names are held by its delivery and told when the turn that takes it starts
// (store's holdKeptDecisions, tellKeptDecisions), so sending it while the tree has nobody to act on
// it would spend a person's decision on an architect no run of the root owns. The answer is the
// workflow's one reading of that question
// (workflow.ArchitectHears), which the hand-over of a released decision reads too, in a short
// read-only transaction of its own: a root that hears is one that is its tree's root, runs, does
// not linger and does not wait in `todo` for its slot.
//
// A claim on an issue the daemon does not record hears, as it holds for the phase: there is no
// record only for a claim the workflow never made.
func (w *workflowRuntime) rootHears(ctx context.Context, c supervise.Claim, _ supervise.Delivery) (bool, error) {
	var hears bool
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		root, err := w.records.Issue(ctx, tx, c.Tree)
		if err != nil || root == nil {
			hears = err == nil
			return err
		}
		hears, err = workflow.ArchitectHears(ctx, tx, w.records, *root, w.gatedSteps)
		return err
	}); err != nil {
		return false, fmt.Errorf("read whether the root of %s has an architect to hear its task: %w", c.Tree, err)
	}
	return hears, nil
}

// treeClosable answers supervise's Deps.TreeClosable: a tree a workflow issue backs closes when
// its linger expires, never on an operator's close of its root claim. The machine asks it where
// the close is decided rather than a round trip before it, for the operator's own close and for a
// refused stop of the tree's root, whose refusal then names that close. The workflow's linger
// close is never asked: it holds that same issue record, so asking would refuse exactly the
// closes the workflow is entitled to make. It is not a lock on what it reads: admission and the
// engine commit issue records in their own transactions and take no machine lock, so one can
// still land between this answer and the retire.
func (w *workflowRuntime) treeClosable(ctx context.Context, c supervise.Claim) (bool, error) {
	issue, err := w.recordedIssue(ctx, c.Tree)
	if err != nil {
		return false, fmt.Errorf("read whether a workflow issue backs tree %s: %w", c.Tree, err)
	}
	return issue == nil, nil
}

// recordedIssue reads one issue in a transaction of its own, which is what both supervisor
// predicates need: the machine asks them while holding its own lock, and neither answer may take
// a lock of the daemon's.
func (w *workflowRuntime) recordedIssue(ctx context.Context, key string) (*record.Issue, error) {
	var issue *record.Issue
	err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = w.records.Issue(ctx, tx, key)
		return err
	})
	return issue, err
}
