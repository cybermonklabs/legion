package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// issueFold is carried from the PATCH input to the existing status decision and issue.closed.
type issueFold struct {
	target      string
	reason      string
	expectedSeq int64
	unseen      bool
}

func parseIssueFold(input UpdateIssueInput, issue, status string) (*issueFold, error) {
	if input.FoldedInto == nil && input.FoldReason == nil {
		return nil, nil
	}
	if input.Status == nil || status != "done" || input.FoldReason == nil {
		leftOut := "fold_reason"
		if input.Status == nil {
			leftOut = "status"
		}
		return nil, InputErrorf(leftOut, apicode.InvalidIssue, "a fold or an ended close requires status done and fold_reason")
	}
	target, reason := "", strings.TrimSpace(pmdoc.LineFeeds(*input.FoldReason))
	if input.FoldedInto != nil {
		target = *input.FoldedInto
		if target == issue || !text.IsIssueKey(target) {
			return nil, Errorf(apicode.InvalidIssue, "folded_into must name another issue")
		}
	}
	if reason == "" {
		return nil, Errorf(apicode.InvalidIssue, "fold_reason must not be blank")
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

const foldTargetNotFoundText = "fold target %s not found"

func (fold issueFold) seesTarget(ctx context.Context, q Queryer, writer IssueWriter) (bool, error) {
	if fold.target == "" {
		return true, nil
	}
	visible, err := IssuesVisibleTo(ctx, q, writer.CallerProject, []string{fold.target})
	return visible[fold.target], err
}

func (fold issueFold) verifyTarget(ctx context.Context, q Queryer, writer IssueWriter) error {
	sees, err := fold.seesTarget(ctx, q, writer)
	if err != nil {
		return err
	}
	if fold.unseen || !sees {
		return Errorf(apicode.InvalidIssue, foldTargetNotFoundText, fold.target)
	}
	return nil
}

func (fold issueFold) mark(actor model.Actor) *model.IssueCloseMark {
	return &model.IssueCloseMark{Disposition: model.IssueCloseCancelled, Actor: actor, FoldedInto: fold.target,
		Reason: fold.reason, ExpectedSeq: fold.expectedSeq}
}

func refuseEndedCloseWithOpenChildren(ctx context.Context, q Queryer, fold *issueFold, key string) error {
	if fold == nil || fold.target != "" {
		return nil
	}
	children, err := openChildren(ctx, q, key)
	if err != nil || len(children) == 0 {
		return err
	}
	reason, _ := CloseChildReason(key, children, CloseSight(ctx))
	return Errorf(apicode.CloseChildOpen, "%s", reason)
}

func authorizeChildFold(ctx context.Context, q Queryer, writer IssueWriter, step IssueWriteStep) (statusAuthorization, error) {
	refusal := fmt.Sprintf("%s stays %s: folding a child needs the current parent's proven architect.", step.Key, step.StatusBefore)
	if step.ended {
		refusal = fmt.Sprintf("%s stays %s: closing it as ended needs the proven architect of its current parent, or of the "+
			"nearest ancestor in its Legion tree that has a proven architect when the issue has no other proven architect.", step.Key, step.StatusBefore)
	}
	if step.ParentBefore == nil || !provenFoldActor(writer) ||
		(writer.CallerProject != "" && writer.CallerProject != step.Project) {
		return statusAuthorization{}, statusWriteRefusal(refusal)
	}
	if step.ended {
		allowed, err := endedCloseArchitect(ctx, q, step, writer.Credential.Session)
		if err != nil {
			return statusAuthorization{}, err
		}
		if !allowed {
			return statusAuthorization{}, statusWriteRefusal(refusal)
		}
		return statusAuthorization{marked: true}, nil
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

var endedCloseScopeSQL = `with recursive ` + issueChainSQL(`
	select i.key, $2::text as parent_key, i.labels, i.project_key, 0 as depth
	from issues i where i.key = $1
`) + `, root as (
	select max(c.depth) as depth from chain c, unnest(c.labels) as label where ` + legion.LabelSQL + `
), tree_root as (
	select min(c.depth) as depth
	from chain c join legion_current reported
		on reported.project = c.project_key and reported.issue_key = c.key and reported.field = $5
	where jsonb_typeof(reported.value) = 'string' and reported.value #>> '{}' = c.key
), architects as (
	select c.depth, h.session
	from chain c join issue_role_session_holders h on h.issue_key = c.key
	where h.role = $4 and h.daemon_proven
), managing as (
	select a.depth, a.session from architects a, root
	where a.depth between 1 and least(root.depth, coalesce((select depth from tree_root), root.depth))
)
select root.depth is not null,
	exists (select 1 from managing m where m.depth = 1 and m.session = $3),
	exists (select 1 from managing m where m.session = $3 and m.depth = (select min(depth) from managing)),
	exists (select 1 from architects a where a.depth = 0 and a.session <> $3)
from root`

func endedCloseArchitect(ctx context.Context, q Queryer, step IssueWriteStep, session string) (bool, error) {
	var managed, parentArchitect, nearestArchitect, otherArchitect bool
	if err := q.QueryRow(ctx, endedCloseScopeSQL, step.Key, step.ParentBefore, session, SpecWriterArchitectRole, legion.FieldTree).
		Scan(&managed, &parentArchitect, &nearestArchitect, &otherArchitect); err != nil {
		return false, fmt.Errorf("read the managing architects of %s: %w", step.Key, err)
	}
	return managed && (parentArchitect || nearestArchitect && !otherArchitect), nil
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

func (fold issueFold) verifyRetry(ctx context.Context, q Queryer, issue string, writer IssueWriter) error {
	mark, _, err := ReadCommittedCloseMark(ctx, q, issue)
	if err != nil {
		return err
	}
	if !provenFoldActor(writer) || mark.Disposition != model.IssueCloseCancelled ||
		mark.Actor.Kind != writer.Actor.Kind || mark.Actor.ID != writer.Actor.ID || mark.FoldedInto != fold.target || mark.Reason != fold.reason {
		return Errorf(apicode.IssueClosed, "issue is closed")
	}
	if mark.ExpectedSeq != fold.expectedSeq {
		return Errorf(apicode.IssueChanged, "the issue changed since the sequence you read")
	}
	return nil
}
