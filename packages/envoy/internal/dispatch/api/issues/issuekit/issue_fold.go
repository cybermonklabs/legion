package issuekit

import (
	"context"

	"fmt"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

func parseIssueFold(input core.UpdateIssueInput, issue, status string) (*core.IssueFold, error) {
	if input.FoldedInto == nil && input.FoldReason == nil {
		return nil, nil
	}
	if input.Status == nil || status != "done" || input.FoldedInto == nil || input.FoldReason == nil {
		leftOut := ""
		switch {
		case input.Status == nil:
			leftOut = "status"
		case input.FoldedInto == nil:
			leftOut = "folded_into"
		case input.FoldReason == nil:
			leftOut = "fold_reason"
		}
		return nil, core.InputErrorf(leftOut, apicode.InvalidIssue, "a fold requires status done, folded_into and fold_reason")
	}
	target, reason := *input.FoldedInto, strings.TrimSpace(pmdoc.LineFeeds(*input.FoldReason))
	if target == issue || !text.IsIssueKey(target) || reason == "" {
		return nil, core.Errorf(apicode.InvalidIssue, "folded_into must name another issue and fold_reason must not be blank")
	}
	if input.ExpectedSeq == nil || *input.ExpectedSeq < 1 {
		return nil, core.InputErrorf("expected_sequence", apicode.InvalidIssue, "a fold requires expected_sequence from the child's read")
	}
	if input.Title != nil || input.Rank != nil || input.Labels != nil || input.LabelsAdd != nil ||
		input.Priority != nil || input.Route != nil || input.ExternalLinks != nil || input.Assignee != nil ||
		input.Parent != nil || input.Waits.Provided || input.NeedsAdd != nil || input.NeedsRemove != nil ||
		input.Advances != nil || input.AdvancesRevision != nil || input.Components != nil || input.Repo != nil ||
		input.DueDate != nil || input.RefuseOpenForeignChildren {
		return nil, core.Errorf(apicode.InvalidIssue, "send a fold without other issue edits")
	}
	return &core.IssueFold{Target: target, Reason: reason, ExpectedSeq: *input.ExpectedSeq}, nil
}

func authorizeChildFold(ctx context.Context, q core.Queryer, writer core.IssueWriter, step core.IssueWriteStep) (statusAuthorization, error) {
	refusal := fmt.Sprintf("%s stays %s: folding a child needs the current parent's proven architect.", step.Key, step.StatusBefore)
	if step.ParentBefore == nil || !core.ProvenFoldActor(writer) ||
		!writer.CallerProject.Allows(step.Project) {
		return statusAuthorization{}, core.StatusWriteRefusal(refusal)
	}
	scope, err := core.ReadChildStatusScope(ctx, q, step.Key, step.ParentBefore, nil, writer.Credential.Session, true)
	if err != nil {
		return statusAuthorization{}, err
	}
	if !scope.Managed || !slices.Contains(scope.ArchitectOn, *step.ParentBefore) {
		return statusAuthorization{}, core.StatusWriteRefusal(refusal)
	}
	return statusAuthorization{marked: true}, nil
}
