package daemon

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

func TestABootAndTheCheckPassWhatAPaneLeftWhereTheBootMakesItsStateDir(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		path func(stateDir string) string
	}{
		{"panes/credentials", paneuser.CredentialsDir},
		{"repos/github.com", workspace.CloneRoot},
	} {
		for _, tc := range []struct {
			name  string
			stood string
			leave func(t *testing.T, path string)
		}{
			{name: "a symlink", stood: "stood=symlink", leave: func(t *testing.T, path string) {
				t.Helper()
				if err := os.Symlink(t.TempDir(), path); err != nil {
					t.Fatal(err)
				}
			}},
			{name: "a file", stood: "stood=file", leave: func(t *testing.T, path string) {
				t.Helper()
				if err := os.WriteFile(path, []byte("what the pane wrote"), 0o600); err != nil {
					t.Fatal(err)
				}
			}},
		} {
			t.Run(row.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: "/var/lib/legion-pane"}
				cfg, panes := standInPaneUser(testConfig(t), account, &paneUserSwitch{})
				o := bootEnviron(cfg, fakeRuntime(fake.NewRuntime(), &built{}))
				o.paneUser = panes
				if _, err := prepare(cfg, quietLogger(), o); err != nil {
					t.Fatalf("the first boot under the pane user: %v", err)
				}
				left := row.path(cfg.StateDir)
				if err := os.Remove(left); err != nil {
					t.Fatalf("remove %s as the pane user may: %v", left, err)
				}
				tc.leave(t, left)

				if _, _, err := checkStartWith(cfg, tmuxCheckEnviron(cfg.StateDir, nil), checkGetenv(t), *panes, ""); err != nil {
					t.Errorf("legion config check refused what a pane left at %s: %v", left, err)
				}
				var logged syncBuffer
				if _, err := prepare(cfg, slog.New(slog.NewTextHandler(&logged, nil)), o); err != nil {
					t.Fatalf("the boot refused what a pane left at %s: %v; a pane cannot stop a boot", left, err)
				}

				if info, err := os.Lstat(left); err != nil || !info.IsDir() {
					t.Errorf("%s is %v (%v) after the boot, want the daemon's own directory", left, info, err)
				}
				asides, err := filepath.Glob(left + ".pane-*")
				if err != nil || len(asides) != 1 {
					t.Fatalf("beside %s stand %q (%v), want the one entry the pane left, renamed aside", left, asides, err)
				}
				named := logLinesNaming(logged.String(), "aside", asides[0])
				if len(named) != 1 || !strings.Contains(named[0], " path="+left+" ") || !strings.Contains(named[0], tc.stood) {
					t.Errorf("the boot's lines naming %s are %q, want one naming %s and %q; the log reads:\n%s", asides[0], named, left, tc.stood, logged.String())
				}
			})
		}
	}
}
