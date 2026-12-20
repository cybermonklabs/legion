package api

import "testing"

// The issue-creates family asks the create of a credential that names one project, on servers
// whose DISPATCH_ISSUE_CREATE_SCOPE is off, its default: the issues family's servers turn it on, and
// there the project-scoped class, which holds neither person nor issue-create, is refused before
// the create asks about a parent or a blocker of another project (foreignDependencyTargets). Its
// cases name capabilityFixture's private issue, so its fill writes nothing.
var _ = registerCapabilityMatrixFamily(capabilityMatrixFamily{
	name:    "issue-creates",
	private: privateTestProject,
	fill:    func(*testing.T, capabilityMatrixFill) error { return nil },
	cases:   capabilityMatrixIssueCreatesCases,
})

func TestCapabilityMatrixIssueCreates(t *testing.T) {
	t.Parallel()
	runCapabilityMatrix(t, "issue-creates")
}

// capabilityMatrixIssueCreatesCases are creates in brokerTestProject, the project-scoped class's
// own, that name capabilityPrivateIssue, an issue of a private project that class does not name:
// as its parent, and as an issue it waits on.
var capabilityMatrixIssueCreatesCases = []capabilityMatrixCase{
	{tool: "dispatch_issue", state: "scoped-parent-in-a-private-project",
		policy: map[string]any{"project": brokerTestProject, "title": "A child of the private project's issue", "parent": capabilityPrivateIssue, "force": true},
		want:   matrixIssuesWant(wantAllowed(), map[string]matrixWant{"project-scoped": wantDenied("PARENT_INPUT")}),
		// The parent check holds a token to its list (access.CredentialCovers), not to what its
		// person reads, and the unseen class's token lists the parent's project.
		unseen: &matrixUnseenAllowed},
	{tool: "dispatch_issue", state: "scoped-blocker-in-a-private-project",
		policy: map[string]any{"project": brokerTestProject, "title": "A create that waits on the private project's issue", "blocked_by": []any{capabilityPrivateIssue}, "force": true},
		want:   matrixIssuesWant(wantAllowed(), map[string]matrixWant{"project-scoped": wantDenied("BLOCKED_BY_INPUT")}),
		unseen: &matrixUnseenAllowed},
}

var _ = capabilityMatrixStates{
	"api.foreignDependencyTargets": {cases: []string{"dispatch_issue/scoped-parent-in-a-private-project", "dispatch_issue/scoped-blocker-in-a-private-project"}},
}
