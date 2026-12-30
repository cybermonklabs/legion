package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// issueFold is carried from the PATCH input to the existing status decision and issue.closed.
type issueFold struct {
	target      string
	reason      string
	expectedSeq int64
}

func parseIssueFold(input UpdateIssueInput, issue, status string) (*issueFold, error) {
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
		return nil, InputErrorf(leftOut, apicode.InvalidIssue, "a fold requires status done, folded_into and fold_reason")
	}
	target, reason := *input.FoldedInto, strings.TrimSpace(pmdoc.LineFeeds(*input.FoldReason))
	if target == issue || !text.IsIssueKey(target) || reason == "" {
		return nil, Errorf(apicode.InvalidIssue, "folded_into must name another issue and fold_reason must not be blank")
	}
	if input.ExpectedSeq == nil || *input.ExpectedSeq < 1 {
		return nil, InputErrorf("expected_sequence", apicode.InvalidIssue, "a fold requires expected_sequence from the child's read")
	}
	if input.Title != nil || input.Rank != nil || input.Labels != nil || input.LabelsAdd != nil ||
		input.Priority != nil || input.Route != nil || input.ExternalLinks != nil || input.Assignee != nil ||
		input.Parent != nil || input.Waits.Provided || input.NeedsAdd != nil || input.NeedsRemove != nil ||
		input.Advances != nil || input.AdvancesRevision != nil || input.Components != nil || input.Repo != nil ||
		input.DueDate != nil || input.RefuseOpenForeignChildren {
		return nil, Errorf(apicode.InvalidIssue, "send a fold without other issue edits")
	}
	return &issueFold{target: target, reason: reason, expectedSeq: *input.ExpectedSeq}, nil
}

func (fold issueFold) verifyTarget(ctx context.Context, q Queryer, writer IssueWriter) error {
	found, err := readDependencyKeys(ctx, q, []string{fold.target})
	if err != nil {
		return err
	}
	target := found[0]
	if target.project == "" || !ReferenceSeen(ctx)(target.project) ||
		(writer.CallerProject != "" && !access.CredentialCovers(ListedCredential(ctx, writer.CallerProject), target.project, target.private)) {
		return Errorf(apicode.InvalidIssue, "fold target %s not found", fold.target)
	}
	return nil
}

func (fold issueFold) mark(actor model.Actor) *model.IssueCloseMark {
	return &model.IssueCloseMark{Disposition: model.IssueCloseCancelled, Actor: actor, FoldedInto: fold.target,
		Reason: fold.reason, ExpectedSeq: fold.expectedSeq}
}

func authorizeChildFold(ctx context.Context, q Queryer, writer IssueWriter, step IssueWriteStep) (statusAuthorization, error) {
	refusal := fmt.Sprintf("%s stays %s: folding a child needs the current parent's proven architect.", step.Key, step.StatusBefore)
	if step.ParentBefore == nil || !provenFoldActor(writer) ||
		(writer.CallerProject != "" && writer.CallerProject != step.Project) {
		return statusAuthorization{}, statusWriteRefusal(refusal)
	}
	scope, err := readChildStatusScope(ctx, q, step.Key, step.ParentBefore, nil, writer.Credential.Session, true)
	if err != nil {
		return statusAuthorization{}, err
	}
	if !scope.managed || !slices.Contains(scope.architectOn, *step.ParentBefore) {
		return statusAuthorization{}, statusWriteRefusal(refusal)
	}
	return statusAuthorization{marked: true}, nil
}

func provenFoldActor(writer IssueWriter) bool {
	return writer.Actor.Kind == "session" && writer.Actor.Proven && writer.Credential != nil &&
		writer.Credential.Session != "" && writer.Actor.ID == writer.Credential.Session
}

func ReadCommittedCloseMark(ctx context.Context, q Queryer, key string) (model.IssueCloseMark, int64, error) {
	mark := model.IssueCloseMark{Disposition: model.IssueCloseOrdinary}
	var raw []byte
	var seq int64
	err := q.QueryRow(ctx, `select payload->'close', seq from events where issue_key = $1 and type = 'issue.closed' order by seq desc limit 1`, key).
		Scan(&raw, &seq)
	if errors.Is(err, pgx.ErrNoRows) {
		return mark, 0, nil
	}
	if err != nil {
		return mark, 0, err
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &mark); err != nil {
			return mark, 0, fmt.Errorf("decode the committed close of %s: %w", key, err)
		}
	}
	return mark, seq, nil
}

func (fold issueFold) committedAs(mark model.IssueCloseMark, writer IssueWriter) bool {
	return provenFoldActor(writer) && mark.Disposition == model.IssueCloseCancelled &&
		mark.Actor.Kind == writer.Actor.Kind && mark.Actor.ID == writer.Actor.ID && mark.FoldedInto == fold.target && mark.Reason == fold.reason
}

func (fold issueFold) committed(ctx context.Context, q Queryer, issue string, writer IssueWriter) (bool, error) {
	mark, _, err := ReadCommittedCloseMark(ctx, q, issue)
	return fold.committedAs(mark, writer), err
}

func (fold issueFold) verifyRetry(ctx context.Context, q Queryer, issue string, writer IssueWriter) error {
	mark, _, err := ReadCommittedCloseMark(ctx, q, issue)
	if err != nil {
		return err
	}
	if !fold.committedAs(mark, writer) {
		return Errorf(apicode.IssueClosed, "issue is closed")
	}
	if mark.ExpectedSeq != fold.expectedSeq {
		return Errorf(apicode.IssueChanged, "the issue changed since the sequence you read")
	}
	return nil
}
