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
	"In a listed project or below an issue of a listed project, Dispatch refuses Done from anyone except a person " +
	"or the issue's proven Legion daemon while that daemon reports the close waits. The controller is refused too. " +
	"The daemon reports this during verification, while the issue's open next change has a pull request, after its own pull request " +
	"merges in the current workflow generation, or while a person's request for a next change is open without a pull request. " +
	"If the daemon names the person who requested a change with no pull request, no other person may close it. " +
	"A refusal is 403 STATUS_WRITE_NOT_PERMITTED. " +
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

var closeWaitsAncestorsSQL = `select ` + refs.IssueAncestorsTerm("$1::text")

// The daemon decides whether the close waits. Refuse it at the source because the reopen gate
// can prevent the daemon from restoring the child's prior status.
func (rule ParentStatusRule) refuseMergedWorkClose(ctx context.Context, q queryer, writer issueWriter, step issueWriteStep) error {
	if !rule.On() || !step.changesStatus() || *step.statusAfter != "done" ||
		writer.actor == parentStatusRuleActor || writer.provesProjectDaemon(step.project) {
		return nil
	}
	parent := step.parentBefore
	if step.reparent {
		parent = step.parentAfter
	}
	listed := rule.holds(step.project)
	if !listed && parent == nil {
		return nil
	}
	waits, requester, err := legion.CloseWaits(ctx, q, step.project, step.key)
	if err != nil {
		return fmt.Errorf("read whether the close of %s waits: %w", step.key, err)
	}
	if !waits {
		return nil
	}
	if !listed {
		var ancestors []string
		if err := q.QueryRow(ctx, closeWaitsAncestorsSQL, *parent).Scan(&ancestors); err != nil {
			return fmt.Errorf("read the ancestors of %s: %w", step.key, err)
		}
		if !rule.holdsAncestor(ancestors) {
			return nil
		}
	}
	if requester != "" {
		person, _ := actorPerson(writer.actor)
		if writer.credential.IsPerson() && person == model.CanonicalLogin(requester) {
			return nil
		}
		return statusWriteRefusal(fmt.Sprintf("%s stays %s: only %s's own close or a merged pull request ends this change.",
			step.key, step.statusBefore, requester))
	}
	if writer.credential.IsPerson() {
		return nil
	}
	return statusWriteRefusal(fmt.Sprintf("%s stays %s: Legion reports that its close waits. Only the daemon or a person can close it.", step.key, step.statusBefore))
}

// The cascade preflights without locks on the controller row. The issue write keeps the issue
// and ancestor locks throughout, and rechecks the controller binding when the write phase starts.
func (s *server) authorizeChildStatus(ctx context.Context, q queryer, writer issueWriter, step issueWriteStep, labels *[]string, attribute bool) (statusAuthorization, error) {
	if err := s.deps.ParentStatusRule.refuseMergedWorkClose(ctx, q, writer, step); err != nil {
		return statusAuthorization{}, err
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

// A close settles documents in transactions of their own before taking issue locks. A caller
// that already lacks permission must not cause that settlement. The write still rechecks under
// its locks; this read grants nothing.
func (s *server) refuseUnauthorizedCloseBeforeSettlement(ctx context.Context, call issueWriteCall, parentProvided bool, parent *string, replacement *[]string, added []string) error {
	if call.writer.actor == parentStatusRuleActor || (!s.deps.ParentStatusRule.On() && replacement == nil) {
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
