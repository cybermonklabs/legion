package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const issueFoldDescription = "To cancel a child whose work moves to another issue the caller can read, its current parent's proven architect sends status done, folded_into and fold_reason with expected_sequence from the child's read. " +
	"A fold accepts no other edits. It records the target and reason with the cancelled close and keeps the child's check results. " +
	"An exact retry from the same proven session returns the already closed issue even after later edits. A retry with an old sequence after reopening changes nothing (409 ISSUE_CHANGED). "

// issueFold is carried from the PATCH input to the existing status decision and issue.closed.
type issueFold struct {
	target      string
	reason      string
	expectedSeq int64
}

func parseIssueFold(input updateIssueInput, issue, status string) (*issueFold, error) {
	if input.FoldedInto == nil && input.FoldReason == nil {
		return nil, nil
	}
	if input.Status == nil || status != "done" || input.FoldedInto == nil || input.FoldReason == nil {
		return nil, errorf(apicode.InvalidIssue, "a fold requires status done, folded_into and fold_reason")
	}
	target, reason := *input.FoldedInto, strings.TrimSpace(pmdoc.LineFeeds(*input.FoldReason))
	if target == issue || !text.IsIssueKey(target) || reason == "" {
		return nil, errorf(apicode.InvalidIssue, "folded_into must name another issue and fold_reason must not be blank")
	}
	if input.ExpectedSeq == nil || *input.ExpectedSeq < 1 {
		return nil, errorf(apicode.InvalidIssue, "a fold requires expected_sequence from the child's read")
	}
	if input.Title != nil || input.Rank != nil || input.Labels != nil || input.LabelsAdd != nil ||
		input.Priority != nil || input.Route != nil || input.ExternalLinks != nil || input.Assignee != nil ||
		input.Parent != nil || input.waits.provided || input.NeedsAdd != nil || input.NeedsRemove != nil ||
		input.Advances != nil || input.AdvancesRevision != nil || input.Components != nil || input.Repo != nil ||
		input.DueDate != nil || input.RefuseOpenForeignChildren {
		return nil, errorf(apicode.InvalidIssue, "send a fold without other issue edits")
	}
	return &issueFold{target: target, reason: reason, expectedSeq: *input.ExpectedSeq}, nil
}

func (fold issueFold) verifyTarget(ctx context.Context, q queryer, writer issueWriter) error {
	found, err := readDependencyKeys(ctx, q, []string{fold.target})
	if err != nil {
		return err
	}
	target := found[0]
	if target.project == "" || !referenceSeen(ctx)(target.project) ||
		(writer.callerProject != "" && !access.CredentialCovers(listedCredential(ctx, writer.callerProject), target.project, target.private)) {
		return errorf(apicode.InvalidIssue, "fold target %s not found", fold.target)
	}
	return nil
}

func (fold issueFold) mark(actor model.Actor) *model.IssueCloseMark {
	return &model.IssueCloseMark{Disposition: model.IssueCloseCancelled, Actor: actor, FoldedInto: fold.target,
		Reason: fold.reason, ExpectedSeq: fold.expectedSeq}
}

func authorizeChildFold(ctx context.Context, q queryer, writer issueWriter, step issueWriteStep) (statusAuthorization, error) {
	refusal := fmt.Sprintf("%s stays %s: folding a child needs the current parent's proven architect.", step.key, step.statusBefore)
	if step.parentBefore == nil || !provenFoldActor(writer) ||
		(writer.callerProject != "" && writer.callerProject != step.project) {
		return statusAuthorization{}, statusWriteRefusal(refusal)
	}
	scope, err := readChildStatusScope(ctx, q, step.key, step.parentBefore, nil, writer.credential.Session)
	if err != nil {
		return statusAuthorization{}, err
	}
	if !scope.provenParent {
		return statusAuthorization{}, statusWriteRefusal(refusal)
	}
	return statusAuthorization{marked: true}, nil
}

func provenFoldActor(writer issueWriter) bool {
	return writer.actor.Kind == "session" && writer.actor.Proven && writer.credential != nil &&
		writer.credential.Session != "" && writer.actor.ID == writer.credential.Session
}

func readCommittedCloseMark(ctx context.Context, q queryer, key string) (model.IssueCloseMark, int64, error) {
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
	if mark.Disposition == model.IssueCloseCancelled {
		valid := mark.Actor.Kind == "session" && mark.Actor.ID != "" &&
			strings.TrimSpace(mark.Reason) != "" && !strings.ContainsRune(mark.Reason, 0)
		if mark.RequestID == nil {
			valid = valid && text.IsIssueKey(mark.FoldedInto) && mark.FoldedInto != key
		} else {
			valid = valid && isWriteID(*mark.RequestID) && mark.FoldedInto == ""
		}
		if !valid {
			return mark, 0, fmt.Errorf("invalid cancelled close mark on %s at sequence %d", key, seq)
		}
	}
	return mark, seq, nil
}

func (fold issueFold) verifyRetry(ctx context.Context, q queryer, issue string, writer issueWriter) error {
	mark, _, err := readCommittedCloseMark(ctx, q, issue)
	if err != nil {
		return err
	}
	if !provenFoldActor(writer) || mark.Disposition != model.IssueCloseCancelled ||
		mark.Actor.Kind != writer.actor.Kind || mark.Actor.ID != writer.actor.ID || mark.FoldedInto != fold.target || mark.Reason != fold.reason {
		return errorf(apicode.IssueClosed, "issue is closed")
	}
	if mark.ExpectedSeq != fold.expectedSeq {
		return errorf(apicode.IssueChanged, "the issue changed since the sequence you read")
	}
	return nil
}
