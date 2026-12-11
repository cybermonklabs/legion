package workflow

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// dropFixWay is the one act of a stop of a task, a leave of its issue and a new generation of its
// run on the task's fix: the latest fix of w's task of issue whose way is not taken (Way 0), in
// whatever state, takes no way (wayNone) in one write. A fix that reads its job or runs ends
// stopped at the task's head (endFix), so a later read of its job starts nothing and the task's
// next failure may start a fix of its own; where it ran, its claim gets the step_stop the running
// step of a stop gets, said as said ("" for a leave or a new generation, whose claims their own
// acts stop). A fix that ended with its way pending keeps its result and its end. A fix whose way
// is taken is left as it is.
//
// At a stop that marks a fix so, the owner is told by one task-stopped notice of the fix, with no
// StoppedBy, so it reaches an owner that made the stop as well: the fix ended with the stop, and
// where the work beside it stands (besideWorkSentence). A stop deletes no branch beside a fix, since
// a todo on the root starts the task again and that work can be the only copy. A leave and a new
// generation defer the deletion of every branch beside the task's fixes at that generation until
// every old-generation start of that task ended (factRuns.deleteAfterOldRuns), whatever the latest
// fix's way.
func (e *Engine) dropFixWay(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, said string) error {
	if !w.Stored {
		return nil
	}
	if said == "" {
		runs, err := factRunsOf(ctx)
		if err != nil {
			return err
		}
		if runs.deleteAfterOldRuns == nil {
			runs.deleteAfterOldRuns = map[runAt]record.Issue{}
		}
		runs.deleteAfterOldRuns[runAt{issue: issue.Key, generation: issue.Generation, place: record.StepPlace{Task: w.Task}}] = issue
	}
	fix, err := e.store.LatestFix(ctx, tx, issue.Key, issue.Generation, w.Task)
	if err != nil || fix == nil || fixWay(fix.Way) != wayPending {
		return err
	}
	fix.Way = int(wayNone)
	if fix.State == record.FixEnded {
		if err := e.store.UpdateFix(ctx, tx, *fix); err != nil {
			return err
		}
		return e.fixStopped(ctx, tx, issue, *fix, said)
	}
	ran := fix.State == record.FixRunning
	pr, err := e.store.PullRequestOfTask(ctx, tx, issue.Key, w.Task)
	if err != nil {
		return err
	}
	if pr == nil && w.Branch != "" {
		// A new generation's rows are classified by that generation's plan (record's classify), so
		// the pull request of a task of the generation before is no longer found by its task: the
		// stopped task's own is the one on that task's branch, in the issue's own repository.
		if pr, err = e.store.PullRequestOnBranch(ctx, tx, issue.Key, w.Branch); err != nil {
			return err
		}
	}
	_, head := taskHead(pr)
	if err := e.endFix(ctx, tx, issue, w, fix, StepEnd{Result: ResultStopped}, head); err != nil {
		return err
	}
	if ran && said != "" {
		if err := e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{Op: "step_stop", Tree: issue.Tree, Role: claim.RoleImplementer,
			Generation: issue.Generation, Reason: said}); err != nil {
			return err
		}
	}
	return e.fixStopped(ctx, tx, issue, *fix, said)
}

// fixStopped tells the owner of the fix a stop of its task, said, marked as taking no way
// (dropFixWay): one task-stopped notice of the implementer, with no StoppedBy, so it reaches the
// owner even where the owner made the stop, naming the fix, that it ended with the stop, and where
// the commits of the fix and of each step beside it stand (besideWorkSentence), which the stop keeps.
// A leave and a new generation (said "") tell nothing here.
func (e *Engine) fixStopped(ctx context.Context, tx pgx.Tx, issue record.Issue, fix record.TaskFix, said string) error {
	if said == "" {
		return nil
	}
	return e.notice(ctx, tx, issue.Key, record.Notice{Kind: "task-stopped", Role: claim.RoleImplementer, Phase: phase.Implementing,
		Reason: fmt.Sprintf("Fix %d of task %s ended with the stop.", fix.Fix, fix.Task) + besideWorkSentence(issue.Key, issue.Generation, fix.Task, fix.Fix)})
}

// dropRunFix is dropFixWay on the walk of every task of issue's run as the store holds it
// (scopes), preserving each task's own branch.
func (e *Engine) dropRunFix(ctx context.Context, tx pgx.Tx, issue record.Issue, said string) error {
	scopes, err := e.scopes(ctx, tx, issue)
	if err != nil {
		return err
	}
	for _, s := range scopes {
		if err := e.dropFixWay(ctx, tx, s.issue, s.walk, said); err != nil {
			return err
		}
	}
	return nil
}
