package sandbox

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestALaunchCutWhileItAwaitsItsLauncherSaysItStartedNoProcessAndTheProcessSearchStillRefuses(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.autoStart.Store(false)
	spec := workerSpec(t)
	l, err := g.r.prepare(spec)
	if err != nil {
		t.Fatal(err)
	}
	reaching, cutShort := context.WithCancel(g.ctx)
	defer cutShort()
	result := make(chan error, 1)
	go func() {
		_, err := g.r.Spawn(reaching, spec)
		result <- err
	}()
	name := SandboxName(spec.Claim)
	testwait.Eventually(t, "the Sandbox Running with its new pod, its role launchers bound to it", func() bool {
		stored, err := g.r.storedSandbox(name)
		if err != nil || stored == nil || stored.mode() != modeRunning {
			return false
		}
		pod := g.r.storedPod(name)
		if !ownedBy(pod, stored.UID) {
			return false
		}
		unbound, err := g.r.launcherBound(g.ctx, stored, pod, &l)
		return err == nil && unbound == ""
	})
	cutShort()

	err = testwait.Receive(t, "the launch cut while it awaits its role launcher", result)
	if err == nil || !errors.Is(err, runtime.ErrNoProcessStarted) || !errors.Is(err, context.Canceled) {
		t.Fatalf("Spawn = %v, want the cut that says the launch started no process", err)
	}
	if text := err.Error(); !strings.Contains(text, "wait for its role launcher: context canceled") || strings.Contains(text, runtime.ErrNoProcessStarted.Error()) {
		t.Fatalf("Spawn's error reads %q, want the launcher wait's own words and nothing added", text)
	}
	if got := commandsOf(g.sent(spec.Claim)); got != "" {
		t.Fatalf("the launcher was sent %q, want nothing: the launch was cut before it connected", got)
	}

	loc, found, err := g.r.FindTaskProcess(g.ctx, spec.Claim, spec.Generation)
	if err == nil || found || !strings.Contains(err.Error(), "has not reported its process") {
		t.Fatalf("FindTaskProcess after the cut = %+v, %t, %v, want the refusal a silent launcher gives: the search reads no cut", loc.Sandbox, found, err)
	}
}

func TestALaunchWhoseStartReachedItsLauncherDoesNotSayItStartedNoProcess(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(func(o *Options) { o.BootTimeout = reconnectBoot }))
	g.spawn(workerSpec(t))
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
	redial(t, g, workerToken, 2, false)

	done := awaitLaunch(t, result)
	if done.err == nil || !strings.Contains(done.err.Error(), "start through its authenticated launcher") {
		t.Fatalf("Spawn = %+v, %v; want it failed after its Start reached the launcher", done.loc.Sandbox, done.err)
	}
	if errors.Is(done.err, runtime.ErrNoProcessStarted) {
		t.Fatalf("Spawn = %v says it started no process, but its Start reached the launcher (%q)", done.err, hangs.commands())
	}
}
