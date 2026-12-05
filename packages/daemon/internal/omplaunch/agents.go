package omplaunch

import (
	"path/filepath"

	"github.com/sjawhar/legion/daemon/internal/ompdirs"
)

// AgentCatalogRoot is the rebuilt agent-only extension root. Legacy uses the ordinary plugin
// root, which keeps main's definitions for role launches and ordinary plugin installs alike.
func AgentCatalogRoot(pluginRoot, profile string) string {
	if profile != "rebuilt" {
		return ""
	}
	return filepath.Join(pluginRoot, "profiles", "rebuilt")
}

// InstalledAgentCatalog selects from the same installed plugin tree the boot gate checks.
// It reads the launch environment, not this process's ambient profile.
func InstalledAgentCatalog(env map[string]string, workDir, profile string) (string, error) {
	if profile != "rebuilt" {
		return "", nil
	}
	root, _, err := ompdirs.ProfileRoot(env, workDir)
	if err != nil {
		return "", err
	}
	return AgentCatalogRoot(filepath.Join(root, "plugins", "node_modules", "@sjawhar", "pi-legion"), profile), nil
}
