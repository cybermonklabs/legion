package core

import (
	"context"
	"fmt"
	"slices"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

type ClosedIssueFields uint8

const (
	ClosedStatus ClosedIssueFields = 1 << iota
	ClosedSidecar
	ClosedLabelRemoval
	ClosedOther
)

func (fields ClosedIssueFields) Permits(reopening bool) bool {
	if fields&ClosedLabelRemoval != 0 {
		return fields == ClosedLabelRemoval
	}
	return fields != 0 && fields&ClosedOther == 0 && (fields&ClosedStatus == 0 || reopening)
}

type PatchReopenDecision uint8

const (
	reopenNoCheck PatchReopenDecision = iota
	ReopenAsController
	ReopenUndoKept
)

func (rule ParentStatusRule) DecidePatchReopen(ctx context.Context, q Queryer, call IssueWriteCall, before model.Issue, chain []string, fields ClosedIssueFields) (PatchReopenDecision, error) {
	if before.Parent != nil && before.CancelledCloseSeq > 0 && !PersonOrStatusRepair(call.Writer) {
		matches, err := ProjectStatusControllerMatches(ctx, q, call.Writer, before.Project)
		if err != nil {
			return reopenNoCheck, err
		}
		if !matches {
			return reopenNoCheck, StatusWriteRefusal(fmt.Sprintf("%s was closed as cancelled; only a person or its project controller can reopen it.", before.Key))
		}
		return ReopenAsController, nil
	}
	if !rule.childReopenNeedsController(call.Writer, before, chain) {
		return reopenNoCheck, nil
	}
	if fields == ClosedStatus && call.Step == nil && call.WriteID == "" && call.Fields.ExpectedSeq != nil && call.Writer.ProvesProjectDaemon(before.Project) {
		undo, kept, err := call.canUndoAcceptanceClose(ctx, q, before, chain)
		switch {
		case err != nil:
			return reopenNoCheck, err
		case kept:
			return ReopenUndoKept, nil
		case undo:
			return reopenNoCheck, nil
		}
	}
	return ReopenAsController, RequireChildReopenController(ProjectStatusControllerMatches(ctx, q, call.Writer, before.Project))
}

func (call IssueWriteCall) AcceptancePreviousStatus(before, after model.Issue, closing bool) string {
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
	return RequireChildReopenController(ProjectStatusControllerMatches(ctx, q, writer, issue.Project))
}

func RequireChildReopenController(matches bool, err error) error {
	if err != nil {
		return err
	}
	if !matches {
		return StatusWriteRefusal("The child stays done: only a person or the project's controller can reopen a closed child.")
	}
	return nil
}
