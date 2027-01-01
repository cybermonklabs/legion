// Package rolestart holds the parts of a role's start frame that name no Kubernetes object: the
// paths a role uses on its issue's tree, the variables that point the role's processes at them and
// tell its agent which issue and role it serves, and the start script that installs the role's
// plugins and Claude Code before the agent runs. A runtime builds its own launcher start frame
// from these, so every runtime starts a role in the same places.
package rolestart

import (
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/launcher"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

const (
	// TreeRoot is where an issue's tree is mounted: its workspaces and each role's scratch.
	TreeRoot = "/legion"
	// ScratchRoot holds each role's caches, data, temporary files and state on the tree.
	ScratchRoot = TreeRoot + "/scratch"
	// ConfigHome is XDG_CONFIG_HOME for every role.
	ConfigHome = launcher.Home + "/" + launcher.ConfigHomeDir
	// ClaudeRuntimeDir is the private runtime directory that the start script makes for Claude Code.
	ClaudeRuntimeDir = launcher.FixedRoot + "/" + launcher.RoleStateDir + "/claude-run"
)

const (
	goBuildCache = TreeRoot + "/go/build"
	goModCache   = TreeRoot + "/go/mod"
)

// RoleEnvironment returns, as NAME=value, the variables that put the slot's XDG homes, temporary
// files and Go and Bun caches on the tree, and that name the pod's one CodeGraph build lock.
func RoleEnvironment(slot claim.Agent) []string {
	return []string{
		"XDG_CONFIG_HOME=" + ConfigHome,
		"XDG_CACHE_HOME=" + ScratchRoot + "/cache",
		"XDG_DATA_HOME=" + ScratchRoot + "/data",
		"XDG_STATE_HOME=" + launcher.RoleStateHome(string(slot)),
		"TMPDIR=" + ScratchRoot + "/tmp",
		"GOCACHE=" + goBuildCache,
		"GOMODCACHE=" + goModCache,
		"BUN_INSTALL_CACHE_DIR=" + ScratchRoot + "/bun/install/cache",
		"CODEGRAPH_BUILD_LOCK=" + launcher.CodegraphBuildLock,
	}
}

// ClaudeConfigDir is the slot's Claude Code configuration directory.
func ClaudeConfigDir(slot claim.Agent) string {
	return launcher.RoleStateHome(string(slot)) + "/claude"
}

// WorkspaceDir is the directory of the issue's working copy of the repository on the tree.
func WorkspaceDir(repository ghrepo.Repository, issue string) (string, error) {
	working, err := workspace.Location(TreeRoot, repository, issue)
	if err != nil {
		return "", err
	}
	return working.Dir, nil
}
