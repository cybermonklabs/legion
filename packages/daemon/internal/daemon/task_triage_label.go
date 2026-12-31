package daemon

import (
	"context"
	"fmt"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
)

func (q *taskIssueQueue) applyTriageLabel(ctx context.Context, hint intake.IssueHint, readEvent taskIssueEventRead) error {
	w := q.work
	if !hint.Labelled || !claim.KeyOfProject(w.dispatchProject, hint.Issue) {
		return nil
	}
	fact, err := intake.ReadTaskIssueFact(ctx, readEvent, hint)
	if err != nil {
		return err
	}
	issue, ok := fact.(intake.DispatchIssue)
	if !ok {
		return fmt.Errorf("Dispatch event %d of %s carries no issue", hint.Event, hint.Issue)
	}
	if !issue.LabelledTriageRoot() {
		return nil
	}
	recorded, err := w.recordOf(ctx, issue.Key)
	if err != nil || recorded != nil {
		return err
	}
	if issue.LabelSetter, err = w.labelSetter(ctx, issue.Key); err != nil {
		return err
	}
	_, err = intake.ApplyFact(ctx, w.pool, "dispatch", intake.DispatchEventID(hint.Event), issue, q.lifecycleHandlers...)
	return err
}
