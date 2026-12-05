package daemon

import (
	"fmt"
	"os"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// standInPaneUser is cfg with account named as its pane user (runtime.tmux.pane_user), as an
// operator names one, and the steps a boot and `legion config check` ask this host about that
// user through (paneUserHost), each standing in for what this pod cannot give: a lookup that
// finds account by that name, a sudo an operator's rule admits, which nothing a row runs
// reaches, a daemon that is a member of the account's group, and the pane user built whole
// (paneuser.NewDeployment) over host, which stands in for the helper, with no probe run through
// it. Every other step of the boot reads the pane user from the configuration, as it does in
// production. cfg's own runtime.tmux block is left as it was, so a row may boot cfg again with
// no pane user.
func standInPaneUser(cfg config.Config, account paneuser.Account, host paneuser.Switch) (config.Config, *paneUserHost) {
	block := config.Tmux{}
	if cfg.Runtime.Tmux != nil {
		block = *cfg.Runtime.Tmux
	}
	block.PaneUser = account.Name
	cfg.Runtime.Tmux = &block
	return cfg, &paneUserHost{
		account: func(name string) (paneuser.Account, error) {
			if name != account.Name {
				return paneuser.Account{}, fmt.Errorf("this host has no user %q", name)
			}
			return account, nil
		},
		sudo:    func(func(string) (string, bool), string, string) (string, error) { return "/usr/bin/sudo", nil },
		inGroup: func(paneuser.Account) error { return nil },
		deployment: func(_ config.Config, _ []string, _ func(string) (string, bool), account paneuser.Account, sudo string) (paneUserRead, error) {
			pane, err := paneuser.NewDeployment(account, host, sudo)
			return paneUserRead{pane: pane}, err
		},
	}
}

// A boot under a pane user reads that user from runtime.tmux.pane_user, and `legion config check`
// reads it the same way: the name rule runs over the pane user's account, so a pane variable
// naming HOME, which the runtime gives every pane from that account, is refused by both in one
// sentence. The same configuration with no pane user leaves HOME to the operator.
func TestAPaneUserBootHoldsThePaneVariablesToThatUsersAccount(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.Runtime.Tmux = &config.Tmux{PaneEnv: map[string]string{"HOME": "/srv/panes"}}
	account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"}
	paneCfg, panes := standInPaneUser(cfg, account, &paneUserSwitch{})

	_, _, checked := checkStartWith(paneCfg, tmuxCheckEnviron(cfg.StateDir, nil), checkGetenv(t), *panes)
	if checked == nil || !strings.Contains(checked.Error(), "HOME") {
		t.Fatalf("legion config check under a pane user answered %v, want a refusal of the pane variable HOME, which the runtime gives every pane from that user's account", checked)
	}
	o := bootEnviron(paneCfg, fakeRuntime(fake.NewRuntime(), &built{}))
	o.paneUser = panes
	if _, booted := prepare(paneCfg, quietLogger(), o); booted == nil || booted.Error() != checked.Error() {
		t.Errorf("the boot's refusal is %v, want the check's own %q", booted, checked)
	}

	if _, _, err := checkStartWith(cfg, tmuxCheckEnviron(cfg.StateDir, nil), checkGetenv(t), thisHost()); err != nil {
		t.Errorf("legion config check with no pane user refused the pane variable HOME: %v", err)
	}
}

// A boot under a pane user makes every directory a pane uses itself, with that user's group and
// the mode paneuser.Modes gives it: the state directory 0710, which the group passes through and
// does not list; the secrets and the launcher directory 02750, which the daemon alone writes; and
// the pane's own state directory, the directory its provisioning credentials are made in and the
// layout above the workspaces, the clones and the reviewer clones 02770, which the pane user
// writes in as well.
// Every directory is setgid, so a file either user makes in one keeps the group the other reads
// it by.
func TestAPaneUserBootGivesTheStateDirectoryToTheGroup(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	// The account stands for the operator's pane user. Its group is this process's own, since a
	// process may give a file away only to a group it is itself in, and this pod has one user.
	account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"}
	o := bootEnviron(cfg, fakeRuntime(fake.NewRuntime(), &built{}))
	cfg, o.paneUser = standInPaneUser(cfg, account, &paneUserSwitch{})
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
