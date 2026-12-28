package tmux

import (
	"path/filepath"

	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/workerbin"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

func StateDirLayout(stateDir string) []paneuser.LayoutDir {
	clones := workspace.CloneRoot(stateDir)
	return []paneuser.LayoutDir{
		{Path: runtime.SecretsDir(stateDir)},
		{Path: workerbin.LauncherDir(stateDir)},
		{Path: ClaudeConfigRoot(stateDir), PaneWrites: true},
		{Path: paneuser.PaneStateDir(stateDir), PaneWrites: true},
		{Path: paneuser.CredentialsDir(stateDir), PaneWrites: true},
		{Path: workspace.WorkspaceRoot(stateDir), PaneWrites: true},
		{Path: filepath.Dir(clones), PaneWrites: true},
		{Path: clones, PaneWrites: true},
	}
}
