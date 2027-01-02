package sandbox

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const quickProbeSecond = 5 * time.Millisecond

func (g *rig) readyWithProbe(name string) {
	g.t.Helper()
	g.answers(name)
	g.update(g.pod(name), probeEveryTenSeconds)
	g.eventually("the pod store to hold the pod's probe", func() bool {
		pod := g.r.storedPod(name)
		return podServes(pod) && probeOf(pod).FailureThreshold == 30
	})
}

func awaitsFate(log *logBuffer) int {
	return strings.Count(log.String(), "a start failed and no launcher of its pod answers")
}

func (g *rig) holdLaunchers() (release func()) {
	held := make(chan struct{})
	g.commandsMu.Lock()
	defer g.commandsMu.Unlock()
	g.holdFrames = held
	return func() {
		g.commandsMu.Lock()
		defer g.commandsMu.Unlock()
		g.holdFrames = nil
		close(held)
	}
}

func TestAFailedStartInAPodThatWasReadyWaitsUntilItsPodAnswersOrEnds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                          string
		then                          func(g *rig, name, pod string, release func(), closeListener func())
		answersOthers, hangsUp        bool
		ofPod, tellsFreeze, tellStart bool
	}{
		{name: "the launcher answers every request but one", answersOthers: true},
		{name: "the launcher closes its connection at the question", answersOthers: true, hangsUp: true},
		{name: "the launcher stays silent and Kubernetes marks nothing"},
		{name: "the daemon closes its listener", then: func(_ *rig, _, _ string, _, closeListener func()) { closeListener() }},
		{name: "Kubernetes marks the pod", ofPod: true, tellsFreeze: true,
			then: func(g *rig, name, _ string, _, _ func()) { g.update(g.pod(name), frozenNow) }},
		{name: "the pod goes", ofPod: true, tellStart: true,
			then: func(g *rig, name, _ string, _, _ func()) { g.endPod(name) }},
		{name: "the launcher answers again", ofPod: true, tellStart: true,
			then: func(g *rig, _, _ string, release, _ func()) { release(); g.connect(workerToken) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			told, closed, log := make(chan runtime.PodFailure, 4), make(chan struct{}), &logBuffer{}
			g := newRig(t, nil, withLog(log), withLeakCheckHello(testLeakCheckTag, false), withPodFailures(told),
				withOptions(func(o *Options) { o.LeakCheck, o.LaunchersClosed = servedLeakCheck(), closed }))
			g.suspendDelay.Store(int64(time.Hour))
			loc := g.spawn(rootSpec(t))
			name, pod := loc.Sandbox.Name, loc.Sandbox.PodUID
			g.readyWithProbe(name)
			g.r.launchers.leakCheckHop, g.r.probeSecond = 50*time.Millisecond, quickProbeSecond
			release := func() {}
			if tc.answersOthers {
				g.silentLeakCheck, g.hangsUp = true, tc.hangsUp
			} else {
				release = g.holdLaunchers()
			}
			spec := workerSpec(t)
			g.launcher(spec.Claim)

			failed := spawnAsync(g, spec)
			if tc.then != nil {
				g.eventually("the daemon to wait for the fate of the pod", func() bool { return awaitsFate(log) == 1 })
				tc.then(g, name, pod, release, func() { close(closed) })
			}
			err := awaitLaunch(t, failed).err

			if runtime.LeakCheckCause(err) == "" || errors.Is(err, runtime.ErrPodFailed) != tc.ofPod {
				t.Errorf("the start ended with %v, want the unanswered install as a failure of the pod: %t", err, tc.ofPod)
			}
			if waited := awaitsFate(log) != 0; waited == tc.answersOthers {
				t.Errorf("the daemon waited for the fate of the pod: %t, want that only where no launcher answers at once", waited)
			}
			if g.endedAsFrozen(name) != tc.tellsFreeze {
				t.Errorf("the Sandbox is %s, want the pod ended: %t", g.sandbox(name).mode(), tc.tellsFreeze)
			}
			switch {
			case !tc.tellsFreeze && !tc.tellStart:
				if len(told) != 0 {
					t.Errorf("the daemon was told of %+v, want no failure of the pod", <-told)
				}
			default:
				f := testwait.Receive(t, "the failure of the pod", told)
				if f.Frozen != tc.tellsFreeze || !f.Frozen && (f.Claim != spec.Claim || f.WaitedIn != pod) || len(told) != 0 {
					t.Errorf("the daemon was told of %+v and %d more, want one failure of pod %s", f, len(told), pod)
				}
			}
		})
	}
}

func TestAStartWhosePodIsGoneWhenItFailsIsAFailureOfThatPod(t *testing.T) {
	t.Parallel()
	told := make(chan runtime.PodFailure, 4)
	g := newRig(t, nil, withPodFailures(told))
	loc := g.spawn(rootSpec(t))
	g.readyWithProbe(loc.Sandbox.Name)
	spec, lost := workerSpec(t), errors.New("the connection to the pod is lost")
	spec.CheckProcessStart = func(context.Context) error {
		g.endPod(loc.Sandbox.Name)
		g.eventually("the pod store to forget the pod", func() bool {
			pod := g.r.storedPod(loc.Sandbox.Name)
			return pod == nil || string(pod.UID) != loc.Sandbox.PodUID
		})
		return lost
	}
	g.launcher(spec.Claim)

	_, err := g.r.Spawn(g.ctx, spec)

	if !errors.Is(err, lost) || !errors.Is(err, runtime.ErrPodFailed) {
		t.Errorf("the start ended with %v, want a failure of the pod", err)
	}
	if f := testwait.Receive(t, "the failure of the pod", told); f.Frozen || f.Claim != spec.Claim || f.WaitedIn != loc.Sandbox.PodUID || len(told) != 0 {
		t.Errorf("the daemon was told of %+v and %d more, want one failed start in pod %s", f, len(told), loc.Sandbox.PodUID)
	}
}

func TestFailedStartsOfTwoAgentsInOneFrozenPodAreOneFailureOfThatPod(t *testing.T) {
	t.Parallel()
	told, log := make(chan runtime.PodFailure, 4), &logBuffer{}
	g := newRig(t, nil, withLog(log), withLeakCheckHello(testLeakCheckTag, false), withPodFailures(told),
		withOptions(func(o *Options) { o.LeakCheck = servedLeakCheck() }))
	g.suspendDelay.Store(int64(time.Hour))
	loc := g.spawn(rootSpec(t))
	name := loc.Sandbox.Name
	g.readyWithProbe(name)
	g.r.launchers.leakCheckHop, g.r.probeSecond = 50*time.Millisecond, 100*time.Millisecond
	g.holdLaunchers()
	worker, other := workerSpec(t), workerSpec(t)
	other.Claim, other.Role = otherToken, "reviewer"
	g.launcher(worker.Claim)
	g.launcher(other.Claim)

	first, second := spawnAsync(g, worker), spawnAsync(g, other)
	g.eventually("both starts to wait for the fate of the pod", func() bool { return awaitsFate(log) == 2 })
	g.update(g.pod(name), frozenNow)

	for _, start := range []<-chan launched{first, second} {
		if err := awaitLaunch(t, start).err; !errors.Is(err, runtime.ErrPodFailed) {
			t.Errorf("a start ended with %v, want a failure of the pod", err)
		}
	}
	if f := testwait.Receive(t, "the failure of the frozen pod", told); !f.Frozen || len(told) != 0 {
		t.Errorf("the daemon was told of %+v and %d more, want the frozen pod once", f, len(told))
	}
}

func TestAStartThatWaitsForAnAnswerEndsWhenItsPodIsFrozen(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		loseStart bool
	}{
		{name: "nothing answered the order to start"},
		{name: "the order was lost with its connection, and nothing answers the stop after it", loseStart: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			told, stops := make(chan runtime.PodFailure, 4), make(chan struct{})
			g := newRig(t, nil, withPodFailures(told), withHeldStops(stops))
			defer close(stops)
			g.suspendDelay.Store(int64(time.Hour))
			loc := g.spawn(rootSpec(t))
			name := loc.Sandbox.Name
			g.readyWithProbe(name)
			g.silentStart.Store(true)
			spec := workerSpec(t)
			g.launcher(spec.Claim)

			failed := spawnAsync(g, spec)
			g.eventually("the order to start", func() bool { return countOf(g.sent(spec.Claim), shimwire.TypeLauncherStart) == 1 })
			if tc.loseStart {
				dropLauncher(t, g, spec.Claim)
				g.connectRunning(spec.Claim, spec.Generation)
				g.eventually("the stop", func() bool { return countOf(g.sent(spec.Claim), shimwire.TypeLauncherStop) == 1 })
			}
			g.update(g.pod(name), frozenNow)
			err := awaitLaunch(t, failed).err

			if !errors.Is(err, runtime.ErrPodFailed) || !errors.Is(err, errFroze) {
				t.Errorf("the start ended with %v, want it to end as its pod froze, as a failure of the pod", err)
			}
			if !g.endedAsFrozen(name) {
				t.Errorf("the Sandbox is %s, want the frozen pod ended", g.sandbox(name).mode())
			}
			if f := testwait.Receive(t, "the failure of the frozen pod", told); !f.Frozen || f.PodUID != loc.Sandbox.PodUID || len(told) != 0 {
				t.Errorf("the daemon was told of %+v and %d more, want the frozen pod once", f, len(told))
			}
		})
	}
}

func TestAStartThatFailsWhileTheDaemonLosesItsViewOfThePodsCountsForNobodyUnlessALauncherAnswers(t *testing.T) {
	t.Parallel()
	for _, answers := range []bool{false, true} {
		t.Run(fmt.Sprintf("a launcher answers %t", answers), func(t *testing.T) {
			t.Parallel()
			told := make(chan runtime.PodFailure, 4)
			g := newRig(t, nil, withMeasuredBootTimeout(frozenTestBoot), withPodFailures(told),
				withOptions(func(o *Options) { o.TerminationGrace = time.Second }))
			g.suspendDelay.Store(int64(time.Hour))
			g.asksBriefly()
			g.r.answerWait = time.Second
			if answers {
				g.r.answerWait = time.Hour
			}
			spec, other := workerSpec(t), rootSpec(t)
			name := g.spawn(other).Sandbox.Name
			g.neverAnswered(name, time.Hour)
			g.autoStart.Store(false)
			release := g.holdLaunchers()
			asked := countOf(g.sent(other.Claim), shimwire.TypeLauncherRefreshGitHub)

			failed := spawnAsync(g, spec)
			g.eventually("the question to the silent launcher", func() bool {
				return countOf(g.sent(other.Claim), shimwire.TypeLauncherRefreshGitHub) > asked
			})
			g.r.podFeed.record(errors.New("the API server refuses the watch"), g.r.now())
			if answers {
				release()
			}
			err := awaitLaunch(t, failed).err

			if err == nil || errors.Is(err, runtime.ErrPodFailed) == answers || strings.Contains(err.Error(), "the daemon lost its view of the pods") == answers {
				t.Errorf("the start ended with %v, want it to count for its agent: %t", err, answers)
			}
			if g.endedAsFrozen(name) || len(told) != 0 {
				t.Fatalf("the Sandbox is %s after %d failures of the pod, want the pod to stay and none", g.sandbox(name).mode(), len(told))
			}
			if answers {
				return
			}

			g.r.podFeed.record(nil, g.r.now())
			if err := awaitLaunch(t, spawnAsync(g, spec)).err; !errors.Is(err, runtime.ErrPodFailed) || !g.endedAsFrozen(name) {
				t.Errorf("the next start ended with %v and the Sandbox is %s, want the frozen pod ended", err, g.sandbox(name).mode())
			}
			if f := testwait.Receive(t, "the failure of the frozen pod", told); !f.Frozen || len(told) != 0 {
				t.Errorf("the daemon was told of %+v and %d more, want the frozen pod once", f, len(told))
			}
		})
	}
}

func TestAnOrderedStartInAPodThatFrozeBeforeItWasReadyIsOneFailureOfThatPod(t *testing.T) {
	t.Parallel()
	told := make(chan runtime.PodFailure, 4)
	g := newRig(t, nil, withMeasuredBootTimeout(frozenTestBoot), withPodFailures(told),
		withOptions(func(o *Options) { o.TerminationGrace = time.Second }))
	g.suspendDelay.Store(int64(time.Hour))
	g.asksBriefly()
	loc := g.spawn(rootSpec(t))
	name := loc.Sandbox.Name
	g.neverAnswered(name, time.Hour)
	g.silentStart.Store(true)
	spec := workerSpec(t)
	g.launcher(spec.Claim)

	failed := spawnAsync(g, spec)
	g.eventually("the order to start", func() bool { return countOf(g.sent(spec.Claim), shimwire.TypeLauncherStart) == 1 })
	g.holdLaunchers()
	err := awaitLaunch(t, failed).err

	if !errors.Is(err, runtime.ErrPodFailed) || !g.endedAsFrozen(name) {
		t.Errorf("the start ended with %v and the Sandbox is %s, want the frozen pod ended", err, g.sandbox(name).mode())
	}
	if f := testwait.Receive(t, "the failure of the frozen pod", told); !f.Frozen || f.PodUID != loc.Sandbox.PodUID || len(told) != 0 {
		t.Errorf("the daemon was told of %+v and %d more, want the frozen pod once", f, len(told))
	}
}
