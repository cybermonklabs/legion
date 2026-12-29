package api

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const childReopenRuleText = "Only a person or the child's project controller can reopen a cancelled child, " +
	"or a closed child in or beneath a listed project. Other requests receive 403 STATUS_WRITE_NOT_PERMITTED. "

const acceptanceUndoRuleText = "The issue's proven Legion daemon can use a status-only PATCH with expected_sequence " +
	"to restore the status that preceded its own current acceptance close. It cannot reopen other closes. " +
	"When a person has since closed an ancestor, the undo writes nothing and answers 200 with the issue as it stands, " +
	"so the person's close stays. "

type closedIssueFields uint8

const (
	closedStatus closedIssueFields = 1 << iota
	closedSidecar
	closedOther
)

func fieldsOnClosedIssue(call issueWriteCall, before model.Issue, componentsProvided, updatesOther bool) closedIssueFields {
	input := call.fields
	var fields closedIssueFields
	if input.Status != nil {
		fields |= closedStatus
	}
	if input.Rank != nil || componentsProvided || input.ExternalLinks != nil || call.gates != nil {
		fields |= closedSidecar
	}
	if updatesOther || input.Title != nil || input.Labels != nil || input.LabelsAdd != nil || input.Route != nil ||
		input.Advances != nil || input.ExternalLinks != nil && !isExternalLinksSubset(*input.ExternalLinks, before.ExternalLinks) {
		fields |= closedOther
	}
	return fields
}

func (fields closedIssueFields) permits(reopening bool) bool {
	return fields != 0 && fields&closedOther == 0 && (fields&closedStatus == 0 || reopening)
}

type patchReopenDecision uint8

const (
	reopenNoCheck patchReopenDecision = iota
	reopenAsController
	reopenUndoKept
)

func (rule ParentStatusRule) decidePatchReopen(ctx context.Context, tx pgx.Tx, call issueWriteCall, before model.Issue, chain []string, fields closedIssueFields) (patchReopenDecision, error) {
	if before.Parent != nil && before.CancelledCloseSeq > 0 && !personOrStatusRepair(call.writer) {
		matches, err := projectStatusControllerMatches(ctx, tx, call.writer, before.Project)
		if err != nil {
			return reopenNoCheck, err
		}
		if !matches {
			return reopenNoCheck, statusWriteRefusal(fmt.Sprintf("%s was closed as cancelled; only a person or its project controller can reopen it.", before.Key))
		}
		return reopenAsController, nil
	}
	needsController, err := rule.childReopenNeedsController(ctx, tx, call.writer, before, chain)
	if err != nil {
		return reopenNoCheck, err
	}
	if !needsController {
		return reopenNoCheck, nil
	}
	if fields == closedStatus && call.step == nil && call.writeID == "" && call.fields.ExpectedSeq != nil && call.writer.provesProjectDaemon(before.Project) {
		undo, kept, err := call.canUndoAcceptanceClose(ctx, tx, before, chain)
		switch {
		case err != nil:
			return reopenNoCheck, err
		case kept:
			return reopenUndoKept, nil
		case undo:
			return reopenNoCheck, nil
		}
	}
	return reopenAsController, requireChildReopenController(projectStatusControllerMatches(ctx, tx, call.writer, before.Project))
}

func (decision patchReopenDecision) recheck(ctx context.Context, tx pgx.Tx, writer issueWriter, project string) error {
	if decision != reopenAsController {
		return nil
	}
	return requireChildReopenController(lockProjectStatusControllerMatch(ctx, tx, writer, project))
}

func (call issueWriteCall) acceptancePreviousStatus(before, after model.Issue, closing bool) string {
	if closing && after.Parent != nil && call.fields.RefuseOpenForeignChildren && call.writer.provesProjectDaemon(before.Project) {
		return before.Status
	}
	return ""
}

func (call issueWriteCall) canUndoAcceptanceClose(ctx context.Context, q queryer, before model.Issue, chain []string) (undo, kept bool, err error) {
	err = store.AsOwnerIn(ctx, q, store.OwnerWalksIssueTree, func(q store.Queryer) error {
		return q.QueryRow(ctx, `
		with child_close as (
			select id, payload->>'acceptance_previous_status' = $2 and actor->>'id' = $3
				and (payload->>'closed_at')::timestamptz = $4 as matches
			from events where issue_key = $1 and type = 'issue.closed'
			order by seq desc limit 1
		)
		select coalesce((select matches from child_close), false),
			exists (
				select 1 from issues i
				join child_close on child_close.matches
				cross join lateral (
					select id, actor, payload from events where issue_key = i.key and type = 'issue.closed'
					order by seq desc limit 1
				) closer
				where i.key = any($5) and i.closed_at is not null and closer.id > child_close.id
					and (closer.actor->>'kind' = 'user' or (closer.payload->>'closed_by_person')::boolean is true)
			)
	`, before.Key, *call.fields.Status, call.writer.actor.ID, before.ClosedAt, chain).Scan(&undo, &kept)
	})
	if err != nil {
		return false, false, fmt.Errorf("read the current acceptance close of %s: %w", before.Key, err)
	}
	return undo, kept, nil
}

func (rule ParentStatusRule) childReopenNeedsController(ctx context.Context, q queryer, writer issueWriter, issue model.Issue, ancestors []string) (bool, error) {
	if !rule.On() || issue.Parent == nil || writer.actor == parentStatusRuleActor || writer.credential.IsPerson() {
		return false, nil
	}
	if rule.holds(issue.Project) {
		return true, nil
	}
	projects, err := readIssueProjects(ctx, q, ancestors)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(ancestors, func(key string) bool { return rule.holds(projects[key]) }), nil
}

func (rule ParentStatusRule) requireChildReopenAuthority(ctx context.Context, q queryer, writer issueWriter, issue model.Issue, above []string) error {
	needsController, err := rule.childReopenNeedsController(ctx, q, writer, issue, above)
	if err != nil {
		return err
	}
	if !needsController {
		return nil
	}
	return requireChildReopenController(projectStatusControllerMatches(ctx, q, writer, issue.Project))
}
func requireChildReopenController(matches bool, err error) error {
	if err != nil {
		return err
	}
	if !matches {
		return statusWriteRefusal("The child stays done: only a person or the project's controller can reopen a closed child.")
	}
	return nil
}
