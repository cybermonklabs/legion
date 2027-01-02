//go:build actors_runtime_suite

package actors

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/actorrequests"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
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

// The runtime stops generation 1 of the tester before it starts generation 2 (relaunch). Control:
// a role launcher whose stop leaves generation 1 running refuses the start of generation 2, and
// the lifecycle fails at that spawn.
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

// The lifecycle suspends and resumes the replacement's actor through the runtime's operator
// route. Control: a suspend that does nothing leaves Agent Substrate's actor RUNNING, and the
// lifecycle fails with "did not suspend".
func TestRuntimeSuiteControlNoSuspend(t *testing.T) {
	t.Parallel()
	runtimetest.Control(t, suiteFixture, runtimetest.NoSuspend)
}

func suiteFixture(t *testing.T, _ runtime.Backend) runtimetest.Fixture {
	g := newRig(t)
	// A suspended actor keeps its processes: after the resume, each role launcher tells the
	// generation it runs on its new link.
	g.keepChildren.Store(true)
	operate := func(ctx context.Context, op actorrequests.Op, loc runtime.Locator) error {
		_, err := g.r.Serve(ctx, op, loc.Actor.Atespace, loc.Actor.UID, nil)
		return err
	}
	return runtimetest.Fixture{
		Runtime:   g.r,
		StopGrace: testStopGrace,
		// Each role launcher runs one generation at a time, as a real launcher does, and the
		// runtime stops the running generation before it starts the next.
		ReplacesLive: true,
		Spec: func(role claim.Role, generation uint64) runtime.SpawnSpec {
			return g.spec(testIssue, role, generation)
		},
		AwaitStarted: func(spec runtime.SpawnSpec, _ runtime.Locator) runtime.Backend {
			start := testwait.Until(t, "the launcher start of "+string(spec.Claim), func() (shimwire.LauncherStart, bool) {
				return g.launcherStart(spec.Claim, spec.Generation)
			})
			return startedHarness(t, g, spec, start)
		},
		Suspend: func(ctx context.Context, loc runtime.Locator) error {
			return operate(ctx, actorrequests.OpSuspend, loc)
		},
		Resume: func(ctx context.Context, loc runtime.Locator) error {
			return operate(ctx, actorrequests.OpResume, loc)
		},
		CheckSuspended: func(ctx context.Context, loc runtime.Locator, suspended bool) error {
			want := substrate.StateRunning
			if suspended {
				want = substrate.StateSuspended
			}
			actor, err := g.client.GetActor(ctx, substrate.Ref{Atespace: loc.Actor.Atespace, Name: loc.Actor.Name})
			if err != nil {
				return fmt.Errorf("read actor %s from Agent Substrate: %w", loc.Actor.Name, err)
			}
			if actor.UID != loc.Actor.UID || actor.State != want {
				return fmt.Errorf("Agent Substrate holds actor %s (uid %s) %s, want uid %s %s", actor.Name, actor.UID, actor.State, loc.Actor.UID, want)
			}
			return nil
		},
		Plant: func(fault runtimetest.Fault) (string, bool) {
			if fault != runtimetest.Unfenced {
				return "", false
			}
			g.ignoreStops.Store(true)
			return "generation 1 is still running", true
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
