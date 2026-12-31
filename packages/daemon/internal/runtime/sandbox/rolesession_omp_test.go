package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/podsafety"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testbin"
)

//nolint:paralleltest // testbin.OMPDir sets the process TMPDIR for the fixture.
func TestPodLaunchSettingsReachOhMyPiThroughTheWorkerShim(t *testing.T) {
	for _, tc := range []struct {
		name string
		spec func(*testing.T) runtime.SpawnSpec
		want bool
		kept bool
	}{
		{"worker", workerSpec, true, false},
		{"kept worker", workerSpec, true, true},
		{"root architect", rootSpec, true, false},
		{"controller", controllerSpec, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe := testbin.NewOMPSettingsProbe(t, "LEGION_TEST_SANDBOX_LEGION", podsafety.ScratchVariables...)
			spec := tc.spec(t)
			if tc.want {
				if err := os.WriteFile(probe.Role, []byte("eval:\n  autoBackground:\n    enabled: false\nbash:\n  autoBackground:\n    enabled: false\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			g := newRig(t, nil, withOptions(func(o *Options) {
				o.Pod.Env = map[string]string{"PI_CONFIG_FILES": probe.Operator}
				o.RoleConfigFiles = map[claim.Role][]string{spec.Role: {probe.Role}}
			}))
			loc := g.spawn(spec)
			if tc.kept {
				next := resumeTester(t, g, g.r, loc)
				if next.Sandbox.PodUID != loc.Sandbox.PodUID || next.Sandbox.Generation != 2 {
					t.Fatalf("resume changed pod %s to %s at generation %d, want the same pod at generation 2",
						loc.Sandbox.PodUID, next.Sandbox.PodUID, next.Sandbox.Generation)
				}
			}
			start := lastStart(t, g, spec.Claim)
			mounted := filepath.Join(probe.Dir, "generation")
			if err := os.Mkdir(mounted, 0o700); err != nil {
				t.Fatal(err)
			}
			for name, content := range start.Files {
				if err := os.WriteFile(filepath.Join(mounted, name), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			from := generationDir(start.Generation) + "/"
			env := slices.Clone(start.Env)
			for i, entry := range env {
				env[i] = strings.ReplaceAll(entry, from, mounted+"/")
			}
			env = append(env, "LEGION_WORKSPACE="+probe.Dir)
			at := slices.Index(start.Argv, "--")
			if at < 2 || start.Argv[1] != "worker-shim" {
				t.Fatalf("the pod launch does not run worker-shim: %q", start.Argv)
			}
			argv := slices.Clone(start.Argv[:at])
			connect := slices.Index(argv, "--connect")
			if connect < 0 || connect+1 == len(argv) {
				t.Fatalf("the pod shim names no daemon endpoint: %q", argv)
			}
			argv[0], argv[connect+1] = probe.Legion, probe.Addr
			provider := slices.Index(argv, "--provider-env-dir")
			if provider < 0 || provider+1 == len(argv) {
				t.Fatalf("the pod shim names no provider directory: %q", argv)
			}
			providerDir := filepath.Join(probe.Dir, "providers")
			if err := os.Mkdir(providerDir, 0o700); err != nil {
				t.Fatal(err)
			}
			argv[provider+1] = providerDir
			for i, arg := range argv {
				argv[i] = strings.ReplaceAll(arg, from, mounted+"/")
			}
			argv = append(argv, "--", probe.Script)
			configured := []string{probe.Operator, probe.Role}
			t.Run("launch", func(t *testing.T) { probe.Check(t, argv, env, tc.want, true, configured...) })
			t.Run("without runtime overlay", func(t *testing.T) {
				probe.Check(t, argv, probe.WithoutRuntimeOverlay(env, configured...), false, !tc.want, configured...)
			})
		})
	}
}
