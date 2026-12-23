package launcher

import (
	"io/fs"
	"os"
	"path/filepath"

	"github.com/sjawhar/legion/daemon/internal/vwsclient"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// virtualRoot is where a virtual-mode issue pod mounts each issue's workspace
// (workspace.VirtualRoot), virtualStateDir the issue volume its clone, and a fallback's checkout,
// sit on (workspace.VirtualStateDir), and vwsAdminDir the directory vwsd serves its admin socket in
// (vwsclient.AdminDir). A test points each at a directory of its own.
var (
	virtualRoot     = workspace.VirtualRoot
	virtualStateDir = workspace.VirtualStateDir
	vwsAdminDir     = filepath.Join(vwsclient.RunDir, vwsclient.AdminDir)
)

// inVirtualRoot is dir's path below virtualRoot, and whether dir is below it at all: whether dir
// is a virtual-mode pod's workspace.
func inVirtualRoot(dir string) (string, bool) {
	rel, err := filepath.Rel(virtualRoot, dir)
	return rel, err == nil && filepath.IsLocal(rel)
}

// fallbackCheckout is the workspace the launcher reads and sweeps for dir, the workspace it was
// told. Where vwsd could not mount a virtual workspace, workspace-init checked the issue out on
// the issue volume and made the virtual workspace a symbolic link to that checkout
// (workspace.ProvisionVirtual), and the workspace guards refuse every link in the layout
// (workspace.GuardJJ). So a dir under virtualRoot that is a link to exactly the checkout Location
// names for the same repository and issue under virtualStateDir answers that checkout. Every other
// dir answers itself, a link to anywhere else included, which the guards then refuse.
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
