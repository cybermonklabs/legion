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
	"triage. A move of a Legion root to backlog also needs a person or its proven controller. A refusal is " +
	"403 STATUS_WRITE_NOT_PERMITTED. " +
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

// controllerStatusSessionLock is controllerStatusSessionSelect under a share lock of the
// binding's row, the read a PATCH rechecks the status controller with in its write phase
// (recheckStatusController): it waits for any concurrent publication or clear, and a match holds
// the binding until the write commits.
const controllerStatusSessionLock = controllerStatusSessionSelect + ` for share`

// recheckStatusController rechecks, through read on q, the status controller binding a PATCH of
// before relies on: a reopen decidePatchReopen let in as the controller (reopen), a status move
// only the binding allowed (authority.controllerGranted), and a removal of the legion label it let
// in (labelController). The write reads it with controllerStatusSessionLock, and a capability check
// with controllerStatusSessionSelect, since its read-only transaction may take no lock. It answers
// authority, no longer naming the writer the controller where the binding moved and the write
// needed no controller.
func recheckStatusController(
	ctx context.Context, q queryer, read string, writer issueWriter, before model.Issue, reopen patchReopenDecision,
	authority statusAuthorization, labelController bool,
) (statusAuthorization, error) {
	if reopen == reopenAsController {
		// A publication can replace the controller during ask restoration.
		return authority, requireChildReopenController(projectControllerMatches(ctx, q, writer, before.Project, read))
	}
	if !authority.controller && !labelController {
		return authority, nil
	}
	matched, err := projectControllerMatches(ctx, q, writer, before.Project, read)
	switch {
	case err != nil:
		return authority, err
	case matched:
	case labelController:
		return authority, legionLabelRefusal(before.Key)
	case authority.controllerGranted:
		return authority, statusWriteRefusal(fmt.Sprintf("%s stays %s: the writer no longer holds the project's controller role.", before.Key, before.Status))
	default:
		// The binding moved after it named the writer, and the write needed no controller.
		authority.controller = false
	}
	return authority, nil
}

// statusAuthorization is what authorizeChildStatus decided for one status move. marked is a
// protected move Dispatch authorized. controller names the writer as the project's status
// controller (status_role) and grants nothing alone; controllerGranted is a move that only the
// controller's binding allowed, which the write refuses when that binding moves before it commits.
type statusAuthorization struct {
	marked, controller, controllerGranted bool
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

// The cascade preflights without locks on the controller row. The issue write keeps the issue
// and ancestor locks throughout, and rechecks the controller binding when the write phase starts.
func (s *server) authorizeChildStatus(ctx context.Context, q queryer, writer issueWriter, step issueWriteStep, labels *[]string, attribute bool) (statusAuthorization, error) {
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
	var err error
	if step.parentBefore != nil || parent != nil || status == "backlog" {
		var session string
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
func (s *server) refuseUnauthorizedCloseBeforeSettlement(ctx context.Context, call issueWriteCall, read issueWriteRead) error {
	if !closeChecksRights(s.deps.ParentStatusRule, call) {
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

// closeChecksRights reports whether a close of call has a right to check before it settles
// anything: a writer that is no person, where rule holds in some project or the close replaces
// the issue's labels.
func closeChecksRights(rule ParentStatusRule, call issueWriteCall) bool {
	return !personOrStatusRepair(call.writer) && (rule.On() || call.fields.Labels != nil)
}

// unauthorizedCloseRefusal is the check of refuseUnauthorizedCloseBeforeSettlement, read on q:
// the close's own read-only transaction, or a capability check's. read is the close's read of its
// call before any lock (readIssueWrite): the labels it replaces the issue's with, or the labels it
// adds, and the parent it writes.
func (s *server) unauthorizedCloseRefusal(ctx context.Context, q queryer, call issueWriteCall, read issueWriteRead) error {
	status := "done"
	step := issueWriteStep{key: call.key, statusAfter: &status, reparent: read.parentProvided, parentAfter: read.parent}
	var before []string
	err := q.QueryRow(ctx, `select project_key, status, parent_key, labels from issues where key = $1`, call.key).
		Scan(&step.project, &step.statusBefore, &step.parentBefore, &before)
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
	_, err = s.authorizeChildStatus(ctx, q, call.writer, step, labels, false)
	return err
}
