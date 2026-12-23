package launcher

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// useVirtualPaths points the paths of a virtual-mode pod (virtualRoot, virtualStateDir, and
// vwsAdminDir at run/admin beside root, as vwsd's is beside /vws/workspaces) at a test's own
// directories, since a machine running the tests has no /vws and no /legion and could not create
// them, makes the admin directory, which vwsd makes before any launcher starts, and puts them back
// when the test ends.
func useVirtualPaths(t *testing.T, root, stateDir string) {
	t.Helper()
	admin := filepath.Join(filepath.Dir(root), "run", "admin")
	if err := os.MkdirAll(admin, 0o755); err != nil {
		t.Fatal(err)
	}
	previousRoot, previousStateDir, previousAdmin := virtualRoot, virtualStateDir, vwsAdminDir
	virtualRoot, virtualStateDir, vwsAdminDir = root, stateDir, admin
	t.Cleanup(func() { virtualRoot, virtualStateDir, vwsAdminDir = previousRoot, previousStateDir, previousAdmin })
}

// linkFallback makes the virtual workspace of checkout, the workspace provisioning laid out under
// the state directory virtualStateDir names, a symbolic link to target, as workspace-init's
// fallback links it to checkout itself (workspace.ProvisionVirtual), and answers the link's path.
// A link already there is replaced.
func linkFallback(t *testing.T, checkout, target string) string {
	t.Helper()
	rel, err := filepath.Rel(workspace.WorkspaceRoot(virtualStateDir), checkout)
	if err != nil || !filepath.IsLocal(rel) {
		t.Fatalf("the checkout %s is not under %s: %v", checkout, workspace.WorkspaceRoot(virtualStateDir), err)
	}
	link := filepath.Join(virtualRoot, rel)
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(link); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	return link
}
