package daemon

import (
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/logtest"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// A pane cannot stop a boot with what it leaves where the boot makes a directory of its own
// inside a directory the pane user writes, and `legion config check` passes the same state
// directory. The pane user writes `<state_dir>/panes` and `<state_dir>/repos`, so it may take away
// `panes/credentials` or `repos/github.com` and leave a symlink or a file of its own there. The
// boot renames the entry aside with one line naming both paths and makes its own directory
// (paneuser.PrepareStateDir); the check, which writes nothing, reads that name only where it looks
// for an earlier daemon's clone, and passes it. paneuser's own rows hold the boot to a directory
// of the pane user's there, and to an entry a pane puts back while the boot makes its directory.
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

				if _, _, err := checkStartWith(cfg, tmuxCheckEnviron(cfg.StateDir, nil), checkGetenv(t), *panes); err != nil {
					t.Errorf("legion config check refused what a pane left at %s: %v", left, err)
				}
				var logged logtest.Buffer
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
