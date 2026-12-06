package omplaunch

import (
	"path/filepath"

	"github.com/sjawhar/legion/daemon/internal/ompdirs"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// AgentCatalogRoot is the rebuilt agent-only extension root, overlaid on the shared agents.
func AgentCatalogRoot(pluginRoot string) string {
	return filepath.Join(pluginRoot, "profiles", runtime.RebuiltRoleProfile)
}

// InstalledAgentCatalog selects from the same installed plugin tree the boot gate checks.
func InstalledAgentCatalog(env map[string]string, workDir string) (string, error) {
	root, _, err := InstalledPluginRoot(env, workDir)
	if err != nil {
		return "", err
	}
	return AgentCatalogRoot(root), nil
}

// InstalledPluginRoot is pi-legion's installed package root and its Oh My Pi profile name.
func InstalledPluginRoot(env map[string]string, workDir string) (root, profile string, err error) {
	root, profile, err = ompdirs.ProfileRoot(env, workDir)
	if err != nil {
		return "", "", err
	}
	return filepath.Join(root, "plugins", "node_modules", "@sjawhar", "pi-legion"), profile, nil
}
