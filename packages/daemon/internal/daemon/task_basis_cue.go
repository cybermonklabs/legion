package daemon

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const basisCueSource = "dispatch-basis-cue"

func (q *taskIssueQueue) applyBasisCue(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint, readEvent taskIssueEventRead) error {
	w := q.work
	if hint.Kind != "issue.updated" || !hint.Accepted || hint.Lifecycle || !record.AcceptedStatus(snapshot.Status) ||
		!claim.KeyOfProject(w.dispatchProject, hint.Issue) {
		return nil
	}
	pending, err := store.ReadOnly(ctx, w.pool, "read the steps waiting on "+hint.Issue,
		func(ctx context.Context, tx pgx.Tx) ([]record.DesignGate, error) {
			return workflow.PendingOn(ctx, w.records, tx, hint.Issue)
		})
	if err != nil || len(pending) == 0 {
		return err
	}
	fact, err := intake.ReadTaskIssueFact(ctx, readEvent, hint)
	if err != nil {
		return err
	}
	issue, ok := fact.(intake.DispatchIssue)
	if !ok || !workflow.AncestorLeaves(issue) {
		return nil
	}
	if current, err := basisCueCurrent(ctx, w.dispatch.EventsPage, snapshot, issue); err != nil || !current {
		return err
	}
	cue := taskLifecycleFactWrite(func(ctx context.Context, tx pgx.Tx, settled intake.Fact) error {
		cued, ok := settled.(intake.DispatchIssue)
		if !ok {
			return nil
		}
		return w.engine.BasisIssueCue(ctx, tx, cued, snapshot.Status)
	})
	_, err = intake.ApplyFact(ctx, w.pool, basisCueSource, intake.DispatchEventID(hint.Event), issue, cue)
	return err
}

func basisCueCurrent(ctx context.Context, events func(context.Context, string, int64) (dispatch.EventPage, error), snapshot dispatch.WorkflowSnapshot, issue intake.DispatchIssue) (bool, error) {
	if !issue.StatusChanged || issue.Status != snapshot.Status || issue.Seq > snapshot.Revision {
		return false, nil
	}
	if issue.Seq == snapshot.Revision {
		return true, nil
	}
	moved, err := intake.TaskStatusMovedAfter(ctx, events, issue.Key, issue.Seq, snapshot.Revision)
	return err == nil && !moved, err
}
