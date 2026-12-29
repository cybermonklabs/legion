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

const childStatusRightsText = "In projects the parent-status rule lists, a status change on a Legion child needs " +
	"a person, its proven project controller, or its proven managing architect for a permitted move. " +
	"The managing architect can move an unstarted and unpaused child from triage to todo. " +
	"In listed projects and projects with proven sessions enabled, the managing architect can park an active child in backlog. " +
	"The same session can return that child to todo if the child can run and the parent is unchanged. " +
	"Only a person or the project's controller can resume a child they stopped or a child without a verified parent park. " +
	"The daemon keeps lifecycle writes for children already in Todo or in flight. " +
	"A move of a Legion root to backlog in a listed project also needs a person or its proven controller. " +
	"With proven sessions enabled, a move of Legion work to triage, icebox, backlog or done, or a parent change, " +
	"needs a person or its proven controller. The managing architect can park its active child or move work inside its own Legion tree. " +
	"The daemon's status writes still follow the listed-project rule. The other requirements for changing parents still apply. " +
	"A refusal is 403 STATUS_WRITE_NOT_PERMITTED. The status_role on an event records the permission used to park or stop the child. "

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
	repeatParkNoop                        bool
	managingResume                        bool
	parkRole                              string
}

const childStatusHolderEligibleSQL = `(not $6::boolean or h.daemon_proven)`

var childStatusScopeSQL = `with recursive ` + issueChainSQL(`
	select i.key, $2::text as parent_key, coalesce($3::text[], i.labels) as labels, i.project_key, 0 as depth
	from issues i where i.key = $1
`) + `, root as (
	select max(c.depth) as depth from chain c, unnest(c.labels) as label where ` + legion.LabelSQL + `
)
select root.depth is not null, holder.unproven_issue, coalesce(holder.architect_on, '{}'), coalesce(holder.proven_parent, false)
from root
cross join lateral (
	select (array_agg(c.key order by c.depth) filter (where not ` + childStatusHolderEligibleSQL + `))[1] as unproven_issue,
		array_agg(c.key) filter (where ` + childStatusHolderEligibleSQL + `) as architect_on,
		bool_or(c.depth = 1 and h.daemon_proven) as proven_parent
	from chain c join issue_role_session_holders h on h.issue_key = c.key
	where c.depth between 1 and root.depth and h.session = $4 and h.role = $5
) holder`

type childStatusScope struct {
	managed, architect, provenParent bool
	unprovenArchitectIssue           *string
	architectOn                      []string
}

func readChildStatusScope(ctx context.Context, q queryer, key string, parent *string, labels *[]string, session string, provenSessions bool) (childStatusScope, error) {
	var scope childStatusScope
	if err := q.QueryRow(ctx, childStatusScopeSQL, key, parent, labels, session, specWriterArchitectRole, provenSessions).
		Scan(&scope.managed, &scope.unprovenArchitectIssue, &scope.architectOn, &scope.provenParent); err != nil {
		return childStatusScope{}, fmt.Errorf("read the Legion status authority on %s: %w", key, err)
	}
	scope.architect = len(scope.architectOn) > 0
	return scope, nil
}

func provesManagingCloseSession(writer issueWriter, project string) bool {
	return writer.actor.Proven && credentialProvesSession(writer.actor) && writer.credential != nil &&
		writer.credential.Session == writer.actor.ID && (writer.callerProject == "" || writer.callerProject == project)
}

// closeGuardProvenSessions is the proven-sessions gate the close guard reads the scope with. The
// guard reads provenParent alone, which the scope computes from h.daemon_proven at depth 1 and not
// from that gate, so the value cannot change the guard's answer; the gate selects architect_on,
// which this guard never reads.
const closeGuardProvenSessions = false

func authorizeManagingParentClose(ctx context.Context, q queryer, writer issueWriter, key, project string, parent *string) error {
	refuse := func() error {
		return errorf(apicode.CloseCallerForbidden, "closing %s on behalf of its parent requires the current managing parent's proven architect session", key)
	}
	if parent == nil || !provesManagingCloseSession(writer, project) {
		return refuse()
	}
	scope, err := readChildStatusScope(ctx, q, key, parent, nil, writer.actor.ID, closeGuardProvenSessions)
	if err != nil {
		return err
	}
	if !scope.provenParent {
		return refuse()
	}
	return nil
}

func authorizeRootDisplayStatus(ctx context.Context, q queryer, writer issueWriter, step issueWriteStep, session, status string) error {
	if writer.actor.Proven && credentialProvesSession(writer.actor) && session == writer.actor.ID && !writer.provesProjectDaemon(step.project) {
		holder, err := readIssueActorRole(ctx, q, step.key, writer.actor)
		if err != nil {
			return err
		}
		if holder.role == specWriterArchitectRole && holder.daemonProven {
			return nil
		}
	}
	return statusWriteRefusal(fmt.Sprintf("%s stays %s: only the issue architect's proven session can move it to %s.", step.key, step.statusBefore, status))
}

func (s *server) authorizeManagementWrite(ctx context.Context, q queryer, writer issueWriter, step issueWriteStep, provenSessions bool, labels *[]string, attribute bool) (statusAuthorization, error) {
	if step.fold {
		return authorizeChildFold(ctx, q, writer, step)
	}
	changesStatus, changesParent := step.changesStatus(), step.changesParent()
	rootDisplay := changesStatus && (*step.statusAfter == "testing" || *step.statusAfter == "needs_review") &&
		(step.parentBefore == nil || changesParent && step.parentAfter == nil)
	listedProject := s.deps.ParentStatusRule.holds(step.project)
	listed := changesStatus && listedProject
	proven := provenSessions && (changesStatus || changesParent)
	repeatsBacklog := step.statusAfter != nil && *step.statusAfter == "backlog" && step.statusBefore == "backlog"
	if !listed && !proven && !rootDisplay && !(repeatsBacklog && (listedProject || provenSessions)) {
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
	if proven || rootDisplay || step.parentBefore != nil || parent != nil || status == "backlog" {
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
	if rootDisplay && (step.parentBefore == nil && before.managed || parent == nil && after.managed) {
		if err := authorizeRootDisplayStatus(ctx, q, writer, step, session, status); err != nil {
			return authorization, err
		}
	}
	childBefore := step.parentBefore != nil && before.managed
	child := childBefore || (parent != nil && after.managed)
	managed := before.managed || after.managed
	working := step.statusBefore == "todo" || slices.Contains(model.IssueStatusesInFlight, step.statusBefore)
	// The managing architect's park reaches an active child, as the right above says: a child in
	// todo is admitted to nothing yet, and the daemon, a person or the project's controller moves
	// it. The status read here is the row this write locked, so it is the child's status now; the
	// child's start history is another question and answers it wrongly, because a child that ran
	// and went back to todo has started and is waiting again.
	active := slices.Contains(model.IssueStatusesInFlight, step.statusBefore)
	daemon := writer.provesProjectDaemon(step.project)
	managingPark := status == "backlog" && child && active && before.architect && after.architect && writer.actor.Proven && !daemon
	changesParkedStatus := changesStatus && slices.Contains(model.IssueStatusesParked, step.statusBefore)
	resume := childBefore && changesParkedStatus && status == "todo"
	todoFromTriageOrActive := status == "todo" && (step.statusBefore == model.IssueStatusTriage || active)
	managingArchitect := (before.architect || after.architect) && writer.actor.Proven && !daemon
	managingStart := provenSessions && managingArchitect &&
		(todoFromTriageOrActive || changesParkedStatus && (status == "todo" || slices.Contains(model.IssueStatusesInFlight, status)))
	ownParkResume := resume && !changesParent && before.architect && after.architect && writer.actor.Proven
	checkRecordedStart := provenSessions && managingArchitect && changesStatus &&
		(status == "todo" || slices.Contains(model.IssueStatusesInFlight, status))
	repeatPark := repeatsBacklog && childBefore
	listedProtected := listed && (child || (status == "backlog" && managed)) && !managingPark
	statusProtected := listedProtected || resume || repeatPark ||
		(proven && changesStatus && managed && defersOrCloses(status) && !managingPark)
	parentProtected := proven && changesParent && before.managed
	reopensClosedChild := step.parentBefore != nil && step.statusBefore == "done"
	reopenGate := listed && reopensClosedChild
	managedTodo := child && changesStatus && status == "todo"
	managedTriage := childBefore && changesStatus && status == model.IssueStatusTriage
	if (managedTodo || managedTriage) && writer.actor.Kind != "user" && writer.credential.IsPerson() {
		authorization.parkRole = personParkRole
	}
	if !statusProtected && !parentProtected && !managingPark && !managingStart && !checkRecordedStart {
		if attribute && (listed && !reopensClosedChild || provenSessions && managedTodo && !listedProject) {
			authorization.controller, err = readStatusController(ctx, q, writer, step.project)
		}
		return authorization, err
	}
	authorization.marked = statusProtected || managingPark
	if personOrStatusRepair(writer) {
		if writer.credential.IsPerson() && childBefore && slices.Contains(model.IssueStatusesParked, status) && (changesStatus || repeatPark) {
			authorization.parkRole = personParkRole
		}
		return authorization, nil
	}
	if daemon {
		if repeatPark && listedProject {
			authorization.marked = false
			authorization.repeatParkNoop = true
		}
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
		if repeatPark {
			authorization.parkRole = controllerStatusRole
		}
		return authorization, nil
	}
	switch {
	case repeatPark:
		authorization.marked = false
		authorization.repeatParkNoop = true
	case managingPark:
		authorization.parkRole = managingParentParkRole
	case ownParkResume:
		if err := requireClearChildStop(ctx, q, step, session); err != nil {
			return statusAuthorization{}, err
		}
		if step.statusBefore == "backlog" {
			reason, err := childTriageHold(ctx, q, step.key, step.project)
			if err != nil {
				return statusAuthorization{}, err
			}
			if reason == "" {
				return authorization, refuseAgentStatus(ctx, q, step, status, before, after, session)
			}
		}
		if err := requireManagingParentPark(ctx, q, step, session, after.architectOn); err != nil {
			return statusAuthorization{}, err
		}
		authorization.managingResume = true
		if !attribute {
			return authorization, requireRunnableChild(ctx, q, step.key)
		}
	case (statusProtected || managingStart) && !reopenGate:
		if err := refuseAgentStatus(ctx, q, step, status, before, after, session); err != nil {
			return statusAuthorization{}, err
		}
	}
	if checkRecordedStart && !ownParkResume && !reopenGate {
		if err := requireClearChildStop(ctx, q, step, session); err != nil {
			return statusAuthorization{}, err
		}
	}
	if parentProtected && !slices.ContainsFunc(before.architectOn, func(issue string) bool { return slices.Contains(after.architectOn, issue) }) {
		return statusAuthorization{}, parentWriteRefusal(step)
	}
	return authorization, nil
}

func requireClearChildStop(ctx context.Context, q queryer, step issueWriteStep, session string) error {
	reason, err := legion.UnclearedChildStop(ctx, q, step.key, session, append([]string{model.IssueStatusTriage}, model.IssueStatusesParked...))
	if err != nil {
		return fmt.Errorf("read the child's stop history for %s: %w", step.key, err)
	}
	if reason != "" {
		return childResumeRefusal(step, reason)
	}
	return nil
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
	case step.statusBefore == "backlog":
	case slices.Contains(model.IssueStatusesParked, step.statusBefore):
		return statusWriteRefusal(fmt.Sprintf("%s stays %s: the child is paused; only a person or the project's controller can resume it.", step.key, step.statusBefore))
	case step.statusBefore != model.IssueStatusTriage:
		return statusWriteRefusal(fmt.Sprintf("%s stays %s: the child has already started; its architect can only set an unstarted child to todo.", step.key, step.statusBefore))
	}
	if reason, err := childTriageHold(ctx, q, step.key, step.project); err != nil {
		return err
	} else if reason != "" {
		return statusWriteRefusal(fmt.Sprintf("%s stays %s: the child %s; only a person or the project's controller can move it to todo.", step.key, step.statusBefore, reason))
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
		return "was stopped or paused", nil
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
