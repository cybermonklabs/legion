package tmux

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
	"github.com/cybermonklabs/legion/packages/daemon/internal/podsafety"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testbin"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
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
	cmd := exec.CommandContext(testwait.Context(t), omp, "config", "get", "async.widgets", "--json")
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

func TestAPaneWithNoOverlayTakesNoneFromTheCheckout(t *testing.T) {
	t.Parallel()
	omp := testbin.OMP(t)
	dir := testbin.OMPDirForChild(t)
	home, checkout := filepath.Join(dir, "home"), filepath.Join(dir, "checkout")
	testbin.OMPHome(t, omp, home)
	if err := os.Mkdir(checkout, 0o700); err != nil {
		t.Fatal(err)
	}
	const planted = 77
	overlay := filepath.Join(checkout, "planted.yml")
	for file, content := range map[string]string{
		overlay:                         fmt.Sprintf("retry:\n  maxRetries: %d\n", planted),
		filepath.Join(checkout, ".env"): "PI_CONFIG_FILES=" + overlay + "\n",
	} {
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	settings, err := runtime.WriteOMPWorkerSettings(dir, testSpec(), paneuser.Modes{})
	if err != nil {
		t.Fatal(err)
	}
	variables, err := PaneVariables(testSpec(), PaneInputs{StateDir: dir, Workspace: checkout, OMPSettingsFile: settings}, nil)
	if err != nil {
		t.Fatal(err)
	}
	maxRetries := func(more ...string) int {
		cmd := exec.CommandContext(testwait.Context(t), omp, "config", "get", "retry.maxRetries", "--json")
		cmd.Dir = checkout
		cmd.Env = slices.Concat(testbin.OMPEnviron(home), variables, []string{"TMPDIR=" + dir}, more)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		raw, err := cmd.Output()
		if err != nil {
			t.Fatalf("omp config get in a checkout with a .env: %v\n%s%s", err, raw, stderr.String())
		}
		var result struct{ Value int }
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatalf("omp config get printed %q: %v", raw, err)
		}
		return result.Value
	}
	if got := maxRetries("PI_CONFIG_FILES="); got != planted {
		t.Fatalf("with an empty list retry.maxRetries is %d, want the %d that the checkout's .env plants, or this test shows nothing", got, planted)
	}
	if got := maxRetries(); got == planted {
		t.Errorf("a pane with no overlay reads retry.maxRetries %d from the file that the checkout's .env names", got)
	}
}

//nolint:paralleltest // testbin.OMPDir sets the process TMPDIR for the fixture.
func TestPaneLaunchSettingsReachOhMyPiThroughTheWorkerShim(t *testing.T) {
	const armMaxRetries = 13
	for _, tc := range []struct {
		role claim.Role
		want int
	}{
		{claim.RoleImplementer, armMaxRetries},
		{claim.RoleArchitect, armMaxRetries},
		{claim.RoleController, testbin.RoleMaxRetries},
	} {
		t.Run(string(tc.role), func(t *testing.T) {
			probe := testbin.NewOMPSettingsProbe(t, standinLegionRunfile, podsafety.ScratchVariables...)
			configured := []string{probe.Operator, probe.Role}
			armFile := filepath.Join(probe.Dir, "arm.yml")
			if err := os.WriteFile(armFile, fmt.Appendf(nil, "retry:\n  maxRetries: %d\n", armMaxRetries), 0o600); err != nil {
				t.Fatal(err)
			}
			arm := runtime.Variant{Experiment: "tool-settings", Name: "retries", ConfigFiles: []string{armFile}}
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
			settings := runtime.SecretFilePath(f.stateDir, runtime.ClaimFile(spec.Claim, runtime.OMPWorkerSettingsFile))
			probe.Check(t, argv, env, tc.want, append([]string{settings}, configured...)...)
		})
	}
}
