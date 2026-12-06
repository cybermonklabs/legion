package omplaunch

import (
	"path/filepath"

	"github.com/sjawhar/legion/daemon/internal/ompdirs"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// AgentCatalogRoot is the rebuilt agent-only extension root. Legacy uses the ordinary plugin
// root, which keeps main's definitions for role launches and ordinary plugin installs alike.
func AgentCatalogRoot(pluginRoot, profile string) string {
	if profile != runtime.RebuiltRoleProfile {
		return ""
	}
	return filepath.Join(pluginRoot, "profiles", runtime.RebuiltRoleProfile)
}

// InstalledAgentCatalog selects from the same installed plugin tree the boot gate checks.
// It reads the launch environment, not this process's ambient profile.
func InstalledAgentCatalog(env map[string]string, workDir, profile string) (string, error) {
	if profile != runtime.RebuiltRoleProfile {
		return "", nil
	}
	root, _, err := InstalledPluginRoot(env, workDir)
	if err != nil {
		return "", err
	}
	return AgentCatalogRoot(root, profile), nil
}

// InstalledPluginRoot is pi-legion's installed package root and its Oh My Pi profile name.
func InstalledPluginRoot(env map[string]string, workDir string) (root, profile string, err error) {
	root, profile, err = ompdirs.ProfileRoot(env, workDir)
	if err != nil {
		return "", "", err
	}
	return filepath.Join(root, "plugins", "node_modules", "@sjawhar", "pi-legion"), profile, nil
}
