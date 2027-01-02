//go:build tmux_runtime_suite

package tmux

import (
	"os/exec"
	"testing"

	"github.com/sjawhar/envoy/clock"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/runtimetest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestRuntimeSuiteOmp(t *testing.T) {
	t.Parallel()
	runtimetest.Run(t, suiteFixture, runtime.BackendOmp)
}

func TestRuntimeSuiteClaude(t *testing.T) {
	t.Parallel()
	runtimetest.Run(t, suiteFixture, runtime.BackendClaude)
}

func TestRuntimeSuiteControlUnfenced(t *testing.T) {
	t.Parallel()
	runtimetest.Control(t, suiteFixture, runtimetest.Unfenced)
}

func TestRuntimeSuiteControlStaleStop(t *testing.T) {
	t.Parallel()
	runtimetest.Control(t, suiteFixture, runtimetest.StaleStop)
}

func TestRuntimeSuiteControlStaleReport(t *testing.T) {
	t.Parallel()
	runtimetest.Control(t, suiteFixture, runtimetest.StaleReport)
}

func TestRuntimeSuiteControlWrongHarness(t *testing.T) {
	t.Parallel()
	runtimetest.Control(t, suiteFixture, runtimetest.WrongHarness)
}

func suiteFixture(t *testing.T, backend runtime.Backend) runtimetest.Fixture {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Fatalf("the runtime suite needs a real tmux: %v", err)
	}
	backends := []runtime.Backend{runtime.BackendOmp, runtime.BackendClaude}
	r := newRig(t, func(o *Options) {
		o.Clock, o.Launchers = clock.Real(), map[runtime.Backend]Launcher{}
		for _, backend := range backends {
			o.Launchers[backend] = standinLauncher(t, backend)
		}
	})
	return runtimetest.Fixture{
		Runtime:   r.rt,
		StopGrace: r.rt.stopGrace,
		Spec: func(role claim.Role, generation uint64) runtime.SpawnSpec {
			spec := r.ofGeneration(r.spec("LEGION-6", "LEGION-6", role), generation)
			spec.Backend, spec.AgentProgram = backend, runtime.Backends[backend].AgentProgram
			return spec
		},
		AwaitStarted: func(spec runtime.SpawnSpec, loc runtime.Locator) runtime.Backend {
			pane := panePid(t, loc)
			return testwait.Until(t, "an agent of "+string(spec.Claim)+" to start", func() (runtime.Backend, bool) {
				for _, backend := range backends {
					if _, ok := readStandinPID(pane, standinPIDFile(r.workspace(spec.Issue), backend, spec)); ok {
						return backend, true
					}
				}
				return "", false
			})
		},
	}
}
