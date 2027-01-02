package tmux

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
)

func TestThePathOfAPaneIsInItsCommandAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		paneEnv func(launcher string) map[string]string
		environ func(launcher string) []string
		path    func(f *fakeServerRuntime, launcher string) string
	}{
		{
			name: "pane_env's PATH",
			paneEnv: func(launcher string) map[string]string {
				return map[string]string{"PATH": launcher + ":/opt/toolchain/bin:/usr/bin"}
			},
			path: func(_ *fakeServerRuntime, launcher string) string { return launcher + ":/opt/toolchain/bin:/usr/bin" },
		},
		{
			name: "the daemon's own",
			path: func(f *fakeServerRuntime, launcher string) string { return launcher + ":" + f.paneEnv["PATH"] },
		},
		{
			name: "pane_env's PATH that names the launcher directory again, which leads once",
			paneEnv: func(launcher string) map[string]string {
				return map[string]string{"PATH": launcher + ":/opt/toolchain/bin:" + launcher + ":/usr/bin"}
			},
			path: func(_ *fakeServerRuntime, launcher string) string { return launcher + ":/opt/toolchain/bin:/usr/bin" },
		},
		{
			name: "the daemon's own PATH led by the launcher directory, which leads once",
			environ: func(launcher string) []string {
				return []string{"PATH=" + launcher + ":/opt/go/bin:/usr/bin"}
			},
			path: func(_ *fakeServerRuntime, launcher string) string { return launcher + ":/opt/go/bin:/usr/bin" },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stateDir := t.TempDir()
			launcher := workerbin.LauncherDir(stateDir)
			f := newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
				o.StateDir = stateDir
				if tc.paneEnv != nil {
					o.PaneEnv = tc.paneEnv(launcher)
				}
				if tc.environ != nil {
					o.Environ = tc.environ(launcher)
				}
			})
			spec := f.spec(t, claim.RoleTester)
			if _, err := f.Spawn(context.Background(), spec); err != nil {
				t.Fatalf("Spawn: %v", err)
			}
			command, path := f.paneCommand(t), tc.path(f, launcher)
			if want := "export PATH=" + shellprefix.Word(path) + " && "; !strings.Contains(command, want) {
				t.Errorf("the pane's command = %q, want %q in it", command, want)
			}
			for _, pair := range f.pairs(t) {
				if strings.HasPrefix(pair, "PATH=") {
					t.Errorf("PATH rode a -e pair: %q", pair)
				}
			}
		})
	}
}
