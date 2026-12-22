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
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const childStatusRightsText = "In projects the parent-status rule lists, a status change on a child Legion runs " +
	"needs a person (a person's own credential, not a person's pod token), the child's proven project controller, " +
	"or (while it is still unstarted and unpaused) a proven architect above it in its Legion tree setting it to todo. " +
	"The daemon keeps lifecycle writes for children already in Todo or in flight, not moves to backlog, icebox or " +
	"triage. A move of a Legion root to backlog also needs a person or its proven controller. " +
	"In other projects, proven agent sessions cannot move Legion work to done, triage, backlog or icebox. " +
	"The proven project daemon, the proven controller and a person keep their authority there. " +
	"In every project, the restriction on proven agents also covers open children in another project's Legion tree. " +
	"A refusal is 403 STATUS_WRITE_NOT_PERMITTED. " +
	"An event for an actual transition by a proven project status controller carries status_role: controller. "

var legionStatusRefusal = apicode.Refusal{Condition: apicode.LegionStatusForbidden, Code: apicode.StatusWriteNotPermitted}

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

// statusAuthorization is what authorizeChildStatus decided for one status move. marked is a
// protected move Dispatch authorized. controller names the writer as the project's status
// controller (status_role) and grants nothing alone; controllerGranted is a move that only the
// controller's binding allowed, which the write refuses when that binding moves before it commits.
type statusAuthorization struct {
	marked, controller, controllerGranted bool
}

var issueAuthorityScopeChain = `with subject as (
	select i.key, coalesce(m.authority_parent, $2::text) as parent_key,
		coalesce($3::text[], i.labels) as labels, i.project_key
	from issues i left join issue_managers m on m.issue_key = i.key and $4::boolean
	where i.key = $1
), chain as (
	select s.key, s.labels collate "C" as labels, 0 as depth, true as in_project, null::text[] as replaced_sessions from subject s
	union all
	select a.key, a.labels collate "C", a.depth,
		bool_and(a.project_key = s.project_key) over (order by a.depth rows unbounded preceding), a.replaced_sessions
	from subject s
	cross join lateral ` + refs.IssueAuthorityAncestorRowsTerm("s.parent_key") + ` a
)`

func treeScopeRootSQL(rootScope string) string {
	return `, root as (
	select c.key, c.depth from chain c, unnest(c.labels) as label where ` + legion.LabelSQL + rootScope + `
	order by c.depth desc limit 1
)`
}

const treeScopeResult = `
select coalesce((select key from root), ''), exists (
	select from chain c join issue_role_session_holders h on h.issue_key = c.key
	where c.depth between 1 and (select depth from root) and h.session = $5 and h.role = $6 and c.in_project
		and not h.session = any(coalesce(c.replaced_sessions, '{}'))
)`

var childStatusScopeSQL = issueAuthorityScopeChain + treeScopeRootSQL(" and c.in_project") + treeScopeResult
var foreignStatusScopeSQL = issueAuthorityScopeChain + treeScopeRootSQL(" and not c.in_project") + ` select exists (select from root)`

type childStatusScope struct {
	root      string
	architect bool
}

func (s childStatusScope) managed() bool {
	return s.root != ""
}

func readChildStatusScope(ctx context.Context, q queryer, key string, parent *string, labels *[]string, session string) (childStatusScope, error) {
	return readIssueTreeScope(ctx, q, childStatusScopeSQL, key, parent, labels, session, true)
}

func readIssueTreeScope(ctx context.Context, q queryer, statement, key string, parent *string, labels *[]string, session string, current bool) (childStatusScope, error) {
	var scope childStatusScope
	if err := q.QueryRow(ctx, statement, key, parent, labels, current, session, specWriterArchitectRole).Scan(&scope.root, &scope.architect); err != nil {
		return childStatusScope{}, fmt.Errorf("read the Legion tree authority on %s: %w", key, err)
	}
	return scope, nil
}

func inForeignLegionTree(ctx context.Context, q queryer, step issueWriteStep) (bool, error) {
	parents := [2]*string{step.parentBefore, step.parentAfter}
	for i, parent := range parents {
		current := i == 0
		if !current && (!step.changesParent() || parent == nil) {
			break
		}
		var managed bool
		if err := q.QueryRow(ctx, foreignStatusScopeSQL, step.key, parent, nil, current).Scan(&managed); err != nil {
			return false, fmt.Errorf("read whether %s is under a Legion tree in another project: %w", step.key, err)
		}
		if managed {
			return true, nil
		}
	}
	return false, nil
}

// The cascade preflights without locks on the controller row. The issue write keeps the issue
// and ancestor locks throughout, and rechecks the controller binding when the write phase starts.
func (s *server) authorizeChildStatus(ctx context.Context, q queryer, writer issueWriter, step issueWriteStep, labels *[]string, attribute bool) (statusAuthorization, error) {
	if !step.changesStatus() {
		return statusAuthorization{}, nil
	}
	if !s.deps.ParentStatusRule.holds(step.project) {
		return authorizeUnlistedLegionStatus(ctx, q, writer, step, labels)
	}
	var authorization statusAuthorization
	status := *step.statusAfter
	parent := step.writtenParent()
	var session string
	if writer.credential != nil && (writer.callerProject == "" || writer.callerProject == step.project) {
		session = writer.credential.Session
	}
	before, err := readChildStatusScope(ctx, q, step.key, step.parentBefore, nil, session)
	if err != nil {
		return authorization, err
	}
	after := before
	if step.changesParent() || labels != nil {
		after, err = readIssueTreeScope(ctx, q, childStatusScopeSQL, step.key, parent, labels, session, !step.changesParent())
		if err != nil {
			return authorization, err
		}
	}
	child := (before.managed() && (step.parentBefore != nil || before.root != step.key)) ||
		(after.managed() && (parent != nil || after.root != step.key))
	protected := child || (status == "backlog" && (before.managed() || after.managed()))
	if !protected && checksLegionStatusAcrossProjects(writer, step.project, status) {
		protected, err = inForeignLegionTree(ctx, q, step)
		if err != nil {
			return authorization, err
		}
	}
	// A reopen of a closed child is the parent-status rule's reopen gate's to judge: its writer is
	// named as the controller from that gate's own check (decidePatchReopen), not read here again.
	reopensClosedChild := step.parentBefore != nil && step.statusBefore == "done"
	if !protected {
		// A controller's unprotected transition still names the owner of the requested work.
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

// A close settles documents in transactions of their own before taking issue locks. A caller
// that already lacks permission must not cause that settlement. The write still rechecks under
// its locks; this read grants nothing.
func (s *server) refuseUnauthorizedCloseBeforeSettlement(ctx context.Context, call issueWriteCall, parentProvided bool, parent *string, replacement *[]string, added []string) error {
	if personOrStatusRepair(call.writer) ||
		(!s.deps.ParentStatusRule.On() && replacement == nil && !parentProvided &&
			!checksLegionStatusAcrossProjects(call.writer, legionProjectOf(call.key), "done")) {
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
	if err != nil {
		return err
	}
	_, err = authorizeIssueMove(ctx, q, call.writer, step, replacement, false)
	return err
}
