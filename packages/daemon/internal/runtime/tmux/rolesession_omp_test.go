package tmux

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/podsafety"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testbin"
)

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
			t.Run("launch", func(t *testing.T) { probe.Check(t, argv, env, tc.want, !tc.want, configured...) })
			t.Run("without runtime overlay", func(t *testing.T) {
				probe.Check(t, argv, probe.WithoutRuntimeOverlay(env, configured...), false, !tc.want, configured...)
			})
		})
	}
}
