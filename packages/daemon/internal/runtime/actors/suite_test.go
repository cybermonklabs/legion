//go:build actors_runtime_suite

package actors

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/rolestart"
	"github.com/sjawhar/legion/daemon/internal/runtime/runtimetest"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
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

func suiteFixture(t *testing.T, _ runtime.Backend) runtimetest.Fixture {
	g := newRig(t)
	return runtimetest.Fixture{
		Runtime:   g.r,
		StopGrace: testStopGrace,
		Spec: func(role claim.Role, generation uint64) runtime.SpawnSpec {
			return g.spec(testIssue, role, generation)
		},
		AwaitStarted: func(spec runtime.SpawnSpec, _ runtime.Locator) runtime.Backend {
			start := testwait.Until(t, "the launcher start of "+string(spec.Claim), func() (shimwire.LauncherStart, bool) {
				return g.launcherStart(spec.Claim, spec.Generation)
			})
			return startedHarness(t, g, spec, start)
		},
	}
}

func startedHarness(t *testing.T, g *rig, spec runtime.SpawnSpec, start shimwire.LauncherStart) runtime.Backend {
	t.Helper()
	split := slices.Index(start.Argv, "--")
	if split < 0 {
		t.Fatalf("the launcher start of %s has no agent command: %q", spec.Claim, start.Argv)
	}
	agent := start.Argv[split+1:]
	slot, ok := spec.Claim.Slot()
	if !ok {
		t.Fatalf("claim %s names no agent slot", spec.Claim)
	}
	claude := slices.Contains(agent, rolestart.ClaudeCodeBinary(launcher.RoleStateHome(string(slot)), spec.Generation))
	omp := slices.Contains(agent, g.agent) && slices.Contains(agent, "rpc")
	switch {
	case claude && !omp:
		return runtime.BackendClaude
	case omp && !claude:
		return runtime.BackendOmp
	}
	t.Fatalf("the launcher start of %s runs neither harness alone: %q", spec.Claim, agent)
	return ""
}
