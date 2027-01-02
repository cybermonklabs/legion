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
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Fault names a fault that Control plants in a runtime, and that Run's steps must catch.
type Fault string

const (
	Unfenced     Fault = "unfenced"
	StaleStop    Fault = "stale-stop"
	StaleReport  Fault = "stale-report"
	WrongHarness Fault = "wrong-harness"
	// NoSuspend makes the fixture's Suspend return with no suspend: the lifecycle must see that
	// the place did not suspend.
	NoSuspend Fault = "no-suspend"
)

type control struct {
	fault   Fault
	backend runtime.Backend
	want    string
	// plant plants the fault in the runtime; a control with no plant plants it in the fixture.
	plant func(trackedRuntime) runtime.Runtime
}

var controls = []control{
	{Unfenced, runtime.BackendOmp, "observe reported the wrong live incarnation", func(r trackedRuntime) runtime.Runtime { return &unfencedRuntime{r} }},
	{StaleStop, runtime.BackendOmp, "a stop of the replaced incarnation ended", func(r trackedRuntime) runtime.Runtime { return &staleStopRuntime{trackedRuntime: r} }},
	{StaleReport, runtime.BackendOmp, "observe reported the wrong live incarnation", func(r trackedRuntime) runtime.Runtime { return &staleReportRuntime{r} }},
	{WrongHarness, runtime.BackendClaude, "started harness omp, want claude", func(r trackedRuntime) runtime.Runtime { return &wrongHarnessRuntime{r} }},
	{NoSuspend, runtime.BackendOmp, "did not suspend", nil},
}

// fixtureWantPrefix begins the line on which a control's child process names the failure that
// its fixture's own plant (Fixture.Plant) must cause.
const fixtureWantPrefix = "runtimetest: the fixture planted the fault, want: "

// plantFault plants the control's fault: through the fixture's Plant where it plants the fault,
// and otherwise through the control's own plant.
func plantFault(t *testing.T, f *Fixture, c control) {
	t.Helper()
	if f.Plant != nil {
		if want, planted := f.Plant(c.fault); planted {
			if want == "" || strings.Contains(want, "\n") {
				t.Fatalf("the fixture planted fault %s with want %q: want one nonempty line", c.fault, want)
			}
			fmt.Fprintf(os.Stdout, "%s%s\n", fixtureWantPrefix, want)
			return
		}
	}
	switch {
	case c.fault == NoSuspend:
		if f.Suspend == nil {
			t.Fatal("the no-suspend control needs a fixture that suspends a place (Fixture.Suspend)")
		}
		f.Suspend = func(context.Context, runtime.Locator) error { return nil }
	case c.plant == nil:
		t.Fatalf("the fixture did not plant fault %s, and the suite has no plant of its own for it", c.fault)
	default:
		f.Runtime = c.plant(trackedRuntime{Runtime: f.Runtime})
	}
}

const staleReportDelay = 20 * time.Millisecond

var suiteChild = flag.Bool("runtimetest.child", false, "run the runtime suite lifecycle in this process; runChild sets it on the child process it starts")

const controlMargin = 5 * time.Second

const childMargin = 2 * time.Second

func controlRun(t *testing.T) (context.Context, string) {
	deadline, bounded := t.Deadline()
	if !bounded {
		return testwait.Context(t), "-test.timeout=0"
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline.Add(-controlMargin/2))
	t.Cleanup(cancel)
	return ctx, "-test.timeout=" + max(time.Until(deadline)-controlMargin, time.Second).Truncate(time.Second).String()
}

func runChild(t *testing.T, sub string, flags ...string) ([]byte, error) {
	t.Helper()
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	name := strings.Split(t.Name(), "/")
	if sub != "" {
		name = append(name, sub)
	}
	for i, part := range name {
		name[i] = "^" + regexp.QuoteMeta(part) + "$"
	}
	ctx, timeout := controlRun(t)
	args := append([]string{"-test.run=" + strings.Join(name, "/"), timeout, "-testwait.margin=" + childMargin.String(), "-runtimetest.child"}, flags...)
	began := time.Now()
	out, err := exec.CommandContext(ctx, bin, args...).CombinedOutput()
	t.Logf("child %s ran %.3fs", strings.Join(args, " "), time.Since(began).Seconds())
	return out, err
}

func checkSuiteControl(t *testing.T, c control) {
	t.Helper()
	out, err := runChild(t, string(c.backend))
	want, rest := fixtureWant(string(out))
	if want == "" {
		want = c.want
	}
	var exit *exec.ExitError
	lifecycleFailed := "--- FAIL: " + t.Name() + "/" + string(c.backend) + " ("
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(rest, lifecycleFailed) || !strings.Contains(rest, want) {
		t.Fatalf("runtime suite control %s: want the lifecycle in the child process to fail with %q, got %v\n%s", c.fault, want, err, out)
	}
	t.Logf("runtime suite control %s failed at the intended assertion:\n%s", c.fault, out)
}

// fixtureWant returns the failure that the child's fixture named for the fault it planted, or ""
// where the fixture planted none, and the child's output without the line that names it.
func fixtureWant(out string) (want, rest string) {
	var kept strings.Builder
	for _, line := range strings.SplitAfter(out, "\n") {
		if named, ok := strings.CutPrefix(line, fixtureWantPrefix); ok {
			want = strings.TrimSuffix(named, "\n")
			continue
		}
		kept.WriteString(line)
	}
	return want, kept.String()
}

type trackedRuntime struct {
	runtime.Runtime
	first, replacement, peer runtime.Locator
}

func (r *trackedRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	loc, err := r.Runtime.Spawn(ctx, spec)
	if err != nil {
		return loc, err
	}
	switch {
	case spec.Role == claim.RoleTester && spec.Generation == 1:
		r.first = loc
	case spec.Role == claim.RoleTester:
		r.replacement = loc
	default:
		r.peer = loc
	}
	return loc, nil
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

func (r *staleStopRuntime) Stop(ctx context.Context, loc runtime.Locator) error {
	err := r.Runtime.Stop(ctx, loc)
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
	if err := r.Runtime.Stop(ctx, loc); err != nil {
		return obs, fmt.Errorf("stale-stop control could not end the replacement: %w", err)
	}
	return obs, nil
}

type staleReportRuntime struct{ trackedRuntime }

func (r *staleReportRuntime) Observe(ctx context.Context) (<-chan runtime.Observation, error) {
	in, err := r.Runtime.Observe(ctx)
	if err != nil {
		return nil, err
	}
	first, replacement, peer := r.first, r.replacement, r.peer
	out := make(chan runtime.Observation)
	go func() {
		defer close(out)
		send := func(obs runtime.Observation) bool {
			select {
			case out <- obs:
				return true
			case <-ctx.Done():
				return false
			}
		}
		var replacementAlive, peerAlive bool
		var stale <-chan time.Time
		armed := replacement.Incarnation != ""
		for {
			select {
			case <-ctx.Done():
				return
			case <-stale:
				stale = nil
				if !send(runtime.Observation{Locator: first, Kind: runtime.Alive, At: time.Now()}) {
					return
				}
			case obs, ok := <-in:
				if !ok || !send(obs) {
					return
				}
				if obs.Kind == runtime.Alive {
					replacementAlive = replacementAlive || sameIncarnation(obs.Locator, replacement)
					peerAlive = peerAlive || sameIncarnation(obs.Locator, peer)
				}
				if armed && replacementAlive && peerAlive {
					armed = false
					stale = time.After(staleReportDelay)
				}
			}
		}
	}()
	return out, nil
}

type wrongHarnessRuntime struct{ trackedRuntime }

func (r *wrongHarnessRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if runtime.Of(spec.Backend) == runtime.BackendClaude {
		spec.Backend = runtime.BackendOmp
	}
	return r.trackedRuntime.Spawn(ctx, spec)
}
