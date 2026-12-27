<<<<<<< HEAD
package api

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// childReopenRuleText describes requests for new work, not the daemon's rollback of a close.
const childReopenRuleText = "In a listed project or below an issue of a listed project, only a person " +
	"or the child's project controller can request new work by reopening a closed child. Other requests receive 409 ISSUE_CLOSED. "

// acceptanceUndoRuleText applies only to plain PATCH. An undo may not undo a person's later close.
const acceptanceUndoRuleText = "The issue's proven Legion daemon can use a status-only PATCH with expected_sequence " +
	"to restore the status that preceded its own current acceptance close. It cannot reopen other closes. " +
	"When a person has since closed an ancestor, the undo writes nothing and answers 200 with the issue as it stands, " +
	"so the person's close stays. "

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
//     Dispatch's start-up repair. So does the project's proven daemon where it restores, with a
//     status-only PATCH fenced by expected_sequence, the status before its own current acceptance
//     close (canUndoAcceptanceClose): that rollback asks for no new work, so it needs no controller
//     binding.
//   - reopenUndoKept: that same undo, after a person closed an ancestor of the issue later than
//     the daemon's close. The write keeps the issue as it stands and answers it with no event: the
//     person's close stays, the daemon's undo is settled, and nothing that reads the issue or the
//     ancestor starts work again.
//   - reopenAsController: every other reopen of a closed child in a listed tree. The writer must be
//     the project's published status controller (409 ISSUE_CLOSED otherwise), and recheck holds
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

// canUndoAcceptanceClose runs once the writer holds the child and all its ancestors. undo says the
// child's current close is the writer's own acceptance close, which recorded the status the write
// asks for. kept says a person closed an ancestor after that close, which the undo keeps: a cookie's
// close records a user actor, and a bearer's close records a session actor and, when its credential
// holds the person scope and is no person's pod's token, closed_by_person.
func (call issueWriteCall) canUndoAcceptanceClose(ctx context.Context, q queryer, before model.Issue, chain []string) (undo, kept bool, err error) {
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
	`, before.Key, *call.fields.Status, call.writer.actor.ID, before.ClosedAt, chain).Scan(&undo, &kept)
	if err != nil {
		return false, false, fmt.Errorf("read the current acceptance close of %s: %w", before.Key, err)
	}
	return undo, kept, nil
}

// childReopenNeedsController covers a closed child in, or under an issue in, a listed project.
// A person's own writes (model.Credential.IsPerson) and Dispatch's startup repair do not use the
// published controller. A person's pod's token is no person, so its reopen needs the controller
// as an agent's does.
func (rule ParentStatusRule) childReopenNeedsController(writer issueWriter, issue model.Issue, ancestors []string) bool {
	if !rule.On() || issue.Parent == nil || writer.actor == parentStatusRuleActor || writer.credential.IsPerson() {
		return false
	}
	return rule.holds(issue.Project) || slices.ContainsFunc(ancestors, func(key string) bool {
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

// requireChildReopenController preserves the closed-issue refusal for an unbound writer.
func requireChildReopenController(matches bool, err error) error {
	if err != nil {
		return err
	}
	if !matches {
		return errorf(apicode.IssueClosed, "only a person or the project's controller can reopen a closed child issue")
	}
	return nil
}
||||||| 51a11bc9573c
=======
package api

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// childReopenRuleText describes requests for new work, not the daemon's rollback of a close.
const childReopenRuleText = "In a listed project or below an issue of a listed project, only a person " +
	"or the child's project controller can request new work by reopening a closed child. Other requests receive 403 STATUS_WRITE_NOT_PERMITTED. "

// acceptanceUndoRuleText applies only to plain PATCH. An undo may not undo a person's later close.
const acceptanceUndoRuleText = "The issue's proven Legion daemon can use a status-only PATCH with expected_sequence " +
	"to restore the status that preceded its own current acceptance close. It cannot reopen other closes. " +
	"When a person has since closed an ancestor, the undo writes nothing and answers 200 with the issue as it stands, " +
	"so the person's close stays. "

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
//     Dispatch's start-up repair. So does the project's proven daemon where it restores, with a
//     status-only PATCH fenced by expected_sequence, the status before its own current acceptance
//     close (canUndoAcceptanceClose): that rollback asks for no new work, so it needs no controller
//     binding.
//   - reopenUndoKept: that same undo, after a person closed an ancestor of the issue later than
//     the daemon's close. The write keeps the issue as it stands and answers it with no event: the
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

// canUndoAcceptanceClose runs once the writer holds the child and all its ancestors. undo says the
// child's current close is the writer's own acceptance close, which recorded the status the write
// asks for. kept says a person closed an ancestor after that close, which the undo keeps: a cookie's
// close records a user actor, and a bearer's close records a session actor and, when its credential
// holds the person scope and is no person's pod's token, closed_by_person.
func (call issueWriteCall) canUndoAcceptanceClose(ctx context.Context, q queryer, before model.Issue, chain []string) (undo, kept bool, err error) {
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
	`, before.Key, *call.fields.Status, call.writer.actor.ID, before.ClosedAt, chain).Scan(&undo, &kept)
	if err != nil {
		return false, false, fmt.Errorf("read the current acceptance close of %s: %w", before.Key, err)
	}
	return undo, kept, nil
}

// childReopenNeedsController covers a closed child in, or under an issue in, a listed project.
// A person's own writes (model.Credential.IsPerson) and Dispatch's startup repair do not use the
// published controller. A person's pod's token is no person, so its reopen needs the controller
// as an agent's does.
func (rule ParentStatusRule) childReopenNeedsController(writer issueWriter, issue model.Issue, ancestors []string) bool {
	if !rule.On() || issue.Parent == nil || writer.actor == parentStatusRuleActor || writer.credential.IsPerson() {
		return false
	}
	return rule.holds(issue.Project) || slices.ContainsFunc(ancestors, func(key string) bool {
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
>>>>>>> 3cb3e25b5c220036f22fe68ba282f8caece6c965
