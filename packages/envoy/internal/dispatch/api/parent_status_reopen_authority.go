package api

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// childReopenRuleText describes requests for new work, not the daemon's rollback of a close.
const childReopenRuleText = "In a listed project or below an issue of a listed project, only a person " +
	"or the child's project controller can request new work by reopening a closed child. Other requests receive 403 STATUS_WRITE_NOT_PERMITTED. "

// closeUndoRuleText applies only to plain PATCH. An undo may not undo a person's later close.
const closeUndoRuleText = "The issue's proven Legion daemon can use a status-only PATCH with expected_sequence " +
	"to restore the status before its own current acceptance close. While the daemon reports the close waits, " +
	"it can also restore the status before a current close by a writer other than a person or that daemon. " +
	"It can also undo a person's close when the daemon names a different requester and Dispatch can prove who closed it. " +
	"If a person closed an ancestor after the issue closed, the undo writes nothing and answers 200 with the issue as it stands. "

// closedIssueFields is what a PATCH of a closed issue writes, by kind: its status, the sidecar a
// closed issue still takes without a reopen (its board rank, its component attachment, its design
// gates, and an external_links write that adds no URL, so that a link can move to the issue that
// replaced it), and any other field.
type closedIssueFields uint8

const (
	closedStatus closedIssueFields = 1 << iota
	closedSidecar
	closedOther
)

// fieldsOnClosedIssue separates a status write from the metadata a closed issue can still take.
// External links are metadata only if they add no new URL, so links can move to a replacement.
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

// permits reports whether a closed issue takes the write: a status that reopens the issue, the
// sidecar, or both. Every other field waits for a reopen. A status that is no reopen is a second
// close, which is refused 409 ISSUE_CLOSED, so that a writer whose close was queued before another
// writer closed the issue learns of that close and records no close of its own.
func (fields closedIssueFields) permits(reopening bool) bool {
	return fields != 0 && fields&closedOther == 0 && (fields&closedStatus == 0 || reopening)
}

type patchReopenDecision uint8

const (
	reopenNoCheck patchReopenDecision = iota
	reopenAsController
	reopenUndoKept
)

// decidePatchReopen judges who may reopen the closed issue before, while the write holds the
// owner locks of the issue and of each issue above it (chain). It answers one of three decisions:
//   - reopenNoCheck: the reopen needs no controller. Neither the issue's project nor the project of
//     an issue above it is listed, the issue has no parent, or the writer is a person or
//     Dispatch's start-up repair. The project's proven daemon also needs no controller when it
//     restores only the status the current close replaced, with a status-only PATCH fenced by
//     expected_sequence. It can undo its own acceptance close or another agent's close while
//     Dispatch holds close_waits (canUndoClose). That rollback asks for no new work, so it needs
//     no controller binding.
//   - reopenUndoKept: either undo, after a person closed an ancestor of the issue later than
//     the issue's close. The write keeps the issue as it stands and answers it with no event: the
//     person's close stays, the daemon's undo is settled, and nothing that reads the issue or the
//     ancestor starts work again.
//   - reopenAsController: every other reopen of a closed child in a listed tree. The writer must be
//     the project's published status controller (403 STATUS_WRITE_NOT_PERMITTED otherwise), and recheck holds
//     that binding until the write commits.
//
// The undo is transitional: it goes once Dispatch alone decides the close, and the daemon takes
// no undo of its own in its place.
func (rule ParentStatusRule) decidePatchReopen(ctx context.Context, tx pgx.Tx, call issueWriteCall, before model.Issue, chain []string, fields closedIssueFields) (patchReopenDecision, error) {
	if !rule.childReopenNeedsController(call.writer, before, chain) {
		return reopenNoCheck, nil
	}
	// A status-change step or a marked write is not a plain fenced status rollback.
	if fields == closedStatus && call.step == nil && call.writeID == "" && call.fields.ExpectedSeq != nil && call.writer.provesProjectDaemon(before.Project) {
		undo, kept, err := call.canUndoClose(ctx, tx, before, chain)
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
	// A publication can replace the controller during ask restoration.
	return requireChildReopenController(lockProjectStatusControllerMatch(ctx, tx, writer, project))
}

// acceptancePreviousStatus marks only the acceptance close that the proven daemon can roll back.
func (call issueWriteCall) acceptancePreviousStatus(before, after model.Issue, closing bool) string {
	if closing && after.Parent != nil && call.fields.RefuseOpenForeignChildren && call.writer.provesProjectDaemon(before.Project) {
		return before.Status
	}
	return ""
}

// canUndoClose runs under the child and ancestor locks. The proven daemon can undo its own
// acceptance close, another agent's close while the issue waits, or a person's close when the
// active request names a different person and the closer's identity is known. The status must be
// the one the close replaced. A person's later close of an ancestor always wins.
func (call issueWriteCall) canUndoClose(ctx context.Context, q queryer, before model.Issue, chain []string) (bool, bool, error) {
	var acceptance, agentClose, kept bool
	var closer string
	err := q.QueryRow(ctx, `
		with child_close as (
			select id, seq, actor, payload
			from events where issue_key = $1 and type = 'issue.closed'
			order by seq desc limit 1
		), undoable as (
			select id,
				payload->>'acceptance_previous_status' = $2 and actor->>'id' = $3 as acceptance,
				$2 = coalesce(payload->>'previous_status', (
					select earlier.payload->>'status'
					from events earlier where earlier.issue_key = $1 and earlier.seq < child_close.seq
						and earlier.type in ('issue.created', 'issue.updated', 'issue.closed')
						and earlier.payload ? 'status'
					order by earlier.seq desc limit 1
				)) as restores,
				actor->>'kind' <> 'user' and actor->>'id' <> $3
					and payload->'closed_by_person' is distinct from 'true'::jsonb as agent_close,
				case
					when actor->>'kind' = 'user' and actor->'proven' = 'true'::jsonb then actor->>'id'
					when actor->>'kind' = 'session' and payload->'closed_by_person' = 'true'::jsonb then actor->>'owner'
				end as person
			from child_close where (payload->>'closed_at')::timestamptz = $4
		)
		select coalesce((select acceptance from undoable), false),
			coalesce((select restores and agent_close from undoable), false),
			coalesce((select person from undoable where restores), ''),
			exists (
				select 1 from issues i
				join undoable on undoable.acceptance or undoable.restores
				cross join lateral (
					select id, actor, payload from events where issue_key = i.key and type = 'issue.closed'
					order by seq desc limit 1
				) closer
				where i.key = any($5) and i.closed_at is not null and closer.id > undoable.id
					and (closer.actor->>'kind' = 'user' or (closer.payload->>'closed_by_person')::boolean is true)
			)
	`, before.Key, *call.fields.Status, call.writer.actor.ID, before.ClosedAt, chain).Scan(&acceptance, &agentClose, &closer, &kept)
	if err != nil {
		return false, false, fmt.Errorf("read the current close of %s: %w", before.Key, err)
	}
	if acceptance || !agentClose && closer == "" {
		return acceptance, kept, nil
	}
	waits, requester, err := legion.CloseWaits(ctx, q, before.Project, before.Key)
	if err != nil {
		return false, false, fmt.Errorf("read whether the close of %s waits: %w", before.Key, err)
	}
	closer, requester = model.CanonicalLogin(closer), model.CanonicalLogin(requester)
	undo := waits && (agentClose || closer != "" && requester != "" && closer != requester)
	return undo, undo && kept, nil
}

// childReopenNeedsController covers a closed child in, or under an issue in, a listed project.
// A person's own writes (model.Credential.IsPerson) and Dispatch's startup repair do not use the
// published controller. A person's pod's token is no person, so its reopen needs the controller
// as an agent's does.
func (rule ParentStatusRule) childReopenNeedsController(writer issueWriter, issue model.Issue, ancestors []string) bool {
	if !rule.On() || issue.Parent == nil || personOrStatusRepair(writer) {
		return false
	}
	return rule.holds(issue.Project) || rule.holdsAncestor(ancestors)
}

func (rule ParentStatusRule) holdsAncestor(ancestors []string) bool {
	return slices.ContainsFunc(ancestors, func(key string) bool {
		return rule.holds(legionProjectOf(key))
	})
}

// requireChildReopenAuthority refuses the reopen of issue, whose ancestors are above, by a writer
// that childReopenNeedsController asks to be the project's controller and that is not.
func (rule ParentStatusRule) requireChildReopenAuthority(ctx context.Context, q queryer, writer issueWriter, issue model.Issue, above []string) error {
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
