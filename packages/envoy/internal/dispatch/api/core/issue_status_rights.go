package core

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

func personOrStatusRepair(writer IssueWriter) bool {
	return writer.Credential.IsPerson() || writer.Actor == ParentStatusRuleActor
}

func readStatusController(ctx context.Context, q Queryer, writer IssueWriter, project string) (bool, error) {
	if personOrStatusRepair(writer) || writer.ProvesProjectDaemon(project) {
		return false, nil
	}
	return projectStatusControllerMatches(ctx, q, writer, project)
}

func statusWriteRefusal(reason string) error {
	return Errorf(apicode.StatusWriteNotPermitted, "%s", reason)
}

func carriesLegion(labels []string) bool {
	return slices.ContainsFunc(labels, func(label string) bool { return strings.EqualFold(label, legion.Label) })
}

func checkLegionLabelRemoval(ctx context.Context, q Queryer, writer IssueWriter, key, project string, before, after []string, knownController bool) (bool, error) {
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
	return Errorf(apicode.LegionLabelNotPermitted, "%s keeps its legion label: only a person or its project controller can remove it.", key)
}

func recheckStatusController(
	ctx context.Context, q Queryer, matches func(context.Context, Queryer, IssueWriter, string) (bool, error), writer IssueWriter,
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

func readChildStatusScope(ctx context.Context, q Queryer, key string, parent *string, labels *[]string, session string, provenSessions bool) (childStatusScope, error) {
	var scope childStatusScope
	if err := q.QueryRow(ctx, childStatusScopeSQL, key, parent, labels, session, SpecWriterArchitectRole, provenSessions).
		Scan(&scope.managed, &scope.unprovenArchitectIssue, &scope.architectOn, &scope.provenParent); err != nil {
		return childStatusScope{}, fmt.Errorf("read the Legion status authority on %s: %w", key, err)
	}
	scope.architect = len(scope.architectOn) > 0
	return scope, nil
}

func provesManagingCloseSession(writer IssueWriter, project string) bool {
	return writer.Actor.Proven && CredentialProvesSession(writer.Actor) && writer.Credential != nil &&
		writer.Credential.Session == writer.Actor.ID && writer.CallerProject.Allows(project)
}

// closeGuardProvenSessions is the proven-sessions gate the close guard reads the scope with. The
// guard reads provenParent alone, which the scope computes from h.daemon_proven at depth 1 and not
// from that gate, so the value cannot change the guard's answer; the gate selects architect_on,
// which this guard never reads.
const closeGuardProvenSessions = false

var treeCloseBoundsSQL = `with recursive ` + issueChainSQL(`
	select i.key, $2::text as parent_key, i.labels, i.project_key, 0 as depth
	from issues i where i.key = $1
`) + `, reported as (
	select c.depth, c.key, case when jsonb_typeof(r.value) = 'string' then r.value #>> '{}' end as tree
	from chain c left join legion_current r on r.project = c.project_key and r.issue_key = c.key and r.field = $5
), own as (
	select tree from reported where tree is not null order by depth limit 1
), root as (
	select max(c.depth) as depth from chain c, unnest(c.labels) as label where ` + legion.LabelSQL + `
), tree_root as (
	select min(r.depth) as depth from reported r left join own on true where r.tree = r.key or r.key = own.tree
), effective as (
	select r.depth, (select coalesce(t.tree, t.key) from reported t, own
		where t.depth >= r.depth and (t.tree is not null or t.key = own.tree) order by t.depth limit 1) as tree
	from reported r
), other_tree as (
	select min(a.depth) as depth from effective a, own where a.tree is distinct from own.tree
), reach as (
	select least(root.depth, coalesce((select depth from tree_root), root.depth),
		coalesce((select depth from other_tree) - 1, root.depth)) as depth
	from root where root.depth is not null
), architects as (
	select c.depth, h.session
	from chain c join issue_role_session_holders h on h.issue_key = c.key
	where h.role = $4 and h.daemon_proven
), managing as (
	select a.depth, a.session from architects a, reach where a.depth between 1 and reach.depth
)
select exists (select 1 from managing m where m.session = $3 and m.depth = (select min(depth) from managing))
		and not exists (select 1 from architects a where a.depth = 0 and a.session <> $3),
	exists (select 1 from reported r left join own on true where r.depth = 0 and (r.tree = r.key or r.key = own.tree))
		or exists (select 1 from effective p, own where p.depth = 1 and p.tree is distinct from own.tree)`

type treeCloseBounds struct {
	nearest, parentOutside bool
}

func readTreeCloseBounds(ctx context.Context, q Queryer, key string, parent *string, session string) (treeCloseBounds, error) {
	var bounds treeCloseBounds
	if err := q.QueryRow(ctx, treeCloseBoundsSQL, key, parent, session, SpecWriterArchitectRole, legion.FieldTree).
		Scan(&bounds.nearest, &bounds.parentOutside); err != nil {
		return treeCloseBounds{}, fmt.Errorf("read the Legion tree that bounds a reasoned close of %s: %w", key, err)
	}
	return bounds, nil
}

func authorizeManagingParentClose(ctx context.Context, q Queryer, writer IssueWriter, key, project string, parent *string, reasoned bool) error {
	refuse := func() error {
		return Errorf(apicode.CloseCallerForbidden, "closing %s on behalf of its parent requires the current managing parent's proven architect session. "+
			"A close with a reason also takes the proven architect of the nearest issue above %s in its Legion tree that has one, when %s has no other proven architect. "+
			"Its tree, and each ancestor's, is the one the Legion daemon reports for it or, where it reports none, for its nearest ancestor that reports one. "+
			"The walk stops at the Legion-labelled root, at an issue that reports itself as its tree's root, at an ancestor whose key is %s's tree, "+
			"and before an ancestor whose tree differs from %s's. "+
			"An ancestor whose key is %s's tree counts as reporting that tree. While %s's tree is known, an ancestor whose tree is unknown, as neither it nor any issue above it reports one, "+
			"counts as another tree: it stops the walk, and as the parent it bars the parent's architect. While %s's own tree is unknown, no tree stops the walk. "+
			"The parent's architect may not cancel an issue that reports itself as a tree root, an issue whose key is its own tree, "+
			"or one whose tree differs from the parent's", key, key, key, key, key, key, key, key)
	}
	if parent == nil || !provesManagingCloseSession(writer, project) {
		return refuse()
	}
	scope, err := readChildStatusScope(ctx, q, key, parent, nil, writer.Actor.ID, closeGuardProvenSessions)
	if err != nil {
		return err
	}
	if !reasoned {
		if scope.provenParent {
			return nil
		}
		return refuse()
	}
	bounds, err := readTreeCloseBounds(ctx, q, key, parent, writer.Actor.ID)
	if err != nil {
		return err
	}
	if (scope.provenParent && !bounds.parentOutside) || bounds.nearest {
		return nil
	}
	return refuse()
}

func authorizeRootDisplayStatus(ctx context.Context, q Queryer, writer IssueWriter, step IssueWriteStep, session, status string) error {
	if writer.ProvesProjectDaemon(step.Project) {
		if tasks, err := RunsTaskWorkflow(ctx, q, step.Key); err != nil || !tasks {
			return err
		}
		return displayStatusRefusal(step, status)
	}
	return authorizeIssueArchitectDisplay(ctx, q, writer, step, session, status)
}

// authorizeIssueArchitectDisplay takes a move to testing or needs_review from the issue's own
// architect alone: the writer's proven session holds the architect role on this issue, published by
// its daemon. The architect of an ancestor, of another tree or of no tree is refused, as a worker is.
func authorizeIssueArchitectDisplay(ctx context.Context, q Queryer, writer IssueWriter, step IssueWriteStep, session, status string) error {
	if writer.Actor.Proven && CredentialProvesSession(writer.Actor) && session == writer.Actor.ID {
		holder, err := ReadIssueActorRole(ctx, q, step.Key, writer.Actor)
		if err != nil {
			return err
		}
		if holder.Role == SpecWriterArchitectRole && holder.DaemonProven {
			return nil
		}
	}
	return displayStatusRefusal(step, status)
}

func displayStatusRefusal(step IssueWriteStep, status string) error {
	return statusWriteRefusal(fmt.Sprintf("%s stays %s: only the issue architect's proven session can move it to %s.", step.Key, step.StatusBefore, status))
}

// AuthorizeManagementWrite decides whether writer may change the status or the parent of an issue. A
// session whose token lost the issue's project keeps the refusals that its role brings and none of the
// role's rights: its write has to be open to the role's holder, and to a session that holds no role.
func (s *Server) AuthorizeManagementWrite(ctx context.Context, q Queryer, writer IssueWriter, step IssueWriteStep, provenSessions bool, labels *[]string, attribute bool) (statusAuthorization, error) {
	if step.fold {
		return authorizeChildFold(ctx, q, writer, step)
	}
	var session string
	if writer.Credential != nil {
		session = writer.Credential.Session
	}
	authorization, err := s.authorizeManagementWriteAs(ctx, q, session, writer, step, provenSessions, labels, attribute)
	if err != nil || writer.CallerProject.Allows(step.Project) {
		return authorization, err
	}
	return s.authorizeManagementWriteAs(ctx, q, "", writer, step, provenSessions, labels, attribute)
}

func (s *Server) authorizeManagementWriteAs(ctx context.Context, q Queryer, session string, writer IssueWriter, step IssueWriteStep, provenSessions bool, labels *[]string, attribute bool) (statusAuthorization, error) {
	changesStatus, changesParent := step.ChangesStatus(), step.ChangesParent()
	display := changesStatus && (*step.StatusAfter == "testing" || *step.StatusAfter == "needs_review")
	rootDisplay := display && (step.ParentBefore == nil || changesParent && step.ParentAfter == nil)
	listedProject := s.Deps.ParentStatusRule.Holds(step.Project)
	listed := changesStatus && listedProject
	proven := provenSessions && (changesStatus || changesParent)
	repeatsBacklog := step.StatusAfter != nil && *step.StatusAfter == "backlog" && step.StatusBefore == "backlog"
	if !listed && !proven && !display && !(repeatsBacklog && (listedProject || provenSessions)) {
		return statusAuthorization{}, nil
	}
	var authorization statusAuthorization
	status := step.StatusBefore
	if step.StatusAfter != nil {
		status = *step.StatusAfter
	}
	parent := step.ParentBefore
	if step.Reparent {
		parent = step.ParentAfter
	}
	var before, after childStatusScope
	var err error
	if proven || rootDisplay || step.ParentBefore != nil || parent != nil || status == "backlog" {
		before, err = readChildStatusScope(ctx, q, step.Key, step.ParentBefore, nil, session, provenSessions)
		if err != nil {
			return authorization, err
		}
		after = before
		if changesParent || labels != nil {
			after, err = readChildStatusScope(ctx, q, step.Key, parent, labels, session, provenSessions)
			if err != nil {
				return authorization, err
			}
		}
	}
	if rootDisplay && (step.ParentBefore == nil && before.managed || parent == nil && after.managed) {
		if err := authorizeRootDisplayStatus(ctx, q, writer, step, session, status); err != nil {
			return authorization, err
		}
	}
	// A Legion child's display stages are its own architect's, as a root's are. The write is a child's
	// display move when the issue is a Legion child before it or after it, so a write that also
	// attaches or detaches the issue is one. A person, the status repair, the project's controller
	// and the project's daemon keep the rights the rules below give them; the controller's grant is
	// recorded so the recheck reads it again. Any other writer needs the child's own architect
	// session. That architect's move of its active child under the same parent is not the
	// listed-project move the rules below keep for a person or the controller; every other rule below
	// still applies to it.
	var ownDisplay bool
	if display && (step.ParentBefore != nil && before.managed || parent != nil && after.managed) &&
		!personOrStatusRepair(writer) && !writer.ProvesProjectDaemon(step.Project) {
		controller, err := readStatusController(ctx, q, writer, step.Project)
		if err != nil {
			return authorization, err
		}
		if controller {
			authorization.controller, authorization.controllerGranted = true, true
		} else {
			if err := authorizeIssueArchitectDisplay(ctx, q, writer, step, session, status); err != nil {
				return authorization, err
			}
			ownDisplay = !changesParent && slices.Contains(model.IssueStatusesInFlight, step.StatusBefore)
		}
	}
	childBefore := step.ParentBefore != nil && before.managed
	child := childBefore || (parent != nil && after.managed)
	managed := before.managed || after.managed
	working := step.StatusBefore == "todo" || slices.Contains(model.IssueStatusesInFlight, step.StatusBefore)
	// The managing architect's park reaches an active child, as the right above says: a child in
	// todo is admitted to nothing yet, and the daemon, a person or the project's controller moves
	// it. The status read here is the row this write locked, so it is the child's status now; the
	// child's start history is another question and answers it wrongly, because a child that ran
	// and went back to todo has started and is waiting again.
	active := slices.Contains(model.IssueStatusesInFlight, step.StatusBefore)
	daemon := writer.ProvesProjectDaemon(step.Project)
	managingPark := status == "backlog" && child && active && before.architect && after.architect && writer.Actor.Proven && !daemon
	changesParkedStatus := changesStatus && slices.Contains(model.IssueStatusesParked, step.StatusBefore)
	resume := childBefore && changesParkedStatus && status == "todo"
	todoFromTriageOrActive := status == "todo" && (step.StatusBefore == model.IssueStatusTriage || active)
	managingArchitect := (before.architect || after.architect) && writer.Actor.Proven && !daemon
	managingStart := provenSessions && managingArchitect &&
		(todoFromTriageOrActive || changesParkedStatus && (status == "todo" || slices.Contains(model.IssueStatusesInFlight, status)))
	ownParkResume := resume && !changesParent && before.architect && after.architect && writer.Actor.Proven
	checkRecordedStart := provenSessions && managingArchitect && changesStatus &&
		(status == "todo" || slices.Contains(model.IssueStatusesInFlight, status))
	repeatPark := repeatsBacklog && childBefore
	listedProtected := listed && (child || (status == "backlog" && managed)) && !managingPark && !ownDisplay
	statusProtected := listedProtected || resume || repeatPark ||
		(proven && changesStatus && managed && defersOrCloses(status) && !managingPark)
	parentProtected := proven && changesParent && before.managed
	reopensClosedChild := step.ParentBefore != nil && step.StatusBefore == "done"
	reopenGate := listed && reopensClosedChild
	managedTodo := child && changesStatus && status == "todo"
	managedTriage := childBefore && changesStatus && status == model.IssueStatusTriage
	if (managedTodo || managedTriage) && writer.Actor.Kind != "user" && writer.Credential.IsPerson() {
		authorization.parkRole = personParkRole
	}
	if !statusProtected && !parentProtected && !managingPark && !managingStart && !checkRecordedStart {
		if attribute && (listed && !reopensClosedChild || provenSessions && managedTodo && !listedProject) {
			authorization.controller, err = readStatusController(ctx, q, writer, step.Project)
		}
		return authorization, err
	}
	authorization.marked = statusProtected || managingPark
	if personOrStatusRepair(writer) {
		if writer.Credential.IsPerson() && childBefore && slices.Contains(model.IssueStatusesParked, status) && (changesStatus || repeatPark) {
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
			return statusAuthorization{}, statusWriteRefusal(fmt.Sprintf("%s stays %s: the daemon cannot move it to %s; use its managing architect, a person or the project's controller.", step.Key, step.StatusBefore, status))
		case parentProtected:
			return statusAuthorization{}, parentWriteRefusal(step)
		}
		return authorization, nil
	}
	if reopenGate && !parentProtected {
		return authorization, nil
	}
	if authorization.controller, err = readStatusController(ctx, q, writer, step.Project); err != nil {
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
		if step.StatusBefore == "backlog" {
			reason, err := childTriageHold(ctx, q, step.Key, step.Project)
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
			return authorization, requireRunnableChild(ctx, q, step.Key)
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

func requireClearChildStop(ctx context.Context, q Queryer, step IssueWriteStep, session string) error {
	reason, err := legion.UnclearedChildStop(ctx, q, step.Key, session, append([]string{model.IssueStatusTriage}, model.IssueStatusesParked...))
	if err != nil {
		return fmt.Errorf("read the child's stop history for %s: %w", step.Key, err)
	}
	if reason != "" {
		return childResumeRefusal(step, reason)
	}
	return nil
}

func defersOrCloses(status string) bool {
	return status == model.IssueStatusTriage || status == "done" || slices.Contains(model.IssueStatusesParked, status)
}

func parentWriteRefusal(step IssueWriteStep) error {
	if step.ParentBefore == nil {
		return statusWriteRefusal(fmt.Sprintf("%s stays a root: only a person or the project's controller can give a Legion root a parent.", step.Key))
	}
	return statusWriteRefusal(fmt.Sprintf("%s keeps its parent: only a person or the project's controller can clear the parent of work Legion runs or move it out of its Legion tree; its managing architect can move it only under another issue of that tree.", step.Key))
}

func refuseAgentStatus(ctx context.Context, q Queryer, step IssueWriteStep, status string, before, after childStatusScope, session string) error {
	if status != "todo" {
		return statusWriteRefusal(fmt.Sprintf("%s stays %s: only a person or the project's controller can move it to %s.", step.Key, step.StatusBefore, status))
	}
	if !before.architect || !after.architect {
		if (before.architect || before.unprovenArchitectIssue != nil) && (after.architect || after.unprovenArchitectIssue != nil) {
			issue := before.unprovenArchitectIssue
			if before.architect {
				issue = after.unprovenArchitectIssue
			}
			return statusWriteRefusal(fmt.Sprintf("%s stays %s: %s", step.Key, step.StatusBefore,
				UnprovenRoleHolderNotice(*issue, SpecWriterArchitectRole, session)))
		}
		return statusWriteRefusal(fmt.Sprintf("%s stays %s: setting a child to todo needs the current managing architect's proven session, a person or the project's controller.", step.Key, step.StatusBefore))
	}
	switch {
	case step.StatusBefore == "backlog":
	case slices.Contains(model.IssueStatusesParked, step.StatusBefore):
		return statusWriteRefusal(fmt.Sprintf("%s stays %s: the child is paused; only a person or the project's controller can resume it.", step.Key, step.StatusBefore))
	case step.StatusBefore != model.IssueStatusTriage:
		return statusWriteRefusal(fmt.Sprintf("%s stays %s: the child has already started; its architect can only set an unstarted child to todo.", step.Key, step.StatusBefore))
	}
	if reason, err := childTriageHold(ctx, q, step.Key, step.Project); err != nil {
		return err
	} else if reason != "" {
		return statusWriteRefusal(fmt.Sprintf("%s stays %s: the child %s; only a person or the project's controller can move it to todo.", step.Key, step.StatusBefore, reason))
	}
	return nil
}

func childTriageHold(ctx context.Context, q Queryer, key, project string) (string, error) {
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

func (s *Server) refuseUnauthorizedCloseBeforeSettlement(ctx context.Context, call IssueWriteCall, read issueWriteRead) error {
	if personOrStatusRepair(call.Writer) {
		return nil
	}
	pool, err := s.ReadyPool()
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

func (s *Server) unauthorizedCloseRefusal(ctx context.Context, q Queryer, call IssueWriteCall, read issueWriteRead) error {
	status := "done"
	step := IssueWriteStep{Key: call.Key, StatusAfter: &status, Reparent: read.parentProvided, ParentAfter: read.parent}
	var before []string
	var provenSessions bool
	err := q.QueryRow(ctx, `select i.project_key, p.proven_sessions, i.status, i.parent_key, i.labels
		from issues i join projects p on p.key = i.project_key where i.key = $1`, call.Key).
		Scan(&step.Project, &provenSessions, &step.StatusBefore, &step.ParentBefore, &before)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var labels *[]string
	if call.Fields.Labels != nil {
		if _, err := checkLegionLabelRemoval(ctx, q, call.Writer, call.Key, step.Project, before, read.labels, false); err != nil {
			return err
		}
		labels = &read.labels
	} else if carriesLegion(read.labelsAdd) && !carriesLegion(before) {
		labels = &read.labelsAdd
	}
	_, err = s.AuthorizeManagementWrite(ctx, q, call.Writer, step, provenSessions, labels, false)
	return err
}
