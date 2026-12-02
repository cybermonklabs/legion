package tmux

import (
	"path/filepath"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// StateDirLayout is every directory below stateDir that a pane of this runtime reaches, as the
// boot makes it under a pane user (paneuser.PrepareStateDir), with whether that user writes in it
// as well as reads it. Each path is named by the package that owns the directory, and each
// directory comes before the ones below it, which is the order the boot makes them in.
func StateDirLayout(stateDir string) []paneuser.LayoutDir {
	reviewGit, clones := workspace.ReviewGitDir(stateDir), workspace.CloneRoot(stateDir)
	return []paneuser.LayoutDir{
		// The secret files every pane is pointed at and the launcher directory its PATH leads
		// with: the daemon writes both and a pane only reads them.
		{Path: runtime.SecretsDir(stateDir)},
		{Path: workerbin.LauncherDir(stateDir)},
		// The reviewer's git, whose shim a reviewer pane runs off its PATH before any other git
		// (workspace.InstallReviewGit): the daemon writes the shim at every reviewer launch and a
		// pane only runs it.
		{Path: reviewGit},
		{Path: workspace.ReviewGitBin(reviewGit)},
		// A Claude Code pane writes its own transcripts under its claim's directory
		// (ClaudeConfigDir), and a pane writes its own state directory and the directory its
		// provisioning credential is made in, so the pane user writes these three.
		{Path: ClaudeConfigRoot(stateDir), PaneWrites: true},
		{Path: paneuser.PaneStateDir(stateDir), PaneWrites: true},
		{Path: paneuser.CredentialsDir(stateDir), PaneWrites: true},
		// The layout above every workspace and clone (workspace.Location) and above every
		// reviewer's own clone of an issue (workspace.ReviewLocation), which the helper makes its
		// own directories under as the pane user. The clones' host directory stands in a
		// directory of its own, which the pane user writes as well.
		{Path: workspace.WorkspaceRoot(stateDir), PaneWrites: true},
		{Path: filepath.Dir(clones), PaneWrites: true},
		{Path: clones, PaneWrites: true},
		{Path: workspace.ReviewRoot(stateDir), PaneWrites: true},
	}
}
