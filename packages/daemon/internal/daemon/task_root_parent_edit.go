package daemon

import (
	"context"
	"fmt"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const rootParentReadSource = "dispatch-root-parent"

func (q *taskIssueQueue) recordRootParent(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint, readEvent taskIssueEventRead) error {
	w := q.work
	lateRead := hint.Lifecycle && snapshot.Revision > hint.Revision
	if w.records == nil || w.engine == nil || hint.Kind != "issue.updated" || !snapshot.Open || !hint.ParentChanged && !lateRead {
		return nil
	}
	recorded, err := w.recordOf(ctx, hint.Issue)
	if err != nil || recorded == nil || recorded.Status == record.DoneStatus || !claim.IsTreeRoot(recorded.Key, recorded.Tree) {
		return err
	}
	change, issue, err := intake.ReadTaskIssueLifecycle(ctx, readEvent, hint)
	if err != nil {
		return err
	}
	if !change.ParentChanged {
		if !lateRead || !recorded.Behind(snapshot.Revision) {
			return nil
		}
		later, err := intake.TaskParentChangedAfter(ctx, w.dispatch.EventsPage, hint.Issue, max(hint.Revision, recorded.LastDispatchSeq), snapshot.Revision)
		if err != nil || !later {
			return err
		}
	}
	if snapshot.Revision > issue.Seq {
		current, err := w.dispatch.IssueRow(ctx, hint.Issue)
		if err != nil {
			return err
		}
		if current.Key != hint.Issue || current.LastSeq < snapshot.Revision {
			return fmt.Errorf("Dispatch shows %s at revision %d, behind its workflow at %d", current.Key, current.LastSeq, snapshot.Revision)
		}
		issue = intake.ObservedIssue(current)
	}
	var chain []string
	if issue.QueuesUnderParent(recorded) {
		if chain, err = w.chainOf(ctx, ancestry{}, issue.Key, issue.Parent); err != nil {
			return err
		}
	}
	source := "dispatch"
	if hint.Lifecycle || hint.Labelled {
		source = rootParentReadSource
	}
	_, err = intake.ApplyFact(ctx, w.pool, source, intake.DispatchEventID(hint.Event),
		intake.RootParentRead{Issue: issue.Key, Parent: issue.Parent, Ancestry: chain, Seq: issue.Seq}, w.engine)
	return err
}
