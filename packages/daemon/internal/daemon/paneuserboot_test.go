package daemon

import (
	"os"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// A boot under a pane user makes every directory of the table of decision D14 itself, with that
// user's group and the mode the table gives it: the state directory 0710, which the group passes
// through and does not list (departure P6); the secrets and the launcher directory 02750, which
// the daemon alone writes; and the pane's own state directory, the directory its provisioning
// credentials are made in and the layout above the workspaces, the clones and the reviewer
// clones 02770, which the pane user writes in as well.
// Every directory is setgid, so a file either user makes in one keeps the group the other reads
// it by.
func TestAPaneUserBootGivesTheStateDirectoryToTheGroup(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	// The account stands for the operator's pane user. Its group is this process's own, since a
	// process may give a file away only to a group it is itself in, and this pod has one user.
	account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"}
	o := bootEnviron(cfg, fakeRuntime(fake.NewRuntime(), &built{}))
	o.paneUser = paneUserOf(t, account, &paneUserSwitch{})
	if _, err := prepare(cfg, quietLogger(), o); err != nil {
		t.Fatalf("prepare: %v", err)
	}

	for _, row := range []struct {
		what string
		path string
		mode uint32
	}{
		{"the state directory", cfg.StateDir, 0o710},
		{"the secrets directory", runtime.SecretsDir(cfg.StateDir), 0o2750},
		{"the launcher directory", workerbin.LauncherDir(cfg.StateDir), 0o2750},
		{"the reviewer's git directory", workspace.ReviewGitDir(cfg.StateDir), 0o2750},
		{"the directory the reviewer's git shim stands in", workspace.ReviewGitBin(workspace.ReviewGitDir(cfg.StateDir)), 0o2750},
		{"the panes' own state directory", paneuser.PaneStateDir(cfg.StateDir), 0o2770},
		{"the provisioning credentials' directory", paneuser.CredentialsDir(cfg.StateDir), 0o2770},
		{"the workspace layout", workspace.WorkspaceRoot(cfg.StateDir), 0o2770},
		{"the clone layout", workspace.CloneRoot(cfg.StateDir), 0o2770},
		{"the review clone layout", workspace.ReviewRoot(cfg.StateDir), 0o2770},
	} {
		info, err := os.Stat(row.path)
		if err != nil {
			t.Errorf("%s was not made: %v", row.what, err)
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
