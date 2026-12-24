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

const childStatusRightsText = "An active Legion issue's current architect or a person can set or leave its display stages. " +
	"A managing architect can stop an active child, or set an eligible child to todo without undoing a person or controller's stop. " +
	"Only a person resumes a paused root. A person's direct in_progress write changes status only, not admission. " +
	"The proven project daemon requests workflow admission through admission-grants. Existing compatibility-mode child lifecycle writes remain in listed projects. " +
	"A person or the proven project controller can close administratively; an architect requests close through the work record. " +
	"A refusal is 403 STATUS_WRITE_NOT_PERMITTED. A transition by the proven project status controller carries status_role: controller. "

const legionLabelRightsText = "Removing the legion label (case-insensitive) needs a person (a person's own " +
	"credential, not a person's pod token) or the issue's proven project controller, or the entire patch is " +
	"refused with 403 LEGION_LABEL_NOT_PERMITTED. "

func personOrStatusRepair(writer issueWriter) bool {
	return writer.credential.IsPerson() || writer.actor == parentStatusRuleActor
}

func readStatusController(ctx context.Context, q queryer, writer issueWriter, project string) (bool, error) {
	return statusControllerForIssueWrite(ctx, q, writer, project, controllerStatusSessionSelect)
}

func lockStatusControllerForIssueWrite(ctx context.Context, tx pgx.Tx, writer issueWriter, project string) (bool, error) {
	return statusControllerForIssueWrite(ctx, tx, writer, project, controllerStatusSessionSelect+` for share`)
}

func statusControllerForIssueWrite(ctx context.Context, q queryer, writer issueWriter, project, statement string) (bool, error) {
	if personOrStatusRepair(writer) || writer.provesProjectDaemon(project) {
		return false, nil
	}
	return projectControllerMatches(ctx, q, writer, project, statement)
}

func statusWriteRefusal(reason string) error {
	return errorf(apicode.StatusWriteNotPermitted, "%s", reason)
}

func carriesLegion(labels []string) bool {
	return slices.ContainsFunc(labels, func(label string) bool { return strings.EqualFold(label, legion.Label) })
}

func checkLegionLabelRemoval(ctx context.Context, q queryer, writer issueWriter, key, project string, before, after []string, knownController bool) (bool, error) {
	if !carriesLegion(before) || carriesLegion(after) || personOrStatusRepair(writer) {
		return false, nil
	}
	if knownController {
		return true, nil
	}
	if controller, err := readStatusController(ctx, q, writer, project); err != nil || controller {
		return controller, err
	}
	return false, legionLabelRefusal(key)
}

func legionLabelRefusal(key string) error {
	return errorf(apicode.LegionLabelNotPermitted, "%s keeps its legion label: only a person or its project controller can remove it.", key)
}

type statusAuthorization struct {
	marked, controller, controllerGranted bool
	architect                             bool
}

var childStatusScopeSQL = `with recursive ` + issueChainSQL(`
	select i.key, $2::text as parent_key, coalesce($3::text[], i.labels) as labels, i.project_key, 0 as depth
	from issues i where i.key = $1
`) + `, root as (
	select max(c.depth) as depth from chain c, unnest(c.labels) as label where ` + legion.LabelSQL + `
)
select root.depth is not null, coalesce(holder.eligible, false), holder.unproven_issue
from root
cross join lateral (
	select bool_or(` + roleHolderEligibleSQL + `) as eligible,
		(array_agg(c.key order by c.depth) filter (where not ` + roleHolderEligibleSQL + `))[1] as unproven_issue
	from chain c join issue_role_session_holders h on h.issue_key = c.key
	join projects p on p.key = c.project_key
	where c.depth between 1 and root.depth and h.session = $4 and h.role = $5
) holder`

type childStatusScope struct {
	managed, architect     bool
	unprovenArchitectIssue *string
}

func readChildStatusScope(ctx context.Context, q queryer, key string, parent *string, labels *[]string, session string) (childStatusScope, error) {
	var scope childStatusScope
	if err := q.QueryRow(ctx, childStatusScopeSQL, key, parent, labels, session, specWriterArchitectRole).
		Scan(&scope.managed, &scope.architect, &scope.unprovenArchitectIssue); err != nil {
		return childStatusScope{}, fmt.Errorf("read the Legion status authority on %s: %w", key, err)
	}
	return scope, nil
}

func (s *server) authorizeChildStatus(ctx context.Context, q queryer, writer issueWriter, step issueWriteStep, labels *[]string, attribute bool) (statusAuthorization, error) {
	if auth, handled, err := s.authorizeEngineStatus(ctx, q, writer, step, labels); handled {
		return auth, err
	}
	if !step.changesStatus() || !s.deps.ParentStatusRule.holds(step.project) {
		return statusAuthorization{}, nil
	}
	var authorization statusAuthorization
	status := *step.statusAfter
	parent := step.parentBefore
	if step.reparent {
		parent = step.parentAfter
	}
	var before, after childStatusScope
	var session string
	var err error
	if step.parentBefore != nil || parent != nil || status == "backlog" {
		if writer.credential != nil && (writer.callerProject == "" || writer.callerProject == step.project) {
			session = writer.credential.Session
		}
		before, err = readChildStatusScope(ctx, q, step.key, step.parentBefore, nil, session)
		if err != nil {
			return authorization, err
		}
		after = before
		if step.changesParent() || labels != nil {
			after, err = readChildStatusScope(ctx, q, step.key, parent, labels, session)
			if err != nil {
				return authorization, err
			}
		}
	}
	child := (step.parentBefore != nil && before.managed) || (parent != nil && after.managed)
	protected := child || (status == "backlog" && (before.managed || after.managed))
	reopensClosedChild := step.parentBefore != nil && step.statusBefore == "done"
	if !protected {
		if attribute && !reopensClosedChild {
			authorization.controller, err = readStatusController(ctx, q, writer, step.project)
		}
		return authorization, err
	}
	authorization.marked = true
	if personOrStatusRepair(writer) {
		return authorization, nil
	}
	if writer.provesProjectDaemon(step.project) {
		if reopensClosedChild ||
			(child && (step.statusBefore == "todo" || slices.Contains(model.IssueStatusesInFlight, step.statusBefore)) &&
				!slices.Contains(model.IssueStatusesParked, status) && status != model.IssueStatusTriage) {
			return authorization, nil
		}
		return statusAuthorization{}, statusWriteRefusal(fmt.Sprintf("%s stays %s: the daemon cannot move it to %s; use its managing architect, a person or the project's controller.", step.key, step.statusBefore, status))
	}
	if reopensClosedChild {
		return authorization, nil
	}
	if authorization.controller, err = readStatusController(ctx, q, writer, step.project); err != nil {
		return authorization, err
	}
	if authorization.controller {
		authorization.controllerGranted = true
		return authorization, nil
	}
	if status != "todo" {
		return statusAuthorization{}, statusWriteRefusal(fmt.Sprintf("%s stays %s: only a person or the project's controller can move it to %s.", step.key, step.statusBefore, status))
	}
	if !before.architect || !after.architect {
		if (before.architect || before.unprovenArchitectIssue != nil) && (after.architect || after.unprovenArchitectIssue != nil) {
			issue := before.unprovenArchitectIssue
			if before.architect {
				issue = after.unprovenArchitectIssue
			}
			return statusAuthorization{}, statusWriteRefusal(fmt.Sprintf("%s stays %s: %s", step.key, step.statusBefore,
				unprovenRoleHolderNotice(*issue, specWriterArchitectRole, session)))
		}
		return statusAuthorization{}, statusWriteRefusal(fmt.Sprintf("%s stays %s: setting a child to todo needs the current managing architect's proven session, a person or the project's controller.", step.key, step.statusBefore))
	}
	switch {
	case slices.Contains(model.IssueStatusesParked, step.statusBefore):
		return statusAuthorization{}, statusWriteRefusal(fmt.Sprintf("%s stays %s: the child is paused; only a person or the project's controller can resume it.", step.key, step.statusBefore))
	case step.statusBefore != model.IssueStatusTriage:
		return statusAuthorization{}, statusWriteRefusal(fmt.Sprintf("%s stays %s: the child has already started; its architect can only set an unstarted child to todo.", step.key, step.statusBefore))
	}
	if reason, err := childTriageHold(ctx, q, step.key, step.project); err != nil {
		return statusAuthorization{}, err
	} else if reason != "" {
		return statusAuthorization{}, statusWriteRefusal(fmt.Sprintf("%s stays triage: the child %s; only a person or the project's controller can move it to todo.", step.key, reason))
	}
	return authorization, nil
}

func childTriageHold(ctx context.Context, q queryer, key, project string) (string, error) {
	started, paused, err := legion.ChildStartHistory(ctx, q, project, key, model.IssueStatusesInFlight)
	if err != nil {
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

func (s *server) refuseUnauthorizedCloseBeforeSettlement(ctx context.Context, call issueWriteCall, parentProvided bool, parent *string, replacement *[]string, added []string) error {
	if personOrStatusRepair(call.writer) {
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
		if _, err := checkLegionLabelRemoval(ctx, q, call.writer, call.key, step.project, before, *replacement, false); err != nil {
			return err
		}
	} else if carriesLegion(added) && !carriesLegion(before) {
		replacement = &added
	}
	_, err = s.authorizeChildStatus(ctx, q, call.writer, step, replacement, false)
	return err
}
