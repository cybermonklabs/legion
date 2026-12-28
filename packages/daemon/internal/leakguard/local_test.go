package leakguard

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixtureenv"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
)

func TestStaysLocalRunsNoGitOfAForeignExecPath(t *testing.T) {
	t.Parallel()
	home, root := t.TempDir(), t.TempDir()
	repo := filepath.Join(root, "repo")
	fixture := fixturegit.Isolated(t, home)
	fixture.Run(root, fixturegit.InitWorkTree(repo, "main")...)
	noAutoMaintenance(fixture, "git", repo)
	execPath, log := t.TempDir(), filepath.Join(t.TempDir(), "runs")
	logging(t, filepath.Join(execPath, "git"), log)
	guard := New(Options{Env: append(fixtureenv.Isolated(t.TempDir()), "GIT_EXEC_PATH="+execPath, pathWith(execPath))})
	if guard.StaysLocal(bound(t), repo, filepath.Join(root, "remote.git")) {
		t.Error("StaysLocal cleared a push under a GIT_EXEC_PATH that is not git's own")
	}
	if ran, err := os.ReadFile(log); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the git in GIT_EXEC_PATH ran for StaysLocal: %q (%v)", ran, err)
	}
}
