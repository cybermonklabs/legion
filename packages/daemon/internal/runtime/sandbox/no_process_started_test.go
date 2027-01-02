package sandbox

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/launcherconn"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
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

func TestARefusedStartProvesNoProcessOnlyWithLauncherEvidence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		disposition shimwire.StartDisposition
		absent      bool
	}{
		{name: "typed pre-exec refusal", disposition: shimwire.StartNotStarted, absent: true},
		{name: "legacy untyped refusal"},
		{name: "potentially executed Start", disposition: shimwire.StartMayHaveRun},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			spec := workerSpec(t)
			first := g.spawn(spec)
			const reason = "could not complete launch setup"
			launcher := g.scriptedStartLauncher(spec.Claim, 1, func(start shimwire.LauncherStart) *shimwire.LauncherStartResult {
				return &shimwire.LauncherStartResult{ID: start.ID, Error: reason, Disposition: tc.disposition}
			})
			spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-g2", resumeSession
			_, err := g.r.Resume(g.ctx, &first, spec)
			launcher.start(t, 2)
			if err == nil || !strings.Contains(err.Error(), reason) || errors.Is(err, runtime.ErrNoProcessStarted) != tc.absent {
				t.Fatalf("Resume = %v, want the launcher refusal with proof of no process = %t", err, tc.absent)
			}
		})
	}
}

func TestCancellationWhileRecordingTheAgentOrderProvesNoProcessStarted(t *testing.T) {
	t.Parallel()
	orders := &cancelingAgentOrder{recording: make(chan uint64, 1)}
	g := newRig(t, nil, withOptions(func(o *Options) { o.AgentRuns = orders }))
	spec := agentOrderSpec(t)
	program := spec.AgentProgram
	spec.AgentProgram = ""
	g.spawn(spec)
	launcher := g.scriptedStartLauncher(spec.Claim, 1, func(start shimwire.LauncherStart) *shimwire.LauncherStartResult {
		return &shimwire.LauncherStartResult{ID: start.ID, OK: true, RunningGeneration: start.Generation}
	}, program)
	spec = nextGeneration(spec, 2)
	spec.AgentProgram = program

	ctx, cancel := context.WithCancel(g.ctx)
	defer cancel()
	result := make(chan error, 1)
	go func() { _, err := g.r.Spawn(ctx, spec); result <- err }()
	if generation := testwait.Receive(t, "the agent order to reach its recorder", orders.recording); generation != 2 {
		t.Fatalf("recording generation %d, want 2", generation)
	}
	cancel()

	err := testwait.Receive(t, "the launch whose agent order was canceled", result)
	select {
	case start := <-launcher.starts:
		t.Errorf("the launcher received Start for generation %d after its order was canceled", start.Generation)
	default:
	}
	var notWritten launcherconn.RequestNotWritten
	if !errors.Is(err, context.Canceled) || !errors.Is(err, runtime.ErrNoProcessStarted) || !errors.As(err, &notWritten) {
		t.Fatalf("spawn = %v, want the canceled native order and proof that the Start was never written", err)
	}
}

type cancelingAgentOrder struct {
	launcherconn.AgentRuns
	recording chan uint64
}

func (r *cancelingAgentOrder) Ordered(ctx context.Context, _ claim.Token, _ string, generation uint64, _ string) error {
	r.recording <- generation
	<-ctx.Done()
	return ctx.Err()
}

func (*cancelingAgentOrder) AgentStateTold(claim.Token, string, uint64, shimwire.LauncherChild) {}
