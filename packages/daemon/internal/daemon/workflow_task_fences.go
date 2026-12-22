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
// A task that names no plan task, as a release before deliveries named one queued it, is held to
// the run it is provably of (unnamedTaskOf): the run its entry raised for its role where it keeps
// an entry, else the one task whose steps its claim ran at the generation. A keyed agent's claim
// that ran several tasks binds it to none, and it is dropped rather than sent to the task its
// claim runs now: neither the issue's phase nor the role's newest run says whose work it was.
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
		if d.ID != "" && d.Phase != "" && d.PlanTask == "" {
			task, bound, err := w.unnamedTaskOf(ctx, tx, c, d, generation)
			if err != nil || !bound {
				stands = false
				return err
			}
			d.PlanTask = task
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

// unnamedTaskOf is the plan task a task d that names none is of, read in tx, and true: the task of
// the run of c's claim whose start raised d's entry for d's role (c's where d names none) at
// generation, where d keeps an entry and that run is stored (record.Store.RunOfEntry), else the
// one task whose steps c's claim ran at generation (record.Store.TasksOfClaim). It is "" and false
// where neither binds d: the claim ran the steps of several tasks, or of none.
func (w *workflowRuntime) unnamedTaskOf(ctx context.Context, tx pgx.Tx, c supervise.Claim, d supervise.Delivery, generation uint64) (string, bool, error) {
	if d.Entry > 0 {
		role := d.Role
		if role == "" {
			role = c.Role
		}
		run, found, err := w.records.RunOfEntry(ctx, tx, c.Issue, generation, c.Token, role, d.Entry)
		if err != nil || found {
			return run.Ref.Task().String(), found, err
		}
	}
	tasks, err := w.records.TasksOfClaim(ctx, tx, c.Issue, generation, c.Token)
	if err != nil || len(tasks) != 1 {
		return "", false, err
	}
	return tasks[0], true, nil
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
// its task's leaving its merge (workflow's endRetroBesideMerge) each end the retro as stopped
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

// rootRunHears answers supervise's Deps.RootRunHears from one read of the root issue's record, in
// a read-only transaction of its own: whether d, a root architect's task held by a launch that
// waited across its tree's close and reopen, is of the run the root's architect of c's tree runs
// on, the tree's run (record.Issue.ArchitectGeneration), which is the run such a task is stamped
// with (the workflow's start of it, record.Issue.GenerationOf) and which a root's next change
// leaves, and whether that root has an architect to hear it (workflow.ArchitectHears, as
// rootHears reads it). The run and the answer come from the same read: a re-admission that commits
// between two reads raises the tree's run and can give the root its slot, so a run read before it
// and an answer read after it would launch an earlier run's task. A tree no issue backs stands in
// no run, and answers false.
func (w *workflowRuntime) rootRunHears(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
	var holds bool
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		holds = false
		root, err := w.records.Issue(ctx, tx, c.Tree)
		if err != nil || root == nil || root.ArchitectGeneration() != d.Generation {
			return err
		}
		holds, err = workflow.ArchitectHears(ctx, tx, w.records, *root, w.gatedSteps)
		return err
	}); err != nil {
		return false, fmt.Errorf("read whether the root of %s stands in run %d and has an architect to hear its task: %w", c.Tree, d.Generation, err)
	}
	return holds, nil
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

// worksCurrentRun answers the supervisor's question of whether c still works its issue's current
// run (supervisor.worksCurrentRun), which decides whether c's background work holds another claim's
// adoption of the issue's working copy (supervisor.claimBackgroundWork), in one read-only
// transaction. An architect does: it owns its issue in every phase, and its background work, a
// subagent among it, may write in the issue's copy. Any other role does while it works an open
// step of the issue's run (openStepRun), except its retro: a worker in its retro, beside the merge
// or after it, has handed off its work on the copy, and the retro's task names no phase and adopts
// no copy (workflow's handRetroTask). Its open retro run would otherwise keep its jobs holding the
// merger's task for as long as the retro stands, up to its bound; its turns still hold through
// claimInTurn. A claim on an issue the daemon does not record does, as stepStands holds such a
// claim's task: the workflow never made it.
func (w *workflowRuntime) worksCurrentRun(ctx context.Context, c supervise.Claim) (bool, error) {
	if c.Role == claim.RoleArchitect {
		return true, nil
	}
	works := true
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := w.records.Issue(ctx, tx, c.Issue)
		if err != nil || issue == nil {
			return err
		}
		var at phase.Phase
		_, at, works, err = openStepRun(ctx, w.records, tx, issue.Key, issue.Generation, c.Token)
		works = works && at != phase.Retro
		return err
	}); err != nil {
		return false, fmt.Errorf("read whether %s's %s works the issue's current run: %w", c.Issue, c.Role, err)
	}
	return works, nil
}

// openStepRun is the run token's claim works at an open step of issue's run generation, and that
// step's phase: the run the claim runs or last ran there (record.Store.RunOfClaim) is open and of
// that run, its kind and role name a phase, and its step still stands at that phase
// (record.Store.StandingRun, held to that run's task, role and entry). works is false for a claim
// that works no such step: one whose step has ended, one whose run is of an earlier run of the
// issue, and one that ran no step of it. It is the one statement of that rule for the reader that
// asks whether a claim works its issue now: the background hold of another claim's adoption of the
// issue's working copy (workflowRuntime.worksCurrentRun).
func openStepRun(ctx context.Context, records record.Store, tx pgx.Tx, issue string, generation uint64,
	token claim.Token) (run record.Run, at phase.Phase, works bool, err error) {
	run, found, err := records.RunOfClaim(ctx, tx, issue, generation, token)
	if err != nil || !found || run.Mark != record.RunOpen || run.Ref.Generation() != generation {
		return record.Run{}, "", false, err
	}
	at, known := run.Phase()
	if !known {
		return record.Run{}, "", false, nil
	}
	standing, stands, err := records.StandingRun(ctx, tx, record.RunScope{Issue: issue, Generation: generation, Claim: token,
		Phase: at, PlanTask: run.Ref.Task().String(), Role: run.Role, Entry: run.Entry.Entry})
	if err != nil || !stands || standing.Ref != run.Ref {
		return record.Run{}, "", false, err
	}
	return run, at, true, nil
}
