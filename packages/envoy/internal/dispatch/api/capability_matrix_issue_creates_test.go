package api

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	matrixIssueCreatesPrivate = "MXICP"
	matrixIssueCreatesParent  = matrixIssueCreatesPrivate + "-1"
)

var _ = registerCapabilityMatrixFamily(capabilityMatrixFamily{
	name:    "issue-creates",
	private: matrixIssueCreatesPrivate,
	fill:    fillCapabilityMatrixIssueCreates,
	cases:   capabilityMatrixIssueCreatesCases,
	classesApart: []string{"delegated", "read-only-broker", "cut", "read-only-personal", "writing-personal", "shared-agent", "service-token",
		"project-scoped-unseen", "project-scoped-restricted"},
})

func TestCapabilityMatrixIssueCreates(t *testing.T) {
	t.Parallel()
	runCapabilityMatrix(t, "issue-creates")
}

func TestCapabilityMatrixIssueCreatesByNarrowedCredentials(t *testing.T) {
	t.Parallel()
	runCapabilityMatrixClassesApart(t, "issue-creates")
}

func TestCapabilityIssueCreateReferencesUseOriginalReadAuthority(t *testing.T) {
	t.Parallel()
	fill := capabilityMatrixFixture(t)
	for _, reference := range []struct {
		field, code string
	}{
		{"parent", "PARENT_INPUT"},
		{"blocked_by", "BLOCKED_BY_INPUT"},
	} {
		t.Run(reference.field, func(t *testing.T) {
			for _, row := range []struct {
				name, class, target string
				want                matrixWant
			}{
				{"listed-private-reference", "project-scoped-unseen", matrixIssueCreatesParent, wantDenied(reference.code)},
				{"unlisted-private-reference", "person-broker", matrixIssueCreatesParent, wantDenied(reference.code)},
				{"missing-reference", "project-scoped-unseen", matrixIssueCreatesPrivate + "-999", wantDenied(reference.code)},
				{"readable-reference", "project-scoped-unseen", capabilityTitled, wantAllowed()},
			} {
				t.Run(row.name, func(t *testing.T) {
					rig := newCapabilityMatrixRig(t, fill, capabilityMatrixFamilies["issue-creates"], row.class)
					policy := map[string]any{"project": brokerTestProject, "title": "A create with a body reference", "force": true}
					if reference.field == "parent" {
						policy[reference.field] = row.target
					} else {
						policy[reference.field] = []any{row.target}
					}
					want := row.want
					rig.run(t, capabilityMatrixCase{
						tool: "dispatch_issue", state: row.name, policy: policy,
						want: func(credentialClass) matrixWant { return want }, unseen: &want,
					})
				})
			}
		})
	}
}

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
