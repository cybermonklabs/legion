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
	"needs a person (a person's own credential, not a person's pod token), the child's proven project controller, " +
	"or (while it is still unstarted and unpaused) a proven architect above it in its Legion tree setting it to todo. " +
	"The daemon keeps lifecycle writes for children already in Todo or in flight, not moves to backlog, icebox or " +
	"triage. A move of a Legion root to backlog also needs a person or its proven controller. " +
	"In every project whose proven_sessions setting is on, listed or not, a write that takes work away from Legion " +
	"needs a person or the issue's proven project controller, whatever the rule above allows: a move to triage, " +
	"icebox, backlog or done of an issue Legion runs (the issue or a same-project ancestor carries the legion " +
	"label), and a change of its parent, including each open child that unlink_children would take off. Three " +
	"exceptions hold there: only the rule above judges the project's daemon's status writes, so outside a listed " +
	"project the daemon still makes them all, the controller's and the operator's moves to backlog and icebox " +
	"among them; in a project the rule above does not list, a proven architect above a child in Todo or in flight " +
	"can move it to backlog; and a proven architect above an " +
	"issue can move it under another issue of the Legion tree its role covers. A refusal is 403 " +
	"STATUS_WRITE_NOT_PERMITTED. " +
	"An event for an actual transition by a proven project status controller carries status_role: controller. "

const legionLabelRightsText = "Removing the legion label (case-insensitive) needs a person (a person's own " +
	"credential, not a person's pod token) or the issue's proven project controller, or the entire patch is " +
	"refused with 403 LEGION_LABEL_NOT_PERMITTED. "

func personOrStatusRepair(writer issueWriter) bool {
	return writer.credential.IsPerson() || writer.actor == parentStatusRuleActor
}

func readStatusController(ctx context.Context, q queryer, writer issueWriter, project string) (bool, error) {
	if personOrStatusRepair(writer) || writer.provesProjectDaemon(project) {
		return false, nil
	}
	return projectStatusControllerMatches(ctx, q, writer, project)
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

func recheckStatusController(
	ctx context.Context, q queryer, matches func(context.Context, queryer, issueWriter, string) (bool, error), writer issueWriter,
	before model.Issue, reopen patchReopenDecision, authority statusAuthorization, labelController bool,
) (statusAuthorization, error) {
	if reopen == reopenAsController {
		return authority, requireChildReopenController(matches(ctx, q, writer, before.Project))
	}
	if !authority.controller && !labelController {
		return authority, nil
	}
	matched, err := matches(ctx, q, writer, before.Project)
	switch {
	case err != nil:
		return authority, err
	case matched:
	case labelController:
		return authority, legionLabelRefusal(before.Key)
	case authority.controllerGranted:
		return authority, statusWriteRefusal(fmt.Sprintf("%s stays %s: the writer no longer holds the project's controller role.", before.Key, before.Status))
	default:
		authority.controller = false
	}
	return authority, nil
}

type statusAuthorization struct {
	marked, controller, controllerGranted bool
}

const childStatusHolderEligibleSQL = `(not $6::boolean or h.daemon_proven)`

var childStatusScopeSQL = `with recursive ` + issueChainSQL(`
	select i.key, $2::text as parent_key, coalesce($3::text[], i.labels) as labels, i.project_key, 0 as depth
	from issues i where i.key = $1
`) + `, root as (
	select max(c.depth) as depth from chain c, unnest(c.labels) as label where ` + legion.LabelSQL + `
)
select root.depth is not null, holder.unproven_issue, coalesce(holder.architect_on, '{}')
from root
cross join lateral (
	select (array_agg(c.key order by c.depth) filter (where not ` + childStatusHolderEligibleSQL + `))[1] as unproven_issue,
		array_agg(c.key) filter (where ` + childStatusHolderEligibleSQL + `) as architect_on
	from chain c join issue_role_session_holders h on h.issue_key = c.key
	where c.depth between 1 and root.depth and h.session = $4 and h.role = $5
) holder`

type childStatusScope struct {
	managed, architect     bool
	unprovenArchitectIssue *string
	architectOn            []string
}

func readChildStatusScope(ctx context.Context, q queryer, key string, parent *string, labels *[]string, session string, provenSessions bool) (childStatusScope, error) {
	var scope childStatusScope
	if err := q.QueryRow(ctx, childStatusScopeSQL, key, parent, labels, session, specWriterArchitectRole, provenSessions).
		Scan(&scope.managed, &scope.unprovenArchitectIssue, &scope.architectOn); err != nil {
		return childStatusScope{}, fmt.Errorf("read the Legion status authority on %s: %w", key, err)
	}
	scope.architect = len(scope.architectOn) > 0
	return scope, nil
}

func (s *server) authorizeManagementWrite(ctx context.Context, q queryer, writer issueWriter, step issueWriteStep, provenSessions bool, labels *[]string, attribute bool) (statusAuthorization, error) {
	changesStatus, changesParent := step.changesStatus(), step.changesParent()
	listed := changesStatus && s.deps.ParentStatusRule.holds(step.project)
	proven := provenSessions && (changesStatus || changesParent)
	if !listed && !proven {
		return statusAuthorization{}, nil
	}
	var authorization statusAuthorization
	status := step.statusBefore
	if step.statusAfter != nil {
		status = *step.statusAfter
	}
	parent := step.parentBefore
	if step.reparent {
		parent = step.parentAfter
	}
	var before, after childStatusScope
	var session string
	var err error
	if proven || step.parentBefore != nil || parent != nil || status == "backlog" {
		if writer.credential != nil && (writer.callerProject == "" || writer.callerProject == step.project) {
			session = writer.credential.Session
		}
		before, err = readChildStatusScope(ctx, q, step.key, step.parentBefore, nil, session, provenSessions)
		if err != nil {
			return authorization, err
		}
		after = before
		if changesParent || labels != nil {
			after, err = readChildStatusScope(ctx, q, step.key, parent, labels, session, provenSessions)
			if err != nil {
				return authorization, err
			}
		}
	}
	child := (step.parentBefore != nil && before.managed) || (parent != nil && after.managed)
	managed := before.managed || after.managed
	working := step.statusBefore == "todo" || slices.Contains(model.IssueStatusesInFlight, step.statusBefore)
	managingPark := status == "backlog" && child && working && before.architect && after.architect
	listedProtected := listed && (child || (status == "backlog" && managed))
	statusProtected := listedProtected || (proven && changesStatus && managed && defersOrCloses(status) && !managingPark)
	parentProtected := proven && changesParent && before.managed
	reopensClosedChild := step.parentBefore != nil && step.statusBefore == "done"
	reopenGate := listed && reopensClosedChild
	if !statusProtected && !parentProtected {
		if listed && attribute && !reopensClosedChild {
			authorization.controller, err = readStatusController(ctx, q, writer, step.project)
		}
		return authorization, err
	}
	authorization.marked = statusProtected
	if personOrStatusRepair(writer) {
		return authorization, nil
	}
	if writer.provesProjectDaemon(step.project) {
		lifecycle := reopensClosedChild ||
			(child && working && !slices.Contains(model.IssueStatusesParked, status) && status != model.IssueStatusTriage)
		switch {
		case listedProtected && !lifecycle:
			return statusAuthorization{}, statusWriteRefusal(fmt.Sprintf("%s stays %s: the daemon cannot move it to %s; use its managing architect, a person or the project's controller.", step.key, step.statusBefore, status))
		case parentProtected:
			return statusAuthorization{}, parentWriteRefusal(step)
		}
		return authorization, nil
	}
	if reopenGate && !parentProtected {
		return authorization, nil
	}
	if authorization.controller, err = readStatusController(ctx, q, writer, step.project); err != nil {
		return authorization, err
	}
	if authorization.controller {
		authorization.controllerGranted = true
		return authorization, nil
	}
	if statusProtected && !reopenGate {
		if err := refuseAgentStatus(ctx, q, step, status, before, after, session); err != nil {
			return statusAuthorization{}, err
		}
	}
	if parentProtected && !slices.ContainsFunc(before.architectOn, func(issue string) bool { return slices.Contains(after.architectOn, issue) }) {
		return statusAuthorization{}, parentWriteRefusal(step)
	}
	return authorization, nil
}

func defersOrCloses(status string) bool {
	return status == model.IssueStatusTriage || status == "done" || slices.Contains(model.IssueStatusesParked, status)
}

func parentWriteRefusal(step issueWriteStep) error {
	if step.parentBefore == nil {
		return statusWriteRefusal(fmt.Sprintf("%s stays a root: only a person or the project's controller can give a Legion root a parent.", step.key))
	}
	return statusWriteRefusal(fmt.Sprintf("%s keeps its parent: only a person or the project's controller can clear the parent of work Legion runs or move it out of its Legion tree; its managing architect can move it only under another issue of that tree.", step.key))
}

func refuseAgentStatus(ctx context.Context, q queryer, step issueWriteStep, status string, before, after childStatusScope, session string) error {
	if status != "todo" {
		return statusWriteRefusal(fmt.Sprintf("%s stays %s: only a person or the project's controller can move it to %s.", step.key, step.statusBefore, status))
	}
	if !before.architect || !after.architect {
		if (before.architect || before.unprovenArchitectIssue != nil) && (after.architect || after.unprovenArchitectIssue != nil) {
			issue := before.unprovenArchitectIssue
			if before.architect {
				issue = after.unprovenArchitectIssue
			}
			return statusWriteRefusal(fmt.Sprintf("%s stays %s: %s", step.key, step.statusBefore,
				unprovenRoleHolderNotice(*issue, specWriterArchitectRole, session)))
		}
		return statusWriteRefusal(fmt.Sprintf("%s stays %s: setting a child to todo needs the current managing architect's proven session, a person or the project's controller.", step.key, step.statusBefore))
	}
	switch {
	case slices.Contains(model.IssueStatusesParked, step.statusBefore):
		return statusWriteRefusal(fmt.Sprintf("%s stays %s: the child is paused; only a person or the project's controller can resume it.", step.key, step.statusBefore))
	case step.statusBefore != model.IssueStatusTriage:
		return statusWriteRefusal(fmt.Sprintf("%s stays %s: the child has already started; its architect can only set an unstarted child to todo.", step.key, step.statusBefore))
	}
	if reason, err := childTriageHold(ctx, q, step.key, step.project); err != nil {
		return err
	} else if reason != "" {
		return statusWriteRefusal(fmt.Sprintf("%s stays triage: the child %s; only a person or the project's controller can move it to todo.", step.key, reason))
	}
	return nil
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

func (s *server) refuseUnauthorizedCloseBeforeSettlement(ctx context.Context, call issueWriteCall, read issueWriteRead) error {
	if personOrStatusRepair(call.writer) {
		return nil
	}
	pool, err := s.readyPool()
	if err != nil {
		return err
	}
	q, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer q.Rollback(ctx)
	return s.unauthorizedCloseRefusal(ctx, q, call, read)
}

func (s *server) unauthorizedCloseRefusal(ctx context.Context, q queryer, call issueWriteCall, read issueWriteRead) error {
	status := "done"
	step := issueWriteStep{key: call.key, statusAfter: &status, reparent: read.parentProvided, parentAfter: read.parent}
	var before []string
	var provenSessions bool
	err := q.QueryRow(ctx, `select i.project_key, p.proven_sessions, i.status, i.parent_key, i.labels
		from issues i join projects p on p.key = i.project_key where i.key = $1`, call.key).
		Scan(&step.project, &provenSessions, &step.statusBefore, &step.parentBefore, &before)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var labels *[]string
	if call.fields.Labels != nil {
		if _, err := checkLegionLabelRemoval(ctx, q, call.writer, call.key, step.project, before, read.labels, false); err != nil {
			return err
		}
		labels = &read.labels
	} else if carriesLegion(read.labelsAdd) && !carriesLegion(before) {
		labels = &read.labelsAdd
	}
	_, err = s.authorizeManagementWrite(ctx, q, call.writer, step, provenSessions, labels, false)
	return err
}
