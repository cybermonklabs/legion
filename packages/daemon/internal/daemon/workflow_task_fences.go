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

// stepStands checks a delivery or start against its own task and entry, not the issue's phase
// or the latest work of its claim. A delivery with generation zero uses the current generation.
// An unrecorded issue is not workflow work, so the workflow does not refuse a start on it.
func (w *workflowRuntime) stepStands(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
	stands := true
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := w.records.Issue(ctx, tx, c.Issue)
		if err != nil || issue == nil {
			return err
		}
		generation := d.Generation
		switch {
		case generation == 0:
			generation = issue.Generation
		case generation != issue.Generation:
			stands = false
			return nil
		}
		entry := d.Entry
		if entry == 0 {
			entry = d.PhaseAssignmentEntry
		}
		role := d.Role
		reportedJoin := d.ID == "" && d.ReportedJoin
		if d.ID == "" && role == "" && d.Task == "" && entry == 0 && !d.NewsOnly &&
			(c.Role == claim.RoleTester || c.Role == claim.RoleReviewer) {
			// A legacy work-free start can only bring back the claim's own joined role.
			role, reportedJoin = c.Role, true
		}
		run, holds, err := stepStandsIn(ctx, tx, w.records, record.RunScope{Issue: c.Issue, Generation: generation,
			Claim: c.Token, Phase: d.Phase, PlanTask: d.PlanTask, Role: role, Entry: entry, ReportedJoin: reportedJoin})
		stands = holds
		if err == nil && stands && c.Role == claim.RoleMerger && d.Phase == phase.Merging && c.SignOffMarked() {
			stands = signOffRunHolds(run, c.SignOffMarkEntry)
		}
		return err
	}); err != nil {
		return false, fmt.Errorf("read %s for the step of its task: %w", c.Issue, err)
	}
	return stands, nil
}

// stepStandsIn reads the exact run for ordinary phase work. A retro already running at the
// close keeps its worker on the entry the close recorded, even after leaving the issue's
// phases. A retro opened after the close (entry zero) gets a separate task of no phase.
func stepStandsIn(ctx context.Context, tx pgx.Tx, records record.Store, scope record.RunScope) (record.Run, bool, error) {
	if scope.Phase == phase.Retro {
		stands, decided, err := records.RetainedRetroStands(ctx, tx, scope)
		if err != nil || decided {
			return record.Run{}, stands, err
		}
	}
	return records.StandingRun(ctx, tx, scope)
}

func signOffRunHolds(run record.Run, entry int64) bool {
	return entry != 0 && run.Entry.Entry == entry && run.Entry.Given != ""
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
// daemon's clock. A root the record does not hold holds the task, as stepStands holds a task of an
// issue it does not record.
func (w *workflowRuntime) retroWakeHolds(ctx context.Context, key string) (bool, error) {
	return w.readRetroWake(ctx, key, nil)
}

func (w *workflowRuntime) readRetroWake(ctx context.Context, key string, generation *uint64) (bool, error) {
	stands := false
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		root, err := w.records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if root == nil {
			stands = generation == nil
			return nil
		}
		if generation != nil && root.GenerationOf("start", claim.RoleArchitect) != *generation {
			return nil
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
// the record does not hold holds the task, as stepStands holds a task of an issue it does not
// record.
func (w *workflowRuntime) retroAfterCloseHolds(ctx context.Context, key string, run supervise.RetroRun) (bool, error) {
	return w.readRetroAfterClose(ctx, key, run, "")
}

func (w *workflowRuntime) readRetroAfterClose(ctx context.Context, key string, run supervise.RetroRun, agent claim.Token) (bool, error) {
	open := false
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := w.records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if issue == nil {
			open = agent == ""
			return nil
		}
		retro, err := w.records.RunRetro(ctx, tx, key, uint64(run))
		open = retro != nil && retro.Open() && record.RetroTaskHolds(*issue, uint64(run))
		if open && agent != "" {
			open = retro.AfterClose() && retro.Agent == agent
		}
		return err
	}); err != nil {
		return false, fmt.Errorf("read whether the retro of no phase, after the close or beside the merge, of run %d of %s is open: %w", run, key, err)
	}
	return open, nil
}

// specialStartHolds adds the accepted launch's identity to the existing workflow checks.
func (w *workflowRuntime) specialStartHolds(ctx context.Context, key string, token claim.Token, start supervise.StartWork) (bool, error) {
	switch fence := start.Fence; fence.Special {
	case supervise.StartRetro:
		return w.readRetroAfterClose(ctx, key, fence.RetroRun, token)
	case supervise.StartRetroWake:
		return w.readRetroWake(ctx, key, &start.Generation)
	case supervise.StartCheckWake:
		var holds bool
		err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			issue, err := w.records.Issue(ctx, tx, key)
			if err != nil || issue == nil {
				return err
			}
			check, err := workflow.CheckWakeOf(ctx, w.records, tx, *issue, token, fence.CheckLook.OpenedAt)
			holds = check != nil && check.Role == fence.Role
			return err
		})
		if err != nil {
			return false, fmt.Errorf("read the check between looks for claim %s: %w", token, err)
		}
		return holds, nil
	default:
		return false, nil
	}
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

// rootRun answers supervise's Deps.RootRun from the issue record: the run the root's architect of
// c's tree runs on, the tree's run (record.Issue.ArchitectGeneration), which is the run a root
// architect's task is stamped with (the workflow's start of it, record.Issue.GenerationOf), and
// which such a task held by a launch that waited across the tree's close and reopen must be of to
// launch the claim. A root's next change raises the root's own generation and leaves this run. A
// tree no issue backs stands in no run, and answers 0.
func (w *workflowRuntime) rootRun(ctx context.Context, c supervise.Claim) (uint64, error) {
	root, err := w.recordedIssue(ctx, c.Tree)
	if err != nil {
		return 0, fmt.Errorf("read the run the root of %s stands in: %w", c.Tree, err)
	}
	if root == nil {
		return 0, nil
	}
	return root.ArchitectGeneration(), nil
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
