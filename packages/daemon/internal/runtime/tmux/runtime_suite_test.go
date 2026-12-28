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

// The suite's tests stay together in this order: the target's shards deal tests by their place in
// the binary's list, so its six shards give each of them a shard, and a deadline, of its own.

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
	r := newRig(t, func(o *Options) {
		o.Clock = clock.Real()
		if backend == runtime.BackendClaude {
			o.Launchers[backend] = standinClaudeLauncher(t)
		}
	})
	return runtimetest.Fixture{
		Runtime:   r.rt,
		StopGrace: r.rt.stopGrace,
		Spec: func(role claim.Role, generation uint64) runtime.SpawnSpec {
			spec := r.spec("LEGION-6", "LEGION-6", role)
			spec.Generation = generation
			r.daemon.mu.Lock()
			boot := r.daemon.claims[spec.BootToken]
			boot.generation = generation
			r.daemon.claims[spec.BootToken] = boot
			r.daemon.mu.Unlock()
			return spec
		},
		AwaitStarted: func(spec runtime.SpawnSpec, loc runtime.Locator) runtime.Backend {
			pane := panePid(t, loc)
			pidFile := standinClaudePIDFile(r.workspace(spec.Issue), spec)
			return testwait.Until(t, "an agent of "+string(spec.Claim)+" to start", func() (runtime.Backend, bool) {
				if _, ok := readStandinClaudePID(pane, pidFile); ok {
					return runtime.BackendClaude, true
				}
				if _, ok := r.daemon.readyRegistration(spec.BootToken); ok {
					return runtime.BackendOmp, true
				}
				return "", false
			})
		},
	}
}
