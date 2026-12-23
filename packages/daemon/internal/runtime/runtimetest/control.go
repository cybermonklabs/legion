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
)

var suiteFault = flag.String("runtimetest.fault", "", "runtime suite control fault: unfenced or stale-stop")

func checkSuiteControl(t *testing.T, fault, want string) {
	t.Helper()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	name := strings.Split(t.Name(), "/")
	for i, part := range name {
		name[i] = "^" + regexp.QuoteMeta(part) + "$"
	}
	cmd := exec.CommandContext(testwait.Context(t), bin, "-test.run="+strings.Join(name, "/")+"/^omp$", "-test.timeout="+testwait.Remaining(t).String(), "-runtimetest.fault="+fault)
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

// Relabel the real replacement's live report. A suite that only counts
// live claims misses the old incarnation.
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
	release chan struct{}
	stopped chan error
}

func (r *staleStopRuntime) Suspend(ctx context.Context, loc runtime.Locator) error {
	err := r.Runtime.Suspend(ctx, loc)
	if err != nil || r.replacement.Incarnation == "" || !sameIncarnation(loc, r.first) {
		return err
	}
	release, stopped := make(chan struct{}), make(chan error, 1)
	r.release, r.stopped = release, stopped
	go func(rt runtime.Runtime, replacement runtime.Locator) {
		select {
		case <-release:
			stopped <- rt.Suspend(ctx, replacement)
		case <-ctx.Done():
			stopped <- ctx.Err()
		}
	}(r.Runtime, r.replacement)
	return nil
}

func (r *staleStopRuntime) Probe(ctx context.Context, loc runtime.Locator) (runtime.Observation, error) {
	obs, err := r.Runtime.Probe(ctx, loc)
	if err != nil || r.release == nil || !sameIncarnation(loc, r.replacement) {
		return obs, err
	}
	// The first probe can still report the snapshot it read before shutdown.
	// Gate delivery on that read so a slow host cannot change the test's order.
	close(r.release)
	r.release = nil
	select {
	case err := <-r.stopped:
		if err != nil {
			return obs, fmt.Errorf("stale-stop control could not end the replacement: %w", err)
		}
	case <-ctx.Done():
		return obs, ctx.Err()
	}
	return obs, nil
}
