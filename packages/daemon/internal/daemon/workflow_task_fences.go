package daemon

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// stepStands answers supervise's Deps.StepStands from the record, in one read-only transaction: a
// task carries the phase and the run (generation) it was queued for, and it is still the work of
// its claim while the claim runs an open run of the issue at that phase and run whose task is
// neither held nor stopped (stepStandsIn, over record.Store.StepStands). Once that run ended — its
// task moved to another step, or a stop ended it — or its task is held, or the issue is on another
// run, a delivery still queued for it is finished work and is dropped rather than sent. The step
// is read by the run, never by the issue's phase: one role runs several phases — the implementer
// runs implementing and retro, and the role the project's `production_check` named at the open
// (record.ProductionCheck.Role) runs each look of the check — and a task written for the first is
// not the work of the third; two tasks of one plan stand at two phases at once, each of its own
// run. The run is compared too, against the issue's, because a re-admission can restart the
// issue in the phase it stood in: an end of a claim's session that keeps its queued task (supervise's
// settle) would, without it, send the run that is over's task into the new run at the claim's next
// start, ahead of the new run's own. A task of no run (generation 0) is read at the issue's run.
// A task that carries a phase entry (Delivery.Entry) is held to it as well: one of an entry below
// the one its claim's run stands on now (record.Store.RunOfClaim, the run the claim runs or last ran
// at the task's generation, as the outbox's start fence reads it, startEntry) is work a later entry
// has superseded, so it is dropped, which closes the window between the outbox's start fence and
// the delivery. Such a task, and one that names a plan task (Delivery.PlanTask), is dropped too
// where the claim ran no run at that generation, or that run is of another task or role than the
// task names.
// A task that names no plan task, as a release before deliveries named one queued it, is held to
// the run it is provably of (unnamedTaskOf): the run its entry raised for its role where it keeps
// an entry, else the one task whose steps its claim ran at the generation. A keyed agent's claim
// that ran several tasks binds it to none, and it is dropped rather than sent to the task its
// claim runs now: neither the issue's phase nor the role's newest run says whose work it was.
//
// A delivery of no phase holds here. Only the workflow names one, so an operator's delivery made
// by hand through the API is not dropped for the step its issue stands at: the operator asked for
// it, was answered 200, and dropping it would make the work silently not happen. An architect's
// task belongs to no phase and names none for the same reason. This predicate is not the only
// way a delivery ends: an end of the claim's session retires an unconfirmed one that names a
// phase, the phase it is ending (supervise's settle).
//
// Nothing else on the delivery would answer this: the id names the task entry and nothing of the
// step, and the task text is the workflow's prose. The phase is typed data, persisted with the
// delivery, and no path rewrites it.
//
// The steps of a join stand at the phase of its first step, `testing` for tester+reviewer, so the
// issue stays in it while a step that has reported waits for the other. So a task of the tester or
// the reviewer is judged by the claim's own run too, never by the issue's phase: a task queued for
// a step whose run has ended, one a provider error took back among them, holds no longer, since the
// ladder would hand its agent the work it has reported. A start names no task (supervise's
// startHolds, a delivery with no id), and is judged by the same read of its claim's run.
//
// A claim on an issue the daemon does not record holds too. The workflow never deletes an issue,
// so there is no record only for a claim the workflow never made — the operator's own spawn, whose
// issue key need not be an issue key at all.
//
// A marked merger (supervise.Claim.SignOffMarked) is held to its work's entry too, read in the same
// transaction (signOffEntryHolds). A task or launch of an earlier entry no longer holds after
// the task moves back out of merging and enters it again.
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
		if stands, err = stepStandsIn(ctx, tx, w.records, c.Issue, generation, c.Token, d.Phase); err != nil {
			return err
		}
		if !stands && d.ID == "" {
			stands, err = reportedJoinedStartStands(ctx, tx, w.records, *issue, generation, c, d)
		}
		if err != nil || !stands {
			return err
		}
		if d.ID != "" && d.Phase != "" && d.PlanTask == "" {
			task, bound, err := w.unnamedTaskOf(ctx, tx, c, d, generation)
			if err != nil || !bound {
				stands = false
				return err
			}
			d.PlanTask = task
		}
		// A task of an entry its claim's run has left is dropped rather than sent, the rule the
		// outbox's start fence judges a start of that entry by (entryHolds), under the same guard the
		// fence reads it at (the outbox's start): only a task that carries an entry or a plan task and
		// names a phase is held to it, against the run the claim runs or last ran at the generation,
		// read as the fence reads it (startEntry, record.Store.RunOfClaim). It closes the window
		// between that fence's read and the delivery: a move that raises the entry between them
		// leaves the task dropped.
		if (d.Entry > 0 || d.PlanTask != "") && d.Phase != "" {
			run, found, err := w.records.RunOfClaim(ctx, tx, c.Issue, generation, c.Token)
			if err != nil {
				return err
			}
			if !found || run.Ref.Generation() != generation ||
				d.PlanTask != "" && run.Ref.Task().String() != d.PlanTask ||
				d.Role != "" && run.Role != d.Role {
				stands = false
				return nil
			}
			if d.Entry > 0 {
				stands = entryHolds(d.Entry, run.Entry.Entry)
			}
		}
		if stands && c.Role == claim.RoleMerger && d.Phase == phase.Merging && c.SignOffMarked() {
			stands, err = signOffEntryHolds(ctx, w.records, tx, *issue, c.SignOffMarkEntry)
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

// reportedJoinedStartStands preserves a start that brings a reported joined worker back while its
// task still stands at that join. It never admits a queued task: those must not repeat the report.
func reportedJoinedStartStands(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, generation uint64, c supervise.Claim, d supervise.Delivery) (bool, error) {
	if c.Role != claim.RoleTester && c.Role != claim.RoleReviewer {
		return false, nil
	}
	run, found, err := records.RunOfClaim(ctx, tx, issue.Key, generation, c.Token)
	if err != nil || !found {
		return false, err
	}
	if run.Mark != record.RunOpen || run.Role != c.Role || run.Ref.Kind() != record.PlaceStep ||
		d.PlanTask != "" && d.PlanTask != run.Ref.Task().String() || d.Role != "" && d.Role != run.Role {
		return false, nil
	}
	stored, err := records.Plan(ctx, tx, issue.Key, generation)
	if err != nil || stored == nil {
		return false, err
	}
	task, found := stored.TaskOf(run.Ref.Task().String())
	if !found || task.State != record.TaskRunning || task.Place.Kind != record.PlaceStep ||
		!slices.Contains(task.JoinReported, run.Ref.Position()) {
		return false, nil
	}
	steps := stored.Steps[task.Task]
	lead := slices.IndexFunc(steps, func(step record.PlanStep) bool { return step.Position == task.Place.Position })
	if lead < 0 || lead+1 >= len(steps) || !steps[lead+1].Together {
		return false, nil
	}
	end := lead + 1
	for end+1 < len(steps) && steps[end+1].Together {
		end++
	}
	if run.Ref.Position() < steps[lead].Position || run.Ref.Position() > steps[end].Position {
		return false, nil
	}
	leadRole := claim.Role(steps[lead].Role)
	leadRun, found, err := records.LatestRun(ctx, tx, issue.Key, task.Place.StepPlace(task.Task))
	if err != nil {
		return false, err
	}
	if found && leadRun.Ref.Generation() == generation &&
		(leadRun.Mark == record.RunOpen || slices.Contains(task.JoinReported, task.Place.Position)) {
		leadRole = leadRun.Role
	}
	at, ok := pods.RunPhase(record.PlaceStep, leadRole)
	return ok && at == d.Phase, nil
}

// stepStandsIn is the one rule of whether the step a task or a start of token's claim was queued
// for, at phase at on run generation of issue, still stands, read in tx: the claim runs an open
// run there whose task is not held (record.Store.StepStands). Its two judges are
// the supervisor's, of a delivery and of a start under the machine's lock (workflowRuntime's
// stepStands, supervise.Deps.StepStands), and the outbox's, of a start row before it acts
// (outbox's supervise).
//
// The retro after the close, or beside the merge, of run generation (record.RunRetro.Open) keeps
// its run open while the issue has left its phases, and decides a task of the retro phase on its
// own: such a task stands where that retro was running at the close (its Entry set). The close
// keeps that retro's turn and sends it no task of its own (workflow's retroAtClose), so
// this task is the retro's whole work: one the claim holds and no turn
// has taken yet, its claim booting after a resume, queued behind a turn of the agent's own or in a
// send's backoff, and one a provider error took back from the turn that had it, which goes again
// on the ladder. Dropped, it would leave the retro to end at its bound with no rating; held, its
// turn's completion is the retro's report (api's servedRetroRun, on the record's entry). A retro
// the close or the move into merging opened instead (Entry 0) is sent its own task of no phase,
// and a task of the retro phase does not stand, though that retro's run is open, so the agent is
// not handed the retro twice.
func stepStandsIn(ctx context.Context, tx pgx.Tx, records record.Store, issue string, generation uint64, token claim.Token, at phase.Phase) (bool, error) {
	if at == phase.Retro {
		retro, err := records.RunRetro(ctx, tx, issue, generation)
		if err != nil {
			return false, err
		}
		if retro != nil && retro.Open() {
			return retro.Entry > 0, nil
		}
	}
	return records.StepStands(ctx, tx, issue, generation, token, at)
}

// signOffEntryHolds is whether the merger of issue, read in tx, still stands on entry, given in the
// issue's generation: the entry of the merger's start a sign-off mark was written for
// (supervise.Claim.SignOffMarkEntry). A move back out of merging and each later entry into it
// leave it.
func signOffEntryHolds(ctx context.Context, records record.Store, tx pgx.Tx, issue record.Issue, entry int64) (bool, error) {
	now, merger, err := roleEntryTx(ctx, tx, records, issue.Key, claim.RoleMerger)
	if err != nil {
		return false, err
	}
	return entry != 0 && now == entry && merger.Entry.Given != "" && merger.Ref.Generation() == issue.Generation, nil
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
// its task's leaving its merge (workflow's endRetroBesideMerge) each end the retro as stopped
// and stop no claim of the issue, so a
// retro task still waiting on the retro's agent is dropped here rather than sent; a retro its
// report or its bound ended has nothing left to ask either. A run of which the record holds no
// retro is none open, as the outbox's fence of the retro's start reads it (retroHolds). An issue
// the record does not hold holds the task, as stepStands holds a task of an issue it does not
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
// (record.Store.StepStands). works is false for a claim that works no such step: one whose step
// has ended, one whose run is of an earlier run of the issue, and one that ran no step of it. It is
// the one statement of that rule for the reader that asks whether a claim works its issue now:
// the background hold of another claim's adoption of the issue's working copy
// (workflowRuntime.worksCurrentRun).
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
	stands, err := records.StepStands(ctx, tx, issue, generation, token, at)
	if err != nil || !stands {
		return record.Run{}, "", false, err
	}
	return run, at, true, nil
}
