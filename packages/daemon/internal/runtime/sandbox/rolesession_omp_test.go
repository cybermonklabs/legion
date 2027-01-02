package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testbin"
)

//nolint:paralleltest // testbin.OMPDir sets the process TMPDIR for the fixture.
func TestPodLaunchSettingsReachOhMyPi(t *testing.T) {
	for _, tc := range []struct {
		name string
		spec func(*testing.T) runtime.SpawnSpec
		kept bool
	}{
		{"worker", workerSpec, false},
		{"kept worker", workerSpec, true},
		{"root architect", rootSpec, false},
		{"controller", controllerSpec, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe := testbin.NewOMPSettingsProbe(t)
			spec := tc.spec(t)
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
			for name, content := range start.Files {
				file := filepath.Join(mounted, name)
				if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			env := slices.Clone(start.Env)
			for i, entry := range env {
				env[i] = strings.ReplaceAll(entry, generationDir(start.Generation)+"/", mounted+"/")
			}
			probe.Run(t, env)
			probe.Check(t, testbin.RoleMaxRetries, filepath.Join(mounted, runtime.OMPWorkerSettingsFile), probe.Operator, probe.Role)
		})
	}
}
