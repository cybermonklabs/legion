package launcher

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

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
