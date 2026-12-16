package workflow

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// BacklogStoppedTasks moves to backlog each issue of the engine's project whose tasks a release
// before stopped, and answers the keys it moved. This release has no stopped task: a stop was a
// person's or an owner's decision, and backlog is its form now (dispatch://INFRA-9097/comment/38bcdbc5-962c-4c40-90ae-91e1eb7ac639),
// so each stop is carried over once. Migration 20261215174634 put each such task of an issue's run
// back where it stood and recorded it (record.StoppedTaskBacklogs); the daemon's first boot of this
// release runs this before the listing's reconcile, its first admission pass and its boot fact, so
// no recorded task starts first. It is the conversion of those stops alone: the daemon gains no
// move of an issue to backlog of its own, and nothing else calls this.
//
// For each recorded issue still in the workflow at the recorded generation, it queues Dispatch's
// status write to backlog over the status Dispatch shows (record.OrdinaryStatusWrite), with its
// reason posted on the issue first; it applies the move as a person's move to backlog is applied
// (leave: the pause of a run that started, the leave of one that never did), and records backlog as
// the issue's status, so Dispatch's event of that write, which reaches the daemon after its first
// admission pass, reads as an edit; it tells the project's controller, naming the issue and the
// tasks, and logs a line. Every recorded issue's record is then deleted, a moved one's and one that
// left the workflow or began a later run since, so each is moved once and a boot that runs again
// moves nothing.
func (e *Engine) BacklogStoppedTasks(ctx context.Context, tx pgx.Tx) ([]string, error) {
	backlogs, err := record.StoppedTaskBacklogs(ctx, tx, e.cfg.Project)
	if err != nil {
		return nil, err
	}
	var moved []string
	for _, b := range backlogs {
		issue, err := e.store.Issue(ctx, tx, b.Issue)
		if err != nil {
			return nil, err
		}
		if issue != nil && issue.Generation == b.Generation && record.InWorkflow(*issue) {
			if err := e.backlogStopped(ctx, tx, *issue, b.Tasks); err != nil {
				return nil, err
			}
			moved = append(moved, b.Issue)
		} else {
			e.logOnCommit(ctx, "workflow: an issue whose task a release before stopped stands out of that run or out of the workflow; the boot moves nothing of it",
				"issue", b.Issue, "generation", b.Generation, "tasks", b.Tasks)
		}
		if err := record.DeleteStoppedTaskBacklog(ctx, tx, b.Issue); err != nil {
			return nil, err
		}
	}
	return moved, nil
}

// backlogStopped moves issue, whose tasks a release before stopped, to backlog (BacklogStoppedTasks).
func (e *Engine) backlogStopped(ctx context.Context, tx pgx.Tx, issue record.Issue, tasks []string) error {
	named := "task " + tasks[0]
	if len(tasks) > 1 {
		named = "tasks " + strings.Join(tasks, ", ")
	}
	reason := fmt.Sprintf("Legion moved %s to backlog: the release before stopped its %s, and this release stops no task, so a stop is a move to backlog. "+
		"Move it to todo to start its work again where it stands.", issue.Key, named)
	if err := e.enqueue(ctx, tx, issue.Key, record.OrdinaryStatusWrite(record.BacklogStatus, issue.DispatchStatus, reason)); err != nil {
		return err
	}
	if err := e.leave(ctx, tx, issue, record.BacklogStatus, "Legion's first boot of this release, for the stop the release before made"); err != nil {
		return err
	}
	now, err := e.store.Issue(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	if now == nil {
		return fmt.Errorf("move %s to backlog: the issue is no longer recorded", issue.Key)
	}
	now.Status = record.BacklogStatus
	if err := e.WriteIssue(ctx, tx, *now); err != nil {
		return err
	}
	if err := e.enqueue(ctx, tx, issue.Key, record.ControllerNotice(record.Notice{Kind: record.StoppedTaskBacklogNotice, Role: claim.RoleArchitect, Reason: reason})); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: the first boot of this release moved an issue whose task the release before stopped to backlog",
		"issue", issue.Key, "generation", issue.Generation, "tasks", tasks)
	return nil
}
