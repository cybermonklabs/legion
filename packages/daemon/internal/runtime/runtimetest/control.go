package runtimetest

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	unfencedFault  = "unfenced"
	staleStopFault = "stale-stop"
	noFreezeFault  = "no-freeze"
	noThawFault    = "no-thaw"
)

var suiteFault = flag.String("runtimetest.fault", "", "runtime suite control fault: unfenced, stale-stop, no-freeze or no-thaw")

func checkSuiteControl(t *testing.T, fault, want string) {
	t.Helper()
	checkSuiteControlAt(t, t.Name()+"/omp", fault, want)
}

func checkSuiteControlAt(t *testing.T, testName, fault, want string) {
	t.Helper()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	name := strings.Split(testName, "/")
	for i, part := range name {
		name[i] = "^" + regexp.QuoteMeta(part) + "$"
	}
	cmd := exec.CommandContext(testwait.Context(t), bin, "-test.run="+strings.Join(name, "/"), "-test.timeout="+testwait.Remaining(t).String(), "-runtimetest.fault="+fault)
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(out), want) {
		t.Fatalf("runtime suite control %s: want failure %q, got %v\n%s", fault, want, err, out)
	}
	t.Logf("runtime suite control %s failed at the intended assertion:\n%s", fault, out)
}

type trackedRuntime struct {
	runtime.Runtime
	first, replacement runtime.Locator
}

func (r *trackedRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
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

func sameIncarnation(a, b runtime.Locator) bool {
	return a.Claim == b.Claim && a.Incarnation == b.Incarnation
}

type unfencedRuntime struct{ trackedRuntime }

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
			if obs.Kind == runtime.Alive && sameIncarnation(obs.Locator, replacement) {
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

type staleStopRuntime struct {
	trackedRuntime
	pending bool
}

func (r *staleStopRuntime) Suspend(ctx context.Context, loc runtime.Locator) error {
	err := r.Runtime.Suspend(ctx, loc)
	if err != nil || r.replacement.Incarnation == "" || !sameIncarnation(loc, r.first) {
		return err
	}
	r.pending = true
	return nil
}

func (r *staleStopRuntime) Probe(ctx context.Context, loc runtime.Locator) (runtime.Observation, error) {
	obs, err := r.Runtime.Probe(ctx, loc)
	if err != nil || !r.pending || !sameIncarnation(loc, r.replacement) {
		return obs, err
	}
	r.pending = false
	if err := r.Runtime.Suspend(ctx, loc); err != nil {
		return obs, fmt.Errorf("stale-stop control could not end the replacement: %w", err)
	}
	return obs, nil
}

type brokenFreezer struct {
	runtime.Runtime
	freezer  runtime.Freezer
	noFreeze bool
	noThaw   bool
}

func (r *brokenFreezer) Freeze(ctx context.Context, loc runtime.Locator) error {
	if r.noFreeze {
		return nil
	}
	return r.freezer.Freeze(ctx, loc)
}

func (r *brokenFreezer) Thaw(ctx context.Context, loc runtime.Locator) error {
	if r.noThaw {
		return nil
	}
	return r.freezer.Thaw(ctx, loc)
}
