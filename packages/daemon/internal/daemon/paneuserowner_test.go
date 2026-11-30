package daemon

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// A boot under a pane user refuses the state directory of a daemon that provisioned before the
// pane user was set: those clones and workspaces belong to the daemon's own Unix user, the
// helper that provisions now is another user, and a provision into them would fail halfway
// through a repository (R4, D15). The refusal names the setting, the directory it found and the
// one `chown -R` that puts it right, and the boot re-owns nothing itself. The same state
// directory boots with no pane user, where every clone is the daemon's own as it always was.
func TestABootRefusesAWorkspaceTheDaemonOwnsUnderAPaneUser(t *testing.T) {
	t.Parallel()
	repo := ghrepo.MustParse("acme/widgets")
	for _, tc := range []struct {
		name string
		// make is what the daemon left on the volume: a clone of a repository, or an issue's
		// workspace with no clone beside it.
		make func(t *testing.T, located workspace.Workspace)
		// names is what the refusal must name beyond the pane user and the chown.
		names func(located workspace.Workspace) string
	}{
		{
			name:  "a shared clone the daemon owns",
			make:  func(t *testing.T, located workspace.Workspace) { makeDir(t, filepath.Join(located.Clone, ".git")) },
			names: func(located workspace.Workspace) string { return located.Clone },
		},
		{
			name:  "a workspace the daemon owns",
			make:  func(t *testing.T, located workspace.Workspace) { makeDir(t, located.Dir) },
			names: func(located workspace.Workspace) string { return located.Dir },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := testConfig(t)
			located, err := workspace.Location(cfg.StateDir, repo, "WIDGETS-7")
			if err != nil {
				t.Fatal(err)
			}
			tc.make(t, located)

			// The pane user of a deployment that set runtime.tmux.pane_user after this daemon had
			// provisioned: another uid than the one that owns what is on the volume, which here is
			// the test process's own.
			account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"}
			o := bootEnviron(cfg, fakeRuntime(fake.NewRuntime(), &built{}))
			o.paneAccount = account
			_, err = prepare(cfg, quietLogger(), o)
			if err == nil {
				t.Fatal("the boot took a state directory whose clones and workspaces belong to another user than the pane user")
			}
			for _, want := range []string{
				"runtime.tmux.pane_user is legion-pane",
				tc.names(located),
				"chown -R legion-pane: " + workspace.CloneRoot(cfg.StateDir) + " " + filepath.Join(cfg.StateDir, "workspaces"),
			} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("the refusal is %q, and it does not name %q", err, want)
				}
			}
			// Nothing was walked and nothing re-owned: what the daemon found it left exactly as
			// it was.
			info, statErr := os.Stat(tc.names(located))
			if statErr != nil {
				t.Fatalf("the refusal removed %s: %v", tc.names(located), statErr)
			}
			if mode := info.Mode().Perm(); mode != 0o750 {
				t.Errorf("%s is %04o after the refusal, want the 0750 it was made with", tc.names(located), mode)
			}

			// The same volume, with no pane user: every clone is the daemon's own, and the boot
			// says nothing of it.
			none := bootEnviron(cfg, fakeRuntime(fake.NewRuntime(), &built{}))
			if _, err := prepare(cfg, quietLogger(), none); err != nil {
				t.Errorf("a boot with no pane user refused the daemon's own clones: %v", err)
			}
		})
	}
}

// makeDir makes dir and the directories above it, owned by this process, as a daemon that
// provisioned before the pane user was set left them.
func makeDir(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
}
