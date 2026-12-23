package api

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// matrixIssueCreatesPrivate is the issue-creates family's private project, owned by
// brokerTestPerson, and matrixIssueCreatesParent its one issue.
const (
	matrixIssueCreatesPrivate = "MXICP"
	matrixIssueCreatesParent  = matrixIssueCreatesPrivate + "-1"
)

// The issue-creates family asks the create of a credential that names one project, on servers
// whose DISPATCH_ISSUE_CREATE_SCOPE is off, its default: the issues family's servers turn it on, and
// there the project-scoped class, which holds neither person nor issue-create, is refused before
// the create asks about a parent or a blocker of another project (foreignDependencyTargets).
var _ = registerCapabilityMatrixFamily(capabilityMatrixFamily{
	name:    "issue-creates",
	private: matrixIssueCreatesPrivate,
	fill:    fillCapabilityMatrixIssueCreates,
	cases:   capabilityMatrixIssueCreatesCases,
})

func TestCapabilityMatrixIssueCreates(t *testing.T) {
	t.Parallel()
	runCapabilityMatrix(t, "issue-creates")
}

// fillCapabilityMatrixIssueCreates files matrixIssueCreatesParent, lists its project on the writing
// personal token, and then makes the project private.
func fillCapabilityMatrixIssueCreates(t *testing.T, fill capabilityMatrixFill) error {
	requireTaken(t, "create project "+matrixIssueCreatesPrivate, fill.asPerson(t, http.MethodPost, "/api/v1/projects",
		map[string]any{"key": matrixIssueCreatesPrivate, "name": matrixIssueCreatesPrivate}), http.StatusCreated)
	if created := createdIssue(t, "file "+matrixIssueCreatesParent, fill.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": matrixIssueCreatesPrivate, "title": "An issue of a private project a create names", "force": true,
	})); created.Key != matrixIssueCreatesParent {
		return fmt.Errorf("filed %s, want %s", created.Key, matrixIssueCreatesParent)
	}
	tx, err := fill.database.Pool.Begin(fill.ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(fill.ctx) }()
	if err := listOnWritingPersonalToken(fill.ctx, tx, matrixIssueCreatesPrivate); err != nil {
		return err
	}
	by := model.Actor{Kind: "user", ID: brokerTestPerson}
	if _, _, err := access.SetOwner(fill.ctx, tx, fill.deps.Events, matrixIssueCreatesPrivate, brokerTestPerson, by); err != nil {
		return err
	}
	if _, _, err := access.SetVisibility(fill.ctx, tx, fill.deps.Events, matrixIssueCreatesPrivate, model.ProjectPrivate, by); err != nil {
		return err
	}
	return tx.Commit(fill.ctx)
}

// capabilityMatrixIssueCreatesCases are creates in brokerTestProject, the project-scoped class's
// own, that name matrixIssueCreatesParent, an issue of a private project that class does not name:
// as its parent, and as an issue it waits on. The create answers a parent or a blocker its caller
// does not see as one nobody filed (foreignDependencyTargets), and the unseen class's person reads
// none of the project its token names.
var capabilityMatrixIssueCreatesCases = []capabilityMatrixCase{
	{tool: "dispatch_issue", state: "scoped-parent-in-a-private-project",
		policy:     map[string]any{"project": brokerTestProject, "title": "A child of the private project's issue", "parent": matrixIssueCreatesParent, "force": true},
		want:       matrixIssuesWant(wantDenied("PARENT_INPUT"), matrixPrivateReaders(wantAllowed())),
		restricted: matrixRestrictedCreate},
	{tool: "dispatch_issue", state: "scoped-blocker-in-a-private-project",
		policy:     map[string]any{"project": brokerTestProject, "title": "A create that waits on the private project's issue", "blocked_by": []any{matrixIssueCreatesParent}, "force": true},
		want:       matrixIssuesWant(wantDenied("BLOCKED_BY_INPUT"), matrixPrivateReaders(wantAllowed())),
		restricted: matrixRestrictedCreate},
}

var _ = capabilityMatrixStates{
	"api.foreignDependencyTargets": {cases: []string{"dispatch_issue/scoped-parent-in-a-private-project", "dispatch_issue/scoped-blocker-in-a-private-project"}},
	"the function literal #1 in api.foreignDependencyTargets": {cases: []string{"dispatch_issue/scoped-parent-in-a-private-project",
		"dispatch_issue/scoped-blocker-in-a-private-project"}},
}
