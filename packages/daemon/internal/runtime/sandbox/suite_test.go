package sandbox

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/runtimetest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	unfencedFault  = "unfenced"
	staleStopFault = "stale-stop"
)

var suiteFault = flag.String("runtime-suite-fault", "", "runtime suite control fault: unfenced or stale-stop")

func TestRuntimeSuite(t *testing.T) {
	t.Parallel()
	switch *suiteFault {
	case "":
		checkSuiteControl(t, unfencedFault, "observe reported the wrong live incarnation")
		checkSuiteControl(t, staleStopFault, "a stop of the replaced incarnation ended")
	case unfencedFault, staleStopFault:
	default:
		t.Fatalf("unknown runtime suite control fault %q", *suiteFault)
	}
	runtimetest.Run(t, func(t *testing.T, _ runtime.Backend) runtimetest.Fixture {
		g := newRig(t, nil)
		var rt runtime.Runtime = g.r
		if *suiteFault != "" {
			rt = &faultyRuntime{Runtime: rt, fault: *suiteFault}
		}
		return runtimetest.Fixture{
			Runtime:   rt,
			StopGrace: g.r.terminationGrace,
			Spec: func(role claim.Role, generation uint64) runtime.SpawnSpec {
				token, err := claim.NewToken(testProject, testTree, role)
				if err != nil {
					t.Fatal(err)
				}
				g.launcher(token)
				return nextGeneration(testSpec(t, token, role, testTree), generation)
			},
		}
	})
}

func checkSuiteControl(t *testing.T, fault, want string) {
	t.Helper()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(testwait.Context(t), bin, "-test.run=^TestRuntimeSuite$/^omp$", "-test.timeout="+testwait.Remaining(t).String(), "-runtime-suite-fault="+fault)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(out), want) {
		t.Fatalf("runtime suite control %s: want failure %q, got %v\n%s", fault, want, err, out)
	}
	t.Logf("runtime suite control %s failed at the intended assertion:\n%s", fault, out)
}

type faultyRuntime struct {
	runtime.Runtime
	fault              string
	first, replacement runtime.Locator
	stopOnProbe        bool
}

func (r *faultyRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	loc, err := r.Runtime.Spawn(ctx, spec)
	if err == nil && spec.Role == claim.RoleTester {
		if spec.Generation == 1 {
			r.first = loc
		} else {
			r.replacement = loc
		}
	}
	return loc, err
}

func (r *faultyRuntime) Suspend(ctx context.Context, loc runtime.Locator) error {
	err := r.Runtime.Suspend(ctx, loc)
	if err == nil && r.fault == staleStopFault && r.replacement.Incarnation != "" &&
		loc.Claim == r.first.Claim && loc.Incarnation == r.first.Incarnation {
		r.stopOnProbe = true
	}
	return err
}

func (r *faultyRuntime) Probe(ctx context.Context, loc runtime.Locator) (runtime.Observation, error) {
	obs, err := r.Runtime.Probe(ctx, loc)
	if err == nil && r.stopOnProbe && loc.Claim == r.replacement.Claim && loc.Incarnation == r.replacement.Incarnation {
		// Return the snapshot read before the stop. Gating the fault on
		// that read rather than a timer avoids a race with host load.
		r.stopOnProbe = false
		if err := r.Runtime.Suspend(ctx, loc); err != nil {
			return obs, fmt.Errorf("stale-stop control could not end the replacement: %w", err)
		}
	}
	return obs, err
}

func (r *faultyRuntime) Observe(ctx context.Context) (<-chan runtime.Observation, error) {
	if r.fault != unfencedFault {
		return r.Runtime.Observe(ctx)
	}
	in, err := r.Runtime.Observe(ctx)
	if err != nil {
		return nil, err
	}
	first, replacement := r.first, r.replacement
	out := make(chan runtime.Observation)
	go func() {
		defer close(out)
		for obs := range in {
			if obs.Kind == runtime.Alive && obs.Locator.Claim == replacement.Claim && obs.Locator.Incarnation == replacement.Incarnation {
				obs.Locator = first
			}
			select {
			case out <- obs:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out, nil
}
