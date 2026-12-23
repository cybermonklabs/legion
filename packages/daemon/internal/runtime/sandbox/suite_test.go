package sandbox

import (
	"context"
	"errors"
	"flag"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/runtimetest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var suiteUnfenced = flag.Bool("runtime-suite-unfenced", false, "report the first incarnation as alive after replacing it")

func TestRuntimeSuite(t *testing.T) {
	t.Parallel()
	if !*suiteUnfenced {
		checkUnfencedControl(t)
	}
	runtimetest.Run(t, func(t *testing.T, _ runtime.Backend) runtimetest.Fixture {
		g := newRig(t, nil)
		var rt runtime.Runtime = g.r
		if *suiteUnfenced {
			rt = &unfencedRuntime{Runtime: rt}
		}
		return runtimetest.Fixture{
			Runtime: rt,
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

func checkUnfencedControl(t *testing.T) {
	t.Helper()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(testwait.Context(t), bin, "-test.run=^TestRuntimeSuite$/^omp$", "-test.timeout="+testwait.Remaining(t).String(), "-runtime-suite-unfenced")
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(out), "observe reported the wrong live incarnation") {
		t.Fatalf("unfenced runtime control: want the incarnation assertion to fail, got %v\n%s", err, out)
	}
	t.Logf("unfenced runtime control failed at the incarnation fence:\n%s", out)
}

// Keep the real start and stop paths but misattribute the replacement's live
// report to the old process. A suite that only counts live claims misses this.
type unfencedRuntime struct {
	runtime.Runtime
	first, replacement runtime.Locator
}

func (r *unfencedRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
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

func (r *unfencedRuntime) Observe(ctx context.Context) (<-chan runtime.Observation, error) {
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
