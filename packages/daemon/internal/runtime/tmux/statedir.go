package tmux

import (
	"errors"
	"fmt"
	"os"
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
	clones := workspace.CloneRoot(stateDir)
	return []paneuser.LayoutDir{
		// The secret files every pane is pointed at and the launcher directory its PATH leads
		// with: the daemon writes both and a pane only reads them.
		{Path: runtime.SecretsDir(stateDir)},
		{Path: workerbin.LauncherDir(stateDir)},
		// A Claude Code pane writes its own transcripts under its claim's directory
		// (ClaudeConfigDir), and a pane writes its own state directory and the directory its
		// provisioning credential is made in, so the pane user writes these three.
		{Path: ClaudeConfigRoot(stateDir), PaneWrites: true},
		{Path: paneuser.PaneStateDir(stateDir), PaneWrites: true},
		{Path: paneuser.CredentialsDir(stateDir), PaneWrites: true},
		// The layout above every workspace and clone (workspace.Location), which the helper
		// makes its own directories under as the pane user. The clones' host directory stands in
		// a directory of its own, which the pane user writes as well.
		{Path: workspace.WorkspaceRoot(stateDir), PaneWrites: true},
		{Path: filepath.Dir(clones), PaneWrites: true},
		{Path: clones, PaneWrites: true},
	}
}

func (r *Runtime) gitHubRevocationDir() string {
	return filepath.Join(r.stateDir, "tmux-github-revocations")
}

func (r *Runtime) openGitHubRevocationDir() (*os.File, error) {
	path := r.gitHubRevocationDir()
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("not a private revocation directory: %s", path)
	}
	return os.Open(path)
}

// Each empty directory records one exact enrollment without keeping its launch key.
func (r *Runtime) recordStoppedGitHubLaunch(id string) error {
	if !paneuser.ValidGitHubEnrollmentID(id) {
		return errors.New("invalid stopped tmux enrollment ID")
	}
	r.revocationMu.Lock()
	defer r.revocationMu.Unlock()
	if err := os.Mkdir(r.gitHubRevocationDir(), 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	dir, err := r.openGitHubRevocationDir()
	if err != nil {
		return err
	}
	defer dir.Close()
	state, err := os.Open(r.stateDir)
	if err != nil {
		return err
	}
	// A prior stop may have created the journal directory without syncing its parent.
	if err := errors.Join(state.Sync(), state.Close()); err != nil {
		return err
	}
	path := filepath.Join(dir.Name(), id)
	if err := os.Mkdir(path, 0o700); errors.Is(err, os.ErrExist) {
		info, err := os.Lstat(path)
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
			return fmt.Errorf("not a private revocation record: %s", path)
		}
	} else if err != nil {
		return err
	}
	return dir.Sync()
}
