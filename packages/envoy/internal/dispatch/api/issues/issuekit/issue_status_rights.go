package issuekit

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func readStatusController(ctx context.Context, q core.Queryer, writer core.IssueWriter, project string) (bool, error) {
	if core.PersonOrStatusRepair(writer) || writer.ProvesProjectDaemon(project) {
		return false, nil
	}
	return core.ProjectStatusControllerMatches(ctx, q, writer, project)
}

func checkLegionLabelRemoval(ctx context.Context, q core.Queryer, writer core.IssueWriter, key, project string, before, after []string, knownController bool) (bool, error) {
	if !core.CarriesLegion(before) || core.CarriesLegion(after) || core.PersonOrStatusRepair(writer) {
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
	return core.Errorf(apicode.LegionLabelNotPermitted, "%s keeps its legion label: only a person or its project controller can remove it.", key)
}

func RecheckStatusController(
	ctx context.Context, q core.Queryer, matches func(context.Context, core.Queryer, core.IssueWriter, string) (bool, error), writer core.IssueWriter,
	before model.Issue, reopen core.PatchReopenDecision, authority statusAuthorization, labelController bool,
) (statusAuthorization, error) {
	if reopen == core.ReopenAsController {
		return authority, core.RequireChildReopenController(matches(ctx, q, writer, before.Project))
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
		return authority, core.StatusWriteRefusal(fmt.Sprintf("%s stays %s: the writer no longer holds the project's controller role.", before.Key, before.Status))
	default:
		authority.controller = false
	}
	return authority, nil
}

type statusAuthorization struct {
	marked, controller, controllerGranted bool
	repeatParkNoop                        bool
	ManagingResume                        bool `json:"-" dispatch:"private"`
	// managingAdmission is the managing architect's move of its child to todo, which the rules
	// below decide: the admission of an unstarted child, or the return of its own park.
	managingAdmission bool
	parkRole          string
}

func authorizeRootDisplayStatus(ctx context.Context, q core.Queryer, writer core.IssueWriter, step core.IssueWriteStep, session, status string) error {
	if writer.ProvesProjectDaemon(step.Project) {
		var tasks bool
		err := store.AsOwnerIn(ctx, q, store.OwnerRunsTaskWorkflow, func(q store.Queryer) (err error) {
			tasks, err = legionkit.RunsTaskWorkflow(ctx, q, step.Key)
			return err
		})
		if err != nil || !tasks {
			return err
		}
		return displayStatusRefusal(step, status)
	}
	return authorizeIssueArchitectDisplay(ctx, q, writer, step, session, status)
}

// authorizeIssueArchitectDisplay takes a move to testing or needs_review from the issue's own
// architect alone: the writer's proven session holds the architect role on this issue, published by
// its daemon. The architect of an ancestor, of another tree or of no tree is refused, as a worker is.
func authorizeIssueArchitectDisplay(ctx context.Context, q core.Queryer, writer core.IssueWriter, step core.IssueWriteStep, session, status string) error {
	if writer.Actor.Proven && core.CredentialProvesSession(writer.Actor) && session == writer.Actor.ID {
		holder, err := legionkit.ReadIssueActorRole(ctx, q, step.Key, writer.Actor)
		if err != nil {
			return err
		}
		if holder.Role == core.SpecWriterArchitectRole && holder.DaemonProven {
			return nil
		}
	}
	return displayStatusRefusal(step, status)
}

func displayStatusRefusal(step core.IssueWriteStep, status string) error {
	return core.StatusWriteRefusal(fmt.Sprintf("%s stays %s: only the issue architect's proven session can move it to %s.", step.Key, step.StatusBefore, status))
}

// AuthorizeManagementWrite decides whether writer may change the status or the parent of an issue. A
// session whose token is bound to another project, or lost the issue's project, keeps the refusals that
// its role brings and none of the role's rights: its write has to be open to the role's holder, and to
// a session that holds no role.
func (s *Server) AuthorizeManagementWrite(ctx context.Context, q core.Queryer, writer core.IssueWriter, step core.IssueWriteStep, provenSessions bool, labels *[]string, attribute bool) (statusAuthorization, error) {
	if step.Fold {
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

func (s *Server) authorizeManagementWriteAs(ctx context.Context, q core.Queryer, session string, writer core.IssueWriter, step core.IssueWriteStep, provenSessions bool, labels *[]string, attribute bool) (statusAuthorization, error) {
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
	var before, after core.ChildStatusScope
	var err error
	if proven || rootDisplay || step.ParentBefore != nil || parent != nil || status == "backlog" {
		before, err = core.ReadChildStatusScope(ctx, q, step.Key, step.ParentBefore, nil, session, provenSessions)
		if err != nil {
			return authorization, err
		}
		after = before
		if changesParent || labels != nil {
			after, err = core.ReadChildStatusScope(ctx, q, step.Key, parent, labels, session, provenSessions)
			if err != nil {
				return authorization, err
			}
		}
	}
	if rootDisplay && (step.ParentBefore == nil && before.Managed || parent == nil && after.Managed) {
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
	if display && (step.ParentBefore != nil && before.Managed || parent != nil && after.Managed) &&
		!core.PersonOrStatusRepair(writer) && !writer.ProvesProjectDaemon(step.Project) {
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
	childBefore := step.ParentBefore != nil && before.Managed
	child := childBefore || (parent != nil && after.Managed)
	managed := before.Managed || after.Managed
	working := step.StatusBefore == "todo" || slices.Contains(model.IssueStatusesInFlight, step.StatusBefore)
	// The managing architect's park reaches an active child, as the right above says: a child in
	// todo is admitted to nothing yet, and the daemon, a person or the project's controller moves
	// it. The status read here is the row this write locked, so it is the child's status now; the
	// child's start history is another question and answers it wrongly, because a child that ran
	// and went back to todo has started and is waiting again.
	active := slices.Contains(model.IssueStatusesInFlight, step.StatusBefore)
	daemon := writer.ProvesProjectDaemon(step.Project)
	managingPark := status == "backlog" && child && active && before.Architect && after.Architect && writer.Actor.Proven && !daemon
	changesParkedStatus := changesStatus && slices.Contains(model.IssueStatusesParked, step.StatusBefore)
	resume := childBefore && changesParkedStatus && status == "todo"
	todoFromTriageOrActive := status == "todo" && (step.StatusBefore == model.IssueStatusTriage || active)
	managingArchitect := (before.Architect || after.Architect) && writer.Actor.Proven && !daemon
	managingStart := provenSessions && managingArchitect &&
		(todoFromTriageOrActive || changesParkedStatus && (status == "todo" || slices.Contains(model.IssueStatusesInFlight, status)))
	ownParkResume := resume && !changesParent && before.Architect && after.Architect && writer.Actor.Proven
	checkRecordedStart := provenSessions && managingArchitect && changesStatus &&
		(status == "todo" || slices.Contains(model.IssueStatusesInFlight, status))
	repeatPark := repeatsBacklog && childBefore
	listedProtected := listed && (child || (status == "backlog" && managed)) && !managingPark && !ownDisplay
	statusProtected := listedProtected || resume || repeatPark ||
		(proven && changesStatus && managed && defersOrCloses(status) && !managingPark)
	parentProtected := proven && changesParent && before.Managed
	reopensClosedChild := step.ParentBefore != nil && step.StatusBefore == "done"
	reopenGate := listed && reopensClosedChild
	managedTodo := child && changesStatus && status == "todo"
	managedTriage := childBefore && changesStatus && status == model.IssueStatusTriage
	if (managedTodo || managedTriage) && writer.Actor.Kind != "user" && writer.Credential.IsPerson() {
		authorization.parkRole = personParkRole
	}
	// The task launch gate reads the admission from its event (managingArchitectStatusRole), so a
	// placement in backlog that the rules below let this architect end no longer holds the child's
	// launches. The rules below decide each such move: a listed project protects every status of a
	// child, and with proven sessions the move is a managingStart. With neither, the write returned
	// above, and no architect is named.
	authorization.managingAdmission = managedTodo && !reopensClosedChild &&
		before.Architect && after.Architect && writer.Actor.Proven && !daemon
	if !statusProtected && !parentProtected && !managingPark && !managingStart && !checkRecordedStart {
		if attribute && (listed && !reopensClosedChild || provenSessions && managedTodo && !listedProject) {
			authorization.controller, err = readStatusController(ctx, q, writer, step.Project)
		}
		return authorization, err
	}
	authorization.marked = statusProtected || managingPark
	if core.PersonOrStatusRepair(writer) {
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
			return statusAuthorization{}, core.StatusWriteRefusal(fmt.Sprintf("%s stays %s: the daemon cannot move it to %s; use its managing architect, a person or the project's controller.", step.Key, step.StatusBefore, status))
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
		if err := requireManagingParentPark(ctx, q, step, session, after.ArchitectOn); err != nil {
			return statusAuthorization{}, err
		}
		authorization.ManagingResume = true
		if !attribute {
			return authorization, RequireRunnableChild(ctx, q, step.Key)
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
	if parentProtected && !slices.ContainsFunc(before.ArchitectOn, func(issue string) bool { return slices.Contains(after.ArchitectOn, issue) }) {
		return statusAuthorization{}, parentWriteRefusal(step)
	}
	return authorization, nil
}

func requireClearChildStop(ctx context.Context, q core.Queryer, step core.IssueWriteStep, session string) error {
	var reason string
	err := store.AsOwnerIn(ctx, q, store.OwnerWalksIssueTree, func(q store.Queryer) (err error) {
		reason, err = legion.UnclearedChildStop(ctx, q, step.Key, session, append([]string{model.IssueStatusTriage}, model.IssueStatusesParked...))
		return err
	})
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

func parentWriteRefusal(step core.IssueWriteStep) error {
	if step.ParentBefore == nil {
		return core.StatusWriteRefusal(fmt.Sprintf("%s stays a root: only a person or the project's controller can give a Legion root a parent.", step.Key))
	}
	return core.StatusWriteRefusal(fmt.Sprintf("%s keeps its parent: only a person or the project's controller can clear the parent of work Legion runs or move it out of its Legion tree; its managing architect can move it only under another issue of that tree.", step.Key))
}

func refuseAgentStatus(ctx context.Context, q core.Queryer, step core.IssueWriteStep, status string, before, after core.ChildStatusScope, session string) error {
	if status != "todo" {
		return core.StatusWriteRefusal(fmt.Sprintf("%s stays %s: only a person or the project's controller can move it to %s.", step.Key, step.StatusBefore, status))
	}
	if !before.Architect || !after.Architect {
		if (before.Architect || before.UnprovenArchitectIssue != nil) && (after.Architect || after.UnprovenArchitectIssue != nil) {
			issue := before.UnprovenArchitectIssue
			if before.Architect {
				issue = after.UnprovenArchitectIssue
			}
			return core.StatusWriteRefusal(fmt.Sprintf("%s stays %s: %s", step.Key, step.StatusBefore,
				legionkit.UnprovenRoleHolderNotice(*issue, core.SpecWriterArchitectRole, session)))
		}
		return core.StatusWriteRefusal(fmt.Sprintf("%s stays %s: setting a child to todo needs the current managing architect's proven session, a person or the project's controller.", step.Key, step.StatusBefore))
	}
	switch {
	case step.StatusBefore == "backlog":
	case slices.Contains(model.IssueStatusesParked, step.StatusBefore):
		return core.StatusWriteRefusal(fmt.Sprintf("%s stays %s: the child is paused; only a person or the project's controller can resume it.", step.Key, step.StatusBefore))
	case step.StatusBefore != model.IssueStatusTriage:
		return core.StatusWriteRefusal(fmt.Sprintf("%s stays %s: the child has already started; its architect can only set an unstarted child to todo.", step.Key, step.StatusBefore))
	}
	if reason, err := childTriageHold(ctx, q, step.Key, step.Project); err != nil {
		return err
	} else if reason != "" {
		return core.StatusWriteRefusal(fmt.Sprintf("%s stays %s: the child %s; only a person or the project's controller can move it to todo.", step.Key, step.StatusBefore, reason))
	}
	return nil
}

func childTriageHold(ctx context.Context, q core.Queryer, key, project string) (string, error) {
	var started, paused bool
	err := store.AsOwnerIn(ctx, q, store.OwnerWalksIssueTree, func(q store.Queryer) (err error) {
		started, paused, err = legion.ChildStartHistory(ctx, q, project, key, model.IssueStatusesInFlight)
		return err
	})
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

func (s *Server) refuseUnauthorizedCloseBeforeSettlement(ctx context.Context, call core.IssueWriteCall, read core.IssueWriteRead) error {
	if core.PersonOrStatusRepair(call.Writer) {
		return nil
	}
	pool, err := s.PoolOf(ctx)
	if err != nil {
		return err
	}
	q, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer q.Rollback(ctx)
	return s.UnauthorizedCloseRefusal(ctx, q, call, read)
}

func (s *Server) UnauthorizedCloseRefusal(ctx context.Context, q core.Queryer, call core.IssueWriteCall, read core.IssueWriteRead) error {
	status := "done"
	step := core.IssueWriteStep{Key: call.Key, StatusAfter: &status, Reparent: read.ParentProvided, ParentAfter: read.Parent}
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
		if _, err := checkLegionLabelRemoval(ctx, q, call.Writer, call.Key, step.Project, before, read.Labels, false); err != nil {
			return err
		}
		labels = &read.Labels
	} else if core.CarriesLegion(read.LabelsAdd) && !core.CarriesLegion(before) {
		labels = &read.LabelsAdd
	}
	_, err = s.AuthorizeManagementWrite(ctx, q, call.Writer, step, provenSessions, labels, false)
	return err
}
