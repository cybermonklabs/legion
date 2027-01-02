package sandbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const frozenTestBoot = 2 * time.Second

func frozenNow(p *corev1.Pod) {
	if len(p.Spec.Containers) == 0 {
		p.Spec.Containers = []corev1.Container{{Name: runtime.IssuePodContainer}}
	}
	for i := range p.Spec.Containers {
		if p.Spec.Containers[i].Name == runtime.IssuePodContainer {
			p.Spec.Containers[i].ReadinessProbe = &corev1.Probe{}
		}
	}
	for i := range p.Status.ContainerStatuses {
		c := &p.Status.ContainerStatuses[i]
		c.Ready, c.State.Running = false, &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(rigNow.Add(-time.Hour))}
	}
	p.Status.Conditions = readyConditions(corev1.ConditionFalse, rigNow, corev1.ConditionFalse, rigNow)
}

func readyConditions(pod corev1.ConditionStatus, podSince time.Time, containers corev1.ConditionStatus, containersSince time.Time) []corev1.PodCondition {
	return []corev1.PodCondition{
		{Type: corev1.PodReady, Status: pod, LastTransitionTime: metav1.NewTime(podSince)},
		{Type: corev1.ContainersReady, Status: containers, LastTransitionTime: metav1.NewTime(containersSince)},
	}
}

func (g *rig) answers(name string) {
	g.t.Helper()
	g.update(g.pod(name), func(p *corev1.Pod) {
		frozenNow(p)
		for i := range p.Status.ContainerStatuses {
			p.Status.ContainerStatuses[i].Ready = true
		}
		p.Status.Conditions = readyConditions(corev1.ConditionTrue, rigNow, corev1.ConditionTrue, rigNow)
	})
	g.eventually("the pod store to hold a pod whose launcher answers", func() bool {
		pod := g.r.storedPod(name)
		return podServes(pod)
	})
}

func (g *rig) freeze(name, uid string) {
	g.t.Helper()
	g.update(g.pod(name), frozenNow)
	g.eventually("the pod store to hold frozen pod "+uid, func() bool {
		pod := g.r.storedPod(name)
		return pod != nil && string(pod.UID) == uid && g.r.frozen(pod)
	})
}

// neverAnswered shows a pod whose container has run for age and was not ready once.
func (g *rig) neverAnswered(name string, age time.Duration) {
	g.t.Helper()
	started := g.now.Load().Add(-age)
	g.update(g.pod(name), func(p *corev1.Pod) {
		frozenNow(p)
		containerStatus(p, runtime.IssuePodContainer).State.Running.StartedAt = metav1.NewTime(started)
		p.Status.Conditions = readyConditions(corev1.ConditionFalse, started, corev1.ConditionFalse, started)
	})
	g.eventually("the pod store to hold a pod that never answered", func() bool {
		pod := g.r.storedPod(name)
		return unanswered(pod) && !g.r.frozen(pod) &&
			containerStatus(pod, runtime.IssuePodContainer).State.Running.StartedAt.Time.Equal(started)
	})
}

func (g *rig) endPod(name string) {
	g.t.Helper()
	if err := g.kube.Tracker().Delete(podsGVR, testNamespace, name); err != nil {
		g.t.Errorf("delete pod %s: %v", name, err)
	}
}

func withPodFailures(told chan<- runtime.PodFailure) rigOption {
	return withOptions(func(o *Options) {
		o.PodFailed = func(_ context.Context, f runtime.PodFailure) error { told <- f; return nil }
	})
}

func (g *rig) endedAsFrozen(name string) bool {
	s := g.sandbox(name)
	return s.mode() == modeSuspended && s.Annotations[endedPodAnnotation] != ""
}

func TestTheIssuePodConfiguresThirtyFailedLauncherProbes(t *testing.T) {
	t.Parallel()
	r, err := configure(goldenOptions())
	if err != nil {
		t.Fatal(err)
	}
	template := r.podTemplate(launchOf(t, r, workerSpec(t)))
	roles := containerNamed(t, template.Spec, "roles")
	p := roles.ReadinessProbe
	if p == nil || p.HTTPGet == nil || p.HTTPGet.Path != "/readyz" || p.HTTPGet.Port.IntValue() != 8170 {
		t.Fatalf("roles readiness probe = %+v, want HTTP GET /readyz on port 8170", p)
	}
	if p.PeriodSeconds != 10 || p.FailureThreshold != 30 {
		t.Errorf("roles readiness probe runs every %d seconds with threshold %d, want 10 seconds and 30 consecutive failures", p.PeriodSeconds, p.FailureThreshold)
	}
}

func TestAPodIsFrozenOnlyWhenItsRunningLauncherStoppedAnswering(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		edit func(*corev1.Pod)
		want bool
	}{
		{"its launcher stopped answering", func(*corev1.Pod) {}, true},
		{"only its node is silent", func(p *corev1.Pod) {
			p.Status.Conditions[0].Status = corev1.ConditionUnknown
			p.Status.Conditions[0].Reason = "NodeStatusUnknown"
			containerStatus(p, runtime.IssuePodContainer).Ready = true
		}, false},
		{"the pod is unready but its launcher still answers", func(p *corev1.Pod) {
			containerStatus(p, runtime.IssuePodContainer).Ready = true
		}, false},
		{"only a sidecar is unready", func(p *corev1.Pod) {
			containerStatus(p, runtime.IssuePodContainer).Ready = true
			p.Status.ContainerStatuses = append([]corev1.ContainerStatus{{Name: "sidecar", State: p.Status.ContainerStatuses[0].State}}, p.Status.ContainerStatuses...)
		}, false},
		{"its launcher is unready while a sidecar answers", func(p *corev1.Pod) {
			p.Status.ContainerStatuses = append([]corev1.ContainerStatus{{Name: "sidecar", Ready: true}}, p.Status.ContainerStatuses...)
		}, true},
		{"its launcher status is absent", func(p *corev1.Pod) {
			p.Status.ContainerStatuses[0].Name = "sidecar"
		}, false},
		{"it was never ready since its container started", func(p *corev1.Pod) {
			p.Status.Conditions[1].LastTransitionTime = p.Status.ContainerStatuses[0].State.Running.StartedAt
		}, false},
		{"its container has no probe", func(p *corev1.Pod) { p.Spec.Containers[0].ReadinessProbe = nil }, false},
		{"it is being deleted", func(p *corev1.Pod) { now := metav1.NewTime(rigNow); p.DeletionTimestamp = &now }, false},
		{"its container ended", func(p *corev1.Pod) {
			p.Status.ContainerStatuses[0].State = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1}}
		}, false},
		{"it has not started", func(p *corev1.Pod) { p.Status.Phase = corev1.PodPending }, false},
		{"its containers are ready", func(p *corev1.Pod) { p.Status.Conditions[1].Status = corev1.ConditionTrue }, false},
		{"the kubelet marked it for less than one whole probe, after its node was silent", func(p *corev1.Pod) {
			probeEveryTenSeconds(p)
			p.Status.Conditions = readyConditions(corev1.ConditionFalse, rigNow.Add(-2*time.Minute), corev1.ConditionFalse, rigNow.Add(-19*time.Second))
		}, false},
		{"the kubelet marked it for one whole probe", func(p *corev1.Pod) {
			probeEveryTenSeconds(p)
			p.Status.Conditions = readyConditions(corev1.ConditionFalse, rigNow.Add(-20*time.Second), corev1.ConditionFalse, rigNow.Add(-20*time.Second))
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pod := podObject("frozen", recorded, sandboxUID, nil, runningStatus())
			frozenNow(pod)
			tc.edit(pod)
			r := &Runtime{now: func() time.Time { return rigNow }}
			if got := r.frozen(pod); got != tc.want {
				t.Errorf("frozen = %t, want %t", got, tc.want)
			}
		})
	}
}

func probeEveryTenSeconds(p *corev1.Pod) {
	p.Spec.Containers[0].ReadinessProbe = &corev1.Probe{PeriodSeconds: 10, TimeoutSeconds: 10, FailureThreshold: 30}
}

// The times are those of a pod on a real node whose kubelet was stopped for two minutes and then started.
func TestAKubeletThatStartsAgainAfterItsNodeWasSilentEndsNoPod(t *testing.T) {
	t.Parallel()
	told := make(chan runtime.PodFailure, 1)
	g := runningIssuePod(t, withPodFailures(told))
	name, loc := SandboxName(workerToken), rolesLocator(workerToken, recorded)
	g.answers(name)
	silent, started, asked := rigNow.Add(43*time.Second), rigNow.Add(121*time.Second), rigNow.Add(128*time.Second)
	for _, look := range []struct {
		name       string
		at         time.Time
		answers    bool
		conditions []corev1.PodCondition
	}{
		{"its node is silent", silent, true, readyConditions(corev1.ConditionFalse, silent, corev1.ConditionTrue, rigNow)},
		{"the new kubelet has not asked its launcher yet", started, false, readyConditions(corev1.ConditionFalse, silent, corev1.ConditionFalse, started)},
		{"the new kubelet asked its launcher", asked, true, readyConditions(corev1.ConditionTrue, asked, corev1.ConditionTrue, asked)},
	} {
		g.now.Store(&look.at)
		g.editPod(name, "the pod store to hold the pod when "+look.name, func(p *corev1.Pod) {
			probeEveryTenSeconds(p)
			p.Status.ContainerStatuses[0].Ready, p.Status.Conditions = look.answers, look.conditions
		})

		obs := g.observed(loc)
		_, _, searched := g.r.FindTaskProcess(g.ctx, workerToken, 1)

		if strings.Contains(obs.Detail, "ending the pod") || searched != nil && strings.Contains(searched.Error(), "ending the pod") {
			t.Fatalf("when %s, the daemon observed %q and its search said %v; want the pod to stay", look.name, obs.Detail, searched)
		}
	}
	if mode := g.sandbox(name).mode(); mode != modeRunning || len(told) != 0 {
		t.Errorf("the Sandbox is %s with %d words of a failed pod, want a pod that runs on and no word", mode, len(told))
	}
}

func TestADaemonThatStartsSoonAfterALauncherStoppedEndsThePodAfterOneWholeProbe(t *testing.T) {
	t.Parallel()
	labels := claimLabels(claim.RoleTester)
	name, loc := SandboxName(workerToken), rolesLocator(workerToken, recorded)
	pod := podObject(name, recorded, sandboxUID, labels, runningStatus())
	frozenNow(pod)
	probeEveryTenSeconds(pod)
	told := make(chan runtime.PodFailure, 4)
	g := newRig(t, []k8sruntime.Object{sandboxObject(t, name, sandboxUID, modeRunning, labels), pod}, withoutController(), withPodFailures(told))
	g.advance(20*time.Second - 100*time.Millisecond)
	if err := g.r.ReconcileOrphans(g.ctx, []runtime.Known{{Claim: workerToken, Locator: &loc}}, time.Hour); err != nil {
		t.Fatal(err)
	}
	observations, err := g.r.Observe(g.ctx)
	if err != nil {
		t.Fatal(err)
	}
	if obs := next(t, observations); strings.Contains(obs.Detail, "ending the pod") || g.sandbox(name).mode() != modeRunning {
		t.Fatalf("observed %+v with the Sandbox %s before one whole probe was over, want the pod to stay", obs, g.sandbox(name).mode())
	}
	g.advance(100 * time.Millisecond)

	g.eventually("the daemon to end the pod although nothing changed in it", func() bool {
		select {
		case <-observations:
		default:
		}
		return g.endedAsFrozen(name)
	})

	if f := testwait.Receive(t, "the word of the frozen pod", told); !f.Frozen || f.PodUID != recorded {
		t.Errorf("the daemon was told %+v, want frozen pod %s", f, recorded)
	}
	if len(told) != 0 {
		t.Errorf("the daemon was told again: %+v, want one word of one pod", <-told)
	}
}

func TestAPodIsEndedOnlyForAnUnresponsiveLauncherInARunningSandbox(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		mode  string
		state func(*corev1.Pod)
		ends  bool
	}{
		{"launcher froze", modeRunning, func(*corev1.Pod) {}, true},
		{"node status is missing", modeRunning, func(p *corev1.Pod) {
			p.Status.Conditions[0].Status = corev1.ConditionUnknown
			p.Status.Conditions[0].Reason = "NodeStatusUnknown"
			containerStatus(p, runtime.IssuePodContainer).Ready = true
		}, false},
		{"sandbox is suspended", modeSuspended, func(*corev1.Pod) {}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			labels := claimLabels(claim.RoleTester)
			name, loc := SandboxName(workerToken), rolesLocator(workerToken, recorded)
			pod := podObject(name, recorded, sandboxUID, labels, runningStatus())
			frozenNow(pod)
			tc.state(pod)
			told := make(chan runtime.PodFailure, 1)
			g := newRig(t, []k8sruntime.Object{sandboxObject(t, name, sandboxUID, tc.mode, labels), pod},
				withoutController(), withPodFailures(told))

			if _, err := g.r.endPodThatIs(g.ctx, g.r.frozen, loc); err != nil {
				t.Fatal(err)
			}
			if got := g.endedAsFrozen(name); got != tc.ends {
				t.Errorf("pod marked ended for a freeze = %t, want %t", got, tc.ends)
			}
			if tc.ends {
				if failure := testwait.Receive(t, "a report of the frozen launcher", told); !failure.Frozen || failure.PodUID != recorded {
					t.Errorf("reported %+v, want a freeze of %s", failure, recorded)
				}
			} else if len(told) != 0 {
				t.Errorf("reported %+v, want no pod failure", <-told)
			}
		})
	}
}

func TestALookEndsAFrozenPodAndItsAgentDiedAlsoWhileThePodStays(t *testing.T) {
	t.Parallel()
	told := make(chan runtime.PodFailure, 4)
	g := runningIssuePod(t, withPodFailures(told))
	name, loc := SandboxName(workerToken), rolesLocator(workerToken, recorded)
	g.answers(name)
	if obs := g.observed(loc); obs.Kind == runtime.Gone || g.sandbox(name).mode() != modeRunning {
		t.Fatalf("observed %+v with the Sandbox %s, want a pod that answers to stay", obs, g.sandbox(name).mode())
	}
	g.freeze(name, recorded)

	g.eventually("the agent of the frozen pod to be seen as gone", func() bool { return g.observed(loc).Kind == runtime.Gone })

	obs := g.observed(loc)
	if obs.Displaced || obs.EndReading == runtime.PodEndNotOurs || !strings.Contains(obs.PodEnd, "did not answer") || obs.Cause.Kind != runtime.DeathPodFroze {
		t.Errorf("observed %+v, want an agent that died in a pod that the daemon ended because its launcher did not answer", obs)
	}
	if !g.endedAsFrozen(name) || g.pod(name) == nil {
		t.Errorf("the Sandbox is %s with %v and the pod is there: %t; want it suspended over a pod that is still there",
			g.sandbox(name).mode(), g.sandbox(name).Annotations, g.pod(name) != nil)
	}
	if f := testwait.Receive(t, "the word of the frozen pod", told); !f.Frozen || f.Issue != testTree || f.PodUID != recorded {
		t.Errorf("the daemon was told %+v, want frozen pod %s of %s", f, recorded, testTree)
	}
	if len(told) != 0 {
		t.Errorf("the daemon was told again: %+v, want one word of one pod", <-told)
	}
}

func (g *rig) asksBriefly() {
	g.r.answerWait, g.r.lastAnswerWait = 50*time.Millisecond, 50*time.Millisecond
}

func (g *rig) asksBrieflyIf(nobodyAnswers bool) {
	if nobodyAnswers {
		g.asksBriefly()
	}
}

func (g *rig) questionEnds(sandbox, pod string) {
	g.t.Helper()
	g.eventually("the question to the launchers of the pod to end", func() bool {
		_, asks := g.r.asking.Load(pod)
		return !asks && !g.r.turnHeld(sandbox)
	})
}

func (g *rig) connectDeaf(token claim.Token, running uint64) {
	g.deafLauncher = true
	g.connectRunning(token, running)
	g.deafLauncher = false
}

func TestALookEndsAPodThatNeverAnsweredKubernetesOnlyIfItsLaunchersAreSilentToTheDaemonToo(t *testing.T) {
	t.Parallel()
	const (
		gone       = "no launcher is connected"
		deaf       = "a launcher is connected and answers nothing"
		answering  = "a launcher answers"
		dialsAgain = "a launcher connects while the daemon waits"
		otherDials = "the launcher of another role connects while the daemon waits"
		otherLives = "a launcher answers nothing and the one of another role connects"
		closing    = "the daemon closed its listener"
		starting   = "a start holds the turn of the pod for a while"
		replaced   = "another pod takes its place while a start holds the turn"
		released   = "the project is released"
		lateDials  = "the launcher of another role connects after the wait and before the end"
		lateAnswer = "a launcher answers while the daemon waits for the turn of the pod"
	)
	for _, tc := range []struct {
		launcher string
		age      time.Duration
		ends     bool
		ready    bool
	}{
		{launcher: gone, age: frozenTestBoot, ends: true},
		{launcher: deaf, age: frozenTestBoot, ends: true},
		{launcher: deaf, age: frozenTestBoot - time.Second, ready: true},
		{launcher: answering, age: 3 * frozenTestBoot},
		{launcher: dialsAgain, age: frozenTestBoot},
		{launcher: otherDials, age: frozenTestBoot},
		{launcher: otherLives, age: frozenTestBoot},
		{launcher: closing, age: frozenTestBoot},
		{launcher: starting, age: frozenTestBoot, ends: true},
		{launcher: replaced, age: frozenTestBoot},
		{launcher: released, age: frozenTestBoot},
		{launcher: lateDials, age: frozenTestBoot},
		{launcher: lateAnswer, age: frozenTestBoot},
	} {
		t.Run(fmt.Sprintf("%s %s after the start", tc.launcher, tc.age), func(t *testing.T) {
			t.Parallel()
			told := make(chan runtime.PodFailure, 4)
			listenerClosed := make(chan struct{})
			g := runningIssuePod(t, withPodFailures(told), withMeasuredBootTimeout(frozenTestBoot),
				withOptions(func(o *Options) {
					o.LaunchersClosed = listenerClosed
					o.ProjectReleaseHolds = func() bool { return tc.launcher == released }
				}))
			name, loc := SandboxName(workerToken), rolesLocator(workerToken, recorded)
			if tc.launcher == closing {
				close(listenerClosed)
			}
			g.asksBrieflyIf(tc.ends || tc.launcher == closing || tc.launcher == released || tc.launcher == lateAnswer)
			switch tc.launcher {
			case lateDials:
				g.r.answerWait = 50 * time.Millisecond
			case replaced:
				g.r.answerWait, g.r.lastAnswerWait = 50*time.Millisecond, time.Hour
			case deaf, otherLives:
				g.connectDeaf(workerToken, loc.Sandbox.Generation)
			case answering:
				g.connectRunning(workerToken, loc.Sandbox.Generation)
			}
			g.neverAnswered(name, tc.age)
			startEnds := func() {}
			if tc.launcher == starting || tc.launcher == replaced || tc.launcher == lateAnswer {
				release, err := g.r.lockPod(g.ctx, name)
				if err != nil {
					t.Fatal(err)
				}
				startEnds = release
			}

			if obs := g.observed(loc); obs.Kind == runtime.Gone {
				t.Fatalf("observed %+v, want the agent to stand until the pod is ended", obs)
			}
			if tc.launcher == dialsAgain || tc.launcher == otherDials || tc.launcher == otherLives {
				release, free := g.r.tryLockPod(name)
				if !free {
					t.Fatal("the question holds the turn of the pod, so no stop, delete or start gets through")
				}
				release()
			}
			switch tc.launcher {
			case dialsAgain:
				g.connectRunning(workerToken, loc.Sandbox.Generation)
			case otherDials, otherLives:
				g.connectRunning(otherToken, loc.Sandbox.Generation)
			case starting, lateAnswer:
				if testwait.Holds(4*g.r.answerWait, testwait.Poll, func() bool { return g.endedAsFrozen(name) }) {
					t.Error("the daemon ended the pod under the turn of a start")
				}
				if tc.launcher == lateAnswer {
					g.r.launchers.Lives(recorded)
				}
				startEnds()
			case replaced:
				g.endPod(name)
				next := podObject(name, "uid-of-the-next-pod", sandboxUID, claimLabels(claim.RoleTester), runningStatus())
				if err := g.kube.Tracker().Add(next); err != nil {
					t.Fatal(err)
				}
				g.eventually("the pod store to hold the next pod", func() bool { pod := g.r.storedPod(name); return pod != nil && pod.UID == next.UID })
				g.neverAnswered(name, tc.age)
				startEnds()
			case lateDials:
				g.eventually("the daemon to take the turn of the pod", func() bool { return g.r.turnHeld(name) })
				g.connectRunning(otherToken, loc.Sandbox.Generation)
			}
			if tc.ready {
				g.answers(name)
				later := g.now.Load().Add(3 * frozenTestBoot)
				g.now.Store(&later)
				if obs := g.observed(loc); obs.Kind == runtime.Gone {
					t.Fatalf("observed %+v, want the agent of a slow start to stand", obs)
				}
			}

			if !tc.ends {
				g.questionEnds(name, recorded)
				if mode := g.sandbox(name).mode(); mode != modeRunning || len(told) != 0 {
					t.Errorf("the Sandbox is %s after %d pod failures, want the pod to stay", mode, len(told))
				}
				if tc.launcher == answering && len(g.sent(workerToken)) == 0 {
					t.Error("the daemon did not ask the launcher")
				}
				return
			}
			g.eventually("the daemon to end the pod after one look", func() bool { return g.endedAsFrozen(name) })
			g.eventually("the agent of the silent pod to be seen as gone", func() bool { return g.observed(loc).Kind == runtime.Gone })
			if obs := g.observed(loc); obs.Cause.Kind != runtime.DeathPodFroze || !g.endedAsFrozen(name) {
				t.Errorf("observed %+v with the Sandbox %s, want an agent that died in a frozen pod that the daemon ended", obs, g.sandbox(name).mode())
			}
			if f := testwait.Receive(t, "the word of the silent pod", told); !f.Frozen || f.PodUID != recorded {
				t.Errorf("the daemon was told %+v, want frozen pod %s", f, recorded)
			}
			if len(told) != 0 {
				t.Errorf("the daemon was told again: %+v, want one word of one pod", <-told)
			}
		})
	}
}

func neverReadyPodOfAStart(t *testing.T, options ...rigOption) (*rig, runtime.Locator) {
	t.Helper()
	g := newRig(t, nil, append([]rigOption{withMeasuredBootTimeout(frozenTestBoot), withPodFailures(make(chan runtime.PodFailure, silentEndTries))}, options...)...)
	loc := g.spawn(workerSpec(t))
	for _, s := range g.r.launchers.Sessions() {
		s.Close()
	}
	g.neverAnswered(loc.Sandbox.Name, frozenTestBoot)
	g.asksBriefly()
	return g, loc
}

func TestTheEndOfASilentPodAndANewLauncherExcludeEachOther(t *testing.T) {
	t.Parallel()
	reset := errors.New("read tcp 10.0.0.1:443: connection reset by peer")
	for _, tc := range []struct {
		name     string
		answers  []error
		lands    bool
		thaws    bool
		requests int32
		ended    bool
	}{
		{name: "the API server takes the end", requests: 1, ended: true},
		{name: "the API server refuses the end", answers: []error{capturedAnswer(t, "forbidden").statusError(t)}, requests: 1},
		{name: "the answer to an end that landed is lost", answers: []error{reset}, lands: true, requests: 1, ended: true},
		{name: "the request for the end is lost", answers: []error{reset}, requests: 2, ended: true},
		{name: "the API server gives up on the end once", answers: []error{apierrors.NewTimeoutError("etcd did not answer", 1)}, requests: 2, ended: true},
		{name: "the request for the end is lost and the pod becomes ready", answers: []error{reset}, thaws: true, requests: 1},
		{name: "each request for the end is lost", answers: slices.Repeat([]error{reset}, silentEndTries), requests: silentEndTries},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var requests, taken atomic.Int32
			var g *rig
			var loc runtime.Locator
			dials := func() bool {
				handler, _, _ := g.r.LauncherResolver()(rigLauncherHello(g, loc.Sandbox.Name, loc.Sandbox.PodUID, claim.RoleTester))
				return handler != nil
			}
			g, loc = neverReadyPodOfAStart(t, func(rig *rig, _ *Options) {
				rig.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
					patch := a.(k8stesting.PatchAction)
					if !modePatched(t, string(patch.GetPatch()), modeSuspended) {
						return false, nil, nil
					}
					if dials() {
						taken.Add(1)
					}
					n := int(requests.Add(1))
					if n > len(tc.answers) {
						return false, nil, nil
					}
					if tc.lands {
						if _, _, err := k8stesting.ObjectReaction(rig.dyn.Tracker())(a); err != nil {
							t.Error(err)
						}
						rig.endPod(patch.GetName())
						rig.eventually("the pod store to hold the ended pod no more", func() bool { return rig.r.storedPod(patch.GetName()) == nil })
					}
					if tc.thaws {
						rig.answers(patch.GetName())
					}
					return true, nil, tc.answers[n-1]
				})
			})

			ended := g.r.endIfSilent(g.ctx, loc)

			if ended != tc.ended || g.endedAsFrozen(loc.Sandbox.Name) != tc.ended || requests.Load() != tc.requests {
				t.Errorf("the daemon says ended %t and the pod ended %t after %d requests, want %t after %d", ended, g.endedAsFrozen(loc.Sandbox.Name), requests.Load(), tc.ended, tc.requests)
			}
			if taken.Load() != 0 {
				t.Error("the daemon took a launcher while it ended its pod")
			}
			if connected := dials(); connected == tc.ended {
				t.Errorf("the daemon took the next launcher of the pod: %t, want %t", connected, !tc.ended)
			}
		})
	}
}

func TestALauncherThatConnectsInTheLastQuestionAndDoesNotTellItsStateKeepsItsPodForOneMoreQuestion(t *testing.T) {
	t.Parallel()
	g, loc := neverReadyPodOfAStart(t)
	g.r.lastAnswerWait = time.Second
	begun := make(chan bool, 1)
	go func() { begun <- g.r.endIfSilent(g.ctx, loc) }()
	g.eventually("the last question", func() bool { return g.r.turnHeld(loc.Sandbox.Name) })
	if handler, _, reason := g.r.LauncherResolver()(rigLauncherHello(g, loc.Sandbox.Name, loc.Sandbox.PodUID, claim.RoleTester)); handler == nil {
		t.Fatalf("the daemon refused a launcher before the end: %s", reason)
	}
	if testwait.Receive(t, "the end of the question", begun) || g.endedAsFrozen(loc.Sandbox.Name) {
		t.Fatal("the daemon ended the pod of a launcher that had connected a moment ago")
	}
	g.asksBriefly()
	if !g.r.endIfSilent(g.ctx, loc) || !g.endedAsFrozen(loc.Sandbox.Name) {
		t.Error("a launcher that never told its state keeps a frozen pod")
	}
}

func TestALauncherThatTheDaemonCannotJudgeKeepsItsPod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                    string
		token                   string
		unbound, inLastQuestion bool
		failing                 string
		staysJudged, ended      bool
		answer                  string
	}{
		{name: "its Secret cannot be read", failing: "get", answer: "launcher credential is unavailable"},
		{name: "its Secret cannot be bound to the pod", unbound: true, failing: "update", answer: "launcher pod could not be bound to its Secret epoch"},
		{name: "its Secret is not bound yet and the last question holds the turn of the pod", unbound: true, inLastQuestion: true,
			answer: "launcher pod UID is not bound to its Secret epoch"},
		{name: "its Secret is still read when the last question ends", failing: "get", inLastQuestion: true, staysJudged: true,
			answer: "launcher credential is unavailable"},
		{name: "its token is wrong", token: "the-token-of-another-pod", ended: true, answer: "launcher token is not current"},
		{name: "its token is wrong, which the daemon sees as it binds the pod", token: "the-token-before", unbound: true, ended: true,
			answer: "launcher token is not current"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g, loc := neverReadyPodOfAStart(t)
			g.r.answerWait, g.r.lastAnswerWait = time.Second, time.Second
			if !tc.ended && !tc.staysJudged {
				g.r.lastAnswerWait = time.Hour
			}
			name := loc.Sandbox.Name
			secret := roleSecretName(name, claim.RoleTester)
			hello := rigLauncherHello(g, name, loc.Sandbox.PodUID, claim.RoleTester)
			if tc.unbound {
				editSecret(g, secret, func(s *corev1.Secret) { s.Annotations[launcherPodUIDAnnotation] = "uid-of-the-pod-before" })
				g.r.cacheLauncherCredential(g.sandbox(name), g.secret(secret))
			}
			if tc.token != "" {
				hello.Token = tc.token
			}
			if tc.token != "" && tc.unbound {
				cached := g.secret(secret).DeepCopy()
				cached.Data[LauncherTokenFile] = []byte(tc.token)
				g.r.cacheLauncherCredential(g.sandbox(name), cached)
			}
			read := make(chan struct{})
			if tc.failing != "" {
				if tc.failing == "get" {
					g.r.launcherAuth.forget(secret)
				}
				g.kube.PrependReactor(tc.failing, "secrets", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
					if tc.staysJudged {
						<-read
					}
					return true, nil, errors.New("the API server serves no Secrets")
				})
			}
			question, over, answers := make(chan bool, 1), make(chan struct{}), make(chan string, 1)
			go func() { question <- g.r.endIfSilent(g.ctx, loc) }()
			if tc.inLastQuestion {
				g.eventually("the last question", func() bool { return g.r.turnHeld(name) })
			}
			var enough <-chan time.Time
			if tc.ended {
				enough = time.After(g.r.answerWait / 2)
			}
			go func() {
				for first := true; ; first = false {
					_, _, answer := g.r.LauncherResolver()(hello)
					if first {
						answers <- answer
					}
					select {
					case <-over:
						return
					case <-enough:
						return
					case <-time.After(20 * time.Millisecond):
					}
				}
			}()

			ended := testwait.Receive(t, "the end of the question", question)
			close(over)
			close(read)

			if ended != tc.ended || g.endedAsFrozen(name) != tc.ended {
				t.Errorf("the daemon says ended %t and the pod ended %t, want %t", ended, g.endedAsFrozen(name), tc.ended)
			}
			if answer := testwait.Receive(t, "the answer to the hello", answers); answer != tc.answer {
				t.Errorf("the daemon answered the hello with %q, want %q", answer, tc.answer)
			}
		})
	}
}

func TestNoPodEndsForASilenceInWhichTheDaemonLostItsViewAndRefusedLaunchers(t *testing.T) {
	t.Parallel()
	lost := errors.New("the API server refuses the watch")
	feeds := map[string]func(*rig) *feed{
		"Sandboxes": func(g *rig) *feed { return &g.r.sandboxFeed },
		"pods":      func(g *rig) *feed { return &g.r.podFeed },
	}
	for name, of := range feeds {
		for _, tc := range []struct {
			when         string
			before, back bool
		}{
			{when: "before the first question", before: true},
			{when: "in the last question"},
			{when: "in the last question, and it is back before its end", back: true},
		} {
			t.Run(name+" "+tc.when, func(t *testing.T) {
				t.Parallel()
				g, loc := neverReadyPodOfAStart(t)
				hello := rigLauncherHello(g, loc.Sandbox.Name, loc.Sandbox.PodUID, claim.RoleTester)
				view, begun := of(g), make(chan bool, 1)
				breaks := func() {
					view.record(lost, g.r.now())
					if handler, _, _ := g.r.LauncherResolver()(hello); handler != nil {
						t.Error("the daemon took a launcher without its view")
					}
				}
				if tc.before {
					g.r.answerWait = time.Hour
					breaks()
				} else {
					g.r.lastAnswerWait = time.Second
				}
				go func() { begun <- g.r.endIfSilent(g.ctx, loc) }()
				if !tc.before {
					g.eventually("the last question", func() bool { return g.r.turnHeld(loc.Sandbox.Name) })
					breaks()
				}
				if tc.back {
					view.record(nil, g.r.now())
				}
				if testwait.Receive(t, "the end of the question", begun) || g.endedAsFrozen(loc.Sandbox.Name) {
					t.Fatal("the daemon ended the pod of a launcher that it refused")
				}
				view.record(nil, g.r.now())
				g.asksBriefly()
				if !g.r.endIfSilent(g.ctx, loc) || !g.endedAsFrozen(loc.Sandbox.Name) {
					t.Error("the silent pod did not end once the view was back")
				}
			})
		}
	}
}

func TestAPodThatAnEarlierDaemonEndedIsNoEndFromOutside(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, end string
		want      runtime.PodEndReading
	}{
		{"the daemon ended it for its silence", "the launcher of pod p on node n did not answer" + endedByDaemon, runtime.PodEndOurs},
		{"the daemon ended it on request", "somebody deleted the pod: its node is gone" + endedByDaemon, runtime.PodEndOurs},
		{"it ended for another reason before a start replaced it", "Evicted", runtime.PodEndNotOurs},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			labels, name := claimLabels(claim.RoleTester), SandboxName(workerToken)
			s := sandboxObject(t, name, sandboxUID, modeSuspended, labels)
			s.SetAnnotations(map[string]string{endedPodAnnotation: recorded, endedPodEndAnnotation: tc.end})
			pod, deleted := podObject(name, recorded, sandboxUID, labels, runningStatus()), metav1.NewTime(rigNow)
			pod.DeletionTimestamp = &deleted
			g := newRig(t, []k8sruntime.Object{s, pod}, withoutController())
			g.awaitEndReading(recorded)

			obs := g.observed(rolesLocator(workerToken, recorded))

			if obs.Kind != runtime.Gone || obs.EndReading != tc.want || obs.PodEnd != tc.end || obs.Displaced {
				t.Errorf("a daemon that started while the pod was being deleted observed %+v, want Gone, %s and the end %q", obs, tc.want, tc.end)
			}
		})
	}
}

func TestAFrozenPodThatEndedBeforeTheNextLookIsStillTheCauseOfItsAgentsEnd(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, froze string
		phase       corev1.PodPhase
		want        bool
	}{
		{"its containers failed", recorded, corev1.PodFailed, true},
		{"its containers succeeded", recorded, corev1.PodSucceeded, true},
		{"an earlier pod froze, and this one failed", "uid-pod-earlier", corev1.PodFailed, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			labels, name := claimLabels(claim.RoleTester), SandboxName(workerToken)
			s := sandboxObject(t, name, sandboxUID, modeSuspended, labels)
			s.SetAnnotations(map[string]string{endedPodAnnotation: tc.froze, frozenPodAnnotation: tc.froze,
				endedPodEndAnnotation: "the launcher of pod p on node n did not answer" + endedByDaemon})
			pod, deleted := podObject(name, recorded, sandboxUID, labels, runningStatus()), metav1.NewTime(rigNow)
			pod.DeletionTimestamp, pod.Status.Phase = &deleted, tc.phase
			g := newRig(t, []k8sruntime.Object{s, pod}, withoutController())

			obs := g.observed(rolesLocator(workerToken, recorded))

			if froze := obs.Cause.Kind == runtime.DeathPodFroze; obs.Kind != runtime.Gone || froze != tc.want {
				t.Errorf("observed %+v, want Gone, and as the end of a frozen pod: %t", obs, tc.want)
			}
		})
	}
}

func TestAFrozenPodThatEndedIsTheCauseOfItsAgentsEndAlsoBeforeTheSandboxStoreHearsOfIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, evicted string
		want          bool
	}{
		{"the frozen pod is evicted", recorded, true},
		{"the pod after the frozen one is evicted", "uid-pod-later", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			held := make(chan struct{})
			close(held)
			g := runningIssuePod(t, withPodFailures(make(chan runtime.PodFailure, 4)), withHeldSandboxInformer(held, make(chan struct{})))
			name, loc := SandboxName(workerToken), rolesLocator(workerToken, tc.evicted)
			g.answers(name)
			g.freeze(name, recorded)
			g.eventually("the daemon to end the frozen pod", func() bool {
				g.observed(rolesLocator(workerToken, recorded))
				return g.endedAsFrozen(name)
			})
			if tc.evicted != recorded {
				g.endPod(name)
				if err := g.kube.Tracker().Add(podObject(name, tc.evicted, sandboxUID, claimLabels(claim.RoleTester), runningStatus())); err != nil {
					t.Fatal(err)
				}
			}
			g.update(g.pod(name), func(p *corev1.Pod) { p.Status = endedPodStatus("Evicted") })
			g.eventually("the pod store to hold the evicted pod", func() bool {
				pod := g.r.storedPod(name)
				return pod != nil && string(pod.UID) == tc.evicted && terminal(pod)
			})
			if s, err := g.r.storedSandbox(name); err != nil || s == nil || s.Annotations[frozenPodAnnotation] != "" || g.sandbox(name).Annotations[frozenPodAnnotation] != recorded {
				t.Fatalf("the store holds the Sandbox %+v (%v) and the API %+v, want the mark of frozen pod %s in the API alone", s, err, g.sandbox(name), recorded)
			}

			obs := g.observed(loc)

			if froze := obs.Cause.Kind == runtime.DeathPodFroze; obs.Kind != runtime.Gone || obs.PodEnd == "" || froze != tc.want {
				t.Errorf("observed %+v, want Gone with the eviction, and as the end of a frozen pod: %t", obs, tc.want)
			}
		})
	}
}

func TestAReportThatWaitsKeepsNoFrozenPodAndALostConnectionEndsNone(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(takesReports))
	g.suspendDelay.Store(int64(time.Hour))
	spec := workerSpec(t)
	loc := g.spawn(spec)
	name := loc.Sandbox.Name
	g.answers(name)
	g.reportLauncher(spec.Claim, shimwire.LauncherState{UnsentReports: 1})
	dropLauncher(t, g, spec.Claim)
	later := rigNow.Add(10 * time.Minute)
	g.now.Store(&later)
	if obs := g.observed(loc); obs.Kind == runtime.Gone || g.sandbox(name).mode() != modeRunning {
		t.Fatalf("observed %+v with the Sandbox %s, want a pod that answers to stay ten minutes after its launcher's connection ended", obs, g.sandbox(name).mode())
	}
	g.freeze(name, loc.Sandbox.PodUID)

	g.eventually("the agent of the frozen pod to be seen as gone", func() bool { return g.observed(loc).Kind == runtime.Gone })

	if !g.endedAsFrozen(name) {
		t.Errorf("the Sandbox is %s with %v, want it suspended although a report of the pod is not sent", g.sandbox(name).mode(), g.sandbox(name).Annotations)
	}
}

func TestAFrozenPodIsRecordedBeforeItEnds(t *testing.T) {
	t.Parallel()
	var away atomic.Bool
	away.Store(true)
	asked, modes := make(chan string, 64), make(chan string, 64)
	var g *rig
	name, loc := SandboxName(workerToken), rolesLocator(workerToken, recorded)
	g = runningIssuePod(t, withOptions(func(o *Options) {
		o.PodFailed = func(_ context.Context, f runtime.PodFailure) error {
			asked <- f.PodUID
			if away.Load() {
				return errors.New("the store is away")
			}
			modes <- string(g.sandbox(name).mode())
			return nil
		}
	}))
	g.answers(name)
	g.freeze(name, recorded)
	g.observed(loc)
	if uid := testwait.Receive(t, "the try to record the frozen pod", asked); uid != recorded {
		t.Fatalf("the daemon was told of pod %s, want %s", uid, recorded)
	}
	g.eventually("a second try, because the first did not record it", func() bool { g.observed(loc); return len(asked) > 0 })
	if g.endedAsFrozen(name) {
		t.Fatal("the pod was ended before the daemon recorded that it did not answer")
	}
	away.Store(false)
	g.eventually("the recorded pod to be ended", func() bool { g.observed(loc); return g.endedAsFrozen(name) })
	if mode := testwait.Receive(t, "the Sandbox at the time of the record", modes); mode != string(modeRunning) {
		t.Errorf("the Sandbox was %s when the daemon recorded the pod, want %s", mode, modeRunning)
	}
}

func TestTheAgentOfAFrozenPodGoesOnInItsNewPod(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.suspendDelay.Store(int64(time.Hour))
	spec := workerSpec(t)
	loc := g.spawn(spec)
	name := loc.Sandbox.Name
	g.freeze(name, loc.Sandbox.PodUID)
	g.eventually("the agent to be seen as gone", func() bool { return g.observed(loc).Kind == runtime.Gone })
	g.eventually("the controller to delete the frozen pod", func() bool {
		pod := g.pod(name)
		return pod != nil && pod.DeletionTimestamp != nil
	})
	g.endPod(name)

	next := g.relaunchOnNewPod(loc, &spec)

	if obs := g.observed(next); obs.Kind == runtime.Gone {
		t.Errorf("observed %+v in the new pod, want a running agent", obs)
	}
}

func TestASearchForAnUnrecordedProcessEndsAFrozenPodAndFindsNoneInIt(t *testing.T) {
	t.Parallel()
	told := make(chan runtime.PodFailure, 4)
	g := newRig(t, nil, withPodFailures(told))
	g.suspendDelay.Store(int64(time.Hour))
	spec := workerSpec(t)
	loc := g.spawn(spec)
	name, uid := loc.Sandbox.Name, loc.Sandbox.PodUID
	g.answers(name)
	dropLauncher(t, g, spec.Claim)
	if _, found, err := g.r.FindTaskProcess(g.ctx, spec.Claim, spec.Generation); err == nil || found {
		t.Fatalf("the search found a process %t with error %v, want an error while the launcher is only not connected", found, err)
	}
	if mode := g.sandbox(name).mode(); mode != modeRunning {
		t.Fatalf("the Sandbox is %s, want a pod that answers its probe to stay", mode)
	}
	g.freeze(name, uid)

	g.eventually("the search to say that no process is left", func() bool {
		_, found, err := g.r.FindTaskProcess(g.ctx, spec.Claim, spec.Generation)
		return !found && err == nil
	})

	if !g.endedAsFrozen(name) || g.pod(name) == nil {
		t.Errorf("the Sandbox is %s with %v and the pod is there: %t; want it suspended over a pod that is still there",
			g.sandbox(name).mode(), g.sandbox(name).Annotations, g.pod(name) != nil)
	}
	if f := testwait.Receive(t, "the word of the frozen pod", told); !f.Frozen || f.PodUID != uid {
		t.Errorf("the daemon was told %+v, want frozen pod %s", f, uid)
	}
	if len(told) != 0 {
		t.Errorf("the daemon was told again: %+v, want one word of one pod", <-told)
	}
}

// The clock of the daemon does not move here, so each case is also a daemon that has just started.
func TestASearchEndsAPodThatNeverAnsweredInTheTimeOfAStart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                             string
		age                              time.Duration
		otherWorks, otherDeaf, connected bool
		ended                            bool
	}{
		{name: "its container is younger", age: frozenTestBoot - time.Second},
		{name: "its container is as old", age: frozenTestBoot, ended: true},
		{name: "its container is as old and another agent's launcher answers nothing", age: frozenTestBoot, otherDeaf: true, ended: true},
		{name: "its container is as old and another agent's launcher answers", age: frozenTestBoot, otherWorks: true},
		{name: "its container is as old and the launcher of the searched agent answers", age: frozenTestBoot, connected: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withMeasuredBootTimeout(frozenTestBoot))
			g.suspendDelay.Store(int64(time.Hour))
			g.asksBrieflyIf(!tc.otherWorks && !tc.connected)
			spec, other := workerSpec(t), rootSpec(t)
			loc := g.spawn(spec)
			name := loc.Sandbox.Name
			if at := g.spawn(other); at.Sandbox.PodUID != loc.Sandbox.PodUID {
				t.Fatalf("the two agents are in pods %s and %s, want one pod", at.Sandbox.PodUID, loc.Sandbox.PodUID)
			}
			if !tc.connected {
				dropLauncher(t, g, spec.Claim)
			}
			if !tc.otherWorks {
				dropLauncher(t, g, other.Claim)
			}
			if tc.otherDeaf {
				g.connectDeaf(other.Claim, other.Generation)
			}
			g.neverAnswered(name, tc.age)

			_, found, err := g.r.FindTaskProcess(g.ctx, spec.Claim, spec.Generation)

			if found != tc.connected || (err == nil) != tc.connected {
				t.Fatalf("the search found a process %t with error %v, want the process only if its launcher told of it", found, err)
			}
			if tc.ended {
				// A search that finds the turn of the pod taken leaves the end to the next one.
				g.eventually("the pod to be ended", func() bool {
					_, _, _ = g.r.FindTaskProcess(g.ctx, spec.Claim, spec.Generation)
					return g.endedAsFrozen(name)
				})
				return
			}
			g.questionEnds(name, loc.Sandbox.PodUID)
			if mode := g.sandbox(name).mode(); mode != modeRunning {
				t.Errorf("the Sandbox is %s, want the pod to stay", mode)
			}
		})
	}
}

func TestAFailedStartEndsAPodThatNeverAnsweredUnlessTheStartWasCutOrTheContainerIsYoung(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                string
		age                                 time.Duration
		cut, otherWorks, otherDeaf, ownDeaf bool
		ended                               bool
	}{
		{name: "the daemon stops during the wait", age: time.Hour, cut: true},
		{name: "the start runs out before the container had its time", age: frozenTestBoot - time.Second},
		{name: "the start runs out and another agent's launcher answers", age: time.Hour, otherWorks: true},
		{name: "the start runs out and another agent's launcher answers nothing", age: time.Hour, otherDeaf: true, ended: true},
		{name: "the start runs out and no launcher is connected", age: time.Hour, ended: true},
		{name: "the launcher of the agent is connected and does not stop its earlier process", age: time.Hour, ownDeaf: true, ended: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			told := make(chan runtime.PodFailure, 4)
			g := newRig(t, nil, withMeasuredBootTimeout(frozenTestBoot), withPodFailures(told),
				withOptions(func(o *Options) { o.TerminationGrace = time.Second }))
			g.suspendDelay.Store(int64(time.Hour))
			g.asksBrieflyIf(!tc.otherWorks)
			spec, other := workerSpec(t), rootSpec(t)
			name, step := g.spawn(other).Sandbox.Name, "wait for its role launcher"
			if tc.ownDeaf {
				g.spawn(spec)
				step = fmt.Sprintf("stop its earlier generation %d", spec.Generation)
			}
			g.neverAnswered(name, tc.age)
			if !tc.otherWorks {
				dropLauncher(t, g, other.Claim)
			}
			if tc.otherDeaf {
				g.connectDeaf(other.Claim, other.Generation)
			}
			if tc.ownDeaf {
				dropLauncher(t, g, spec.Claim)
				g.connectDeaf(spec.Claim, spec.Generation)
				spec.Generation++
			}
			g.autoStart.Store(false)
			start := func(cutAfter time.Duration) error {
				starting, cut := context.WithCancel(g.ctx)
				defer cut()
				failed := make(chan error, 1)
				go func() { _, err := g.r.Spawn(starting, spec); failed <- err }()
				if tc.cut {
					time.AfterFunc(cutAfter, cut)
				}
				return testwait.Receive(t, "the start", failed)
			}

			// A cut before the wait ends the start earlier and changes nothing, so the next one comes later.
			cutAfter := 10 * time.Millisecond
			err := start(cutAfter)
			for tc.cut && err != nil && !strings.Contains(err.Error(), step) && cutAfter < frozenTestBoot/2 {
				cutAfter *= 2
				err = start(cutAfter)
			}

			if err == nil || !strings.Contains(err.Error(), step) || errors.Is(err, context.Canceled) != tc.cut {
				t.Fatalf("the start ended with %v, want it to fail where it says %q, cut: %t", err, step, tc.cut)
			}
			if got := g.endedAsFrozen(name); got != tc.ended {
				t.Errorf("the Sandbox is %s with %v; want the pod ended: %t", g.sandbox(name).mode(), g.sandbox(name).Annotations, tc.ended)
			}
			ofPod := tc.ended || tc.age < frozenTestBoot
			if errors.Is(err, runtime.ErrPodFailed) != ofPod || (len(told) != 0) != ofPod {
				t.Errorf("the start ended with %v and %d failures of the pod, want a failure of the pod: %t, and else of its agent alone", err, len(told), ofPod)
			}
		})
	}
}

func TestAFailedStartInAnAdoptedWarmPodThatNeverAnsweredEndsThatPod(t *testing.T) {
	t.Parallel()
	g := newWarmRig(t, 1, withMeasuredBootTimeout(frozenTestBoot), withPodFailures(make(chan runtime.PodFailure, 4)))
	g.suspendDelay.Store(int64(time.Hour))
	g.asksBriefly()
	guest := g.awaitReadyGuests(1)[0]
	g.neverAnswered(guest.Name, time.Hour)
	g.autoStart.Store(false)
	failed := make(chan error, 1)

	go func() { _, err := g.r.Spawn(g.ctx, rootSpec(t)); failed <- err }()

	if err := testwait.Receive(t, "the start", failed); !errors.Is(err, runtime.ErrPodFailed) {
		t.Errorf("the start ended with %v, want a failure of the pod", err)
	}
	if !g.endedAsFrozen(guest.Name) {
		t.Errorf("the Sandbox is %s, want the pod ended", g.sandbox(guest.Name).mode())
	}
}

func TestADaemonNamesTheIssuePodsWithoutAProbeWhenItStartsAndEndsNone(t *testing.T) {
	t.Parallel()
	logs := &lockedLog{}
	labels := claimLabels(claim.RoleTester)
	name, loc := SandboxName(workerToken), rolesLocator(workerToken, recorded)
	old := podObject(name, recorded, sandboxUID, labels, runningStatus())
	frozenNow(old)
	old.Spec.Containers[0].ReadinessProbe = nil
	asked := podObject("pod-with-the-probe", "uid-pod-with-the-probe", "", labels, runningStatus())
	frozenNow(asked)
	g := newRig(t, []k8sruntime.Object{sandboxObject(t, name, sandboxUID, modeRunning, labels), old, asked}, withoutController(),
		withOptions(func(o *Options) {
			o.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
		}))
	later := rigNow.Add(24 * time.Hour)
	g.now.Store(&later)

	for range 3 {
		g.observed(loc)
		if _, _, err := g.r.FindTaskProcess(g.ctx, workerToken, 1); err != nil && strings.Contains(err.Error(), "ending the pod") {
			t.Fatalf("the search said %v, want it to end no pod without a probe", err)
		}
	}

	if mode := g.sandbox(name).mode(); mode != modeRunning {
		t.Errorf("the Sandbox is %s, want a pod without a probe to stay", mode)
	}
	said := slices.DeleteFunc(strings.Split(logs.String(), "\n"), func(line string) bool { return !strings.Contains(line, "no readiness probe") })
	if len(said) != 1 || !strings.Contains(said[0], name) || strings.Contains(said[0], asked.Name) {
		t.Errorf("the log says %q, want one line with pod %s and without %s", said, name, asked.Name)
	}
}

func TestAStartWaitsForAFrozenPodToGoAndTellsOfItsFailure(t *testing.T) {
	t.Parallel()
	told := make(chan runtime.PodFailure, 4)
	g := runningIssuePod(t, withMeasuredBootTimeout(frozenTestBoot), withPodFailures(told))
	name := SandboxName(workerToken)
	g.update(g.pod(name), func(p *corev1.Pod) { p.Spec.NodeName = "node-of-the-frozen-pod" })
	g.freeze(name, recorded)
	spec := workerSpec(t)
	spec.Generation = 2

	_, err := g.r.Spawn(g.ctx, spec)

	if got := steps(t, g.writes(), name); slices.Contains(got, "run") {
		t.Fatalf("wrote %v while the old pod was still there, want no request to run the replacement", got)
	}
	if !errors.Is(err, runtime.ErrPodFailed) {
		t.Fatalf("a start answered %v while the frozen pod was there, want a failure of the pod", err)
	}
	if pod := g.pod(name); pod == nil || string(pod.UID) != recorded {
		t.Errorf("the pod is %v, want the frozen one and no second", pod)
	}
	if f := testwait.Receive(t, "the word of the frozen pod", told); !f.Frozen || f.PodUID != recorded {
		t.Errorf("the daemon was told %+v first, want the frozen pod", f)
	}
	f := testwait.Receive(t, "the word of the failed start", told)
	if f.Frozen || f.WaitedIn != "" || f.Issue != testTree || f.Claim != spec.Claim || f.PodUID != recorded || f.Node != "node-of-the-frozen-pod" || f.Cause == "" {
		t.Errorf("the daemon was told %+v, want the failed start of %s, which waited for pod %s on its node", f, spec.Claim, recorded)
	}
}

func TestANativeTaskStartsAfterItsFrozenPodAndAnUnansweredReplacementAreGone(t *testing.T) {
	t.Parallel()
	told := make(chan runtime.PodFailure, 8)
	g := newRig(t, nil, withMeasuredBootTimeout(frozenTestBoot), withPodFailures(told))
	g.suspendDelay.Store(int64(time.Hour))
	g.asksBriefly()
	original := g.spawn(workerSpec(t))
	name, old := original.Sandbox.Name, original.Sandbox.PodUID
	spec := rootSpec(t)
	g.launcher(spec.Claim)
	var receipts []runtime.Locator
	saveOnly := errors.New("leave the task prepared in the original pod")
	spec.PrepareTaskPodStart = func(_ context.Context, loc runtime.Locator) error {
		receipts = append(receipts, loc)
		if len(receipts) == 1 {
			return saveOnly
		}
		return nil
	}
	if _, err := g.r.Spawn(g.ctx, spec); !errors.Is(err, saveOnly) || !errors.Is(err, runtime.ErrNoProcessStarted) {
		t.Fatalf("save the original prepared binding without starting it: %v", err)
	}
	if len(receipts) != 1 || receipts[0].Sandbox.PodUID != old || receipts[0].PreparedOn == nil {
		t.Fatalf("prepared %+v, want one receipt for pod %s", receipts, old)
	}

	g.freeze(name, old)
	spec.Generation++
	if _, err := g.r.Spawn(g.ctx, spec); !errors.Is(err, runtime.ErrNoProcessStarted) {
		t.Fatalf("start in the frozen pod: %v, want proof that it did not start", err)
	}
	g.eventually("the frozen pod to start terminating", func() bool {
		p := g.pod(name)
		return p != nil && string(p.UID) == old && p.DeletionTimestamp != nil
	})
	if _, err := g.r.Spawn(g.ctx, spec); !errors.Is(err, runtime.ErrTaskPodHeld) || !errors.Is(err, runtime.ErrNoProcessStarted) {
		t.Fatalf("retry while the frozen pod terminates: %v, want the start held", err)
	}
	failure := testwait.Receive(t, "the failure of the frozen pod", told)
	if !g.endedAsFrozen(name) || !failure.Frozen || failure.PodUID != old ||
		len(told) != 0 || len(receipts) != 1 || commandsOf(g.sent(spec.Claim)) != "" {
		t.Fatalf("frozen pod ended %t, reported %+v with %d extra reports, prepared %d receipts, sent %q",
			g.endedAsFrozen(name), failure, len(told), len(receipts), commandsOf(g.sent(spec.Claim)))
	}

	g.endPod(name)
	g.eventually("the pod store to forget the frozen pod", func() bool { return g.r.storedPod(name) == nil })
	if found, absent, err := g.r.ReadPreparedTaskStart(g.ctx, receipts[0]); err != nil || found || !absent {
		t.Fatalf("prepared start in the departed pod: found %t, absent %t, error %v", found, absent, err)
	}

	g.autoStart.Store(false)
	g.commandsMu.Lock()
	delete(g.wanted, spec.Claim)
	delete(g.wanted, original.Claim)
	g.commandsMu.Unlock()
	spec.Generation++
	waiting := spawnAsync(g, spec)
	g.eventually("a replacement pod to appear", func() bool { return g.pod(name) != nil })
	replacement := string(g.pod(name).UID)
	if replacement == old {
		t.Fatalf("the start reused frozen pod %s", old)
	}
	g.update(g.pod(name), func(p *corev1.Pod) { p.Status = runningStatusOf(p.Spec) })
	g.neverAnswered(name, time.Hour)
	failed := testwait.Receive(t, "the unanswered start", waiting)
	if !errors.Is(failed.err, runtime.ErrNoProcessStarted) || !errors.Is(failed.err, runtime.ErrPodFailed) {
		t.Fatalf("start in the unanswered replacement: %v, want a counted pod failure without a process", failed.err)
	}
	if !g.endedAsFrozen(name) || len(receipts) != 1 || commandsOf(g.sent(spec.Claim)) != "" {
		t.Fatalf("unanswered pod ended %t, prepared %d receipts, sent %q",
			g.endedAsFrozen(name), len(receipts), commandsOf(g.sent(spec.Claim)))
	}
	if failure := testwait.Receive(t, "the failure of the unanswered pod", told); failure.PodUID != replacement || !failure.Frozen || len(told) != 0 {
		t.Fatalf("unanswered pod %s: reported %+v and %d more, want its end alone", replacement, failure, len(told))
	}

	g.endPod(name)
	g.eventually("the pod store to forget the unanswered replacement", func() bool { return g.r.storedPod(name) == nil })
	g.autoStart.Store(true)
	spec.Generation++
	started := g.spawn(spec)
	if len(told) != 0 {
		t.Fatalf("the recovered start sent an extra pod failure report: %+v", <-told)
	}
	if started.Sandbox.PodUID == old || started.Sandbox.PodUID == replacement || len(receipts) != 2 ||
		receipts[1].Incarnation != started.Incarnation || receipts[1].Sandbox.PodUID != started.Sandbox.PodUID ||
		commandsOf(g.sent(spec.Claim)) != "start 4" {
		t.Fatalf("task prepared %+v and started %+v with commands %q, want one start with its new pod's receipt",
			receipts, started, commandsOf(g.sent(spec.Claim)))
	}
}

func TestAnUpdateWhoseOldPodDoesNotGoIsTold(t *testing.T) {
	t.Parallel()
	told := make(chan runtime.PodFailure, 4)
	g := newRig(t, nil, withPodFailures(told))
	g.suspendDelay.Store(int64(time.Hour))
	loc := g.spawn(workerSpec(t))
	ctx, cancel := context.WithTimeout(g.ctx, time.Second)
	defer cancel()

	err := g.r.ReplacePod(ctx, runtime.Known{Claim: loc.Claim, Locator: &loc}, stillDue)

	if err == nil {
		t.Fatal("the update ended while the old pod was there")
	}
	if f := testwait.Receive(t, "the word of the update", told); !f.Update || f.Frozen || f.Issue != testTree || f.PodUID != loc.Sandbox.PodUID || f.Cause == "" {
		t.Errorf("the daemon was told %+v, want the update that waited for pod %s", f, loc.Sandbox.PodUID)
	}
}

func TestAStartDoesNotEndTheNextPodBecauseTheStoreStillHoldsAFrozenOne(t *testing.T) {
	t.Parallel()
	told := make(chan runtime.PodFailure, 4)
	g := runningIssuePod(t, withMeasuredBootTimeout(frozenTestBoot), withPodFailures(told))
	name := SandboxName(workerToken)
	g.answers(name)
	next := g.pod(name).DeepCopy()
	next.UID = "uid-pod-next"
	g.freeze(name, recorded)
	g.kube.PrependReactor("get", "pods", func(k8stesting.Action) (bool, k8sruntime.Object, error) { return true, next.DeepCopy(), nil })
	spec := workerSpec(t)
	spec.Generation = 2

	_, err := g.r.Spawn(g.ctx, spec)

	if g.endedAsFrozen(name) {
		t.Errorf("the start ended pod %s, which answers, because the pod store still held frozen pod %s (the start said %v)", next.UID, recorded, err)
	}
	for len(told) > 0 {
		if f := <-told; f.Frozen {
			t.Errorf("the daemon was told %+v, want no word of a frozen pod that is gone", f)
		}
	}
}

func TestAPodWhoseLauncherNeverAnswersIsEndedWhenItsStartRunsOut(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		answers, unseen   bool
		runsFor           time.Duration
		ended, podsFailed bool
	}{
		{name: "it never answers", runsFor: frozenTestBoot, ended: true, podsFailed: true},
		{name: "its container is younger than the limit of a start", podsFailed: true},
		{name: "the daemon no longer reads the pods from Kubernetes", unseen: true, podsFailed: true},
		{name: "it answers the probe, and one agent's launcher does not connect", runsFor: frozenTestBoot, answers: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			told := make(chan runtime.PodFailure, 4)
			pods := &breakablePods{}
			g := newRig(t, nil, withMeasuredBootTimeout(frozenTestBoot), withPodFailures(told), withBreakablePods(pods))
			g.asksBriefly()
			g.autoStart.Store(false)
			g.suspendDelay.Store(int64(time.Hour))
			spec := workerSpec(t)
			name, started := SandboxName(spec.Claim), metav1.NewTime(rigNow.Add(-tc.runsFor))
			failed := make(chan error, 1)
			go func() { _, err := g.r.Spawn(g.ctx, spec); failed <- err }()
			g.eventually("the pod of the start", func() bool { return g.pod(name) != nil })
			g.update(g.pod(name), func(p *corev1.Pod) {
				frozenNow(p)
				p.Status.Phase = corev1.PodRunning
				p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: runtime.IssuePodContainer, Ready: tc.answers,
					State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: started}}}}
				p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse, LastTransitionTime: started}}
			})
			if tc.unseen {
				g.eventually("the pod store to hold the pod", func() bool { return unanswered(g.r.storedPod(name)) })
				pods.fail()
			}

			if err := testwait.Receive(t, "the start", failed); err == nil || errors.Is(err, runtime.ErrPodFailed) != tc.podsFailed {
				t.Fatalf("the start answered %v, want no charge for its agent: %t", err, tc.podsFailed)
			}

			if got := g.endedAsFrozen(name); got != tc.ended {
				t.Errorf("the Sandbox is %s with %v; want the pod ended: %t", g.sandbox(name).mode(), g.sandbox(name).Annotations, tc.ended)
			}
			starts, freezes := 0, 0
			for len(told) > 0 {
				f := <-told
				if f.Frozen {
					freezes++
				} else {
					starts++
				}
				if want := string(g.pod(name).UID); !f.Frozen && f.WaitedIn != want {
					t.Errorf("the start says that it waited in pod %q, want %s", f.WaitedIn, want)
				}
			}
			if (freezes == 1) != tc.ended || freezes > 1 {
				t.Errorf("the daemon was told of %d frozen pods, want one: %t", freezes, tc.ended)
			}
			if counted := tc.podsFailed && !tc.ended && !tc.unseen; (starts == 1) != counted || starts > 1 {
				t.Errorf("the daemon was told of %d failed starts of the pod, want one: %t", starts, counted)
			}
		})
	}
}

func TestADeletedPodEndsWhileItsAgentsWorkAndCountsAsNoFailure(t *testing.T) {
	t.Parallel()
	told := make(chan runtime.PodFailure, 4)
	g := runningIssuePod(t, withPodFailures(told))
	name, loc := SandboxName(workerToken), rolesLocator(workerToken, recorded)
	issue, _ := workerToken.Issue()
	g.answers(name)

	pod, err := g.r.DeleteIssuePod(g.ctx, issue, "somebody deleted the pod: its node is gone")

	if err != nil || pod != name {
		t.Fatalf("the delete = %q, %v; want the pod %s", pod, err, name)
	}
	g.eventually("the agent of the deleted pod to be seen as gone", func() bool { return g.observed(loc).Kind == runtime.Gone })
	if obs := g.observed(loc); obs.PodEnd != "somebody deleted the pod: its node is gone"+endedByDaemon || obs.Cause.Kind == runtime.DeathPodFroze {
		t.Errorf("the agent's end is %+v, want the given reason and no freeze", obs)
	}
	if len(told) != 0 {
		t.Errorf("the daemon was told of the failure %+v, want none", <-told)
	}
	if pod, err := g.r.DeleteIssuePod(g.ctx, issue, "again"); err != nil || pod != "" {
		t.Errorf("a second delete = %q, %v; want no pod", pod, err)
	}
}

func TestAControllerDeleteKeepsAnAnsweringPodWithUnsentReports(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(takesReports))
	g.suspendDelay.Store(int64(time.Hour))
	spec := workerSpec(t)
	loc := g.spawn(spec).Sandbox
	g.answers(loc.Name)
	g.reportLauncher(spec.Claim, shimwire.LauncherState{UnsentReports: 1})

	if pod, err := g.r.DeleteIssuePod(g.ctx, spec.Issue, "retire its node"); pod != "" || err == nil || !strings.Contains(err.Error(), "1 unsent report") {
		t.Fatalf("the delete of an answering pod with one report = %q, %v; want a refusal naming the report count", pod, err)
	}
	dropLauncher(t, g, spec.Claim)
	g.eventually("the launcher's connection to be gone", func() bool {
		_, connected := g.r.launchers.State(spec.Claim, loc.PodUID)
		return !connected
	})
	unknown := "it is not known if the pod " + loc.PodUID + " holds unsent reports"
	if pod, err := g.r.DeleteIssuePod(g.ctx, spec.Issue, "retire its node"); pod != "" || err == nil || !strings.Contains(err.Error(), unknown) {
		t.Fatalf("the delete after the launcher's link dropped = %q, %v; want a refusal saying its reports are unknown", pod, err)
	}
	if mode := g.sandbox(loc.Name).mode(); mode != modeRunning {
		t.Fatalf("the refused delete left the Sandbox %s, want Running", mode)
	}
	g.reportLauncher(spec.Claim, shimwire.LauncherState{UnsentReports: 1})
	g.freeze(loc.Name, loc.PodUID)
	if pod, err := g.r.DeleteIssuePod(g.ctx, spec.Issue, "the node stopped answering"); pod != loc.Name || err != nil {
		t.Fatalf("the delete of a frozen pod with one report = %q, %v; want %s", pod, err, loc.Name)
	}
}

func TestAPodThatAStartHoldsAndAnIssueWithoutAPodAreNotDeleted(t *testing.T) {
	t.Parallel()
	g := runningIssuePod(t)
	name := SandboxName(workerToken)
	issue, _ := workerToken.Issue()
	release, free := g.r.tryLockPod(name)
	if !free {
		t.Fatal("the turn of the pod is taken before the test takes it")
	}
	if pod, err := g.r.DeleteIssuePod(g.ctx, issue, "its node is gone"); !errors.Is(err, runtime.ErrTurnBusy) || pod != "" {
		t.Errorf("the delete while a start holds the pod = %q, %v; want runtime.ErrTurnBusy", pod, err)
	}
	release()
	if mode := g.sandbox(name).mode(); mode != modeRunning {
		t.Errorf("the Sandbox is %s after the refused delete, want %s", mode, modeRunning)
	}
	if pod, err := g.r.DeleteIssuePod(g.ctx, "LEGION-999", "its node is gone"); err != nil || pod != "" {
		t.Errorf("the delete for an issue without a pod = %q, %v; want no pod", pod, err)
	}
}
