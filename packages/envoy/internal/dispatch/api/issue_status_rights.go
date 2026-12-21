package api

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const childStatusRightsText = "In projects the parent-status rule lists, a status change on a child Legion runs " +
	"needs a person, the child's proven project controller, or (while it is still unstarted and unpaused) " +
	"a proven architect above it in its Legion tree setting it to todo. The daemon keeps its own lifecycle writes, " +
	"not moves to backlog, icebox or triage. A move of a Legion root to backlog also needs a person or its proven controller. " +
	"A refused write is 403 STATUS_WRITE_NOT_PERMITTED with the current status and the reason. "

const legionLabelRightsText = "Removing the legion label (case-insensitive) needs a person or the issue's proven " +
	"project controller, or the entire patch is refused with 403 LEGION_LABEL_NOT_PERMITTED. "

func personOrStatusRepair(writer issueWriter) bool {
	return writer.credential.Holds(model.ScopePerson) || writer.actor == parentStatusRuleActor
}

func statusController(ctx context.Context, q queryer, writer issueWriter, project string, lock bool) (bool, error) {
	if !canUseControllerRole(writer, project) {
		return false, nil
	}
	statement := controllerSessionSelect
	if lock {
		statement += ` for share`
	}
	role, err := queryControllerRole(ctx, q, statement, project, writer.actor.ID)
	if err != nil {
		return false, fmt.Errorf("read the controller of %s: %w", project, err)
	}
	return role != "", nil
}

func statusWriteRefusal(reason string) error {
	refusal := missingScopeError(model.ScopePerson, reason)
	refusal.code = apicode.StatusWriteNotPermitted
	return refusal
}

func carriesLegion(labels []string) bool {
	return slices.ContainsFunc(labels, func(label string) bool { return strings.EqualFold(label, legion.Label) })
}

func refuseLegionLabelRemoval(ctx context.Context, q queryer, writer issueWriter, key, project string, before, after []string, lock bool) error {
	if !carriesLegion(before) || carriesLegion(after) || personOrStatusRepair(writer) {
		return nil
	}
	if controller, err := statusController(ctx, q, writer, project, lock); err != nil || controller {
		return err
	}
	refusal := missingScopeError(model.ScopePerson, fmt.Sprintf("%s keeps its legion label: only a person or its project controller can remove it.", key))
	refusal.code = apicode.LegionLabelNotPermitted
	return refusal
}

var childStatusScopeSQL = `with recursive ` + issueChainSQL(`
	select i.key, $2::text as parent_key, coalesce($3::text[], i.labels) as labels, i.project_key, 0 as depth
	from issues i where i.key = $1
`) + `, root as (
	select max(c.depth) as depth from chain c, unnest(c.labels) as label where ` + legion.LabelSQL + `
)
select root.depth is not null, exists (
	select from chain c join issue_role_session_holders h on h.issue_key = c.key
	where c.depth between 1 and root.depth and h.session = $4 and h.role = $5
) from root`

type childStatusScope struct {
	managed, architect bool
}

func readChildStatusScope(ctx context.Context, q queryer, key string, parent *string, labels *[]string, session string) (childStatusScope, error) {
	var scope childStatusScope
	if err := q.QueryRow(ctx, childStatusScopeSQL, key, parent, labels, session, specWriterArchitectRole).Scan(&scope.managed, &scope.architect); err != nil {
		return childStatusScope{}, fmt.Errorf("read the Legion status authority on %s: %w", key, err)
	}
	return scope, nil
}

// authorizeChildStatus judges the status before any issue or event is written. The cascade reads
// it for all its steps during planning. Each step decides again under its own issue and ancestor
// locks, which exclude a move, a label change or a role publication until the step commits.
// The bool marks a committed issue event whose child status Dispatch authorized here.
func (s *server) authorizeChildStatus(ctx context.Context, q queryer, writer issueWriter, step issueWriteStep, labels *[]string, lock bool) (bool, error) {
	if !step.changesStatus() || !s.deps.ParentStatusRule.holds(step.project) {
		return false, nil
	}
	status := *step.statusAfter
	parent := step.parentBefore
	if step.reparent {
		parent = step.parentAfter
	}
	if step.parentBefore == nil && parent == nil && status != "backlog" {
		return false, nil
	}
	var session string
	if writer.credential != nil && (writer.callerProject == "" || writer.callerProject == step.project) {
		session = writer.credential.Session
	}
	before, err := readChildStatusScope(ctx, q, step.key, step.parentBefore, nil, session)
	if err != nil {
		return false, err
	}
	after := before
	if step.changesParent() || labels != nil {
		after, err = readChildStatusScope(ctx, q, step.key, parent, labels, session)
		if err != nil {
			return false, err
		}
	}
	child := (step.parentBefore != nil && before.managed) || (parent != nil && after.managed)
	if !child && !(status == "backlog" && (before.managed || after.managed)) {
		return false, nil
	}
	usesParentRuleReopenGate := step.parentBefore != nil && step.statusBefore == "done"
	if personOrStatusRepair(writer) || usesParentRuleReopenGate {
		return child, nil
	}
	if controller, err := statusController(ctx, q, writer, step.project, lock); err != nil || controller {
		return child, err
	}
	if child && !slices.Contains(model.IssueStatusesParked, status) && status != model.IssueStatusTriage &&
		writer.callerProject == step.project && provesIssueDaemon(writer.credential, step.key) {
		return true, nil
	}
	if status != "todo" {
		return false, statusWriteRefusal(fmt.Sprintf("%s stays %s: only a person or the project's controller can move it to %s.", step.key, step.statusBefore, status))
	}
	if !before.architect || !after.architect {
		return false, statusWriteRefusal(fmt.Sprintf("%s stays %s: setting a child to todo needs the current managing architect's proven session, a person or the project's controller.", step.key, step.statusBefore))
	}
	switch {
	case slices.Contains(model.IssueStatusesParked, step.statusBefore):
		return false, statusWriteRefusal(fmt.Sprintf("%s stays %s: the child is paused; only a person or the project's controller can resume it.", step.key, step.statusBefore))
	case step.statusBefore != model.IssueStatusTriage:
		return false, statusWriteRefusal(fmt.Sprintf("%s stays %s: the child has already started; its architect can only set an unstarted child to todo.", step.key, step.statusBefore))
	}
	if reason, err := childTriageHold(ctx, q, step.key, step.project); err != nil {
		return false, err
	} else if reason != "" {
		return false, statusWriteRefusal(fmt.Sprintf("%s stays triage: the child %s; only a person or the project's controller can move it to todo.", step.key, reason))
	}
	return true, nil
}

func childTriageHold(ctx context.Context, q queryer, key, project string) (string, error) {
	var started, paused bool
	if err := q.QueryRow(ctx, `select exists (
		select from events where issue_key = $1 and type in ('issue.created', 'issue.updated', 'issue.closed')
		and (payload->>'status' = any($3) or payload->>'status' = 'done')
	) or exists (
		select from legion_observations where project = $2 and issue_key = $1 and field = 'phase'
		and value not in ('null'::jsonb, '"admitted"'::jsonb, '"held"'::jsonb, '"unrecorded"'::jsonb)
	), exists (
		select from events where issue_key = $1 and type = 'issue.updated'
		and payload->'changed' @> '"status"'::jsonb and payload->>'status' in ('triage', 'backlog', 'icebox')
	)`, key, project, model.IssueStatusesInFlight).Scan(&started, &paused); err != nil {
		return "", fmt.Errorf("read the start and pause history of %s: %w", key, err)
	}
	switch {
	case started:
		return "has already started", nil
	case paused:
		return "was paused", nil
	default:
		return "", nil
	}
}

// A close settles documents in transactions of their own before taking issue locks. A caller
// that already lacks permission must not cause that settlement. The write still rechecks under
// its locks; this read grants nothing.
func (s *server) refuseUnauthorizedCloseBeforeSettlement(ctx context.Context, call issueWriteCall, parentProvided bool, parent *string, replacement *[]string, added []string) error {
	if personOrStatusRepair(call.writer) || (!s.deps.ParentStatusRule.On() && replacement == nil) {
		return nil
	}
	status := "done"
	step := issueWriteStep{key: call.key, statusAfter: &status, reparent: parentProvided, parentAfter: parent}
	var before []string
	pool, err := s.readyPool()
	if err != nil {
		return err
	}
	q, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer q.Rollback(ctx)
	err = q.QueryRow(ctx, `select project_key, status, parent_key, labels from issues where key = $1`, call.key).
		Scan(&step.project, &step.statusBefore, &step.parentBefore, &before)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if replacement != nil {
		if err := refuseLegionLabelRemoval(ctx, q, call.writer, call.key, step.project, before, *replacement, false); err != nil {
			return err
		}
	} else if carriesLegion(added) && !carriesLegion(before) {
		replacement = &added
	}
	_, err = s.authorizeChildStatus(ctx, q, call.writer, step, replacement, false)
	return err
}
