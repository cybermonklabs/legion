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
)

// control is a fault Control plants, with the harness it runs under and the failure that Run's
// steps must report for it.
type control struct {
	fault   Fault
	backend runtime.Backend
	want    string
}

var controls = []control{
	{Unfenced, runtime.BackendOmp, "observe reported the wrong live incarnation"},
	{StaleStop, runtime.BackendOmp, "a stop of the replaced incarnation ended"},
	{StaleReport, runtime.BackendOmp, "observe reported the wrong live incarnation"},
	{WrongHarness, runtime.BackendClaude, "started harness omp, want claude"},
}

// staleReportDelay is how long after both live reports the stale-report control sends the
// replaced incarnation's Alive: within every fixture's stop grace, and after a watch that
// stops reading as soon as both reports arrive has already cancelled.
const staleReportDelay = 20 * time.Millisecond

var suiteFault = flag.String("runtimetest.fault", "", "runtime suite control fault: unfenced, stale-stop, stale-report or wrong-harness")

var suiteChild = flag.Bool("runtimetest.child", false, "run the runtime suite lifecycle in this process; Run sets it on the child process it starts")

// controlMargin puts a child's deadline this long before the deadline of the test that starts it. That test kills a child still running halfway through controlMargin, after the
// child's own -test.timeout alarm has had time to print its goroutines, and fails in the rest.
const controlMargin = 5 * time.Second

// childMargin is what a child's waits leave before its deadline, passed to it as -testwait.margin
// in place of testwait.Margin. The child's -test.timeout already ends controlMargin before the
// deadline of the test that starts it, so the child keeps only what its own cleanup needs: twice
// the longest a measured child took from the end of its testwait.Context to its exit, rounded up
// to a whole second. In Bazel's shape, one test per shard of a 60 s small target, over 4 Jobs,
// 231 children printed the end of their cut waits and exited at most 0.959 s after it (a tmux Oh
// My Pi spawn). At least 2 more were cut but gave up without printing it, and their run times put
// their exits within 0.431 s of the cut. So childMargin is 2 s. Such a child gets a 46 s to 48 s
// -test.timeout, so its waits get 44 s to 46 s. That room must be at least 1.5 times the longest
// child body measured in that shape. The longest measured took 26.31 s (the tmux Claude Code
// lifecycle in build Job run 20261228T193307Z-63aeeae3a142-71c2), so the room needs 39.47 s; that
// child ran 26.44 s of its 45 s and left 18.56 s. A local run of several controls in one process on
// a loaded host can take longer, and can fail on time there: child bodies reached 40.52 s, and one
// child's cleanup started 11.377 s after its context ended. A child out of time fails at any check
// that needs time to pass, and can reach an assertion only on a state it reads as true after its
// time ended.
const childMargin = 2 * time.Second

// controlRun returns the context that bounds a child's run, and the child's -test.timeout.
func controlRun(t *testing.T) (context.Context, string) {
	deadline, bounded := t.Deadline()
	if !bounded {
		return testwait.Context(t), "-test.timeout=0"
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline.Add(-controlMargin/2))
	t.Cleanup(cancel)
	return ctx, "-test.timeout=" + max(time.Until(deadline)-controlMargin, time.Second).Truncate(time.Second).String()
}

// runChild runs the test t names, and its subtest sub when sub is not empty, in a child process of
// this test binary with the given flags, and returns the child's output. It logs the child's
// arguments and how long it ran, so a log shows how much of its time a child used.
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
	args := append([]string{"-test.run=" + strings.Join(name, "/"), timeout, "-testwait.margin=" + childMargin.String()}, flags...)
	began := time.Now()
	out, err := exec.CommandContext(ctx, bin, args...).CombinedOutput()
	t.Logf("child %s ran %.3fs", strings.Join(args, " "), time.Since(began).Seconds())
	return out, err
}

func checkSuiteControl(t *testing.T, c control) {
	t.Helper()
	out, err := runChild(t, string(c.backend), "-runtimetest.fault="+string(c.fault))
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || !strings.Contains(string(out), c.want) {
		t.Fatalf("runtime suite control %s: want failure %q, got %v\n%s", c.fault, c.want, err, out)
	}
	t.Logf("runtime suite control %s failed at the intended assertion:\n%s", c.fault, out)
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

// withFault wraps rt in the runtime that plants fault, or returns it as it is for no fault.
func withFault(rt runtime.Runtime, fault Fault) runtime.Runtime {
	tracked := trackedRuntime{Runtime: rt}
	switch fault {
	case Unfenced:
		return &unfencedRuntime{trackedRuntime: tracked}
	case StaleStop:
		return &staleStopRuntime{trackedRuntime: tracked}
	case StaleReport:
		return &staleReportRuntime{trackedRuntime: tracked}
	case WrongHarness:
		return &wrongHarnessRuntime{trackedRuntime: tracked}
	}
	return rt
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

// staleReportRuntime sends one Alive for the replaced incarnation shortly after its watch has
// reported both the replacement and the peer Alive.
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

// wrongHarnessRuntime starts Oh My Pi when it is asked for Claude Code.
type wrongHarnessRuntime struct{ trackedRuntime }

func (r *wrongHarnessRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if runtime.Of(spec.Backend) == runtime.BackendClaude {
		spec.Backend = runtime.BackendOmp
	}
	return r.trackedRuntime.Spawn(ctx, spec)
}
