package sandbox

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func inInit(init corev1.ContainerStatus) *corev1.Pod {
	pod := runningPod(workerToken, recorded, claim.RoleTester)
	pod.Spec.InitContainers = []corev1.Container{{Name: initContainer}}
	pod.Status = corev1.PodStatus{Phase: corev1.PodPending, InitContainerStatuses: []corev1.ContainerStatus{init}}
	return pod
}

var failedInitStatuses = map[string]corev1.ContainerStatus{
	"workspace-init terminated with an error": terminated(initContainer, 1, "Error"),
	"workspace-init restarting after an error": {Name: initContainer,
		State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
		LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}}},
}

func TestSuspendOfAPodWhoseLauncherNeverConnectedReturnsAtOnce(t *testing.T) {
	t.Parallel()
	for name, status := range failedInitStatuses {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, []k8sruntime.Object{runningSandbox(t, workerToken, claim.RoleTester), inInit(status)}, withoutController(),
				withMeasuredBootTimeout(testwait.Bounded(t, time.Minute, time.Second)))
			loc := sandboxLocator(workerToken, recorded)
			if err := g.r.ReconcileOrphans(g.ctx, []runtime.Known{{Claim: workerToken, Locator: &loc}}, time.Hour); err != nil {
				t.Fatal(err)
			}
			if _, ok := g.r.recorded(workerToken); !ok {
				t.Fatal("the tester is not in the watch before its Stop")
			}
			began := time.Now()
			err := g.r.Stop(g.ctx, loc)
			took := time.Since(began)
			if err != nil {
				t.Fatalf("Stop of a role whose launcher never connected = %v after %s, want nil at once", err, took)
			}
			if took >= g.opts.BootTimeout {
				t.Fatalf("Stop of a role whose launcher never connected took %s, want an answer before the boot timeout %s", took, g.opts.BootTimeout)
			}
			if _, ok := g.r.recorded(workerToken); ok {
				t.Fatal("Stop returned with the tester still in the watch")
			}
			if frames := g.sent(workerToken); len(frames) != 0 {
				t.Fatalf("Stop sent %v, want nothing: no launcher connected", frames)
			}
		})
	}
}

func TestSuspendOfAPodWhoseLauncherDialsAMovedStreamIsRefusedAtOnce(t *testing.T) {
	t.Parallel()
	g, loc := movedStreamRig(t)
	began := time.Now()
	err := g.r.Stop(g.ctx, loc)
	wantMovedStreamRefusal(t, g, loc, "Stop", err, time.Since(began))
}

func TestReleaseOfAPodWhoseLauncherDialsAMovedStreamIsRefusedAtOnce(t *testing.T) {
	t.Parallel()
	g, loc := movedStreamRig(t)
	began := time.Now()
	err := g.r.Release(g.ctx, runtime.Known{Claim: workerToken, Locator: &loc})
	wantMovedStreamRefusal(t, g, loc, "Release", err, time.Since(began))
}

func movedStreamRig(t *testing.T) (*rig, runtime.Locator) {
	t.Helper()
	return launcherRig(t, movedStreamURL)
}

func launcherRig(t *testing.T, connect string) (*rig, runtime.Locator) {
	t.Helper()
	return launcherRigWith(t, connect, []corev1.ContainerStatus{{
		Name: "roles", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
	}})
}

// launcherRigWith is launcherRig with the pod's container statuses given: none for a Running pod
// whose status has no row for its role container.
func launcherRigWith(t *testing.T, connect string, statuses []corev1.ContainerStatus) (*rig, runtime.Locator) {
	t.Helper()
	g, loc := unadoptedLauncherRig(t, connect, statuses)
	adoptTester(t, g, loc)
	return g, loc
}

// unadoptedLauncherRig is a daemon booted over the tester's pod that has not yet adopted any claim:
// its launchers can reach it before the boot's adoption does.
func unadoptedLauncherRig(t *testing.T, connect string, statuses []corev1.ContainerStatus) (*rig, runtime.Locator) {
	t.Helper()
	labels := claimLabels(claim.RoleTester)
	name := SandboxName(workerToken)
	pod := podObject(name, recorded, sandboxUID, labels, corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: statuses})
	pod.Spec.Containers = []corev1.Container{{Name: "roles", Image: testImage, Command: []string{"/opt/legion/bin/legion", "launcher", connectFlag, connect}}}
	g := newRig(t, []k8sruntime.Object{sandboxObject(t, name, sandboxUID, modeRunning, labels), pod}, withoutController(),
		withMeasuredBootTimeout(testwait.Bounded(t, time.Minute, time.Second)))
	return g, rolesLocator(workerToken, recorded)
}

func adoptTester(t *testing.T, g *rig, loc runtime.Locator) {
	t.Helper()
	if err := g.r.ReconcileOrphans(g.ctx, []runtime.Known{{Claim: workerToken, Locator: &loc}}, time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, ok := g.r.recorded(workerToken); !ok {
		t.Fatal("the tester is not in the watch after its adoption")
	}
}

// A launcher can reach a booting daemon before the boot adopts its claim. An exit it reports, then
// loses contact, still ends the generation once the claim is adopted; a claim the boot does not
// take up keeps no exit.
func TestAnExitReportedBeforeTheBootAdoptsItsClaimEndsTheGeneration(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		what   string
		adopt  func(t *testing.T, g *rig, loc runtime.Locator)
		want   runtime.ObservationKind
		detail string
	}{
		{what: "the boot adopts the claim", adopt: func(t *testing.T, g *rig, loc runtime.Locator) { adoptTester(t, g, loc) },
			want: runtime.Gone, detail: "then its launcher lost contact with this daemon"},
		{what: "the boot's whole adoption does not take the claim up, and a later one does", adopt: func(t *testing.T, g *rig, loc runtime.Locator) {
			g.r.adopt(nil, true)
			adoptTester(t, g, loc)
		}, want: runtime.StaleAddress, detail: "role tester's launcher has not reached this daemon"},
	} {
		t.Run(tc.what, func(t *testing.T) {
			t.Parallel()
			g, loc := unadoptedLauncherRig(t, movedStreamURL, []corev1.ContainerStatus{{
				Name: "roles", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
			}})
			g.reportLauncher(workerToken, shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: loc.Sandbox.Generation, Code: 1}})
			g.r.launchers.mu.Lock()
			reporting := g.r.launchers.sessions[workerToken]
			g.r.launchers.mu.Unlock()
			reporting.close()
			tc.adopt(t, g, loc)
			if obs := g.observed(loc); obs.Kind != tc.want || !strings.Contains(obs.Detail, tc.detail) {
				t.Fatalf("observed %s (%s), want %s naming %q", obs.Kind, obs.Detail, tc.want, tc.detail)
			}
		})
	}
}

func TestARoleWhoseLauncherDialsAMovedStreamWaitsForItsTurnUntilItsGenerationEnds(t *testing.T) {
	t.Parallel()
	g, loc := movedStreamRig(t)
	moved := movedAddress{connectFlag, movedStreamURL, testOptions().StreamURL}.String()
	for _, step := range []struct {
		what      string
		launcher  *shimwire.LauncherState
		want      runtime.ObservationKind
		afterTurn bool
	}{
		{what: "its launcher has not reached this daemon", want: runtime.StaleAddress, afterTurn: true},
		{what: "its launcher reached this daemon over the old address and runs the recorded generation",
			launcher: &shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: loc.Sandbox.Generation, PID: 42}},
			want:     runtime.StaleAddress, afterTurn: true},
		{what: "its launcher reports the recorded generation exited",
			launcher: &shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: loc.Sandbox.Generation, Code: 0}},
			want:     runtime.Gone},
	} {
		if step.launcher != nil {
			g.reportLauncher(workerToken, *step.launcher)
		}
		obs := g.observed(loc)
		if obs.Kind != step.want || obs.AfterTurn != step.afterTurn {
			t.Fatalf("%s: observed %s with AfterTurn=%t (%s), want %s with AfterTurn=%t", step.what, obs.Kind, obs.AfterTurn, obs.Detail, step.want, step.afterTurn)
		}
		if step.want == runtime.StaleAddress && !strings.Contains(obs.Detail, moved) {
			t.Errorf("%s: detail %q lacks %q", step.what, obs.Detail, moved)
		}
	}
}

// An exit the launcher reported is evidence of that exit after the launcher's route is gone,
// also when the same launcher says its hello again and loses the route before its report; loss of
// contact alone proves none.
func TestAnExitReportedBeforeALauncherLostContactEndsTheGeneration(t *testing.T) {
	t.Parallel()
	exited := func(loc runtime.Locator) shimwire.LauncherState {
		return shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: loc.Sandbox.Generation, Code: 143, Signal: "terminated"}}
	}
	ran := func(loc runtime.Locator) shimwire.LauncherState {
		return shimwire.LauncherState{Child: &shimwire.LauncherChild{Generation: loc.Sandbox.Generation, PID: 42}}
	}
	earlier := func(loc runtime.Locator) shimwire.LauncherState {
		return shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: loc.Sandbox.Generation - 1, Code: 0}}
	}
	current := testOptions().StreamURL
	for _, tc := range []struct {
		what      string
		connect   string
		noStatus  bool
		reported  func(loc runtime.Locator) shimwire.LauncherState
		want      runtime.ObservationKind
		afterTurn bool
		detail    string
	}{
		{what: "a moved stream, the recorded generation exited", connect: movedStreamURL, reported: exited,
			want: runtime.Gone, detail: "then its launcher lost contact with this daemon"},
		{what: "a moved stream, the recorded generation ran", connect: movedStreamURL, reported: ran,
			want: runtime.StaleAddress, afterTurn: true, detail: "has not reached this daemon"},
		{what: "a moved stream, an earlier generation exited", connect: movedStreamURL, reported: earlier,
			want: runtime.StaleAddress, afterTurn: true, detail: "has not reached this daemon"},
		{what: "the current stream, the recorded generation exited", connect: current, reported: exited,
			want: runtime.Gone, detail: "then its launcher lost contact with this daemon"},
		{what: "the current stream, the recorded generation ran", connect: current, reported: ran,
			want: runtime.Uncertain, detail: "launcher is disconnected"},
		{what: "the current stream with no container status, the recorded generation exited", connect: current, noStatus: true, reported: exited,
			want: runtime.Gone, detail: "then its launcher lost contact with this daemon"},
		{what: "the current stream with no container status, the recorded generation ran", connect: current, noStatus: true, reported: ran,
			want: runtime.Uncertain, detail: "Running has no status for container roles"},
	} {
		for _, order := range []string{"its stream closes, then it says its hello again", "it says its hello again before its stream closes"} {
			t.Run(tc.what+"/"+order, func(t *testing.T) {
				t.Parallel()
				var statuses []corev1.ContainerStatus
				if !tc.noStatus {
					statuses = []corev1.ContainerStatus{{Name: "roles", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}}
				}
				g, loc := launcherRigWith(t, tc.connect, statuses)
				if loc.Sandbox.Generation < 1 {
					t.Fatalf("the recorded generation is %d, want one with an earlier generation below it", loc.Sandbox.Generation)
				}
				want := func(step string) {
					t.Helper()
					obs := g.observed(loc)
					if obs.Kind != tc.want || obs.AfterTurn != tc.afterTurn || !strings.Contains(obs.Detail, tc.detail) {
						t.Fatalf("%s: observed %s with AfterTurn=%t (%s), want %s with AfterTurn=%t naming %q",
							step, obs.Kind, obs.AfterTurn, obs.Detail, tc.want, tc.afterTurn, tc.detail)
					}
				}
				g.reportLauncher(workerToken, tc.reported(loc))
				g.r.launchers.mu.Lock()
				reporting := g.r.launchers.sessions[workerToken]
				g.r.launchers.mu.Unlock()
				hello := func() *launcherSession {
					return g.r.launchers.accept(workerToken, launcherIssue(workerToken), g.keptSince(workerToken),
						shimwire.LauncherHello{LauncherID: reporting.id, PodUID: loc.Sandbox.PodUID})
				}
				var again *launcherSession
				if order == "its stream closes, then it says its hello again" {
					reporting.close()
					want("after its launcher reported and lost contact")
					again = hello()
				} else {
					again = hello()
				}
				want("after the same launcher's hello again, before its report")
				again.close()
				want("after that hello's stream closed before its report")
			})
		}
	}
}

// The exit a launcher reported before its stream closed is kept only while the runtime watches the
// claim: forgetting the claim, or its end under the watch, drops it, and a stream that closes after
// that keeps none. The claim taken up again at the same pod and generation reads its launcher as
// disconnected, not as an exit reported before.
func TestALostExitGoesWithTheClaimsWatch(t *testing.T) {
	t.Parallel()
	forget := func(g *rig, _ runtime.Locator) { g.r.forget(workerToken) }
	endUnderWatch := func(g *rig, loc runtime.Locator) { g.r.forgetIf(loc) }
	for _, tc := range []struct {
		what       string
		drop       func(*rig, runtime.Locator)
		closeFirst bool
	}{
		{what: "its stream closes, then the claim is forgotten", drop: forget, closeFirst: true},
		{what: "the claim is forgotten, then its stream closes", drop: forget},
		{what: "its stream closes, then the claim ends under its watch", drop: endUnderWatch, closeFirst: true},
		{what: "the claim ends under its watch, then its stream closes", drop: endUnderWatch},
	} {
		t.Run(tc.what, func(t *testing.T) {
			t.Parallel()
			g, loc := launcherRig(t, testOptions().StreamURL)
			want := func(step string, kind runtime.ObservationKind, detail string) {
				t.Helper()
				if obs := g.observed(loc); obs.Kind != kind || !strings.Contains(obs.Detail, detail) {
					t.Fatalf("%s: observed %s (%s), want %s naming %q", step, obs.Kind, obs.Detail, kind, detail)
				}
			}
			g.reportLauncher(workerToken, shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: loc.Sandbox.Generation}})
			g.r.launchers.mu.Lock()
			reporting := g.r.launchers.sessions[workerToken]
			g.r.launchers.mu.Unlock()
			if tc.closeFirst {
				reporting.close()
				want("while the claim is watched", runtime.Gone, "then its launcher lost contact with this daemon")
			}
			tc.drop(g, loc)
			reporting.close()
			if err := g.r.ReconcileOrphans(g.ctx, []runtime.Known{{Claim: workerToken, Locator: &loc}}, time.Hour); err != nil {
				t.Fatal(err)
			}
			want("after the claim left its watch and was taken up again", runtime.Uncertain, "role tester's launcher is disconnected")
		})
	}
}

// A move no turn waits for, in the record of the generation the claim runs, replaces it at once
// even while its launcher has not reached this daemon; a move every turn waits for does not.
func TestAMovedStreamBesideAGenerationsMoveNoTurnWaitsForIsReplacedAtOnceWhileItsLauncherIsUnreached(t *testing.T) {
	t.Parallel()
	brokered := func(o *Options) {
		o.AgentSecrets = &AgentSecrets{URL: testBrokerURL, Audience: "agent-secrets", TokenExpiry: time.Hour, ExchangeAudience: testExchangeAudience}
		o.DispatchURL, o.Dispatch = brokerDispatchFor(o.AgentSecrets)
	}
	stream := movedAddress{connectFlag, movedStreamURL, testOptions().StreamURL}.String()
	for name, tc := range map[string]struct {
		launched  func(*Options)
		afterTurn bool
		detail    string
	}{
		"its Dispatch URL moved": {
			launched: func(o *Options) { o.DispatchURL = "https://dispatch-old.internal.example" },
			detail:   movedAddress{"DISPATCH_URL", "https://dispatch-old.internal.example", testDispatchURL}.String(),
		},
		"its daemon URL moved": {
			launched:  func(o *Options) { o.DaemonURL = movedDaemonURL },
			afterTurn: true,
			detail:    "has not reached this daemon",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			launched := addressRuntime(t, func(o *Options) { moveStream(o); tc.launched(o) })
			labels := claimLabels(claim.RoleTester)
			sandboxName := SandboxName(workerToken)
			loc := sandboxLocator(workerToken, recorded)
			pod := podObject(sandboxName, recorded, sandboxUID, labels, corev1.PodStatus{Phase: corev1.PodRunning, ContainerStatuses: []corev1.ContainerStatus{{
				Name: workerContainer, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
			}}})
			pod.Spec = podOf(t, launched, workerSpec(t))
			record, err := launched.recordFor(claim.RoleTester, loc.Sandbox.Generation, launched.enrollsIn(&pod.Spec, claim.RoleTester), false)
			if err != nil {
				t.Fatal(err)
			}
			s := sandboxObject(t, sandboxName, sandboxUID, modeRunning, labels)
			s.SetAnnotations(map[string]string{addressesAnnotation(claim.RoleTester): record})
			g := newRig(t, []k8sruntime.Object{s, pod}, withoutController(), withOptions(brokered))
			obs := g.observed(loc)
			if obs.Kind != runtime.StaleAddress || obs.AfterTurn != tc.afterTurn || !strings.Contains(obs.Detail, stream) || !strings.Contains(obs.Detail, tc.detail) {
				t.Fatalf("observed %s with AfterTurn=%t (%s), want %s with AfterTurn=%t naming %q and %q",
					obs.Kind, obs.AfterTurn, obs.Detail, runtime.StaleAddress, tc.afterTurn, stream, tc.detail)
			}
		})
	}
}

func wantMovedStreamRefusal(t *testing.T, g *rig, loc runtime.Locator, call string, err error, took time.Duration) {
	t.Helper()
	moved := movedAddress{connectFlag, movedStreamURL, testOptions().StreamURL}.String()
	if err == nil || !strings.Contains(err.Error(), moved) {
		t.Fatalf("%s of a role whose launcher dials a moved stream = %v after %s, want a refusal naming %q", call, err, took, moved)
	}
	if took >= g.opts.BootTimeout {
		t.Fatalf("%s of a role whose launcher dials a moved stream took %s, want its refusal before the boot timeout %s", call, took, g.opts.BootTimeout)
	}
	if watched, ok := g.r.recorded(workerToken); !ok || watched.Incarnation != loc.Incarnation {
		t.Fatalf("%s returned with the watch holding %+v (%t), want the tester's process %s still in it", call, watched, ok, loc.Incarnation)
	}
	if frames := g.sent(workerToken); len(frames) != 0 {
		t.Fatalf("%s sent %v, want nothing: no launcher connected", call, frames)
	}
}

func TestSuspendOfAConnectedLauncherStillWaitsForTheStop(t *testing.T) {
	t.Parallel()
	for name, edit := range map[string]func(*rig, runtime.Locator){
		"its pod running": nil,
		"its pod back in workspace-init": func(g *rig, loc runtime.Locator) {
			g.editPod(loc.Sandbox.Name, "the pod store to see the pod back in workspace-init", func(p *corev1.Pod) {
				p.Status = inInit(terminated(initContainer, 1, "Error")).Status
			})
		},
		"its pod's stream moved since its launcher connected": func(g *rig, loc runtime.Locator) {
			g.update(g.pod(loc.Sandbox.Name), func(p *corev1.Pod) {
				for i := range p.Spec.Containers {
					c := &p.Spec.Containers[i]
					if flag := slices.Index(c.Command, connectFlag); flag >= 0 {
						c.Command = slices.Clone(c.Command)
						c.Command[flag+1] = movedStreamURL
					}
				}
			})
			g.eventually("the pod store to see the pod's launcher dial the moved stream", func() bool {
				p := g.r.storedPod(loc.Sandbox.Name)
				if p == nil {
					return false
				}
				_, moved := g.r.movedStream(p, loc.Sandbox.Container)
				return moved
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			held := make(chan struct{})
			release := sync.OnceFunc(func() { close(held) })
			t.Cleanup(release)
			g := newRig(t, nil, withHeldStops(held))
			loc := g.spawn(workerSpec(t))
			if edit != nil {
				edit(g, loc)
			}
			answered := make(chan error, 1)
			go func() { answered <- g.r.Stop(context.WithoutCancel(g.ctx), loc) }()
			g.eventually("the stop to reach the launcher", func() bool { return stopsSent(g, workerToken) == 1 })
			if testwait.Holds(testwait.Bounded(t, 300*time.Millisecond, time.Second), testwait.Poll, func() bool { return len(answered) > 0 }) {
				t.Fatalf("Stop returned %v before the launcher answered its stop", <-answered)
			}
			release()
			if err := testwait.Receive(t, "Stop's answer once the launcher answered its stop", answered); err != nil {
				t.Fatalf("Stop after the launcher answered = %v", err)
			}
			if got := stopsSent(g, workerToken); got != 1 {
				t.Fatalf("%d stops sent, want the one", got)
			}
		})
	}
}

func stopsSent(g *rig, token claim.Token) int {
	n := 0
	for _, frame := range g.sent(token) {
		if _, ok := frame.(shimwire.LauncherStop); ok {
			n++
		}
	}
	return n
}
