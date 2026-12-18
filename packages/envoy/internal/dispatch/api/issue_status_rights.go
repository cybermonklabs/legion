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

// writesAsIssueDaemon reports whether writer is the Legion daemon that writes key's records, key an
// issue of project (issueDaemonOf). A credential that proves no session writes as the daemon only
// while project's proven-sessions setting is off, which this reads in q's transaction, as the
// role-holder publication reads it in its own (putIssueRoleHoldersFrom).
func writesAsIssueDaemon(ctx context.Context, q queryer, writer issueWriter, key, project string) (bool, error) {
	daemon, named := issueDaemonOf(writer, key)
	if !named {
		return daemon, nil
	}
	var provenSessions bool
	if err := q.QueryRow(ctx, `select proven_sessions from projects where key = $1`, project).Scan(&provenSessions); err != nil {
		return false, fmt.Errorf("read the proven-sessions setting of %s: %w", project, err)
	}
	return !provenSessions, nil
}

// refuseStatusChangeWithoutRight judges the writer rights of a status change (POST
// /api/v1/issues/{key}/status-change) whose plan is writes, before its first step writes and for a
// dry run as well, so a call one of whose steps its writer has no right to writes no step:
// unlink_children's detach, which belongs to each child it moves and not to the issue key the call
// names, so it takes the controller of each project a step moves a child out of (project, the named
// issue's own, where no step does); and each step's status (refuseStatusWriteWithoutRight). Each
// step's writeIssue judges it again under its own locks.
func (s *server) refuseStatusChangeWithoutRight(ctx context.Context, tx pgx.Tx, writer issueWriter, key, project string, unlinkChildren bool, writes issueWritePlan) error {
	if unlinkChildren && detachNeedsController(writer) {
		projects := []string{}
		for _, step := range writes.steps {
			if step.reparent && !slices.Contains(projects, step.project) {
				projects = append(projects, step.project)
			}
		}
		if len(projects) == 0 {
			projects = append(projects, project)
		}
		authorized, err := detachAuthorized(ctx, tx, writer, controllerP0Select, projects...)
		if err != nil {
			return err
		}
		if !authorized {
			return detachRefusal(fmt.Sprintf("the status change of %s with unlink_children was not made", key))
		}
	}
	for _, step := range writes.steps {
		if err := s.refuseStatusWriteWithoutRight(ctx, tx, writer, step, false); err != nil {
			return err
		}
	}
	return nil
}

// refuseStatusWriteWithoutRight refuses step, a write of one issue, where it moves a child to a
// status its writer has no right to, with 403 STATUS_WRITE_NOT_PERMITTED under a challenge for
// person. A child is an issue with a parent before the step or after it, and the rights judge it
// only where statusRightsHold says they hold. A person, Dispatch's own system actor, a credential
// that holds person, the child's project's proven controller and the project's Legion daemon
// (writesAsIssueDaemon), which writes for the controller's and the operator's requests too, write
// every status. Any other agent session writes no status there but todo, and that only as the
// proven architect of an issue above the child in its Legion tree (provenArchitectOver) and from
// triage: in backlog or icebox a person or the controller parked it, since no one else moves a
// child there, in any later status it started, and in done it is closed, which no such session
// reopens (R41). lock holds the controller's binding and the architect's role row through the write
// that holds q.
func (s *server) refuseStatusWriteWithoutRight(ctx context.Context, q queryer, writer issueWriter, step issueWriteStep, lock bool) error {
	if !step.changesStatus() || !detachNeedsController(writer) {
		return nil
	}
	status := *step.statusAfter
	parent := step.rightsParent()
	if parent == nil {
		return nil
	}
	if daemon, err := writesAsIssueDaemon(ctx, q, writer, step.key, step.project); err != nil || daemon {
		return err
	}
	if hold, err := s.statusRightsHold(ctx, q, step.key, step.project, *parent); err != nil || !hold {
		return err
	}
	controller, err := controllerHolds(ctx, q, writer, lock, step.project)
	if err != nil || controller {
		return err
	}
	switch {
	case step.statusBefore == "done":
		return statusWriteRefusal(fmt.Sprintf("%s stays done: an agent session does not reopen a closed child.", step.key))
	case status != "todo":
		return statusWriteRefusal(fmt.Sprintf("%s stays %s: an agent session does not move a child to %s.", step.key, step.statusBefore, status))
	}
	manages, err := provenArchitectOver(ctx, q, writer, step.project, *parent, lock)
	switch {
	case err != nil:
		return err
	case !manages:
		return statusWriteRefusal(fmt.Sprintf("%s stays %s: an agent session sets a child to todo only as the architect of an issue above it in its Legion tree, "+
			"its ancestors of its own project up to the highest that carries the legion label, on a broker credential that proves its session.", step.key, step.statusBefore))
	case step.statusBefore != model.IssueStatusTriage:
		return statusWriteRefusal(fmt.Sprintf("%s stays %s: its architect sets a child to todo only from triage, "+
			"before the child starts and while no person or controller has parked it.", step.key, step.statusBefore))
	}
	return nil
}

// rightsParent is the parent the status rights judge step under, the parent the step leaves the
// issue under: the one it writes, or the one the issue had where it writes none or detaches it. nil
// is no parent, a root's write.
func (step issueWriteStep) rightsParent() *string {
	if step.reparent && step.parentAfter != nil {
		return step.parentAfter
	}
	return step.parentBefore
}

// childStatusRights reports whether step moves the status of a child the status rights hold for
// (statusRightsHold), under the parent it leaves the child under (rightsParent). Dispatch judges
// such a write's writer by the rights (refuseStatusWriteWithoutRight), so its issue event says so
// (model.IssueEventPayload.StatusRights).
func (s *server) childStatusRights(ctx context.Context, q queryer, step issueWriteStep) (bool, error) {
	parent := step.rightsParent()
	if !step.changesStatus() || parent == nil {
		return false, nil
	}
	return s.statusRightsHold(ctx, q, step.key, step.project, *parent)
}

// refuseWriteWithoutRight judges a PATCH's writer rights on the issue before as the write leaves
// it: a detach, a re-parent, a status (status, nil for none) and the removal of the legion label
// (labels, nil for none). lock holds the controller's binding and the architect's role row through
// the write that holds tx. The read phase judges with lock off and the write phase again with it
// on, so a binding that moves between the two, as recheckPatchP0 lets it, is read as it stands
// when the write commits.
func (s *server) refuseWriteWithoutRight(ctx context.Context, tx pgx.Tx, writer issueWriter, key string, before model.Issue, status *string, parentProvided bool, parent *string, labels *[]string, lock bool) error {
	if parentProvided && parent == nil && before.Parent != nil && detachNeedsController(writer) {
		authorized, err := controllerHolds(ctx, tx, writer, lock, before.Project)
		if err != nil {
			return err
		}
		if !authorized {
			return detachRefusal(fmt.Sprintf("%s stays under %s", key, *before.Parent))
		}
	}
	if parentProvided && parent != nil && !stringPointersEqual(before.Parent, parent) {
		if err := refuseReparentGiveAway(ctx, tx, writer, before.Project, key, before.Parent, *parent, lock); err != nil {
			return err
		}
	}
	if status != nil {
		if err := s.refuseStatusWriteWithoutRight(ctx, tx, writer, issueWriteStepOfPatch(before, status, parentProvided, parent), lock); err != nil {
			return err
		}
	}
	if labels != nil {
		return refuseLegionLabelRemoval(ctx, tx, writer, before, *labels, lock)
	}
	return nil
}

// statusWriteRefusal is the 403 STATUS_WRITE_NOT_PERMITTED whose message begins with refused, under
// a challenge for person, the scope that would make the write.
func statusWriteRefusal(refused string) error {
	refusal := missingScopeError(model.ScopePerson, refused+personOrControllerClause("child"))
	refusal.code = apicode.StatusWriteNotPermitted
	return refusal
}

// refuseStatusWriteBeforeSettlement is refuseStatusWriteWithoutRight for a close, read before the
// close settles the issue's documents, so a refused close settles nothing. parent and
// parentProvided are the parent the close's body names. The check under the owner lock decides
// each close this read lets through. The read runs in a read-only transaction of its own: its walk
// (legionManagedUnderSQL) is built, so the keyed-write guard cannot read it where it is sent;
// Postgres refuses any write in this transaction instead, and a rolled-back transaction marks no
// Idempotency-Key.
func (s *server) refuseStatusWriteBeforeSettlement(ctx context.Context, writer issueWriter, key, status string, parentProvided bool, parent *string) error {
	pool, err := s.readyPool()
	if err != nil {
		return err
	}
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	step := issueWriteStep{key: key, statusAfter: &status, reparent: parentProvided, parentAfter: parent}
	err = tx.QueryRow(ctx, `select project_key, status, parent_key from issues where key = $1`, key).Scan(&step.project, &step.statusBefore, &step.parentBefore)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.refuseStatusWriteWithoutRight(ctx, tx, writer, step, false)
}

// statusRightsHold reports whether the rights on a child's status hold for key, a child of project
// under parent as the write leaves it: Legion runs key, which carries the legion label or has an
// issue of its own project above it that does (legionManagedUnderSQL), and the parent-status rule
// holds in project. A deployed architect of a release before these rights ends its children with
// its own status writes, so the rights hold only in a project whose cutover lists it in the rule.
func (s *server) statusRightsHold(ctx context.Context, q queryer, key, project, parent string) (bool, error) {
	if !s.deps.ParentStatusRule.holds(project) {
		return false, nil
	}
	var managed bool
	if err := q.QueryRow(ctx, legionManagedUnderSQL, key, parent).Scan(&managed); err != nil {
		return false, fmt.Errorf("resolve whether Legion runs %s: %w", key, err)
	}
	return managed, nil
}

// legionManagedUnderSQL answers whether the issue keyed by $1, its own labels and project read as
// stored and its parent the one keyed by $2, or an issue of its project above that parent carries
// the legion label: legionManagedStatusSQL for the parent a write leaves the issue under.
var legionManagedUnderSQL = legionWalkSQL(`select i.key, $2::text as parent_key, i.labels, i.project_key, 0 as depth from issues i where i.key = $1`)

// refuseLegionLabelRemoval refuses a write that leaves issue with labels, where issue holds the
// legion label in any case it was typed in and labels holds none, from an agent session that is
// not the issue's project's proven controller and whose credential does not hold person: 403
// LEGION_LABEL_NOT_PERMITTED under a challenge for person. The project's Legion daemon is such a
// session: only people and the controller take an issue out of Legion. lock holds the controller's
// binding through the write that holds q.
func refuseLegionLabelRemoval(ctx context.Context, q queryer, writer issueWriter, issue model.Issue, labels []string, lock bool) error {
	held := legionLabelOf(issue.Labels)
	if held == "" || legionLabelOf(labels) != "" || !detachNeedsController(writer) {
		return nil
	}
	controller, err := controllerHolds(ctx, q, writer, lock, issue.Project)
	if err != nil || controller {
		return err
	}
	refusal := missingScopeError(model.ScopePerson, fmt.Sprintf("%s keeps the label %s: an agent session does not take an issue out of Legion.", issue.Key, held)+
		personOrControllerClause("issue"))
	refusal.code = apicode.LegionLabelNotPermitted
	return refusal
}

// legionLabelOf is the label of labels that is legion.Label in any case, as the Legion daemon reads
// it (strings.EqualFold, packages/daemon's CarriesLegionLabel), and "" for none.
func legionLabelOf(labels []string) string {
	for _, label := range labels {
		if strings.EqualFold(label, legion.Label) {
			return label
		}
	}
	return ""
}

// statusRightsText is what each route that writes a status says of refuseStatusWriteWithoutRight,
// so the routes cannot tell it apart.
const statusRightsText = "A status write on a child that Legion runs, an issue with a parent where it or an issue of " +
	"its own project above it carries the legion label, in a project the parent-status rule holds in, is judged by who " +
	"writes it. A person, a " +
	"credential that holds the person scope, the child's project's registered controller on its own broker credential " +
	"and the project's Legion daemon write any status; the daemon's session named on a credential that proves no " +
	"session is the daemon only while the project's proven-sessions setting is off. Any other agent session, an issue's architect and implementer among " +
	"them, writes no status there but todo, and that only as the architect of an issue above the child in its Legion " +
	"tree, the child's ancestors of its own project up to the highest that carries the legion label, on a broker " +
	"credential that proves its session, while the child is in triage, neither started nor parked: a status of work " +
	"(in_progress, testing, needs_review, retro), a held status, done, todo from any other status, and any reopen of " +
	"a closed child are 403 STATUS_WRITE_NOT_PERMITTED under a WWW-Authenticate challenge for person, whatever " +
	"DISPATCH_ISSUE_CREATE_SCOPE says, and write nothing, a close's settlement of the issue's documents included. A " +
	"root's status and the status of an issue Legion does not run are judged by none of this. "

// legionLabelRightsText is what each route that writes labels says of refuseLegionLabelRemoval.
const legionLabelRightsText = "A labels write that leaves out the legion label the issue holds, in any case it was " +
	"typed in, takes the issue out of Legion, so from an agent session it needs a credential that holds the person " +
	"scope, or the project's registered controller on its own broker credential: any other agent session, the issue's " +
	"architect and the project's Legion daemon among them, is 403 LEGION_LABEL_NOT_PERMITTED under a WWW-Authenticate " +
	"challenge for person, and writes nothing. labels_add removes no label and needs neither. "
