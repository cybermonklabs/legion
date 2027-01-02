package tmux

import (
	"path/filepath"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func StateDirLayout(stateDir string) []paneuser.LayoutDir {
	clones := workspace.CloneRoot(stateDir)
	return []paneuser.LayoutDir{
		{Path: runtime.SecretsDir(stateDir)},
		{Path: workerbin.LauncherDir(stateDir)},
		{Path: ClaudeConfigRoot(stateDir), PaneWrites: true},
		{Path: agentStateRoot(stateDir), PaneWrites: true},
		{Path: paneuser.PaneStateDir(stateDir), PaneWrites: true},
		{Path: paneuser.CredentialsDir(stateDir), PaneWrites: true},
		{Path: workspace.WorkspaceRoot(stateDir), PaneWrites: true},
		{Path: filepath.Dir(clones), PaneWrites: true},
		{Path: clones, PaneWrites: true},
	}
}
