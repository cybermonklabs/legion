package omplaunch

import (
	"path/filepath"

	"github.com/sjawhar/legion/daemon/internal/ompdirs"
)

// InstalledPluginRoot is pi-legion's installed package root and its Oh My Pi profile name.
func InstalledPluginRoot(env map[string]string, workDir string) (root, profile string, err error) {
	root, profile, err = ompdirs.ProfileRoot(env, workDir)
	if err != nil {
		return "", "", err
	}
	return filepath.Join(root, "plugins", "node_modules", "@sjawhar", "pi-legion"), profile, nil
}
