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
		if stands, err = stepStandsIn(ctx, tx, w.records, c.Issue, generation, c.Token, d.Phase, d.PlanTask); err != nil {
			return err
		}
		if !stands && d.ID == "" {
			stands, err = reportedJoinedStartStands(ctx, tx, w.records, *issue, generation, c, d)
		}
		if err != nil || !stands {
			return err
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

func stepStandsIn(ctx context.Context, tx pgx.Tx, records record.Store, issue string, generation uint64, token claim.Token, at phase.Phase, task string) (bool, error) {
	if at == phase.Retro {
		retro, err := records.RunRetro(ctx, tx, issue, generation)
		if err != nil {
			return false, err
		}
		if retro != nil && retro.Open() {
			return retro.Entry > 0 && retro.Agent == token, nil
		}
	}
	return records.StepStands(ctx, tx, issue, generation, token, at, task)
}

func retroStartTaskHolds(payload record.SuperviseRequest, run record.Run) bool {
	return payload.Phase != phase.Retro || payload.PlanTask == "" || run.Ref.Task().String() == payload.PlanTask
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

// lookHolds fences a saved delivery on the claim's reporting role as well as the current look.
func (w *workflowRuntime) lookHolds(ctx context.Context, key string, role claim.Role, look supervise.CheckLook, lookID string) (bool, error) {
	var holds bool
	if err := store.TransactWith(ctx, w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		holds, err = record.ReadLookHolds(ctx, w.records, tx, key, role, look, lookID)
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
