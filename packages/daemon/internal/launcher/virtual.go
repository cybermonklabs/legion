package launcher

import (
	"io/fs"
	"os"
	"path/filepath"

	"github.com/cybermonklabs/legion/packages/daemon/internal/vwsclient"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

var (
	virtualRoot     = workspace.VirtualRoot
	virtualStateDir = workspace.VirtualStateDir
	vwsAdminDir     = filepath.Join(vwsclient.RunDir, vwsclient.AdminDir)
)

func inVirtualRoot(dir string) (string, bool) {
	rel, err := filepath.Rel(virtualRoot, dir)
	return rel, err == nil && filepath.IsLocal(rel)
}

func fallbackCheckout(dir string) string {
	rel, virtual := inVirtualRoot(dir)
	if !virtual {
		return dir
	}
	if info, err := os.Lstat(dir); err != nil || info.Mode()&fs.ModeSymlink == 0 {
		return dir
	}
	target, err := os.Readlink(dir)
	if err != nil {
		return dir
	}
	if checkout := filepath.Join(workspace.WorkspaceRoot(virtualStateDir), rel); filepath.Clean(target) == checkout {
		return checkout
	}
	return dir
}
