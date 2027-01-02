//go:build testhooks

package issuestate_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/issuestatetest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
)

// TestAWorkerNeitherClosesNorReopensLegionWorkThatAPersonOrTheControllerDoes: in a project the
// parent-status rule lists and in one it does not, both with proven sessions on, the ordinary
// workers of a Legion tree (the implementer published on its root and the holder of its child's
// task) are refused 403 STATUS_WRITE_NOT_PERMITTED with no change to any issue or event when they
// close the working child on any status route or reopen the closed child into backlog or icebox, as
// are the architects of the tree and of another tree and another project's controller. A person and
// the project's proven controller make each of those administrative writes.
func TestAWorkerNeitherClosesNorReopensLegionWorkThatAPersonOrTheControllerDoes(t *testing.T) {
	t.Parallel()
	closed := func(t *testing.T, read testserver.RuleRig, tree apitest.ManagedTree, _ issuestatetest.ChildStatusRoute) {
		t.Helper()
		read.RequireIssue(t, tree.Child, "done", tree.Root)
	}
	reopen := func(version, status string) managementWrite {
		return managementWrite{name: status + " of the closed child on PATCH /api/" + version, shape: apitest.TreeShape{Child: "done", Whole: true},
			send: func(t *testing.T, _ *testserver.LegionStatusRig, as apitest.LegionCredential, tree apitest.ManagedTree) *httptest.ResponseRecorder {
				return as.Send(t, http.MethodPatch, "/api/"+version+"/issues/"+tree.Child, map[string]any{"status": status})
			},
			after: func(t *testing.T, read testserver.RuleRig, tree apitest.ManagedTree) {
				t.Helper()
				read.RequireIssue(t, tree.Child, status, tree.Root)
			}}
	}
	for _, project := range testserver.ManagementProjects {
		writes := statusManagementWrites(apitest.WholeTree, "the working child", apitest.ManagedChild, "done", closed)
		writes = append(writes, reopen("v1", "backlog"), reopen("v2", "icebox"))
		requireManagementWrites(t, project, func(t *testing.T, rig *testserver.LegionStatusRig) []apitest.ManagementWriter {
			return treeWriters(t, rig, false)
		}, writes)
	}
}
