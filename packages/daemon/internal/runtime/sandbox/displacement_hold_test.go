package sandbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type displacementAsks struct {
	g      *rig
	r      func() *Runtime
	name   string
	answer func(ctx context.Context, d runtime.Displacement) error

	mu           sync.Mutex
	armed        bool
	writesBefore int
	asked        []runtime.Displacement
	writesThen   int
	turnBusy     error
	readErr      error
	standsErr    error
}

func (a *displacementAsks) hold(ctx context.Context, d runtime.Displacement) error {
	turn := a.r().ReadAct(ctx, testTree, runtime.PodAct(d.PodUID), func(context.Context, runtime.ActState) error { return nil })
	_, readErr := d.Read(ctx, runtime.PodAct(d.PodUID))
	a.mu.Lock()
	a.asked = append(a.asked, d)
	a.writesThen = len(displacingWrites(a.g, a.name))
	a.turnBusy, a.readErr = turn, readErr
	answer := a.answer
	a.mu.Unlock()
	err := answer(ctx, d)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.standsErr == nil && d.Stands != nil {
		a.standsErr = d.Stands(ctx)
	}
	return err
}

func (a *displacementAsks) arm() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.armed, a.writesBefore = true, len(displacingWrites(a.g, a.name))
}

func (a *displacementAsks) wantNoWriteBeforeTheAsk(t *testing.T) {
	t.Helper()
	if !a.armed {
		t.Fatal("the test counted no writes before the launch (arm), so it cannot tell a write before the ask")
	}
	if a.writesThen != a.writesBefore {
		t.Fatalf("the launch wrote %v to the Sandbox or its pod before it asked the daemon, want nothing",
			displacingWrites(a.g, a.name)[a.writesBefore:a.writesThen])
	}
}

func waitAnswer(context.Context, runtime.Displacement) error {
	return fmt.Errorf("the test holds the displacement: %w", runtime.ErrDisplacementWaits)
}

func displacingWrites(g *rig, name string) []action {
	var out []action
	for _, w := range g.writes() {
		switch {
		case w.resource == "sandboxes" && w.name == name:
		case w.resource == "pods" && w.name == name && (w.subresource == "eviction" || w.verb == "delete"):
		default:
			continue
		}
		out = append(out, w)
	}
	return out
}

func (a *displacementAsks) wantOneAskBeforeAnyWrite(t *testing.T, launchErr error, live bool, pod string) runtime.Displacement {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.asked) != 1 {
		t.Fatalf("the launch asked the daemon %d times before it displaced the Sandbox (launch error %v), want once", len(a.asked), launchErr)
	}
	if !errors.Is(launchErr, runtime.ErrDisplacementWaits) {
		t.Fatalf("the launch answered %v, want the daemon's wait", launchErr)
	}
	a.wantNoWriteBeforeTheAsk(t)
	d := a.asked[0]
	if d.Claim != workerToken || d.Issue != testTree || d.Live != live || d.PodUID != pod || d.Round {
		t.Fatalf("the launch asked %+v, want claim %s, issue %s, live %t, pod %s and no round's decision", d, workerToken, testTree, live, pod)
	}
	if !errors.Is(a.turnBusy, runtime.ErrTurnBusy) {
		t.Fatalf("a reader that takes the pod's turn read %v during the ask, want ErrTurnBusy: the launch holds the turn", a.turnBusy)
	}
	if a.readErr != nil {
		t.Fatalf("the ask's own act read answered %v, want a read under the launch's turn", a.readErr)
	}
	if a.standsErr != nil {
		t.Fatalf("the ask's identity read answered %v, want the Sandbox and pod the launch decided over", a.standsErr)
	}
	if after := displacingWrites(a.g, a.name); len(after) != a.writesThen {
		t.Fatalf("the launch the daemon held wrote %v to the Sandbox or its pod after the ask, want nothing", after[a.writesThen:])
	}
	if got := a.g.pod(a.name); got == nil || string(got.UID) != pod {
		t.Fatalf("after the held launch the issue's pod is %v, want pod %s standing", got, pod)
	}
	return d
}

func notLiveIssue(t *testing.T, options ...rigOption) *rig {
	t.Helper()
	name := SandboxName(workerToken)
	labels := claimLabels(claim.RoleTester)
	oldSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: secretName(name), Namespace: testNamespace, OwnerReferences: []metav1.OwnerReference{{
			APIVersion: "agents.x-k8s.io/v1beta1", Kind: "Sandbox", Name: name, UID: "uid-sandbox-kept",
		}}},
		Data: map[string][]byte{provisionTokenKey: []byte("ghs_old")},
	}
	g := newRig(t, []k8sruntime.Object{
		sandboxObject(t, name, "uid-sandbox-kept", modeRunning, labels),
		podObject(name, "uid-pod-dead", "uid-sandbox-kept", labels, corev1.PodStatus{
			Phase: corev1.PodFailed, ContainerStatuses: []corev1.ContainerStatus{terminated(workerContainer, 137, "Error")},
		}),
		oldSecret,
	}, options...)
	g.suspendDelay.Store(int64(50 * time.Millisecond))
	g.launcher(workerToken)
	return g
}

var deadPodsStart = runtime.StartIdentity{Phase: "implementing", Generation: 2, PlanTask: "the-task-of-this-start"}

func resumeOverDead(g *rig, r *Runtime) error {
	spec := workerSpec(g.t)
	spec.Generation, spec.Start, spec.BootToken, spec.ResumeSessionFile = 3, deadPodsStart, "boot-g3", resumeSession
	dead := sandboxLocator(workerToken, "uid-pod-dead")
	_, err := r.Resume(g.ctx, &dead, spec)
	return err
}

func TestEveryForcedLaunchAsksTheDaemonBeforeItsFirstWriteToTheSandbox(t *testing.T) {
	t.Parallel()
	t.Run("a pod that is not live", func(t *testing.T) {
		t.Parallel()
		asks := &displacementAsks{name: SandboxName(workerToken), answer: waitAnswer}
		var took []runtime.TakenPod
		g := notLiveIssue(t, withOptions(func(o *Options) {
			o.DisplacementHolds = asks.hold
			o.LaunchTakes = func(_ context.Context, taken runtime.TakenPod) error { took = append(took, taken); return nil }
		}))
		asks.g, asks.r = g, func() *Runtime { return g.r }
		asks.arm()
		err := resumeOverDead(g, g.r)
		d := asks.wantOneAskBeforeAnyWrite(t, err, false, "uid-pod-dead")
		if len(took) != 1 || d.Taken == nil || d.Taken.Operation != took[0].Operation || d.Taken.Generation != 3 || d.Taken.Start != deadPodsStart ||
			d.Generation != 3 || d.Start != deadPodsStart {
			t.Fatalf("the launch recorded %+v and asked with take %+v, generation %d, start %+v; want the ask after the record, "+
				"naming its take at the try's generation 3 and the start %+v", took, d.Taken, d.Generation, d.Start, deadPodsStart)
		}

		asks.mu.Lock()
		asks.answer = func(context.Context, runtime.Displacement) error { return nil }
		asks.mu.Unlock()
		if err := resumeOverDead(g, g.r); err != nil {
			t.Fatalf("the launch the daemon let go: %v", err)
		}
		if got := g.pod(asks.name); got == nil || got.UID == "uid-pod-dead" {
			t.Fatalf("after the daemon let the launch go the pod is %v, want a new pod in place of uid-pod-dead", got)
		}
	})
	t.Run("a disk shape the launch does not render, over another role's live pod", func(t *testing.T) {
		t.Parallel()
		asks := &displacementAsks{name: SandboxName(workerToken), answer: waitAnswer}
		g := supersededIssue(t, withOptions(func(o *Options) { o.DisplacementHolds = asks.hold }))
		asks.g, asks.r = g, func() *Runtime { return g.r }
		g.connectRunning(otherToken, 1)
		asks.arm()
		_, err := g.r.Spawn(g.ctx, workerSpec(t))
		d := asks.wantOneAskBeforeAnyWrite(t, err, true, "uid-pod-old")
		if d.Taken == nil || d.Taken.Act != runtime.VolumeAct("uid-sandbox-superseded") {
			t.Fatalf("the launch asked with take %+v, want the volume act it recorded", d.Taken)
		}
		if made := sandboxRemakes(g, asks.name); len(made) != 0 {
			t.Fatalf("the held launch wrote %v of the issue's Sandbox, want nothing", made)
		}
	})
	t.Run("a fixed facet that moved", func(t *testing.T) {
		t.Parallel()
		asks := &displacementAsks{name: SandboxName(workerToken), answer: waitAnswer}
		g := newRig(t, nil)
		loc := g.spawn(workerSpec(t))
		r2 := restartedOver(t, g, loc, func(o *Options) {
			moveStream(o)
			o.DisplacementHolds = asks.hold
		})
		asks.g, asks.r = g, func() *Runtime { return r2 }
		g.connectRunning(otherToken, 1)
		spec := workerSpec(t)
		spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-tester-g2", resumeSession
		asks.arm()
		_, err := r2.Resume(g.ctx, &loc, spec)
		asks.wantOneAskBeforeAnyWrite(t, err, true, loc.Sandbox.PodUID)
	})
}

func TestALaunchWhosePodIsReplacedWhileTheDaemonAnswersDisplacesNothing(t *testing.T) {
	t.Parallel()
	name := SandboxName(workerToken)
	asks := &displacementAsks{name: name}
	var standsErr error
	g := notLiveIssue(t, withOptions(func(o *Options) { o.DisplacementHolds = asks.hold }))
	asks.g, asks.r = g, func() *Runtime { return g.r }
	asks.answer = func(ctx context.Context, d runtime.Displacement) error {
		if err := g.kube.Tracker().Delete(podsGVR, testNamespace, name); err != nil {
			return err
		}
		if err := g.kube.Tracker().Add(podObject(name, "uid-pod-new", "uid-sandbox-kept", claimLabels(claim.RoleTester), runningStatus())); err != nil {
			return err
		}
		standsErr = d.Stands(ctx)
		if standsErr == nil {
			return nil
		}
		return fmt.Errorf("%w: %w", runtime.ErrDisplacementWaits, standsErr)
	}
	asks.arm()
	err := resumeOverDead(g, g.r)
	if standsErr == nil || !strings.Contains(standsErr.Error(), "uid-pod-new") {
		t.Fatalf("the identity read over the replaced pod answered %v, want it to name the pod uid-pod-new that stands", standsErr)
	}
	if !errors.Is(err, runtime.ErrDisplacementWaits) {
		t.Fatalf("the launch answered %v, want the wait", err)
	}
	asks.mu.Lock()
	writesThen := asks.writesThen
	asks.wantNoWriteBeforeTheAsk(t)
	asks.mu.Unlock()
	if after := displacingWrites(g, name); len(after) != writesThen {
		t.Fatalf("the launch wrote %v to the Sandbox or its pod over the replaced pod, want nothing", after[writesThen:])
	}
	if got := g.pod(name); got == nil || got.UID != "uid-pod-new" {
		t.Fatalf("the issue's pod is %v, want uid-pod-new standing", got)
	}
}

func TestARelabelForANewTreeAsksTheDaemonBeforeItSuspendsTheSandbox(t *testing.T) {
	t.Parallel()
	orphan := claim.Token("legion-legion-legion-209-architect")
	name := SandboxName(orphan)
	oldTree := map[string]string{labelProject: testProject, labelTree: labelValue(testTree), labelIssue: labelValue("LEGION-209")}
	asks := &displacementAsks{name: name, answer: waitAnswer}
	g := newRig(t, []k8sruntime.Object{sandboxObject(t, name, "uid-sandbox-old-tree", modeRunning, oldTree)},
		withOptions(func(o *Options) { o.DisplacementHolds = asks.hold }))
	asks.g, asks.r = g, func() *Runtime { return g.r }
	g.store.running["LEGION-209"] = runningClaim{tree: "LEGION-209", claim: "legion-legion-legion-209-planner:launching"}
	g.eventually("the old tree's pod", func() bool { return g.pod(name) != nil })
	old := g.pod(name).UID
	spec := testSpec(t, orphan, claim.RoleArchitect, "LEGION-209")
	spec.Tree = "LEGION-209"

	asks.arm()
	_, err := g.r.Spawn(g.ctx, spec)
	if !errors.Is(err, runtime.ErrDisplacementWaits) {
		t.Fatalf("the launch answered %v, want the daemon's wait", err)
	}
	asks.mu.Lock()
	asked := slices.Clone(asks.asked)
	asks.wantNoWriteBeforeTheAsk(t)
	asks.mu.Unlock()
	if len(asked) != 1 {
		t.Fatalf("the launch asked the daemon %d times, want once, before the relabel's suspension", len(asked))
	}
	if d := asked[0]; d.Claim != orphan || d.Issue != "LEGION-209" || !d.Live || d.PodUID != string(old) || d.Taken != nil {
		t.Fatalf("the launch asked %+v, want claim %s, issue LEGION-209, the live pod %s and no take", d, orphan, old)
	}
	if after := displacingWrites(g, name); len(after) != asks.writesBefore {
		t.Fatalf("the launch the daemon held wrote %v to the Sandbox or its pod, want nothing", after[asks.writesBefore:])
	}
	if s := g.sandbox(name); s == nil || s.Labels[labelTree] != labelValue(testTree) || s.mode() != modeRunning {
		t.Fatalf("after the held launch the Sandbox is %+v, want it Running and labelled for its old tree", s)
	}
	if pod := g.pod(name); pod == nil || pod.UID != old {
		t.Fatalf("after the held launch the issue's pod is %v, want pod %s standing", pod, old)
	}

	asks.mu.Lock()
	asks.answer = func(context.Context, runtime.Displacement) error { return nil }
	asks.mu.Unlock()
	loc := g.spawn(spec)
	if s := g.sandbox(name); s == nil || s.Labels[labelTree] != labelValue("LEGION-209") {
		t.Fatalf("after the daemon let the launch go the Sandbox is %+v, want it relabelled for LEGION-209", s)
	}
	if pod := g.pod(name); pod == nil || pod.UID == old || string(pod.UID) != loc.Sandbox.PodUID {
		t.Fatalf("after the daemon let the launch go the pod is %v, locator %+v; want a new pod in place of %s", pod, loc, old)
	}
}

func TestALaunchOverASuspendedSandboxGoesPastAnActNoOtherTrySettlesAndResetsTheVolume(t *testing.T) {
	t.Parallel()
	var took tookLaunches
	var mu sync.Mutex
	var other runtime.RecordedAct
	var read []runtime.ActState
	answer := func(ctx context.Context, d runtime.Displacement) error {
		mu.Lock()
		act := other
		mu.Unlock()
		if act.Takes == "" {
			return nil
		}
		state, err := d.Read(ctx, act)
		mu.Lock()
		read = append(read, state)
		mu.Unlock()
		if err != nil || state == runtime.ActUncertain {
			return fmt.Errorf("another claim's act %+v on the Sandbox reads %d (%v): %w", act, state, err, runtime.ErrDisplacementWaits)
		}
		return nil
	}
	g, loc := suspendedKept(t, true, withOptions(func(o *Options) {
		o.DisplacementHolds = answer
		o.LaunchTook = took.record
	}))
	suspended := g.sandbox(loc.Sandbox.Name)
	if suspended.Annotations[volumeResetAnnotation] == "" {
		t.Fatal("the suspension wrote no reset mark, so this case proves nothing")
	}
	old := suspended.UID
	mu.Lock()
	other = runtime.VolumeAct(string(old))
	mu.Unlock()
	_, err := relaunchKept(g, g.r, loc)
	mu.Lock()
	states := slices.Clone(read)
	mu.Unlock()
	if err != nil {
		t.Fatalf("the launch answered %v, the other claim's act on the suspended Sandbox read as %v; want the launch let go: only a launch settles an act on a suspended Sandbox, and the claim that recorded it may never try again",
			err, states)
	}
	if len(states) == 0 {
		t.Fatal("the launch went over the other claim's act with no read of it, so this case proves nothing")
	}
	if s := g.sandbox(loc.Sandbox.Name); s == nil || s.UID == old {
		t.Fatalf("after the launch the issue's Sandbox is %+v, want a new Sandbox in place of %s", s, old)
	}
	took.want(t, volumeTaken(old), "the volume it keeps", "no live pod")
}
