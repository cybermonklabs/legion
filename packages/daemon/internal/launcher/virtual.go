package launcher

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/sjawhar/legion/daemon/internal/vwsclient"
	"github.com/sjawhar/legion/daemon/internal/workspace"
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

func linkTaskCopy(link, checkout string) error {
	if err := os.Symlink(checkout, link); err != nil {
		if target, read := os.Readlink(link); !errors.Is(err, fs.ErrExist) || read != nil || target != checkout {
			return fmt.Errorf("link the task's working copy %s at %s, beside the issue's virtual workspace: %w", checkout, link, err)
		}
	}
	return nil
}
