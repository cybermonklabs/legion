package sandbox

import (
	"errors"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/sjawhar/legion/daemon/internal/runtime"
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

type frozenResult struct {
	again bool
	err   error
}

func (g *rig) replaceFrozen(uid string) <-chan frozenResult {
	done := make(chan frozenResult, 1)
	go func() {
		again, err := g.r.ReplaceFrozenPod(g.ctx, testTree, uid)
		done <- frozenResult{again: again, err: err}
	}()
	return done
}

func (g *rig) awaitSuspended(name, uid string) {
	g.t.Helper()
	g.eventually("the Sandbox to be suspended over frozen pod "+uid, func() bool {
		s := g.sandbox(name)
		return s != nil && s.mode() == modeSuspended && s.Annotations[frozenPodAnnotation] == uid
	})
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

func TestAnAgentOfAFrozenPodIsObservedAsFrozen(t *testing.T) {
	t.Parallel()
	g := runningIssuePod(t)
	loc := rolesLocator(workerToken, recorded)
	if obs := g.observed(loc); obs.Frozen {
		t.Fatalf("observed %+v of a pod whose launcher answers, want it not frozen", obs)
	}
	g.freeze(SandboxName(workerToken), recorded)
	if obs := g.observed(loc); !obs.Frozen {
		t.Fatalf("observed %+v of a pod whose launcher stopped answering, want it frozen", obs)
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
			done := g.replaceFrozen(recorded)
			g.awaitSuspended(sandbox, recorded)
			if err := g.r.frozenPodHolds(g.sandbox(sandbox)); !errors.Is(err, runtime.ErrFrozenPodUnproved) {
				t.Errorf("a start before the end is proved answers %v, want ErrFrozenPodUnproved", err)
			}
			g.endPod(sandbox, last)
			if got := testwait.Receive(t, "the replacement", done); got.err != nil || got.again {
				t.Fatalf("ReplaceFrozenPod = %+v, want a proved end and no second freeze", got)
			}
			s := g.sandbox(sandbox)
			if err := g.r.frozenPodHolds(s); err != nil {
				t.Errorf("a start after the proved end answers %v, want it to go on", err)
			}
			if s.Annotations[displacedAnnotation] != recorded || s.Annotations[endedPodEndAnnotation] != frozenPodEnd {
				t.Errorf("the Sandbox says %v, want it to name the pod the daemon replaced and why", s.Annotations)
			}
			if obs := g.observed(rolesLocator(workerToken, recorded)); obs.Kind != runtime.Gone || !obs.Displaced || obs.PodEnd != frozenPodEnd {
				t.Errorf("observed %+v, want a gone, displaced agent whose pod end says the pod was frozen", obs)
			}
		})
	}
}

func TestAFrozenPodThatGoesWithoutProofHoldsTheNewPodUntilItsMarkIsOff(t *testing.T) {
	t.Parallel()
	g := runningIssuePod(t, withMeasuredBootTimeout(testwait.Remaining(t)))
	name := SandboxName(workerToken)
	g.freeze(name, recorded)
	done := g.replaceFrozen(recorded)
	g.awaitSuspended(name, recorded)
	g.endPod(name, nil)

	got := testwait.Receive(t, "the replacement", done)

	var unproved *runtime.FrozenPodUnproved
	if !errors.As(got.err, &unproved) {
		t.Fatalf("ReplaceFrozenPod = %v, want a FrozenPodUnproved", got.err)
	}
	if want := (runtime.FrozenPodUnproved{Namespace: testNamespace, Sandbox: name, PodUID: recorded, Mark: frozenPodAnnotation, Gone: true}); *unproved != want {
		t.Errorf("the refusal says %+v, want %+v", *unproved, want)
	}
	if uid, held, err := g.r.FrozenPod(testTree); err != nil || uid != recorded || held {
		t.Errorf("FrozenPod = %q, %t, %v; want %s, not held for a person", uid, held, err, recorded)
	}
	if err := g.r.frozenPodHolds(g.sandbox(name)); !errors.Is(err, runtime.ErrFrozenPodUnproved) {
		t.Errorf("a start answers %v, want ErrFrozenPodUnproved", err)
	}
	if _, err := g.r.annotate(g.ctx, g.sandbox(name), map[string]*string{frozenPodAnnotation: nil}); err != nil {
		t.Fatal(err)
	}
	if err := g.r.frozenPodHolds(g.sandbox(name)); err != nil {
		t.Errorf("a start after the mark is off answers %v, want it to go on", err)
	}
}

func TestAFrozenPodThatStaysIsReportedAsStillThere(t *testing.T) {
	t.Parallel()
	g := runningIssuePod(t, withMeasuredBootTimeout(frozenTestBoot))
	name := SandboxName(workerToken)
	g.freeze(name, recorded)

	_, err := g.r.ReplaceFrozenPod(g.ctx, testTree, recorded)

	var unproved *runtime.FrozenPodUnproved
	if !errors.As(err, &unproved) || unproved.Gone {
		t.Fatalf("ReplaceFrozenPod of a pod that stays = %v, want a FrozenPodUnproved that is not gone", err)
	}
	done := g.replaceFrozen(recorded)
	g.endPod(name, confirmedByTheKubelet)
	if got := testwait.Receive(t, "the second try", done); got.err != nil {
		t.Fatalf("the try after the pod ended = %v, want its end proved", got.err)
	}
	if err := g.r.frozenPodHolds(g.sandbox(name)); err != nil {
		t.Errorf("a start answers %v, want it to go on", err)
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
			g := runningIssuePod(t, withMeasuredBootTimeout(testwait.Remaining(t)))
			name := SandboxName(workerToken)
			before := g.now.Load().Add(-tc.after).UTC().Format(time.RFC3339)
			if _, err := g.r.annotate(g.ctx, g.sandbox(name), map[string]*string{frozenPodAtAnnotation: &before}); err != nil {
				t.Fatal(err)
			}
			g.freeze(name, recorded)
			done := g.replaceFrozen(recorded)
			g.awaitSuspended(name, recorded)
			g.endPod(name, confirmedByTheKubelet)
			if got := testwait.Receive(t, "the replacement", done); got.err != nil || got.again != tc.again {
				t.Fatalf("ReplaceFrozenPod = %+v, want again %t", got, tc.again)
			}
			if err := g.r.frozenPodHolds(g.sandbox(name)); errors.Is(err, runtime.ErrFrozenPodHeld) != tc.again {
				t.Fatalf("a start answers %v, want it held for a person: %t", err, tc.again)
			}
			if err := g.r.LetFrozenPodStart(g.ctx, testTree); err != nil {
				t.Fatal(err)
			}
			if err := g.r.frozenPodHolds(g.sandbox(name)); err != nil {
				t.Errorf("a start after a person's start answers %v, want it to go on", err)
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
	done := g.replaceFrozen(loc.Sandbox.PodUID)
	g.eventually("the controller to delete the frozen pod", func() bool {
		pod := g.pod(name)
		return pod != nil && pod.DeletionTimestamp != nil
	})

	early := nextGeneration(spec, spec.Generation+1)
	refused := make(chan error, 1)
	go func() { _, err := g.r.Resume(g.ctx, &loc, early); refused <- err }()

	g.endPod(name, confirmedByTheKubelet)
	if got := testwait.Receive(t, "the replacement", done); got.err != nil {
		t.Fatalf("ReplaceFrozenPod: %v", got.err)
	}
	if err := testwait.Receive(t, "the start asked for while the old pod ended", refused); err != nil && !errors.Is(err, runtime.ErrFrozenPodUnproved) {
		t.Fatalf("the start asked for while the old pod ended = %v, want it to wait out the proof or be refused for it", err)
	}
	next := g.relaunchOnNewPod(loc, &early)
	if obs := g.observed(next); obs.Frozen || obs.Kind == runtime.Gone {
		t.Errorf("observed %+v in the new pod, want a running agent", obs)
	}
}
