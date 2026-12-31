package core

import (
	"context"
	"fmt"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type closedIssueFields uint8

const (
	closedStatus closedIssueFields = 1 << iota
	closedSidecar
	closedLabelRemoval
	closedOther
)

func fieldsOnClosedIssue(call IssueWriteCall, before model.Issue, read issueWriteRead) closedIssueFields {
	input := call.Fields
	var fields closedIssueFields
	if input.Status != nil {
		fields |= closedStatus
	}
	if input.Rank != nil || read.componentsProvided || input.ExternalLinks != nil || call.Gates != nil {
		fields |= closedSidecar
	}
	if read.priorityProvided || read.assigneeProvided || read.parentProvided || read.waits.Provided ||
		read.changesBlockers || read.repoProvided || read.dueDateProvided ||
		input.Title != nil || input.LabelsAdd != nil || input.Route != nil || input.Advances != nil ||
		input.ExternalLinks != nil && !isExternalLinksSubset(*input.ExternalLinks, before.ExternalLinks) {
		fields |= closedOther
	}
	if input.Labels != nil {
		if before.Status == "done" && !input.CheckAdmission && input.AdvancesRevision == nil &&
			call.Comment == nil && removesOnlyLabels(before.Labels, read.labels) {
			fields |= closedLabelRemoval
		} else {
			fields |= closedOther
		}
	}
	return fields
}

func removesOnlyLabels(current, replacement []string) bool {
	return len(replacement) < len(current) && !slices.ContainsFunc(replacement, func(label string) bool {
		return !slices.Contains(current, label)
	})
}

func (fields closedIssueFields) permits(reopening bool) bool {
	if fields&closedLabelRemoval != 0 {
		return fields == closedLabelRemoval
	}
	return fields != 0 && fields&closedOther == 0 && (fields&closedStatus == 0 || reopening)
}

type patchReopenDecision uint8

const (
	reopenNoCheck patchReopenDecision = iota
	reopenAsController
	reopenUndoKept
)

func (rule ParentStatusRule) decidePatchReopen(ctx context.Context, q Queryer, call IssueWriteCall, before model.Issue, chain []string, fields closedIssueFields) (patchReopenDecision, error) {
	if before.Parent != nil && before.CancelledCloseSeq > 0 && !personOrStatusRepair(call.Writer) {
		matches, err := projectStatusControllerMatches(ctx, q, call.Writer, before.Project)
		if err != nil {
			return reopenNoCheck, err
		}
		if !matches {
			return reopenNoCheck, statusWriteRefusal(fmt.Sprintf("%s was closed as cancelled; only a person or its project controller can reopen it.", before.Key))
		}
		return reopenAsController, nil
	}
	if !rule.childReopenNeedsController(call.Writer, before, chain) {
		return reopenNoCheck, nil
	}
	if fields == closedStatus && call.Step == nil && call.WriteID == "" && call.Fields.ExpectedSeq != nil && call.Writer.ProvesProjectDaemon(before.Project) {
		undo, kept, err := call.canUndoAcceptanceClose(ctx, q, before, chain)
		switch {
		case err != nil:
			return reopenNoCheck, err
		case kept:
			return reopenUndoKept, nil
		case undo:
			return reopenNoCheck, nil
		}
	}
	return reopenAsController, requireChildReopenController(projectStatusControllerMatches(ctx, q, call.Writer, before.Project))
}

func (call IssueWriteCall) acceptancePreviousStatus(before, after model.Issue, closing bool) string {
	if closing && after.Parent != nil && call.Fields.RefuseOpenForeignChildren && call.Writer.ProvesProjectDaemon(before.Project) {
		return before.Status
	}
	return ""
}

func (call IssueWriteCall) canUndoAcceptanceClose(ctx context.Context, q Queryer, before model.Issue, chain []string) (undo, kept bool, err error) {
	err = q.QueryRow(ctx, `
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
	`, before.Key, *call.Fields.Status, call.Writer.Actor.ID, before.ClosedAt, chain).Scan(&undo, &kept)
	if err != nil {
		return false, false, fmt.Errorf("read the current acceptance close of %s: %w", before.Key, err)
	}
	return undo, kept, nil
}

func (rule ParentStatusRule) childReopenNeedsController(writer IssueWriter, issue model.Issue, ancestors []string) bool {
	if !rule.On() || issue.Parent == nil || writer.Actor == ParentStatusRuleActor || writer.Credential.IsPerson() {
		return false
	}
	return rule.Holds(issue.Project) || slices.ContainsFunc(ancestors, func(key string) bool {
		return rule.Holds(LegionProjectOf(key))
	})
}

func (rule ParentStatusRule) RequireChildReopenAuthority(ctx context.Context, q Queryer, writer IssueWriter, issue model.Issue, above []string) error {
	if !rule.childReopenNeedsController(writer, issue, above) {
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
