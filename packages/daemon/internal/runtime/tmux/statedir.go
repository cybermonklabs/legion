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
