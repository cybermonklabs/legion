package daemon

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

func TestTheEarlierCloneReadPassesEachEntryAPaneLeftOfItsOwn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		root func(stateDir string) string
	}{
		{"repos/github.com", workspace.CloneRoot},
		{"workspaces", workspace.WorkspaceRoot},
	} {
		for _, tc := range []struct {
			name   string
			leave  func(t *testing.T, root string) string
			logged bool
		}{
			{name: "a file", logged: true, leave: func(t *testing.T, root string) string {
				t.Helper()
				left := filepath.Join(root, "notes")
				if err := os.WriteFile(left, []byte("what the pane wrote"), 0o600); err != nil {
					t.Fatal(err)
				}
				return left
			}},
			{name: "a directory of the pane user's", leave: func(t *testing.T, root string) string {
				t.Helper()
				left := filepath.Join(root, "nothing")
				makeDir(t, left)
				return left
			}},
			{name: "an empty .git", leave: func(t *testing.T, root string) string {
				t.Helper()
				left := filepath.Join(root, "junk")
				makeDir(t, filepath.Join(left, ".git"))
				return left
			}},
			{name: "a name that is no repository's", leave: func(t *testing.T, root string) string {
				t.Helper()
				left := filepath.Join(root, "x.git")
				makeDir(t, filepath.Join(left, ".git"))
				return left
			}},
		} {
			t.Run(row.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				account := paneuser.Account{Name: "legion-pane", UID: os.Getuid(), GID: os.Getgid(), Home: "/var/lib/legion-pane"}
				cfg, panes := standInPaneUser(testConfig(t), account, &paneUserSwitch{})
				o := bootEnviron(cfg, fakeRuntime(fake.NewRuntime(), &built{}))
				o.paneUser = panes
				if _, err := prepare(cfg, quietLogger(), o); err != nil {
					t.Fatalf("the first boot under the pane user: %v", err)
				}
				left := tc.leave(t, row.root(cfg.StateDir))
				before := standing(t, left)

				if _, _, err := checkStartWith(cfg, tmuxCheckEnviron(cfg.StateDir, nil), checkGetenv(t), *panes, ""); err != nil {
					t.Errorf("legion config check refused what a pane left at %s: %v", left, err)
				}
				var logged syncBuffer
				if _, err := prepare(cfg, slog.New(slog.NewTextHandler(&logged, nil)), o); err != nil {
					t.Fatalf("the boot refused what a pane left at %s: %v", left, err)
				}

				if after := standing(t, left); after != before {
					t.Errorf("%s was %+v before the boot and is %+v after it", left, before, after)
				}
				want := 0
				if tc.logged {
					want = 1
				}
				if named := logLinesNaming(logged.String(), "path", left); len(named) != want {
					t.Errorf("the boot named %s in %d lines, want %d; the log reads:\n%s", left, len(named), want, logged.String())
				}
			})
		}
	}
}
