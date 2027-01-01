package sandbox

import (
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/launcherconn"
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
	p.Status.Conditions = append(p.Status.Conditions, corev1.PodCondition{
		Type: corev1.PodReady, Status: corev1.ConditionFalse, Reason: "ContainersNotReady", LastTransitionTime: metav1.NewTime(rigNow),
	})
}

func (g *rig) answers(name string) {
	g.t.Helper()
	g.update(g.pod(name), func(p *corev1.Pod) {
		frozenNow(p)
		for i := range p.Status.ContainerStatuses {
			p.Status.ContainerStatuses[i].Ready = true
		}
		p.Status.Conditions[len(p.Status.Conditions)-1].Status = corev1.ConditionTrue
	})
	g.eventually("the pod store to hold a pod whose launcher answers", func() bool {
		pod := g.r.storedPod(name)
		return probed(pod) && !unanswered(pod)
	})
}

func (g *rig) freeze(name, uid string) {
	g.t.Helper()
	g.update(g.pod(name), frozenNow)
	g.eventually("the pod store to hold frozen pod "+uid, func() bool {
		pod := g.r.storedPod(name)
		return pod != nil && string(pod.UID) == uid && frozen(pod)
	})
}

func (g *rig) endPod(name string, last func(*corev1.Pod)) {
	g.t.Helper()
	if last != nil {
		g.update(g.pod(name), last)
	}
	if err := g.kube.Tracker().Delete(podsGVR, testNamespace, name); err != nil {
		g.t.Errorf("delete pod %s: %v", name, err)
	}
}

func confirmedByTheKubelet(p *corev1.Pod) { p.Status = endedPodStatus("") }

func collected(p *corev1.Pod) {
	p.Status.Conditions = append(p.Status.Conditions, disruptionTarget(deletionByPodGC))
}

func evicted(p *corev1.Pod) {
	now := metav1.NewTime(rigNow)
	p.DeletionTimestamp = &now
	p.Status.Conditions = append(p.Status.Conditions, disruptionTarget(deletionByTaintManager))
}

type heldStart struct {
	issue string
	holds runtime.FrozenPodHolds
}

func withHeldStarts(held chan<- heldStart) rigOption {
	return withOptions(func(o *Options) {
		o.FrozenPodHolds = func(issue string, holds runtime.FrozenPodHolds) { held <- heldStart{issue: issue, holds: holds} }
	})
}

func (g *rig) replaceFrozen(name, uid string) *runtime.FrozenPodHolds {
	g.t.Helper()
	again, err := g.r.ReplaceFrozenPod(g.ctx, testTree, uid)
	if err != nil {
		g.t.Fatalf("ReplaceFrozenPod: %v", err)
	}
	if s := g.sandbox(name); s.mode() != modeSuspended || s.Annotations[frozenPodAnnotation] != uid {
		g.t.Fatalf("the Sandbox is %s with %v, want it suspended over frozen pod %s", s.mode(), s.Annotations, uid)
	}
	return again
}

func (g *rig) startAfterFrozen(name string) <-chan error {
	g.t.Helper()
	s, done := g.sandbox(name), make(chan error, 1)
	go func() { _, err := g.r.awaitFrozenPodEnd(g.ctx, testTree, s); done <- err }()
	return done
}

func (g *rig) awaitMarkOff(name string) {
	g.t.Helper()
	g.eventually("the mark of the frozen pod to be off", func() bool { return g.sandbox(name).Annotations[frozenPodAnnotation] == "" })
}

func TestAPodIsFrozenOnlyWhenItsRunningLauncherStoppedAnswering(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		edit func(*corev1.Pod)
		want bool
	}{
		{"its launcher stopped answering", func(*corev1.Pod) {}, true},
		{"only its node is silent", func(p *corev1.Pod) { p.Status.ContainerStatuses[0].Ready = true }, false},
		{"it was never ready since its container started", func(p *corev1.Pod) {
			p.Status.Conditions[0].LastTransitionTime = p.Status.ContainerStatuses[0].State.Running.StartedAt
		}, false},
		{"its container has no probe", func(p *corev1.Pod) { p.Spec.Containers[0].ReadinessProbe = nil }, false},
		{"it is being deleted", func(p *corev1.Pod) { now := metav1.NewTime(rigNow); p.DeletionTimestamp = &now }, false},
		{"Kubernetes evicts it from a silent node", func(p *corev1.Pod) { p.Status.ContainerStatuses[0].Ready = true; evicted(p) }, true},
		{"its container ended", func(p *corev1.Pod) {
			p.Status.ContainerStatuses[0].State = corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1}}
		}, false},
		{"it has not started", func(p *corev1.Pod) { p.Status.Phase = corev1.PodPending }, false},
		{"it is ready", func(p *corev1.Pod) { p.Status.Conditions[0].Status = corev1.ConditionTrue }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pod := podObject("frozen", recorded, sandboxUID, nil, runningStatus())
			frozenNow(pod)
			tc.edit(pod)
			if got := frozen(pod); got != tc.want {
				t.Errorf("frozen = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestAnAgentOfAFrozenPodIsReplacedAlsoWhileThePodStays(t *testing.T) {
	t.Parallel()
	g := runningIssuePod(t)
	name, loc := SandboxName(workerToken), rolesLocator(workerToken, recorded)
	if obs := g.observed(loc); obs.Frozen {
		t.Fatalf("observed %+v of a pod whose launcher answers, want it not frozen", obs)
	}
	g.freeze(name, recorded)
	if obs := g.observed(loc); !obs.Frozen {
		t.Fatalf("observed %+v of a pod whose launcher stopped answering, want it frozen", obs)
	}
	g.replaceFrozen(name, recorded)
	g.eventually("the agent of the replaced pod to be seen as displaced", func() bool {
		obs := g.observed(loc)
		return obs.Kind == runtime.Gone && obs.Displaced && !obs.Frozen && obs.PodEnd == runtime.FrozenPodEnd
	})
	if g.pod(name) == nil {
		t.Error("the pod is gone, so the case does not show an agent of a pod that stays")
	}
}

func TestAProvedEndOfAFrozenPodLetsTheNewPodStart(t *testing.T) {
	t.Parallel()
	for name, last := range map[string]func(*corev1.Pod){
		"the kubelet confirmed it":      confirmedByTheKubelet,
		"the pod collector removed it":  collected,
		"both say so before it is gone": func(p *corev1.Pod) { confirmedByTheKubelet(p); collected(p) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := runningIssuePod(t, withMeasuredBootTimeout(testwait.Remaining(t)))
			sandbox := SandboxName(workerToken)
			g.freeze(sandbox, recorded)
			g.replaceFrozen(sandbox, recorded)
			started := g.startAfterFrozen(sandbox)
			select {
			case err := <-started:
				t.Fatalf("a start went on (%v) while the old pod was there", err)
			case <-time.After(100 * time.Millisecond):
			}
			g.endPod(sandbox, last)
			if err := testwait.Receive(t, "the start", started); err != nil {
				t.Fatalf("the start after a proved end = %v, want it to go on", err)
			}
			g.awaitMarkOff(sandbox)
			if obs := g.observed(rolesLocator(workerToken, recorded)); obs.Kind != runtime.Gone || !obs.Displaced || obs.PodEnd != runtime.FrozenPodEnd {
				t.Errorf("observed %+v, want a gone, displaced agent whose pod end says the pod was frozen", obs)
			}
		})
	}
}

func TestTheMarkOfAFrozenPodGoesWithTheProofWhenNoStartWaits(t *testing.T) {
	t.Parallel()
	g := runningIssuePod(t)
	name := SandboxName(workerToken)
	g.freeze(name, recorded)
	g.replaceFrozen(name, recorded)
	g.endPod(name, confirmedByTheKubelet)
	g.awaitMarkOff(name)
}

func TestAFrozenPodThatGoesWithoutProofHoldsTheNewPodUntilItsMarkIsOff(t *testing.T) {
	t.Parallel()
	held := make(chan heldStart, 1)
	g := runningIssuePod(t, withMeasuredBootTimeout(testwait.Remaining(t)), withHeldStarts(held))
	name := SandboxName(workerToken)
	g.update(g.pod(name), func(p *corev1.Pod) { p.Spec.NodeName = "node-of-the-frozen-pod" })
	g.freeze(name, recorded)
	g.replaceFrozen(name, recorded)
	g.endPod(name, nil)
	g.eventually("the end of the frozen pod to be seen", func() bool { return g.r.lastSeen(recorded).gone() })
	g.advance(frozenEndDue)

	err := testwait.Receive(t, "the start", g.startAfterFrozen(name))

	want := runtime.FrozenPodHolds{Namespace: testNamespace, Sandbox: name, PodUID: recorded, Node: "node-of-the-frozen-pod", Mark: frozenPodAnnotation, Gone: true}
	var holds *runtime.FrozenPodHolds
	if !errors.As(err, &holds) || *holds != want || !errors.Is(err, runtime.ErrFrozenPodHolds) {
		t.Fatalf("the start = %v, want it refused with %+v", err, want)
	}
	if told := testwait.Receive(t, "the word of the held start", held); told != (heldStart{issue: testTree, holds: want}) {
		t.Errorf("the daemon was told %+v, want %+v of %s", told, want, testTree)
	}
	if _, err := g.r.annotate(g.ctx, g.sandbox(name), map[string]*string{frozenPodAnnotation: nil}); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the start after the mark is off", g.startAfterFrozen(name)); err != nil {
		t.Errorf("a start after the mark is off = %v, want it to go on", err)
	}
}

func TestAFrozenPodThatStaysHoldsTheStartAndLetsTheNextOneGoOnWhenItEnds(t *testing.T) {
	t.Parallel()
	held := make(chan heldStart, 1)
	g := runningIssuePod(t, withMeasuredBootTimeout(frozenTestBoot), withHeldStarts(held))
	name := SandboxName(workerToken)
	g.freeze(name, recorded)
	g.replaceFrozen(name, recorded)

	for _, after := range []time.Duration{0, frozenEndDue - time.Second, time.Second} {
		g.advance(after)
		if err := testwait.Receive(t, "the start", g.startAfterFrozen(name)); !errors.Is(err, runtime.ErrFrozenPodHolds) {
			t.Fatalf("a start over a pod that stays = %v, want it held", err)
		}
		if told, due := len(held), g.now.Load().Sub(rigNow) >= frozenEndDue; (told == 1) != due {
			t.Fatalf("%s after the replacement began the daemon was told %d times, want it told: %t", g.now.Load().Sub(rigNow), told, due)
		}
	}
	if told := testwait.Receive(t, "the word of the held start", held); told.holds.Gone || told.holds.Again {
		t.Errorf("the daemon was told %+v, want a pod that is still there", told)
	}
	g.endPod(name, confirmedByTheKubelet)
	g.awaitMarkOff(name)
	if err := testwait.Receive(t, "the next start", g.startAfterFrozen(name)); err != nil {
		t.Errorf("the start after the pod ended = %v, want it to go on", err)
	}
}

func TestAHealthyPodOrAnotherPodIsNotReplacedAsFrozen(t *testing.T) {
	t.Parallel()
	g := runningIssuePod(t)
	name := SandboxName(workerToken)
	if _, err := g.r.ReplaceFrozenPod(g.ctx, testTree, recorded); err != nil {
		t.Fatal(err)
	}
	g.freeze(name, recorded)
	if _, err := g.r.ReplaceFrozenPod(g.ctx, testTree, "uid-of-an-earlier-pod"); err != nil {
		t.Fatal(err)
	}
	if s := g.sandbox(name); s.mode() != modeRunning || s.Annotations[frozenPodAnnotation] != "" {
		t.Fatalf("the Sandbox is %s with %v, want it running and unmarked", s.mode(), s.Annotations)
	}
}

func TestAStartEndsAFrozenPodThatNobodyReplacedYet(t *testing.T) {
	t.Parallel()
	g := runningIssuePod(t, withMeasuredBootTimeout(testwait.Remaining(t)))
	name := SandboxName(workerToken)
	g.freeze(name, recorded)
	started := g.startAfterFrozen(name)
	g.eventually("the start to suspend the Sandbox over the frozen pod", func() bool {
		s := g.sandbox(name)
		return s.mode() == modeSuspended && s.Annotations[frozenPodAnnotation] == recorded
	})
	g.endPod(name, confirmedByTheKubelet)
	if err := testwait.Receive(t, "the start", started); err != nil {
		t.Errorf("the start = %v, want it to go on after the end", err)
	}
}

func TestAPodThatFreezesAgainWithinSixHoursWaitsForAPerson(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		after time.Duration
		again bool
	}{
		{"within six hours", frozenAgainWithin - time.Minute, true},
		{"after six hours", frozenAgainWithin, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			held := make(chan heldStart, 1)
			g := runningIssuePod(t, withMeasuredBootTimeout(testwait.Remaining(t)), withHeldStarts(held))
			name := SandboxName(workerToken)
			before := g.now.Load().Add(-tc.after).UTC().Format(time.RFC3339)
			if _, err := g.r.annotate(g.ctx, g.sandbox(name), map[string]*string{frozenPodAtAnnotation: &before}); err != nil {
				t.Fatal(err)
			}
			g.freeze(name, recorded)
			if again := g.replaceFrozen(name, recorded); (again != nil) != tc.again {
				t.Fatalf("ReplaceFrozenPod says %+v, want a second freeze: %t", again, tc.again)
			}
			g.endPod(name, confirmedByTheKubelet)
			g.awaitMarkOff(name)
			if err := testwait.Receive(t, "the start", g.startAfterFrozen(name)); errors.Is(err, runtime.ErrFrozenPodHolds) != tc.again {
				t.Fatalf("a start = %v, want it held for a person: %t", err, tc.again)
			}
			if !tc.again {
				return
			}
			if told := testwait.Receive(t, "the word of the held start", held); !told.holds.Again || told.holds.PodUID != recorded {
				t.Errorf("the daemon was told %+v, want the second freeze of %s", told, recorded)
			}
			if err := g.r.FrozenAgainSettled(g.ctx, testTree, recorded); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the start after the daemon stopped the agents", g.startAfterFrozen(name)); err != nil {
				t.Errorf("a start after the daemon stopped the agents = %v, want it to go on", err)
			}
		})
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
	g.replaceFrozen(name, loc.Sandbox.PodUID)
	g.eventually("the controller to delete the frozen pod", func() bool {
		pod := g.pod(name)
		return pod != nil && pod.DeletionTimestamp != nil
	})
	g.endPod(name, confirmedByTheKubelet)
	next := g.relaunchOnNewPod(loc, &spec)
	if obs := g.observed(next); obs.Frozen || obs.Kind == runtime.Gone {
		t.Errorf("observed %+v in the new pod, want a running agent", obs)
	}
}

func TestAPodWhoseLauncherNeverAnswersIsEndedWhenItsStartRunsOut(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                 string
		answers, startsAgain bool
	}{
		{name: "it never answers"},
		{name: "it answers the probe and does not connect", answers: true},
		{name: "its container started again during the start", startsAgain: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withMeasuredBootTimeout(frozenTestBoot))
			g.autoStart.Store(false)
			g.suspendDelay.Store(int64(time.Hour))
			spec := workerSpec(t)
			name, started := SandboxName(spec.Claim), rigNow.Add(-frozenTestBoot)
			if tc.startsAgain {
				started = rigNow
			}
			failed := make(chan error, 1)
			go func() { _, err := g.r.Spawn(g.ctx, spec); failed <- err }()
			g.eventually("the pod of the start", func() bool { return g.pod(name) != nil })
			g.update(g.pod(name), func(p *corev1.Pod) {
				frozenNow(p)
				p.Status.Phase = corev1.PodRunning
				p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: runtime.IssuePodContainer, Ready: tc.answers,
					State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{StartedAt: metav1.NewTime(started)}}}}
				p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionFalse, LastTransitionTime: metav1.NewTime(started)}}
			})
			if tc.startsAgain {
				select {
				case err := <-failed:
					t.Fatalf("the start = %v while its container was younger than the start limit, want it to wait", err)
				case <-time.After(frozenTestBoot + 2*recheckInterval):
				}
				g.advance(frozenTestBoot)
			}
			if err := testwait.Receive(t, "the start", failed); err == nil {
				t.Fatal("the start of a pod whose launcher never connects succeeded")
			}
			s := g.sandbox(name)
			if ended := s.mode() == modeSuspended && s.Annotations[frozenPodAnnotation] == string(g.pod(name).UID); ended == tc.answers {
				t.Errorf("the Sandbox is %s with %v; want the pod ended: %t", s.mode(), s.Annotations, !tc.answers)
			}
		})
	}
}

func (g *rig) elsewhere() *launcherconn.Session {
	return g.r.launchers.Accept("legion-legion-legion-209-tester", "LEGION-209", time.Time{},
		shimwire.LauncherHello{LauncherID: "elsewhere", PodUID: "uid-elsewhere"})
}

func TestAPodThatOnlyTheDaemonDoesNotReachIsReplacedAfterFiveMinutesOfTries(t *testing.T) {
	t.Parallel()
	for name, try := range map[string]func(*testing.T, *rig, runtime.Locator, *runtime.SpawnSpec){
		"a task for an idle agent": func(t *testing.T, g *rig, loc runtime.Locator, _ *runtime.SpawnSpec) {
			if !g.r.LauncherMissed(g.ctx, loc) {
				t.Fatal("the task went to a launcher that is not connected")
			}
		},
		"a look at its agent": func(t *testing.T, g *rig, loc runtime.Locator, _ *runtime.SpawnSpec) {
			if obs := g.observed(loc); obs.Kind != runtime.Uncertain {
				t.Fatalf("an agent whose launcher is not connected = %+v, want it uncertain", obs)
			}
		},
		"a stop": func(t *testing.T, g *rig, loc runtime.Locator, _ *runtime.SpawnSpec) {
			if err := g.r.Stop(g.ctx, loc); err == nil {
				t.Fatal("a stop without a launcher succeeded")
			}
		},
		"a start": func(t *testing.T, g *rig, loc runtime.Locator, spec *runtime.SpawnSpec) {
			*spec = nextGeneration(*spec, spec.Generation+1)
			resumed := *spec
			resumed.ResumeSessionFile = resumeSession
			if _, err := g.r.Resume(g.ctx, &loc, resumed); !errors.Is(err, runtime.ErrFrozenPodHolds) {
				t.Fatalf("a start without a launcher = %v, want one that waits without a charge", err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil, withMeasuredBootTimeout(frozenTestBoot))
			g.suspendDelay.Store(int64(time.Hour))
			spec := workerSpec(t)
			loc := g.spawn(spec)
			name, uid := loc.Sandbox.Name, loc.Sandbox.PodUID
			g.answers(name)
			g.elsewhere()
			launcherSessionOf(g, spec.Claim).Close()
			for _, after := range []time.Duration{0, launcherMissedDue - time.Second} {
				g.advance(after)
				try(t, g, loc, &spec)
				if s := g.sandbox(name); s.mode() != modeRunning || s.Annotations[frozenPodAnnotation] != "" {
					t.Fatalf("%s after the first failed try the Sandbox is %s with %v, want it running and unmarked", after, s.mode(), s.Annotations)
				}
			}
			g.advance(time.Second)
			try(t, g, loc, &spec)
			g.eventually("the Sandbox to be suspended over the pod that was missed for five minutes", func() bool {
				s := g.sandbox(name)
				return s.mode() == modeSuspended && s.Annotations[frozenPodAnnotation] == uid
			})
			g.eventually("the agent of the replaced pod to be seen as displaced", func() bool {
				obs := g.observed(loc)
				return obs.Kind == runtime.Gone && obs.Displaced && obs.PodEnd == runtime.FrozenPodEnd
			})
			if err := g.r.Stop(g.ctx, loc); err != nil {
				t.Errorf("a stop of an agent whose pod the daemon ended = %v, want it done", err)
			}
		})
	}
}

func TestAPodIsNotReplacedWhileNoOtherLauncherIsConnected(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withMeasuredBootTimeout(frozenTestBoot))
	spec := workerSpec(t)
	loc := g.spawn(spec)
	g.answers(loc.Sandbox.Name)
	launcherSessionOf(g, spec.Claim).Close()
	for range 3 {
		if obs := g.observed(loc); obs.Kind != runtime.Uncertain {
			t.Fatalf("an agent whose launcher is not connected = %+v, want it uncertain", obs)
		}
		if g.r.LauncherMissed(g.ctx, loc) {
			t.Fatal("a try counts although no other launcher is connected")
		}
		g.advance(launcherMissedDue)
	}
	resumed := nextGeneration(spec, spec.Generation+1)
	resumed.ResumeSessionFile = resumeSession
	if _, err := g.r.Resume(g.ctx, &loc, resumed); err == nil || errors.Is(err, runtime.ErrFrozenPodHolds) {
		t.Fatalf("a start = %v, want it to fail as before", err)
	}
	if s := g.sandbox(loc.Sandbox.Name); s.mode() != modeRunning || s.Annotations[frozenPodAnnotation] != "" {
		t.Fatalf("the Sandbox is %s with %v, want it running and unmarked", s.mode(), s.Annotations)
	}
}
