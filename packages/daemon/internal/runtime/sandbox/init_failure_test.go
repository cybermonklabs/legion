package sandbox

import (
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestRestartingInitFailureIsGoneForEveryRole(t *testing.T) {
	t.Parallel()
	for _, waiting := range []bool{false, true} {
		t.Run(map[bool]string{false: "terminated", true: "backoff"}[waiting], func(t *testing.T) {
			g := newRig(t, nil)
			loc := g.spawn(workerSpec(t))
			g.update(g.pod(loc.Sandbox.Name), func(p *corev1.Pod) {
				p.Status.Phase = corev1.PodPending
				failed := &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}
				status := corev1.ContainerStatus{Name: initContainer, RestartCount: initRestartGrace + 1}
				if waiting {
					status.State.Waiting = &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}
					status.LastTerminationState.Terminated = failed
				} else {
					status.State.Terminated = failed
				}
				p.Status.InitContainerStatuses = []corev1.ContainerStatus{status}
			})
			g.eventually("the informer to see the restarting init", func() bool {
				p := g.r.storedPod(loc.Sandbox.Name)
				return p != nil && p.Status.Phase == corev1.PodPending
			})
			observation, err := g.r.Probe(g.ctx, loc)
			if err != nil || observation.Kind != runtime.Gone || !strings.Contains(observation.Detail, initContainer) {
				t.Fatalf("restarting init = %+v, %v; want Gone with the failed init and its detail", observation, err)
			}
			if !g.initFailed(loc) {
				t.Fatalf("restarting init = %+v; want it classified a failed init", observation)
			}
		})
	}
}

func TestRelaunchReplacesAPodWhoseInitKeepsFailing(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	old := g.spawn(workerSpec(t))
	if err := g.r.Stop(g.ctx, old); err != nil {
		t.Fatal(err)
	}
	g.update(g.pod(old.Sandbox.Name), func(p *corev1.Pod) {
		p.Status.Phase = corev1.PodPending
		p.Status.InitContainerStatuses = []corev1.ContainerStatus{{Name: initContainer, RestartCount: initRestartGrace + 1,
			State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}},
		}}
	})
	g.eventually("the informer to see the failed init", func() bool { return g.r.storedPod(old.Sandbox.Name).Status.Phase == corev1.PodPending })
	spec := workerSpec(t)
	spec.Generation = 2
	loc := g.spawn(spec)
	if loc.Sandbox.PodUID == old.Sandbox.PodUID {
		t.Fatal("relaunch reused a pod whose init cannot start a launcher")
	}
}

func TestAKeptVolumeWhoseInitContainerFailedIsReplaced(t *testing.T) {
	t.Parallel()
	name, claimName := SandboxName(workerToken), IssueClaimName(workerToken)
	kept := keptVolumes(SandboxMicroVM)
	launched := func(t *testing.T, config func(*Options), log *logBuffer) (*rig, runtime.Locator, *sandbox) {
		t.Helper()
		g := newRig(t, nil, withOptions(config), withLog(log))
		old := g.spawn(workerSpec(t))
		if err := g.r.Stop(g.ctx, old); err != nil {
			t.Fatal(err)
		}
		return g, old, g.sandbox(name)
	}
	fail := func(t *testing.T, g *rig, edit func(*corev1.Pod)) {
		t.Helper()
		g.editPod(name, "the pod store to see the failed init container", edit)
	}
	goesOnSuspension := func(t *testing.T, g *rig) {
		g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
			patch := a.(k8stesting.PatchAction)
			if patch.GetName() == name && modePatched(t, string(patch.GetPatch()), modeSuspended) {
				_ = g.kube.Tracker().Delete(podsGVR, testNamespace, name)
			}
			return false, nil, nil
		})
	}
	next := func(t *testing.T, g *rig) runtime.Locator {
		t.Helper()
		g.clearActions()
		spec := workerSpec(t)
		spec.Generation = 2
		return g.spawn(spec)
	}
	replacements := func(log *logBuffer) []string { return linesHolding(log.String(), "replacing the issue's Sandbox") }
	patches := func(g *rig) []string {
		var bodies []string
		for _, w := range g.writes() {
			if w.resource == "sandboxes" && w.verb == "patch" && w.name == name {
				bodies = append(bodies, w.patch)
			}
		}
		return bodies
	}
	mark := func(g *rig) (string, bool) {
		value, marked := g.sandbox(name).Annotations[volumeResetAnnotation]
		return value, marked
	}
	reset := func(t *testing.T, g *rig, log *logBuffer, loc runtime.Locator, before *sandbox, oldPod, container string) {
		t.Helper()
		want := []string{"delete sandbox", "create sandbox", "secrets", "write template", "run", "record addresses"}
		if before.mode() == modeRunning {
			want = append([]string{"suspend"}, want...)
		}
		var got []string
		for _, step := range steps(t, g.writes(), name) {
			if strings.HasSuffix(step, " secret") {
				step = "secrets"
			}
			if len(got) == 0 || got[len(got)-1] != step {
				got = append(got, step)
			}
		}
		expectSteps(t, got, want...)
		writes := g.writes()
		created := slices.IndexFunc(writes, func(a action) bool {
			return a.resource == "sandboxes" && a.verb == "create" && a.name == name
		})
		role := slices.IndexFunc(writes, func(a action) bool {
			return a.resource == "secrets" && a.verb == "create" && a.name == roleSecretName(name, claim.RoleTester)
		})
		running := slices.IndexFunc(writes, func(a action) bool {
			return a.resource == "sandboxes" && a.verb == "patch" && a.name == name && modePatched(t, a.patch, modeRunning)
		})
		if created < 0 || role < created || running < role {
			t.Fatalf("writes %v: the create is write %d, the tester's Secret %d, the Running patch %d; want the create, then the Secrets, then the Running patch",
				writes, created, role, running)
		}
		s := g.sandbox(name)
		if s == nil || s.UID == before.UID || len(s.Spec.VolumeClaimTemplates) != 1 || !ownsKeptVolume(s) ||
			!sameClaimTemplate(s.Spec.VolumeClaimTemplates[0], before.Spec.VolumeClaimTemplates[0]) {
			t.Fatalf("the issue's Sandbox = %+v, want one with a new uid in place of %s that owns its kept template", s, before.UID)
		}
		if value, marked := s.Annotations[volumeResetAnnotation]; marked {
			t.Fatalf("the Sandbox that the reset created carries the mark %q, want none", value)
		}
		if secret := g.secret(roleSecretName(name, claim.RoleTester)); secret == nil || len(secret.OwnerReferences) != 1 || secret.OwnerReferences[0].UID != s.UID {
			t.Fatalf("the tester's Secret is %+v, want it owned by the new Sandbox %s", secret, s.UID)
		}
		pod := g.pod(name)
		if pod == nil || string(pod.UID) != loc.Sandbox.PodUID || loc.Sandbox.PodUID == oldPod {
			t.Fatalf("pod %+v, locator %+v; want the new pod of the new Sandbox, not %s", pod, loc, oldPod)
		}
		if disk := podDiskSource(t, pod.Spec).PersistentVolumeClaim; disk == nil || disk.ClaimName != claimName {
			t.Fatalf("the new pod takes its disk from %+v, want the claim %s", disk, claimName)
		}
		lines := replacements(log)
		if len(lines) != 1 {
			t.Fatalf("the launch logged %d replacements of the issue's Sandbox, want one: %q", len(lines), log.String())
		}
		for _, want := range []string{"issue=" + testTree, "uid=" + string(before.UID), "claim=" + claimName, container} {
			if !strings.Contains(lines[0], want) {
				t.Errorf("the reset logged %q, want it to name %s", lines[0], want)
			}
		}
	}
	keeps := func(t *testing.T, g *rig, log *logBuffer, loc runtime.Locator, before *sandbox, oldPod string, podReplaced bool) {
		t.Helper()
		if made := sandboxRemakes(g, name); len(made) > 0 {
			t.Fatalf("the launch wrote %v of the issue's Sandbox, want it kept", made)
		}
		if s := g.sandbox(name); s == nil || s.UID != before.UID {
			t.Fatalf("the issue's Sandbox = %+v, want %s kept", s, before.UID)
		}
		if lines := replacements(log); len(lines) > 0 {
			t.Fatalf("the launch logged a replacement of the issue's Sandbox: %q", lines)
		}
		if podReplaced && loc.Sandbox.PodUID == oldPod {
			t.Fatalf("the launch kept the pod %s, whose init container failed", oldPod)
		}
	}
	takeDowns := []struct {
		name string
		act  func(*testing.T, *rig, runtime.Locator)
	}{
		{"ReplacePod", func(t *testing.T, g *rig, loc runtime.Locator) {
			t.Helper()
			if err := g.r.ReplacePod(g.ctx, runtime.Known{Claim: workerToken, Locator: &loc}, stillDue); err != nil {
				t.Fatalf("ReplacePod: %v", err)
			}
		}},
	}
	ended := func(container string, restarts, code int32, reason string) corev1.ContainerStatus {
		return corev1.ContainerStatus{Name: container, RestartCount: restarts, State: corev1.ContainerState{
			Terminated: &corev1.ContainerStateTerminated{ExitCode: code, Reason: reason},
		}}
	}
	restarting := func(container string, restarts, code int32) corev1.ContainerStatus {
		return corev1.ContainerStatus{Name: container, RestartCount: restarts,
			State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: code, Reason: "Error"}},
		}
	}
	initFailed := ended(initContainer, initRestartGrace+1, 1, "Error")
	status := func(phase corev1.PodPhase, statuses ...corev1.ContainerStatus) func(*corev1.Pod) {
		return func(p *corev1.Pod) {
			p.Status = corev1.PodStatus{Phase: phase, InitContainerStatuses: statuses}
		}
	}
	deleting := func(edit func(*corev1.Pod)) func(*corev1.Pod) {
		return func(p *corev1.Pod) {
			edit(p)
			now := metav1.Now()
			p.DeletionTimestamp = &now
		}
	}

	for _, tc := range []struct {
		name, container string
		edit            func(*corev1.Pod)
	}{
		{"workspace-init ended 1", initContainer, status(corev1.PodPending, initFailed)},
		{"workspace-init failed with 1 past its restart grace", initContainer,
			status(corev1.PodPending, restarting(initContainer, initRestartGrace+1, 1))},
		{"workspace-init ended 137 with the reason Error", initContainer, status(corev1.PodPending, ended(initContainer, initRestartGrace+1, 137, "Error"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log := &logBuffer{}
			g, old, _ := launched(t, kept, log)
			fail(t, g, tc.edit)
			before := g.sandbox(name)
			reset(t, g, log, next(t, g), before, old.Sandbox.PodUID, tc.container)
		})
	}

	t.Run("workspace-init ended 3 past its restart grace", func(t *testing.T) {
		t.Parallel()
		log := &logBuffer{}
		g, old, before := launched(t, kept, log)
		fail(t, g, status(corev1.PodPending, restarting(initContainer, initRestartGrace+1, workspace.InitExitOutsideVolume)))
		keeps(t, g, log, next(t, g), before, old.Sandbox.PodUID, true)
	})

	t.Run("task workspace init retry keeps its claim", func(t *testing.T) {
		t.Parallel()
		g := newRig(t, nil, withOptions(kept))
		spec := withTaskPlace(workerSpec(t), runtime.PlacePod, "review")
		old := g.spawn(spec)
		name := old.Sandbox.Name
		before := g.sandbox(name)
		claimName := issueClaimName(name)
		if disk := podDiskSource(t, g.pod(name).Spec).PersistentVolumeClaim; !ownsKeptVolume(before) || disk == nil || disk.ClaimName != claimName {
			t.Fatalf("task pod disk = %+v, want the task's kept claim %s", disk, claimName)
		}
		if err := g.r.Stop(g.ctx, old); err != nil {
			t.Fatal(err)
		}
		g.editPod(name, "the task pod store to see the failed init", status(corev1.PodPending, restarting(initContainer, initRestartGrace+1, workspace.InitExitOutsideVolume)))
		g.clearActions()
		spec.Generation = 2
		retry := g.spawn(spec)
		if retry.Sandbox.Name != name || retry.Sandbox.PodUID == old.Sandbox.PodUID {
			t.Fatalf("retry = %+v, want a new pod in the task's Sandbox %s", retry.Sandbox, name)
		}
		if after := g.sandbox(name); after == nil || after.UID != before.UID || len(sandboxRemakes(g, name)) != 0 {
			t.Fatalf("retry replaced the task's Sandbox %s, which owns kept claim %s", before.UID, claimName)
		}
		if disk := podDiskSource(t, g.pod(name).Spec).PersistentVolumeClaim; disk == nil || disk.ClaimName != claimName {
			t.Fatalf("retry uses disk %+v, want the same task claim %s", disk, claimName)
		}
	})

	for _, down := range takeDowns {
		t.Run("workspace-init ended 1, and "+down.name+" took the pod down", func(t *testing.T) {
			t.Parallel()
			log := &logBuffer{}
			g, old, _ := launched(t, kept, log)
			fail(t, g, status(corev1.PodPending, initFailed))
			g.clearActions()
			down.act(t, g, old)
			bodies := patches(g)
			if len(bodies) != 1 || !isMergePatch(bodies[0]) || !modePatched(t, bodies[0], modeSuspended) ||
				!strings.Contains(bodies[0], volumeResetAnnotation) {
				t.Fatalf("%s patched the Sandbox with %q, want one merge patch that suspends it and marks it", down.name, bodies)
			}
			want := initContainer + " exited 1 in pod " + old.Sandbox.PodUID
			if value, _ := mark(g); value != want {
				t.Fatalf("%s left the mark %q on the Sandbox, want %q", down.name, value, want)
			}
			before := g.sandbox(name)
			reset(t, g, log, next(t, g), before, old.Sandbox.PodUID, initContainer)
		})
	}

	t.Run("workspace-init ended 1 under a Sandbox already Suspended, and the launch stopped before its delete", func(t *testing.T) {
		t.Parallel()
		first, old, _ := launched(t, kept, &logBuffer{})
		fail(t, first, status(corev1.PodPending, initFailed))
		g, _ := first.suspendedCopy(name, withOptions(kept), withTestBootTimeout())
		before := g.sandbox(name)
		g.eventually("the pod store to hold the failed pod", func() bool { return g.r.storedPod(name) != nil })
		spec := workerSpec(t)
		spec.Generation = 2
		if _, err := g.r.Spawn(g.ctx, spec); err == nil || !strings.Contains(err.Error(), "wait out its previous pod") {
			t.Fatalf("the launch = %v, want it to fail waiting out the failed pod", err)
		}
		if made := sandboxRemakes(g, name); len(made) > 0 {
			t.Fatalf("the launch that stopped in its wait wrote %v of the Sandbox, want no delete yet", made)
		}
		bodies := patches(g)
		want := initContainer + " exited 1 in pod " + old.Sandbox.PodUID
		if len(bodies) != 1 || !isMergePatch(bodies[0]) || !strings.Contains(bodies[0], volumeResetAnnotation) || strings.Contains(bodies[0], "operatingMode") {
			t.Fatalf("the launch patched the Sandbox with %q, want one merge patch of the reset mark alone", bodies)
		}
		if value, _ := mark(g); value != want {
			t.Fatalf("the launch left the mark %q on the Sandbox, want %q", value, want)
		}
		if err := g.kube.Tracker().Delete(podsGVR, testNamespace, name); err != nil {
			t.Fatal(err)
		}
		g.eventually("the pod store to lose the failed pod", func() bool { return g.r.storedPod(name) == nil })
		g.clearActions()
		spec.Generation = 3
		_, _ = g.r.Spawn(g.ctx, spec)
		if made := sandboxRemakes(g, name); !slices.Equal(made, []string{"delete", "create"}) {
			t.Fatalf("the next launch wrote %v of the Sandbox, want the reset's delete and create", made)
		}
		if s := g.sandbox(name); s == nil || s.UID == before.UID {
			t.Fatalf("after the next launch the issue's Sandbox is %+v, want one with a new uid in place of %s", s, before.UID)
		}
	})

	for _, tc := range []struct {
		name   string
		edit   func(*corev1.Pod)
		resets bool
	}{
		{"workspace-init ended 1 in the pod of a launch that failed after its Running patch", status(corev1.PodPending, initFailed), true},
		{"the init containers passed in the pod of a launch that failed after its Running patch", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			log := &logBuffer{}
			g, _, _ := launched(t, kept, log)
			if _, err := g.r.suspend(g.ctx, g.sandbox(name)); err != nil {
				t.Fatal(err)
			}
			g.eventually("the pod of the Suspended Sandbox to go", func() bool { return g.pod(name) == nil && g.r.storedPod(name) == nil })
			apply := applySandboxPatches(generationTracker{g.dyn.Tracker()})
			var lost atomic.Bool
			made := ""
			g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				patch := a.(k8stesting.PatchAction)
				if patch.GetName() != name || !modePatched(t, string(patch.GetPatch()), modeRunning) || !lost.CompareAndSwap(false, true) {
					return false, nil, nil
				}
				if _, _, err := apply(a); err != nil {
					return true, nil, err
				}
				g.eventually("the pod that the Running patch made", func() bool { return g.pod(name) != nil })
				made = string(g.pod(name).UID)
				if tc.edit != nil {
					g.editPod(name, "the pod store to see the failed init container", tc.edit)
				}
				g.eventually("the pod store to hold the pod that the Running patch made", func() bool {
					p := g.r.storedPod(name)
					return p != nil && string(p.UID) == made
				})
				return true, nil, errors.New("the answer to the Running patch was lost")
			})
			spec := workerSpec(t)
			spec.Generation = 2
			g.launcher(spec.Claim)
			if err := failedLaunch(t, g, spec); err == nil || !strings.Contains(err.Error(), "set its sandbox running") {
				t.Fatalf("the launch = %v, want it to fail at its Running patch", err)
			}
			value, marked := mark(g)
			if want := initContainer + " exited 1 in pod " + made; tc.resets && value != want {
				t.Fatalf("the failed launch left the mark %q on the Sandbox, want %q", value, want)
			}
			if !tc.resets && marked {
				t.Fatalf("the failed launch marked the Sandbox with %q for a pod whose init containers passed", value)
			}
			g.eventually("the pod of the failed launch to go", func() bool { return g.pod(name) == nil && g.r.storedPod(name) == nil })
			before := g.sandbox(name)
			g.clearActions()
			spec.Generation = 3
			loc := g.spawn(spec)
			if tc.resets {
				reset(t, g, log, loc, before, made, initContainer)
			} else {
				keeps(t, g, log, loc, before, made, true)
			}
		})
	}

	t.Run("workspace-init ended 2", func(t *testing.T) {
		t.Parallel()
		log := &logBuffer{}
		g, old, before := launched(t, kept, log)
		fail(t, g, status(corev1.PodPending, ended(initContainer, initRestartGrace+1, workspace.InitExitUsage, "Error")))
		keeps(t, g, log, next(t, g), before, old.Sandbox.PodUID, true)
	})

	for _, tc := range []struct {
		name     string
		deleting bool
		edit     func(*corev1.Pod)
	}{
		{"being deleted, workspace-init ended 1", true, deleting(status(corev1.PodPending, initFailed))},
		{"being deleted and Failed, workspace-init ended 137", true, deleting(status(corev1.PodFailed, ended(initContainer, 1, 137, "Error")))},
		{"evicted by the kubelet for its storage, workspace-init ended 1", false, func(p *corev1.Pod) {
			p.Status = corev1.PodStatus{
				Phase:                 corev1.PodFailed,
				Reason:                "Evicted",
				Message:               "Pod ephemeral local storage usage exceeds the total limit of containers 50Gi. ",
				InitContainerStatuses: []corev1.ContainerStatus{initFailed},
			}
		}},
		{"terminated by the kubelet for a node shutdown, workspace-init ended 1", false, func(p *corev1.Pod) {
			p.Status = corev1.PodStatus{
				Phase:                 corev1.PodFailed,
				Reason:                "Terminated",
				Message:               "Pod was terminated in response to imminent node shutdown.",
				Conditions:            []corev1.PodCondition{{Type: corev1.DisruptionTarget, Status: corev1.ConditionTrue, Reason: "TerminationByKubelet"}},
				InitContainerStatuses: []corev1.ContainerStatus{initFailed},
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			failed := func(t *testing.T, log *logBuffer) (*rig, runtime.Locator, *sandbox) {
				t.Helper()
				g, old, before := launched(t, kept, log)
				if tc.deleting {
					goesOnSuspension(t, g)
				}
				fail(t, g, tc.edit)
				return g, old, before
			}
			t.Run("the next launch", func(t *testing.T) {
				t.Parallel()
				log := &logBuffer{}
				g, old, before := failed(t, log)
				keeps(t, g, log, next(t, g), before, old.Sandbox.PodUID, true)
			})
			for _, down := range takeDowns {
				t.Run(down.name, func(t *testing.T) {
					t.Parallel()
					log := &logBuffer{}
					g, old, before := failed(t, log)
					down.act(t, g, old)
					if value, marked := mark(g); marked {
						t.Fatalf("%s marked the Sandbox with %q for a pod whose volume is kept", down.name, value)
					}
					keeps(t, g, log, next(t, g), before, old.Sandbox.PodUID, true)
				})
			}
		})
	}

	t.Run("a DisruptionTarget of another reason, workspace-init ended 1", func(t *testing.T) {
		t.Parallel()
		log := &logBuffer{}
		g, old, _ := launched(t, kept, log)
		fail(t, g, func(p *corev1.Pod) {
			p.Status = corev1.PodStatus{
				Phase:                 corev1.PodFailed,
				Conditions:            []corev1.PodCondition{{Type: corev1.DisruptionTarget, Status: corev1.ConditionTrue, Reason: "DeletionByTaintManager"}},
				InitContainerStatuses: []corev1.ContainerStatus{initFailed},
			}
		})
		before := g.sandbox(name)
		reset(t, g, log, next(t, g), before, old.Sandbox.PodUID, initContainer)
	})

	t.Run("workspace-init ended OOMKilled", func(t *testing.T) {
		t.Parallel()
		log := &logBuffer{}
		g, old, before := launched(t, kept, log)
		fail(t, g, status(corev1.PodPending, ended(initContainer, initRestartGrace+1, 137, "OOMKilled")))
		keeps(t, g, log, next(t, g), before, old.Sandbox.PodUID, true)
	})

	t.Run("workspace-init failed inside its restart grace while the pod is Pending", func(t *testing.T) {
		t.Parallel()
		log := &logBuffer{}
		g, old, before := launched(t, kept, log)
		fail(t, g, status(corev1.PodPending, restarting(initContainer, 1, 1)))
		loc := next(t, g)
		keeps(t, g, log, loc, before, old.Sandbox.PodUID, false)
		if loc.Sandbox.PodUID != old.Sandbox.PodUID {
			t.Fatalf("the launch replaced the pod %s with %s, want it kept: workspace-init is still provisioning", old.Sandbox.PodUID, loc.Sandbox.PodUID)
		}
	})

	t.Run("an ephemeral volume, workspace-init ended 1", func(t *testing.T) {
		t.Parallel()
		log := &logBuffer{}
		g, old, before := launched(t, sandboxBlock(SandboxMicroVM), log)
		if len(before.Spec.VolumeClaimTemplates) != 0 {
			t.Fatalf("the Sandbox built with keep_volume off owns %+v, or this case proves nothing", before.Spec.VolumeClaimTemplates)
		}
		fail(t, g, status(corev1.PodPending, initFailed))
		keeps(t, g, log, next(t, g), before, old.Sandbox.PodUID, true)
	})
}

func TestColdInitFailureReachesSupervisionWithoutWaitingForLauncher(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.autoStart.Store(false)
	type launchResult struct {
		loc runtime.Locator
		err error
	}
	result := make(chan launchResult, 1)
	spec := workerSpec(t)
	go func() { loc, err := g.r.Spawn(g.ctx, spec); result <- launchResult{loc, err} }()
	name := SandboxName(workerToken)
	g.eventually("the new Pending pod", func() bool { return g.pod(name) != nil })
	g.update(g.pod(name), func(p *corev1.Pod) {
		p.Status.InitContainerStatuses = []corev1.ContainerStatus{{Name: initContainer, RestartCount: initRestartGrace + 1,
			State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}},
		}}
	})
	launched := testwait.Receive(t, "the launch", result)
	if launched.err != nil {
		t.Fatalf("init failure was hidden as a launcher timeout: %v", launched.err)
	}
	obs, err := g.r.Probe(g.ctx, launched.loc)
	if err != nil || obs.Kind != runtime.Gone || !g.initFailed(launched.loc) {
		t.Fatalf("supervisor cannot observe the confirmed init failure: %+v, %v", obs, err)
	}
}

func TestUnopenableWorkspaceInitReturnsAnErrorAndKeepsItsVolume(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withOptions(keptVolumes(SandboxMicroVM)))
	g.autoStart.Store(false)
	type launchResult struct {
		loc runtime.Locator
		err error
	}
	result := make(chan launchResult, 1)
	spec := withTaskPlace(workerSpec(t), runtime.PlacePod, "review")
	spec.Checkout = runtime.TaskCheckout{RequestID: "r44-unopenable", Base: taskCheckoutBase}
	go func() { loc, err := g.r.Spawn(g.ctx, spec); result <- launchResult{loc, err} }()
	name := keyedPodName(spec.Claim, spec.Issue, spec.Place.Branch)
	g.eventually("the task's new Pending pod", func() bool {
		select {
		case ended := <-result:
			t.Fatalf("launch ended before the pod was created: locator %+v, error %v", ended.loc, ended.err)
			return false
		default:
			return g.pod(name) != nil
		}
	})
	pod, sandbox := g.pod(name), g.sandbox(name)
	if sandbox == nil || !ownsKeptVolume(sandbox) {
		t.Fatalf("the task's Sandbox %s does not own a kept volume", name)
	}
	g.update(pod, func(p *corev1.Pod) {
		p.Status.Phase = corev1.PodFailed
		p.Status.InitContainerStatuses = []corev1.ContainerStatus{{
			Name: initContainer, State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 4, Reason: "Error"}},
		}}
	})
	first := testwait.Receive(t, "the failed launch", result)
	if !errors.Is(first.err, workspace.ErrWorkspaceUnopenable) || first.loc.Sandbox != nil {
		t.Fatalf("the unopenable workspace returned locator %+v, error %v; want the typed open error without a locator", first.loc, first.err)
	}
	if loc, err := g.r.Spawn(g.ctx, nextGeneration(spec, spec.Generation+1)); !errors.Is(err, workspace.ErrWorkspaceUnopenable) || loc.Sandbox != nil {
		t.Fatalf("a second launch returned locator %+v, error %v; want the same typed failure", loc, err)
	}
	if after := g.sandbox(name); after == nil || after.UID != sandbox.UID {
		t.Fatalf("an open failure replaced the Sandbox %s holding the kept volume: %+v", sandbox.UID, after)
	}
	if after := g.pod(name); after == nil || after.UID != pod.UID {
		t.Fatalf("an open failure replaced the pod %s: %+v", pod.UID, after)
	}
	later := nextGeneration(spec, spec.Generation+2)
	later.Checkout.RequestID = "r44-reopen"
	g.autoStart.Store(true)
	g.launcher(later.Claim)
	refreshed, err := g.r.Spawn(g.ctx, later)
	if err != nil || refreshed.Sandbox == nil || refreshed.Sandbox.PodUID == string(pod.UID) {
		t.Fatalf("a new checkout binding returned locator %+v, error %v; want a new pod after checking its kept volume", refreshed, err)
	}
	if after := g.sandbox(name); after == nil || after.UID != sandbox.UID {
		t.Fatalf("a new checkout binding replaced the Sandbox %s holding the kept volume: %+v", sandbox.UID, after)
	}
}

func TestSandboxReportsTheWorkspaceInitCheckoutMismatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		exit  int32
		stale bool
	}{
		{name: "current binding", exit: 5},
		{name: "stale checkout mismatch on the same pod", exit: 5, stale: true},
		{name: "stale workspace-open failure on the same pod", exit: 4, stale: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			g.autoStart.Store(false)
			spec := withTaskPlace(workerSpec(t), runtime.PlacePod, "review")
			spec.Checkout = runtime.TaskCheckout{RequestID: "confirmed-review"}
			type launchResult struct {
				loc runtime.Locator
				err error
			}
			result := make(chan launchResult, 1)
			go func() { loc, err := g.r.Spawn(g.ctx, spec); result <- launchResult{loc, err} }()
			pod := keyedPodName(spec.Claim, spec.Issue, spec.Place.Branch)
			g.eventually("the new task pod before its launcher connects", func() bool { return g.pod(pod) != nil })
			g.editPod(pod, "record a checkout mismatch before role initialization", func(p *corev1.Pod) {
				if tc.stale {
					changed := false
					for i := range p.Spec.InitContainers {
						init := &p.Spec.InitContainers[i]
						if init.Name != initContainer {
							continue
						}
						at := slices.Index(init.Command, "--task-checkout-id")
						if at >= 0 && at+1 < len(init.Command) {
							init.Command[at+1] = "previous-checkout"
							changed = true
						}
					}
					if !changed {
						t.Fatal("the pod had no checkout binding to make stale")
					}
				}
				p.Status.Phase = corev1.PodFailed
				p.Status.InitContainerStatuses = []corev1.ContainerStatus{{
					Name: initContainer, State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: tc.exit, Reason: "Error"}},
				}}
			})
			launched := testwait.Receive(t, "the launch's init result", result)
			var missing runtime.MissingCheckout
			if !tc.stale {
				if !errors.As(launched.err, &missing) || missing.CheckoutMismatchRevision() != spec.Place.At || launched.loc.Sandbox != nil {
					t.Fatalf("the matching initializer returned %+v, %v; want checkout mismatch without a process locator", launched.loc, launched.err)
				}
				return
			}
			if errors.As(launched.err, &missing) || errors.Is(launched.err, runtime.ErrWorkspaceUnopenable) {
				t.Fatalf("the stale initializer reported the current launch's workspace failure: %v", launched.err)
			}
			if launched.loc.Sandbox != nil {
				got, err := g.r.Probe(t.Context(), launched.loc)
				if err != nil || runtime.IsWorkspaceSetupFailure(got.Cause.Kind) {
					t.Fatalf("probe the stale initializer = %+v, %v; want no workspace setup failure", got, err)
				}
			}
		})
	}
}

func TestAWorkspaceInitsFirstThreeRestartsAreStartingAndItsFourthIsAFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		restarts   int32
		terminated bool
		phase      corev1.PodPhase
		deleting   bool
		dead       bool
	}{
		{name: "workspace-init just ended, before the kubelet restarts it", terminated: true},
		{name: "workspace-init's first restart", restarts: 1},
		{name: "workspace-init's third restart", restarts: 3},
		{name: "workspace-init's fourth restart", restarts: 4, dead: true},
		{name: "workspace-init restarting in a pod that has failed", restarts: 1, phase: corev1.PodFailed, dead: true},
		{name: "workspace-init restarting in a pod that is being deleted", restarts: 1, deleting: true, dead: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			phase := corev1.PodPending
			if tc.phase != "" {
				phase = tc.phase
			}
			ended := &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}
			status := corev1.ContainerStatus{Name: initContainer, RestartCount: tc.restarts}
			if tc.terminated {
				status.State.Terminated = ended
			} else {
				status.State.Waiting = &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}
				status.LastTerminationState.Terminated = ended
			}
			pod := &corev1.Pod{Status: corev1.PodStatus{Phase: phase, InitContainerStatuses: []corev1.ContainerStatus{status}}}
			if tc.deleting {
				deleting := metav1.NewTime(time.Now())
				pod.DeletionTimestamp = &deleting
			}

			named, failed := failedInit(pod)
			if (failed != nil) != tc.dead {
				t.Errorf("failedInit = %q, %+v; want the pod dead %t", named, failed, tc.dead)
			}
			if tc.dead && named != initContainer {
				t.Errorf("failedInit named %q, want the pod's %s", named, initContainer)
			}
			if got := provisioning(pod); got == tc.dead {
				t.Errorf("provisioning = %t while failedInit reads the pod dead %t: the two readings of %s disagree", got, tc.dead, initContainer)
			}
		})
	}
}

func TestAPodBeingDeletedIsNotProvisioningWhileItsInitContainerRuns(t *testing.T) {
	t.Parallel()
	running := corev1.ContainerStatus{Name: initContainer, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}
	pod := &corev1.Pod{Status: corev1.PodStatus{Phase: corev1.PodPending, InitContainerStatuses: []corev1.ContainerStatus{running}}}
	if !provisioning(pod) {
		t.Fatal("provisioning = false for a Pending pod whose workspace-init runs, want true: the control for the row below")
	}
	deleting := metav1.NewTime(time.Now())
	pod.DeletionTimestamp = &deleting
	if provisioning(pod) {
		t.Error("provisioning = true for a pod being deleted whose workspace-init runs, want false: a launch would wait out its whole bound on it")
	}
	if named, failed := failedInit(pod); failed != nil {
		t.Errorf("failedInit = %q, %+v for a pod whose workspace-init has not ended, want none", named, failed)
	}
}
