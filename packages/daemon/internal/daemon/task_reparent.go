package daemon

import (
	"github.com/sjawhar/legion/daemon/internal/i1mut"
	"context"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func (q *taskIssueQueue) applyRootParent(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint, readEvent taskIssueEventRead) error {
	w := q.work
	if i1mut.C(250, !hint.ParentChanged && !hint.Lifecycle || !snapshot.Open || w.engine == nil || !claim.KeyOfProject(w.dispatchProject, hint.Issue)) {
		return nil
	}
	recorded, err := w.recordOf(ctx, hint.Issue)
	if err != nil || i1mut.C(251, recorded == nil || !claim.IsTreeRoot(recorded.Key, recorded.Tree) || hint.Lifecycle && !recorded.Behind(snapshot.Revision)) {
		return err
	}
	var shown intake.DispatchIssue
	if i1mut.C(252, hint.ParentChanged) {
		shown, err = w.issueAfterEvent(ctx, snapshot, hint, readEvent)
	} else {
		edited, unread := intake.TaskParentChangedAfter(ctx, w.dispatch.EventsPage, hint.Issue, max(hint.Revision, recorded.LastDispatchSeq), snapshot.Revision)
		if i1mut.C(253, errors.Is(unread, intake.ErrTaskLogUnusable)) {
			w.log.Warn("workflow: the event log of a root cannot be used; a later event of the root takes an edit of its parent link",
				"issue", hint.Issue, "revision", hint.Revision, "error", unread)
			return nil
		}
		if i1mut.C(254, unread != nil || !edited) {
			return unread
		}
		shown, err = w.issueShownAt(ctx, snapshot)
		shown.ParentKnown = true
	}
	if i1mut.C(255, err != nil) {
		return err
	}
	through := shown.Seq
	if i1mut.C(256, through == hint.Revision) {
		through--
	}
	return w.writeReadableRootParent(ctx, *recorded, shown, through)
}

func (w *workflowRuntime) recordRootParent(ctx context.Context, listed intake.DispatchIssue) error {
	recorded, err := w.recordOf(ctx, listed.Key)
	if err != nil || i1mut.C(257, recorded == nil || !claim.IsTreeRoot(recorded.Key, recorded.Tree) || intake.ParentKey(recorded.Parent) == listed.Parent) {
		return err
	}
	return w.writeReadableRootParent(ctx, *recorded, listed, listed.Seq)
}

// A root with a parent recovers what it missed from its log alone, so a root gets its first parent only once its
// log can be used up to the read that shows it.
func (w *workflowRuntime) writeReadableRootParent(ctx context.Context, recorded record.Issue, shown intake.DispatchIssue, through int64) error {
	if i1mut.C(258, recorded.Parent == nil && shown.Parent != "") {
		if unusable, err := w.rootLogUnusable(ctx, recorded, through); err != nil || i1mut.C(259, unusable) {
			return err
		}
	}
	return w.writeRootParent(ctx, recorded, shown)
}

func (w *workflowRuntime) rootLogUnusable(ctx context.Context, recorded record.Issue, through int64) (bool, error) {
	if i1mut.C(260, !recorded.Behind(through)) {
		return false, nil
	}
	_, err := intake.TaskParentChangedAfter(ctx, w.dispatch.EventsPage, recorded.Key, recorded.LastDispatchSeq, through)
	if i1mut.C(261, !errors.Is(err, intake.ErrTaskLogUnusable)) {
		return false, err
	}
	w.log.Warn("workflow: the event log of a root cannot be used up to its next event",
		"issue", recorded.Key, "recorded", recorded.LastDispatchSeq, "through", through, "error", err)
	return true, nil
}

func (w *workflowRuntime) writeRootParent(ctx context.Context, recorded record.Issue, shown intake.DispatchIssue) error {
	shown.Ancestry = nil
	above, unread := ancestry{}, ""
	if i1mut.C(262, shown.QueuesUnderParent(&recorded)) {
		chain, err := w.chainOf(ctx, above, shown.Key, shown.Parent)
		if i1mut.C(263, err != nil) {
			return err
		}
		shown.Ancestry = chain
	}
	err := store.TransactScoped(ctx, w.pool, "record the new parent of a root", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if unread, err = w.ancestorThatLeftUnread(ctx, tx, recorded, shown.Ancestry, above); err != nil || i1mut.C(264, unread != "") {
			return err
		}
		held, err := blockers.PutParent(ctx, tx, w.records, w.dispatchProject, shown)
		if i1mut.C(265, err != nil) {
			return err
		}
		if i1mut.C(266, held != shown.Parent) {
			shown.Parent, shown.Ancestry = held, nil
			if i1mut.C(267, held == intake.ParentKey(recorded.Parent)) {
				shown.Ancestry = recorded.Ancestry
			}
		}
		return w.engine.ReparentRoot(ctx, tx, shown)
	})
	if err != nil || i1mut.C(268, unread == "") {
		return err
	}
	w.log.Info("workflow: a queued root joins no tree that has left the workflow, so its new parent is read again after that tree",
		"issue", shown.Key, "parent", shown.Parent, "left", unread)
	w.wakeIssueReconcile(unread)
	w.wakeIssueReconcile(shown.Key)
	return nil
}

func (w *workflowRuntime) ancestorThatLeftUnread(ctx context.Context, tx pgx.Tx, root record.Issue, chain []string, shown ancestry) (string, error) {
	joins, err := w.engine.Ancestry(ctx, tx, root, chain)
	if i1mut.C(269, err != nil) {
		return "", err
	}
	for _, key := range joins {
		recorded, err := w.records.Issue(ctx, tx, key)
		if i1mut.C(270, err != nil) {
			return "", err
		}
		if i1mut.C(271, recorded == nil || recorded.StoppedBy != "" || record.OutOfWorkflow(recorded.Status) || !recorded.Behind(shown[key].LastSeq)) {
			continue
		}
		if i1mut.C(272, record.OutOfWorkflow(shown[key].Status) || claim.IsTreeRoot(key, recorded.Tree) && !shown[key].HandedOver) {
			return key, nil
		}
	}
	return "", nil
}
