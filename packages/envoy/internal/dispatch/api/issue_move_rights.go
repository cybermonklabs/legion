package api

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const issueMoveRightsText = "An architect cannot detach or give away a Legion child, including with unlink_children. This includes children in another project. " +
	"Use Legion's take_in to attach work to a Legion tree. Moving a child within one tree needs the proven current architect of both parent chains in the child's project. " +
	"A person or the project's proven controller can move, attach or detach work, including changing the parent of an issue that will stay a Legion root. " +
	"A refusal is 403 TREE_MOVE_NOT_PERMITTED. "

var issueMoveRefusal = apicode.Refusal{Condition: apicode.TreeMoveForbidden, Code: apicode.TreeMoveNotPermitted}

// Tree membership follows every parent link. An architect role grants nothing across the first project boundary.
var crossProjectTreeRootSQL = `with subject as (` + statusScopeStart + `), chain as (
	select s.key, s.labels collate "C" as labels, s.depth, true as in_project from subject s
	union all
	select p.key, p.labels collate "C", a.depth,
		bool_and(p.project_key = s.project_key) over (order by a.depth rows unbounded preceding)
	from subject s
	cross join lateral unnest(` + refs.IssueAncestorsTerm("s.parent_key") + `) with ordinality a(key, depth)
	join issues p on p.key = a.key
)` + treeScopeRootSQL

var moveScopeSQL = crossProjectTreeRootSQL + treeScopeResult(" and c.in_project")
var foreignStatusScopeSQL = crossProjectTreeRootSQL + ` select exists (select from root)`

func authorizeIssueMove(ctx context.Context, q queryer, writer issueWriter, step issueWriteStep, labels *[]string, knownController bool) (controller bool, err error) {
	if !step.changesParent() || personOrStatusRepair(writer) || writer.provesProjectDaemon(step.project) {
		return false, nil
	}
	var session string
	if writer.callerProject == "" || writer.callerProject == step.project {
		session = provenIssueWriterSession(writer)
	}
	before, err := readIssueTreeScope(ctx, q, moveScopeSQL, step.key, step.parentBefore, nil, session)
	if err != nil {
		return false, err
	}
	after, err := readIssueTreeScope(ctx, q, moveScopeSQL, step.key, step.parentAfter, labels, session)
	if err != nil {
		return false, err
	}
	if (!before.managed() && !after.managed()) || (before.root == after.root && before.architect && after.architect) {
		return false, nil
	}
	if knownController {
		return true, nil
	}
	if controller, err := readStatusController(ctx, q, writer, step.project); err != nil || controller {
		return controller, err
	}
	switch {
	case before.managed() && before.root != step.key && before.root != after.root:
		return false, errorf(apicode.TreeMoveNotPermitted, "%s keeps its parent: an architect cannot detach work or give it away; a person or the project's controller can.", step.key)
	case after.managed() && after.root != step.key && before.root != after.root:
		return false, errorf(apicode.TreeMoveNotPermitted, "%s keeps its parent: use Legion's take_in to attach work to your tree.", step.key)
	case before.root == step.key || after.root == step.key:
		return false, errorf(apicode.TreeMoveNotPermitted, "%s keeps its parent: only a person or the project's controller can reparent a Legion root without joining another tree.", step.key)
	default:
		return false, errorf(apicode.TreeMoveNotPermitted, "%s keeps its parent: moving a child within a Legion tree needs the proven current architect of both parent chains.", step.key)
	}
}

func provenIssueWriterSession(writer issueWriter) string {
	if writer.actor.Proven && credentialProvesSession(writer.actor) && writer.credential != nil && writer.credential.Session == writer.actor.ID {
		return writer.actor.ID
	}
	return ""
}

func needsUnlistedStatusCheck(writer issueWriter, status string) bool {
	switch status {
	case "done", model.IssueStatusTriage, "backlog", "icebox":
		return !personOrStatusRepair(writer) && provenIssueWriterSession(writer) != ""
	default:
		return false
	}
}

func checksLegionStatusAcrossProjects(writer issueWriter, project, status string) bool {
	return needsUnlistedStatusCheck(writer, status) && !writer.provesProjectDaemon(project)
}

func authorizeUnlistedLegionStatus(ctx context.Context, q queryer, writer issueWriter, step issueWriteStep, labels *[]string) (statusAuthorization, error) {
	status := *step.statusAfter
	if !checksLegionStatusAcrossProjects(writer, step.project, status) {
		return statusAuthorization{}, nil
	}
	before, err := readChildStatusScope(ctx, q, step.key, step.parentBefore, nil, "")
	if err != nil {
		return statusAuthorization{}, err
	}
	if !before.managed() && (step.changesParent() || labels != nil) {
		before, err = readChildStatusScope(ctx, q, step.key, step.writtenParent(), labels, "")
		if err != nil {
			return statusAuthorization{}, err
		}
	}
	if !before.managed() {
		protected, err := inForeignLegionTree(ctx, q, step)
		if err != nil {
			return statusAuthorization{}, err
		}
		if !protected {
			return statusAuthorization{}, nil
		}
	}
	controller, err := readStatusController(ctx, q, writer, step.project)
	if err != nil || controller {
		return statusAuthorization{controller: controller, controllerGranted: controller}, err
	}
	return statusAuthorization{}, statusWriteRefusal(fmt.Sprintf("%s stays %s: only a person or the project's controller can move it to %s.", step.key, step.statusBefore, status))
}
