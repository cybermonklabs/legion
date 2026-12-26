package sandbox

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const reconnectBoot = 15 * time.Second

func TestALaunchStartsItsRoleOnALauncherThatReconnectsDuringIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		running uint64
		want    string
	}{
		{name: "a launcher process that restarted", running: 0, want: "start 2"},
		{name: "a launcher whose connection alone dropped", running: 1, want: "stop 1, start 2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newRig(t, nil, withOptions(func(o *Options) { o.BootTimeout = reconnectBoot }))
			first := g.spawn(workerSpec(t))
			dropLauncher(t, g, workerToken)
			if _, connected := g.r.launchers.state(workerToken, first.Sandbox.PodUID); connected {
				t.Fatal("the tester's launcher still reads connected after its connection dropped")
			}

			g.clearActions()
			result := spawnAsync(g, nextGeneration(workerSpec(t), 2))
			binding := roleSecretName(first.Sandbox.Name, claim.RoleTester)
			testwait.Eventually(t, "the launch to read the tester's launcher binding", func() bool {
				return slices.ContainsFunc(g.requests(), func(a action) bool {
					return a.verb == "get" && a.resource == "secrets" && a.name == binding
				})
			})
			select {
			case early := <-result:
				t.Fatalf("the launch returned before the launcher reconnected: %+v, %v", early.loc, early.err)
			default:
			}
			redialed := redial(t, g, workerToken, tc.running, false)

			done := awaitLaunch(t, result)
			if done.err != nil {
				t.Fatalf("the launch failed after its launcher reconnected: %v", done.err)
			}
			if done.loc.Sandbox.PodUID != first.Sandbox.PodUID || done.loc.Sandbox.Generation != 2 {
				t.Fatalf("the launch answered %+v, want generation 2 in the kept pod %s", done.loc.Sandbox, first.Sandbox.PodUID)
			}
			if got := redialed.commands(); got != tc.want {
				t.Fatalf("the reconnected launcher was sent %q, want %q", got, tc.want)
			}
			if got := commandsOf(g.sent(workerToken)); got != "start 1" {
				t.Fatalf("the connection that dropped was sent %q, want generation 1's start alone, from before the drop", got)
			}
		})
	}
}

func TestALaunchWhoseLauncherReconnectsBeforeItsStartIsWrittenFailsAndTheNextTryStarts(t *testing.T) {
	t.Parallel()
	var g *rig
	var armed atomic.Bool
	dropped, redialed := make(chan struct{}), make(chan struct{})
	g = newRig(t, nil, withOptions(func(o *Options) {
		o.BootTimeout = reconnectBoot
	}))
	g.r.launchers.beforeStart = func(ctx context.Context, _ claim.Token) {
		if armed.CompareAndSwap(true, false) {
			if session := launcherSessionOf(g, workerToken); session != nil {
				session.close()
			}
			close(dropped)
			select {
			case <-redialed:
			case <-ctx.Done():
			}
		}
	}
	first := g.spawn(workerSpec(t))

	armed.Store(true)
	result := spawnAsync(g, nextGeneration(workerSpec(t), 2))
	select {
	case <-dropped:
	case early := <-result:
		t.Fatalf("the launch returned before it reached its start: %+v, %v", early.loc, early.err)
	case <-time.After(90 * time.Second):
		t.Fatal("hang guard: the launch never reached its start")
	}
	again := redial(t, g, workerToken, 0, false)
	close(redialed)

	done := awaitLaunch(t, result)
	t.Logf("Spawn of generation 2, its launcher reconnected before the Start was written: locator %+v, error %v", done.loc.Sandbox, done.err)
	if done.err == nil || !strings.Contains(done.err.Error(), "start through its authenticated launcher: launcher connection closed") {
		t.Fatalf("Spawn = %+v, %v; want it failed on the closed session its start was prepared for", done.loc.Sandbox, done.err)
	}
	if got := commandsOf(g.sent(workerToken)); got != "start 1, stop 1" {
		t.Fatalf("the connection that dropped was sent %q, want generation 1 started and stopped, and no start of generation 2", got)
	}
	if got := again.commands(); got != "stop 2" {
		t.Fatalf("the reconnected launcher was sent %q, want the stop of the generation the unwritten Start named", got)
	}

	retried := retryLaunch(t, g, first, 3)
	if got := again.commands(); got != "stop 2, start 3" {
		t.Fatalf("after the next try the reconnected launcher was sent %q, want generation 3 started (%+v)", got, retried.Sandbox)
	}
}

func TestALaunchWhoseLauncherDropsAfterReadingItsStartFailsAndTheNextTryStarts(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(func(o *Options) { o.BootTimeout = reconnectBoot }))
	first := g.spawn(workerSpec(t))
	dropLauncher(t, g, workerToken)
	hangs := redial(t, g, workerToken, 0, true)

	result := spawnAsync(g, nextGeneration(workerSpec(t), 2))
	select {
	case <-hangs.hungUp:
	case early := <-result:
		t.Fatalf("the launch returned before its Start reached the launcher: %+v, %v", early.loc, early.err)
	case <-time.After(90 * time.Second):
		t.Fatal("hang guard: the launch never sent its Start")
	}
	again := redial(t, g, workerToken, 2, false)

	done := awaitLaunch(t, result)
	t.Logf("Spawn of generation 2, its launcher dropped after reading the Start: locator %+v, error %v", done.loc.Sandbox, done.err)
	if done.err == nil || !strings.Contains(done.err.Error(), "start through its authenticated launcher: launcher connection closed before its answer") {
		t.Fatalf("Spawn = %+v, %v; want it failed on the connection that closed before its answer", done.loc.Sandbox, done.err)
	}
	if got := hangs.commands(); got != "start 2" {
		t.Fatalf("the connection that dropped was sent %q, want generation 2's start", got)
	}
	if got := again.commands(); got != "stop 2" {
		t.Fatalf("the reconnected launcher was sent %q, want the stop of the generation the unanswered Start may have begun", got)
	}

	retried := retryLaunch(t, g, first, 3)
	if got := again.commands(); got != "stop 2, start 3" {
		t.Fatalf("after the next try the reconnected launcher was sent %q, want generation 3 started (%+v)", got, retried.Sandbox)
	}
}

func retryLaunch(t *testing.T, g *rig, first runtime.Locator, generation uint64) runtime.Locator {
	t.Helper()
	next := awaitLaunch(t, spawnAsync(g, nextGeneration(workerSpec(t), generation)))
	if next.err != nil {
		t.Fatalf("the next try at generation %d failed: %v", generation, next.err)
	}
	if next.loc.Sandbox.PodUID != first.Sandbox.PodUID || next.loc.Sandbox.Generation != generation {
		t.Fatalf("the next try answered %+v, want generation %d in the kept pod %s", next.loc.Sandbox, generation, first.Sandbox.PodUID)
	}
	return next.loc
}

type launched struct {
	loc runtime.Locator
	err error
}

func spawnAsync(g *rig, spec runtime.SpawnSpec) <-chan launched {
	result := make(chan launched, 1)
	go func() {
		loc, err := g.r.Spawn(g.ctx, spec)
		result <- launched{loc, err}
	}()
	return result
}

func awaitLaunch(t *testing.T, result <-chan launched) launched {
	t.Helper()
	select {
	case done := <-result:
		return done
	case <-time.After(90 * time.Second):
		t.Fatal("hang guard: the launch never returned")
		return launched{}
	}
}

func dropLauncher(t *testing.T, g *rig, token claim.Token) {
	t.Helper()
	session := launcherSessionOf(g, token)
	if session == nil {
		t.Fatalf("no launcher of %s is connected to drop", token)
	}
	session.close()
}
