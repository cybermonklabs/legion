package workspace

import (
	"log/slog"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
)

// A reviewer pane runs the git shim the daemon installs for it. Under a pane user the pane runs
// as a user of its own, so the directory the shim stands in is 02750 of that user's group, which
// enters and reads it, and the shim 0750, which that group runs: a reviewer whose group cannot
// enter the directory finds no shim on its PATH and runs the real git, without the rule the shim
// holds it to (`--no-ext-diff --no-textconv`, and the refusals of range-diff and text conversion)
// that docs/deployment.md describes.
func TestTheReviewersGitIsInstalledForThePaneUsersGroup(t *testing.T) {
	t.Parallel()
	// The account stands for the operator's pane user. Its group is this process's own, since a
	// process may give a file away only to a group it is itself in, and this pod has one user.
	account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"}
	modes := paneuser.ModesFor(account)
	stateDir := t.TempDir()
	if err := paneuser.PrepareStateDir(stateDir, modes, []paneuser.LayoutDir{{Path: ReviewGitDir(stateDir)}, {Path: ReviewGitBin(ReviewGitDir(stateDir))}}, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatalf("the boot's PrepareStateDir: %v", err)
	}

	git, err := InstallReviewGit(ReviewGitDir(stateDir), modes)
	if err != nil {
		t.Fatalf("InstallReviewGit under a pane user: %v", err)
	}

	for _, row := range []struct {
		what string
		path string
		mode uint32
	}{
		{"the reviewer's git directory", ReviewGitDir(stateDir), 0o2750},
		{"the directory the shim stands in", git.Bin, 0o2750},
		{"the shim itself", filepath.Join(git.Bin, "git"), 0o750},
	} {
		info, err := os.Stat(row.path)
		if err != nil {
			t.Errorf("%s was not installed: %v", row.what, err)
			continue
		}
		stat := info.Sys().(*syscall.Stat_t)
		if mode := uint32(stat.Mode) & 0o7777; mode != row.mode {
			t.Errorf("%s (%s) is %04o, want %04o", row.what, row.path, mode, row.mode)
		}
		if int(stat.Gid) != account.GID {
			t.Errorf("%s (%s) belongs to group %d, want the pane user's own group %d", row.what, row.path, stat.Gid, account.GID)
		}
	}
}
