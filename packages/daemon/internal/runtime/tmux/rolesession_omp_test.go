package tmux

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/podsafety"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestOhMyPiStartsWithBarePaneVariables(t *testing.T) {
	t.Parallel()
	omp := testbin.OMP(t)
	dir := testbin.OMPDirForChild(t)
	home := filepath.Join(dir, "home")
	testbin.OMPHome(t, omp, home)
	variables, err := PaneVariables(testSpec(), PaneInputs{StateDir: dir, Workspace: dir}, nil)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(testwait.Context(t), omp, "config", "get", "eval.autoBackground.enabled", "--json")
	cmd.Dir = dir
	cmd.Env = append(testbin.OMPEnviron(home), variables...)
	cmd.Env = append(cmd.Env, "TMPDIR="+dir)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	raw, err := cmd.Output()
	if err != nil {
		t.Fatalf("omp config get with bare PaneVariables: %v\n%s%s", err, raw, stderr.String())
	}
	var result struct{ Value *bool }
	if err := json.Unmarshal(raw, &result); err != nil || result.Value == nil {
		t.Fatalf("omp config get printed %q (%v), want a boolean setting", raw, err)
	}
	if got, set := pairValue(variables, "PI_CONFIG_FILES"); !set || got != "" {
		t.Errorf("bare PaneVariables gives PI_CONFIG_FILES=%q (set %t), want an empty list", got, set)
	}
}

//nolint:paralleltest // testbin.OMPDir sets the process TMPDIR for the fixture.
func TestPaneLaunchSettingsReachOhMyPiThroughTheWorkerShim(t *testing.T) {
	for _, tc := range []struct {
		role claim.Role
		want bool
	}{
		{claim.RoleImplementer, true},
		{claim.RoleArchitect, true},
		{claim.RoleController, false},
	} {
		t.Run(string(tc.role), func(t *testing.T) {
			probe := testbin.NewOMPSettingsProbe(t, standinLegionRunfile, podsafety.ScratchVariables...)
			configured := []string{probe.Operator, probe.Role}
			armFile := filepath.Join(probe.Dir, "arm.yml")
			if err := os.WriteFile(armFile, []byte(`eval:
  autoBackground:
    enabled: false
bash:
  autoBackground:
    enabled: false
`), 0o600); err != nil {
				t.Fatal(err)
			}
			arm := runtime.Variant{Experiment: "tool-settings", Name: "foreground", ConfigFiles: []string{armFile}}
			tmuxPath := filepath.Join(probe.Dir, "tmux")
			if err := os.WriteFile(tmuxPath, []byte("#!/bin/sh\ntest \"$1\" = set-option\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			f := newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
				o.TmuxPath = tmuxPath
				o.StreamAddress = probe.Addr
				o.Executable = func() (string, error) { return probe.Legion, nil }
				o.Launchers = ompOnly(probe.Script)
				o.PiConfigFiles = []string{probe.Operator}
				o.RoleConfigFiles = map[claim.Role][]string{tc.role: {probe.Role}}
				o.ExperimentVariants = []runtime.Variant{arm}
			})
			var spec runtime.SpawnSpec
			if tc.role == claim.RoleController {
				spec = controllerSpec(t, "omp")
			} else {
				spec = f.spec(t, tc.role)
				spec.Variants = []runtime.Variant{arm}
				configured = append(configured, armFile)
			}
			_, env := newWindow(t, f, spec)
			argv := []string{"/bin/sh", "-c", f.paneCommand(t)}
			t.Run("launch", func(t *testing.T) { probe.Check(t, argv, env, tc.want, true, configured...) })
			t.Run("without runtime overlay", func(t *testing.T) {
				probe.Check(t, argv, probe.WithoutRuntimeOverlay(env, configured...), false, !tc.want, configured...)
			})
		})
	}
}

func TestPaneLaunchedWorkerRoutesPathGhThroughItsGitHubSession(t *testing.T) {
	t.Parallel()
	probe := testbin.NewGitHubLaunchProbe(t, testbin.BuiltLegion(t, standinLegionRunfile))
	gh := testbin.GH(t)
	tmuxPath := filepath.Join(probe.Dir, "tmux")
	if err := os.WriteFile(tmuxPath, []byte("#!/bin/sh\ntest \"$1\" = set-option\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	f := newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
		o.TmuxPath, o.StreamAddress, o.GH = tmuxPath, probe.Addr, gh
		o.PaneEnv = map[string]string{"PATH": workerbin.Path("/usr/bin:/bin", o.StateDir)}
		o.Executable = func() (string, error) { return probe.Legion, nil }
		o.Launchers = ompOnly(probe.Script)
		o.GitHubSession = &GitHubSession{BrokerURL: testbin.GitHubLaunchBroker, Binary: probe.AgentSecrets}
	})
	if err := workerbin.Install(f.stateDir, probe.Legion, f.paneLaunchPath(), paneuser.Modes{}); err != nil {
		t.Fatal(err)
	}
	spec := f.spec(t, claim.RoleTester)
	_, env := newWindow(t, f, spec)
	var launch shimwire.TmuxGitHubLaunch
	path := runtime.SecretFilePath(f.stateDir, runtime.ClaimFile(spec.Claim, runtime.GitHubLaunchFile))
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &launch); err != nil {
		t.Fatal(err)
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(launch.Key))
	probe.Check(t, []string{"/bin/sh", "-c", f.paneCommand(t)}, env, spec.BootToken, digest, shimwire.GitHubCipherLaunchFile)
}

func TestGitHubLaunchHelper(t *testing.T) {
	t.Parallel()
	testbin.GitHubLaunchHelper()
}
