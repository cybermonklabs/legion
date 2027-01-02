package issuekit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// IssueChange is the issue after a write of it, and the other issues that a change of its status moved.
type IssueChange struct {
	core.IssuePatchAnswer `dispatch:"private"`
	Changed               *[]core.StatusChangeEntry `json:"changed,omitempty"`
}

// Change is what the write of call answers: Changed stands where call writes a status, and leaves out each
// issue that its caller does not see.
func (written IssueWriteResult) Change(ctx context.Context, call core.IssueWriteCall) IssueChange {
	change := IssueChange{IssuePatchAnswer: core.IssuePatchAnswer{
		Issue: written.Issue, NeedsChange: written.NeedsChange, AdmissionChecked: call.Fields.CheckAdmission,
	}}
	if call.Fields.Status != nil {
		changed := written.ReopenedAbove.AppendEntries(ctx, []core.StatusChangeEntry{}, call.Writer.CallerProject, nil)
		change.Changed = &changed
	}
	return change
}

func (w *issueWrite) admissionAnswer(ctx context.Context, issue model.Issue) any {
	answer := core.IssuePatchAnswer{Issue: issue, NeedsChange: w.decided.needsChange, AdmissionChecked: true}
	if core.ContextAPIVersion(ctx) != core.ApiV2 {
		return answer
	}
	changed := w.above.moved.AppendEntries(ctx, []core.StatusChangeEntry{}, w.call.Writer.CallerProject, func(key string) int {
		return appendedIssueLastSeq(key, w.changing.appended)
	})
	return IssueChange{IssuePatchAnswer: answer, Changed: &changed}
}
