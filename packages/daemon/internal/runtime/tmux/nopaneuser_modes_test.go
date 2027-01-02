package tmux

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

//nolint:paralleltest // it sets the process umask, which every file and directory made beside it would take.
func TestWithNoPaneUserEachDirectoryKeepsTheModeItsWriterAlwaysLeft(t *testing.T) {
	previous := syscall.Umask(0o022)
	t.Cleanup(func() { syscall.Umask(previous) })
	var modes paneuser.Modes
	spec := testSpec()
	claudeSpec := testSpec()
	claudeSpec.Backend = runtime.BackendClaude
	controller := testSpec()
	controller.Role = claim.RoleController
	ompSpec := testSpec()
	ompSpec.Backend, ompSpec.AgentProgram = runtime.BackendOmp, shimwire.AgentProgramOhMyPi
	orderOhMyPi := func(_ *testing.T, stateDir string) error {
		if err := os.MkdirAll(stateDir, 0o700); err != nil {
			return err
		}
		_, err := ompLauncher{invocation: "/opt/omp/bin/omp", file: "/opt/omp/bin/omp"}.agentRun(ompSpec, Host{StateDir: stateDir, Modes: modes}, paneRun{promptFile: filepath.Join(stateDir, "role.md")})
		return err
	}
	launchClaude := func(_ *testing.T, stateDir string) error {
		if err := os.MkdirAll(stateDir, 0o700); err != nil {
			return err
		}
		_, err := claudeLauncher{launch: testClaude}.agentRun(claudeSpec, Host{StateDir: stateDir, Modes: modes}, paneRun{promptFile: filepath.Join(stateDir, "role.md")})
		return err
	}
	workIn := func(spec runtime.SpawnSpec) func(*testing.T, string) error {
		return func(_ *testing.T, stateDir string) error {
			_, err := (&Runtime{stateDir: stateDir}).workspaceDir(spec)
			return err
		}
	}
	for _, row := range []struct {
		name     string
		dir      func(stateDir string) string
		make     func(t *testing.T, stateDir string) error
		standing uint32
	}{
		{
			name: "the state directory",
			dir:  func(stateDir string) string { return stateDir },
			make: func(_ *testing.T, stateDir string) error {
				return paneuser.PrepareStateDir(stateDir, modes, StateDirLayout(stateDir), quietLog())
			},
			standing: 0o755,
		},
		{
			name: "secrets",
			dir:  runtime.SecretsDir,
			make: func(_ *testing.T, stateDir string) error {
				return runtime.WriteSecretFiles(stateDir, []runtime.SecretFile{{Variable: "ENVOY_TOKEN", Path: runtime.SecretFilePath(stateDir, "envoy-token"), Value: "envoy-secret"}}, modes)
			},
			standing: 0o700,
		},
		{
			name: "secrets/provider-env",
			dir:  config.ProviderEnvDir,
			make: func(t *testing.T, stateDir string) error {
				key := filepath.Join(t.TempDir(), "LEDGER_ENDPOINT")
				if err := os.WriteFile(key, []byte("https://ledger.example\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				_, err := config.MaterializeProviderKeys([]config.ProviderKey{{Env: "LEDGER_ENDPOINT", File: key}}, stateDir, nil, modes, quietLog())
				return err
			},
			standing: 0o700,
		},
		{
			name: "secrets/<claim>-gh",
			dir:  func(stateDir string) string { return runtime.GHConfigDir(stateDir, spec.Claim) },
			make: func(_ *testing.T, stateDir string) error {
				return ghconfig.EmptyBundle(runtime.GHConfigDir(stateDir, spec.Claim), modes)
			},
			standing: 0o700,
		},
		{
			name: "secrets/<claim>-gh/<owner>",
			dir:  func(stateDir string) string { return ghconfig.Dir(runtime.GHConfigDir(stateDir, spec.Claim), "acme") },
			make: func(_ *testing.T, stateDir string) error {
				dir := ghconfig.Dir(runtime.GHConfigDir(stateDir, spec.Claim), "acme")
				_, err := ghconfig.Write(dir, ghconfig.Render("ghs_token", "legion-test", time.Now().Add(time.Hour)), modes)
				return err
			},
			standing: 0o700,
		},
		{
			name: "bin",
			dir:  workerbin.LauncherDir,
			make: func(_ *testing.T, stateDir string) error {
				return workerbin.Install(stateDir, "/opt/legion/legion", "", modes)
			},
			standing: 0o700,
		},
		{name: "claude", dir: ClaudeConfigRoot, make: launchClaude, standing: 0o755},
		{
			name:     "claude/<claim>",
			dir:      func(stateDir string) string { return ClaudeConfigDir(stateDir, claudeSpec.Claim) },
			make:     launchClaude,
			standing: 0o755,
		},
		{name: "agents", dir: agentStateRoot, make: orderOhMyPi, standing: 0o755},
		{
			name:     "agents/<claim>",
			dir:      func(stateDir string) string { return filepath.Join(agentStateRoot(stateDir), string(ompSpec.Claim)) },
			make:     orderOhMyPi,
			standing: 0o755,
		},
		{
			name:     "controller",
			dir:      func(stateDir string) string { return filepath.Join(stateDir, controllerWindow) },
			make:     workIn(controller),
			standing: 0o755,
		},
		{
			name: "workspaces/<issue>, with no repository",
			dir: func(stateDir string) string {
				return filepath.Join(workspace.WorkspaceRoot(stateDir), spec.Issue)
			},
			make:     workIn(spec),
			standing: 0o755,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, stood := range []struct {
				name   string
				before uint32
				want   uint32
			}{
				{name: "standing at 0755", before: 0o755, want: row.standing},
				{name: "made fresh", want: 0o700},
			} {
				t.Run(stood.name, func(t *testing.T) {
					stateDir := filepath.Join(t.TempDir(), "state")
					dir := row.dir(stateDir)
					if stood.before != 0 {
						if err := os.MkdirAll(dir, os.FileMode(stood.before)); err != nil {
							t.Fatal(err)
						}
						if err := os.Chmod(dir, os.FileMode(stood.before)); err != nil {
							t.Fatal(err)
						}
					}
					if err := row.make(t, stateDir); err != nil {
						t.Fatalf("make %s with no pane user: %v", dir, err)
					}
					info, err := os.Stat(dir)
					if err != nil {
						t.Fatal(err)
					}
					if mode := uint32(info.Sys().(*syscall.Stat_t).Mode) & 0o7777; mode != stood.want {
						t.Errorf("with no pane user, %s is %04o after its writer ran, want %04o", dir, mode, stood.want)
					}
				})
			}
		})
	}
}
