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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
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

func TestIssueBlockWorkFillSidecarRestartKeepsThePodAndRoles(t *testing.T) {
	t.Parallel()
	const helper = "workdisk"
	vm := testMicroVM()
	vm.BlockWork = &BlockWork{Image: testWorkDiskImage, WorkerImage: testImage}
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.Sandbox = SandboxConfig{Type: SandboxMicroVM, MicroVM: vm}
	}))
	spec := workerSpec(t)
	old := g.spawn(spec)
	g.update(g.pod(old.Sandbox.Name), func(p *corev1.Pod) {
		if !hasIssueBlockWork(&p.Spec) {
			t.Fatal("fixture Pod did not get the block workspace")
		}
		p.Status.Phase = corev1.PodRunning
		p.Status.InitContainerStatuses = append(p.Status.InitContainerStatuses, corev1.ContainerStatus{
			Name: helper, RestartCount: 1,
			State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
			LastTerminationState: corev1.ContainerState{
				Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "OOMKilled"},
			},
		})
	})
	g.eventually("the informer to see the restarted fill sidecar", func() bool {
		status := initContainerStatus(g.r.storedPod(old.Sandbox.Name), helper)
		return status != nil && status.RestartCount == 1
	})
	if observation, err := g.r.Probe(g.ctx, old); err != nil || observation.Kind == runtime.Gone {
		t.Errorf("the role after the fill sidecar restarted = %+v, %v; want its old Pod still live", observation, err)
	}
	if err := g.r.Stop(g.ctx, old); err != nil {
		t.Fatal(err)
	}
	spec.Generation++
	loc := g.spawn(spec)
	if loc.Sandbox.PodUID != old.Sandbox.PodUID {
		t.Errorf("relaunch replaced Pod %s with %s after its fill sidecar restarted", old.Sandbox.PodUID, loc.Sandbox.PodUID)
	}
}

func TestIssueBlockWorkMountFailureReplacesThePod(t *testing.T) {
	t.Parallel()
	vm := testMicroVM()
	vm.BlockWork = &BlockWork{Image: testWorkDiskImage, WorkerImage: testImage}
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.Sandbox = SandboxConfig{Type: SandboxMicroVM, MicroVM: vm}
	}))
	spec := workerSpec(t)
	old := g.spawn(spec)
	if err := g.r.Stop(g.ctx, old); err != nil {
		t.Fatal(err)
	}
	g.update(g.pod(old.Sandbox.Name), func(p *corev1.Pod) {
		if !hasIssueBlockWork(&p.Spec) {
			t.Fatal("fixture Pod did not get the block workspace")
		}
		p.Status.Phase = corev1.PodPending
		p.Status.InitContainerStatuses = []corev1.ContainerStatus{{Name: "workdisk-mount",
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}},
		}}
		p.Status.ContainerStatuses = nil
	})
	g.eventually("the informer to see the failed mount", func() bool {
		status := initContainerStatus(g.r.storedPod(old.Sandbox.Name), "workdisk-mount")
		return status != nil && status.State.Terminated != nil
	})
	spec.Generation++
	loc := g.spawn(spec)
	if loc.Sandbox.PodUID == old.Sandbox.PodUID {
		t.Fatal("relaunch reused a pod whose disk mount failed before its roles started")
	}
}

func TestIssueBlockWorkMountFailureAfterAVMRestartKeepsThePodAndItsDisk(t *testing.T) {
	t.Parallel()
	vm := testMicroVM()
	vm.BlockWork = &BlockWork{Image: testWorkDiskImage, WorkerImage: testImage}
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.Sandbox = SandboxConfig{Type: SandboxMicroVM, MicroVM: vm}
	}))
	old := g.spawn(workerSpec(t))
	g.update(g.pod(old.Sandbox.Name), func(p *corev1.Pod) {
		if !hasIssueBlockWork(&p.Spec) {
			t.Fatal("fixture Pod did not get the block workspace")
		}
		p.Status.Phase = corev1.PodPending
		p.Status.InitContainerStatuses = []corev1.ContainerStatus{{Name: "workdisk-mount",
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}},
		}}
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: runtime.IssuePodContainer,
			State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}},
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "Error"}},
		}}
	})
	g.eventually("the informer to see the failed second mount", func() bool {
		status := initContainerStatus(g.r.storedPod(old.Sandbox.Name), "workdisk-mount")
		return status != nil && status.State.Terminated != nil
	})
	if observation, err := g.r.Probe(g.ctx, old); err != nil || observation.Kind == runtime.Gone {
		t.Errorf("a pod whose roles ran, after its mount failed again = %+v, %v; want the pod and its disk kept", observation, err)
	}
}

func TestIssueBlockWorkKeptPodNamesItsFailedMountAndFailsItsLaunchAtOnce(t *testing.T) {
	t.Parallel()
	vm := testMicroVM()
	vm.BlockWork = &BlockWork{Image: testWorkDiskImage, WorkerImage: testImage}
	g := newRig(t, nil, withOptions(func(o *Options) {
		o.Sandbox = SandboxConfig{Type: SandboxMicroVM, MicroVM: vm}
	}))
	spec := workerSpec(t)
	old := g.spawn(spec)
	g.update(g.pod(old.Sandbox.Name), func(p *corev1.Pod) {
		p.Status.Phase = corev1.PodPending
		p.Status.InitContainerStatuses = []corev1.ContainerStatus{{Name: "workdisk-mount", RestartCount: 1,
			State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 128, Reason: "StartError"}},
		}}
		p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: runtime.IssuePodContainer,
			State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}},
			LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "Error"}},
		}}
	})
	g.eventually("the informer to see the mount fail to start again", func() bool {
		status := initContainerStatus(g.r.storedPod(old.Sandbox.Name), "workdisk-mount")
		return status != nil && status.State.Waiting != nil
	})
	const step = "init container workdisk-mount exited 128 (StartError)"
	observation, err := g.r.Probe(g.ctx, old)
	if err != nil || observation.Kind != runtime.Uncertain ||
		!strings.Contains(observation.Detail, step) || !strings.Contains(observation.Detail, old.Sandbox.PodUID) {
		t.Errorf("Probe of a kept pod whose mount cannot start again = %+v, %v; want it kept, not read as alive, naming the pod and %q", observation, err, step)
	}
	spec.Generation++
	ctx, cancel := context.WithTimeout(g.ctx, 30*time.Second)
	defer cancel()
	if _, err := g.r.Spawn(ctx, spec); err == nil || !strings.Contains(err.Error(), step) ||
		!strings.Contains(err.Error(), "kept with its Block work disk") || strings.Contains(err.Error(), "timed out") {
		t.Errorf("a relaunch into a kept pod whose mount cannot start again = %v; want it failed at once, naming the pod, its disk and %q", err, step)
	}
	if pod := g.pod(old.Sandbox.Name); pod == nil || string(pod.UID) != old.Sandbox.PodUID {
		t.Errorf("the relaunch left pod %v in sandbox %s, want the kept pod %s and its disk", pod, old.Sandbox.Name, old.Sandbox.PodUID)
	}
}

func blockWorkRig(t *testing.T, options ...rigOption) *rig {
	t.Helper()
	vm := testMicroVM()
	vm.BlockWork = &BlockWork{Image: testWorkDiskImage, WorkerImage: testImage}
	return newRig(t, nil, append(options, withOptions(func(o *Options) {
		o.Sandbox = SandboxConfig{Type: SandboxMicroVM, MicroVM: vm}
	}))...)
}

var rolesRanBeforeTheVMRestart = []corev1.ContainerStatus{{Name: runtime.IssuePodContainer,
	State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}},
	LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "Error"}},
}}

func TestIssueBlockWorkKeptPodCountsCheckoutRestartsSinceItsGuestVMStarted(t *testing.T) {
	t.Parallel()
	g := blockWorkRig(t)
	old := g.spawn(workerSpec(t))
	booted := metav1.NewTime(g.r.now().Add(-10 * time.Minute))
	checkoutFails := func(restarts int32) {
		g.update(g.pod(old.Sandbox.Name), func(p *corev1.Pod) {
			p.Status.Phase = corev1.PodPending
			p.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReadyToStartContainers, Status: corev1.ConditionTrue, LastTransitionTime: booted}}
			p.Status.InitContainerStatuses = []corev1.ContainerStatus{
				{Name: "workdisk-mount", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0, Reason: "Completed"}}},
				{Name: "workdisk", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}},
				{Name: initContainer, RestartCount: restarts,
					State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
					LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}},
				},
			}
			p.Status.ContainerStatuses = rolesRanBeforeTheVMRestart
		})
		g.eventually("the informer to see the checkout's restart count", func() bool {
			status := initContainerStatus(g.r.storedPod(old.Sandbox.Name), initContainer)
			return status != nil && status.RestartCount == restarts
		})
	}
	const lifetime = initRestartGrace + 4
	checkoutFails(lifetime)
	if observation, err := g.r.Probe(g.ctx, old); err != nil || observation.Kind != runtime.Alive {
		t.Errorf("Probe of a kept pod whose checkout first fails after its guest VM started, %d restarts into its life = %+v, %v; want it alive, within its allowance since the VM started", lifetime, observation, err)
	}
	checkoutFails(lifetime + initRestartGrace + 1)
	observation, err := g.r.Probe(g.ctx, old)
	if err != nil || observation.Kind != runtime.Uncertain || !strings.Contains(observation.Detail, "init container workspace-init keeps failing") ||
		strings.Contains(observation.Detail, "recovered from the disk") {
		t.Errorf("Probe of a kept pod whose checkout failed past its allowance since its guest VM started = %+v, %v; want it uncertain, naming the checkout as failing again", observation, err)
	}
}

func keptPodAt(booted metav1.Time, ready corev1.ConditionStatus, restarts int32) *corev1.Pod {
	failed := corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}}
	pod := blockWorkPod(corev1.PodPending, &rolesRanBeforeTheVMRestart[0],
		corev1.ContainerStatus{Name: "workdisk-mount", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0, Reason: "Completed"}}},
		corev1.ContainerStatus{Name: initContainer, RestartCount: restarts,
			State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}, LastTerminationState: failed})
	pod.Name, pod.UID = "legion-kept", types.UID("uid-kept")
	pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReadyToStartContainers, Status: ready, LastTransitionTime: booted}}
	return pod
}

func TestIssueBlockWorkKeptPodGetsANewCheckoutAllowanceEachTimeItsGuestVMStarts(t *testing.T) {
	t.Parallel()
	g := blockWorkRig(t)
	first, second := metav1.NewTime(g.r.now().Add(-time.Hour)), metav1.NewTime(g.r.now().Add(-time.Minute))
	const lifetime = initRestartGrace + 4
	for _, step := range []struct {
		what     string
		booted   metav1.Time
		restarts int32
		blocked  bool
	}{
		{"first seen after its guest VM started", first, lifetime, false},
		{"past its allowance since that start", first, lifetime + initRestartGrace + 1, true},
		{"first seen after its guest VM started again", second, lifetime + initRestartGrace + 2, false},
		{"past its allowance since the second start", second, lifetime + 2*initRestartGrace + 3, true},
	} {
		blocked := g.r.keptPodBlocked(keptPodAt(step.booted, corev1.ConditionTrue, step.restarts))
		if (blocked != "") != step.blocked {
			t.Errorf("a kept pod whose checkout restarted %d times in its life, %s: blocked %q, want blocked %t", step.restarts, step.what, blocked, step.blocked)
		}
	}
}

func TestIssueBlockWorkKeptPodWhoseGuestVMIsStartingWithinItsBootTimeoutIsNotBlocked(t *testing.T) {
	t.Parallel()
	g := blockWorkRig(t)
	const stale = initRestartGrace + 4
	for _, tc := range []struct {
		name string
		down time.Duration
		want string
	}{
		{"its guest VM down for half its boot timeout", g.r.bootTimeout / 2, ""},
		{"control: its guest VM down past its boot timeout", g.r.bootTimeout + time.Second, "past the boot timeout " + g.r.bootTimeout.String()},
	} {
		blocked := g.r.keptPodBlocked(keptPodAt(metav1.NewTime(g.r.now().Add(-tc.down)), corev1.ConditionFalse, stale))
		if (tc.want == "") != (blocked == "") || !strings.Contains(blocked, tc.want) {
			t.Errorf("a kept pod with a checkout failed %d times before its guest VM restarted, %s: blocked %q, want %q", stale, tc.name, blocked, tc.want)
		}
	}
}

func TestIssueBlockWorkForgetsTheGuestVMStartOfAPodThatGoes(t *testing.T) {
	t.Parallel()
	for _, gone := range []bool{false, true} {
		t.Run(fmt.Sprintf("gone %t", gone), func(t *testing.T) {
			t.Parallel()
			g := blockWorkRig(t)
			kept := keptPodAt(metav1.NewTime(g.r.now().Add(-time.Minute)), corev1.ConditionTrue, 1)
			tracked := func() bool {
				g.r.guestBoots.mu.Lock()
				defer g.r.guestBoots.mu.Unlock()
				_, seen := g.r.guestBoots.pods[kept.UID]
				return seen
			}
			g.r.sinceGuestBoot(kept)
			if !tracked() {
				t.Fatal("control: the runtime holds no guest VM start for a kept pod it counted")
			}
			ending := kept.DeepCopy()
			if !gone {
				ending.DeletionTimestamp = new(metav1.NewTime(g.r.now()))
			}
			g.r.notify(ending, gone)
			if tracked() {
				t.Errorf("the runtime still holds the guest VM start of pod %s after its informer reported it %s", kept.UID, map[bool]string{false: "deleting", true: "gone"}[gone])
			}
			if gone {
				return
			}
			if counted := g.r.sinceGuestBoot(ending); counted != ending || tracked() {
				t.Errorf("counting a deleting pod copied it (%t) or held its guest VM start again (%t)", counted != ending, tracked())
			}
		})
	}
}

func TestIssueBlockWorkKeptPodWhoseGuestVMDoesNotStartAgainFailsItsLaunchNamingIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		rolesRan bool
	}{
		{name: "its roles ran before its guest VM went down", rolesRan: true},
		{name: "control: its roles never ran"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g := blockWorkRig(t)
			spec := workerSpec(t)
			old := g.spawn(spec)
			created := metav1.NewTime(g.r.now().Add(-2 * time.Hour))
			g.update(g.pod(old.Sandbox.Name), func(p *corev1.Pod) {
				p.CreationTimestamp = created
				p.Status.Phase = corev1.PodPending
				p.Status.Conditions = []corev1.PodCondition{
					{Type: corev1.PodScheduled, Status: corev1.ConditionTrue, LastTransitionTime: created},
					{Type: corev1.PodReadyToStartContainers, Status: corev1.ConditionFalse, LastTransitionTime: metav1.NewTime(g.r.now().Add(-time.Hour))},
				}
				p.Status.InitContainerStatuses = []corev1.ContainerStatus{{Name: "workdisk-mount",
					State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ContainerCreating"}}}}
				p.Status.ContainerStatuses = nil
				if tc.rolesRan {
					p.Status.ContainerStatuses = rolesRanBeforeTheVMRestart
				}
			})
			g.eventually("the informer to see the pod not ready to start containers", func() bool {
				ready := podCondition(g.r.storedPod(old.Sandbox.Name), corev1.PodReadyToStartContainers)
				return ready != nil && ready.Status == corev1.ConditionFalse
			})
			spec.Generation++
			if !tc.rolesRan {
				if loc := g.spawn(spec); loc.Sandbox.PodUID == old.Sandbox.PodUID {
					t.Fatalf("control: the launch reused pod %s, whose roles never ran and whose VM never started its containers", old.Sandbox.PodUID)
				}
				return
			}
			const notStarting = "its guest VM has not been ready to start containers for 1h0m0s"
			observation, err := g.r.Probe(g.ctx, old)
			if err != nil || observation.Kind != runtime.Uncertain || !strings.Contains(observation.Detail, notStarting) ||
				!strings.Contains(observation.Detail, old.Sandbox.PodUID) {
				t.Errorf("Probe of a kept pod whose guest VM does not start its containers = %+v, %v; want it uncertain, naming the pod and %q", observation, err, notStarting)
			}
			ctx, cancel := context.WithTimeout(g.ctx, 30*time.Second)
			defer cancel()
			if _, err := g.r.Spawn(ctx, spec); err == nil || !strings.Contains(err.Error(), notStarting) ||
				!strings.Contains(err.Error(), "kept with its Block work disk") || strings.Contains(err.Error(), "timed out") {
				t.Errorf("a relaunch into a kept pod whose guest VM does not start its containers = %v; want it failed at once, naming the pod and %q", err, notStarting)
			}
			if pod := g.pod(old.Sandbox.Name); pod == nil || string(pod.UID) != old.Sandbox.PodUID {
				t.Errorf("the relaunch left pod %v in sandbox %s, want the kept pod %s and its disk", pod, old.Sandbox.Name, old.Sandbox.PodUID)
			}
		})
	}
}

func TestALaunchKeepsABlockWorkPodWhoseRolesRanInWorkspaceInitForAnotherRepository(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		rolesRan bool
	}{
		{name: "its roles ran before its guest VM restarted", rolesRan: true},
		{name: "control: its roles never ran"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			logs := &lockedLog{}
			vm := testMicroVM()
			vm.BlockWork = &BlockWork{Image: testWorkDiskImage, WorkerImage: testImage}
			g := newRig(t, nil, withOptions(func(o *Options) {
				o.Sandbox = SandboxConfig{Type: SandboxMicroVM, MicroVM: vm}
				o.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
			}))
			spec := workerSpec(t)
			old := g.spawn(spec)
			g.update(g.pod(old.Sandbox.Name), func(p *corev1.Pod) {
				p.Status.Phase = corev1.PodPending
				p.Status.InitContainerStatuses = []corev1.ContainerStatus{
					{Name: "workdisk-mount", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0, Reason: "Completed"}}},
					{Name: "workdisk", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}},
					{Name: initContainer, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}},
				}
				p.Status.ContainerStatuses = nil
				if tc.rolesRan {
					p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: runtime.IssuePodContainer,
						State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}},
						LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "Error"}},
					}}
				}
			})
			g.eventually("the informer to see workspace-init run", func() bool {
				status := initContainerStatus(g.r.storedPod(old.Sandbox.Name), initContainer)
				return status != nil && status.State.Running != nil
			})
			next := spec
			next.Generation = 2
			next.Repository = ghrepo.MustParse("sjawhar/legion-moved")
			loc := g.spawn(next)
			kept := loc.Sandbox.PodUID == old.Sandbox.PodUID
			if kept != tc.rolesRan {
				t.Fatalf("the launch for a moved repository ran in pod %s, the earlier pod being %s: kept %t, want %t", loc.Sandbox.PodUID, old.Sandbox.PodUID, kept, tc.rolesRan)
			}
			if said := strings.Contains(logs.String(), stillInitAnotherRepositoryWarning); said == tc.rolesRan {
				t.Errorf("the launch logged %q; want the replacement's warning said %t", logs.String(), !tc.rolesRan)
			}
		})
	}
}

func TestIssueBlockWorkPodWhoseRolesRanIsNotReplacedAsNeverStarted(t *testing.T) {
	t.Parallel()
	created := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	now := created.Add(5 * time.Hour)
	restarting := func(roles *corev1.ContainerStatus) *corev1.Pod {
		pod := blockWorkPod(corev1.PodPending, roles)
		pod.CreationTimestamp = metav1.NewTime(created)
		pod.Status.Conditions = []corev1.PodCondition{
			{Type: corev1.PodScheduled, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(created)},
			{Type: corev1.PodReadyToStartContainers, Status: corev1.ConditionFalse, LastTransitionTime: metav1.NewTime(now.Add(-10 * time.Minute))},
		}
		return pod
	}
	ran := &corev1.ContainerStatus{Name: (issuePod{}).container(),
		State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}},
		LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "Error"}},
	}
	if _, _, stuck := neverStarted(restarting(ran), now, 13*time.Minute); stuck {
		t.Error("a Block work pod whose roles ran, waiting for its guest VM to start containers again, reads as never started, so a launch replaces it and its disk")
	}
	if _, _, stuck := neverStarted(restarting(nil), now, 13*time.Minute); !stuck {
		t.Error("control: a Block work pod whose roles never ran, not ready to start containers past its bound, no longer reads as never started")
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
			first := []string{"suspend"}
			if _, marked := before.Annotations[volumeResetAnnotation]; !marked {
				first = []string{"annotate", "suspend"}
			}
			want = append(first, want...)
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
			if _, err := g.r.ReplacePod(g.ctx, runtime.Known{Claim: workerToken, Locator: &loc}, stillDue); err != nil {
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

	for _, stale := range []bool{false, true} {
		t.Run(map[bool]string{false: "scoped disk retries init", true: "scoped disk retries with a stale reset mark"}[stale], func(t *testing.T) {
			t.Parallel()
			log := &logBuffer{}
			g := newRig(t, nil, withOptions(scopedCodexOptions), withLog(log))
			spec := workerSpec(t)
			spec.KeepIssueVolume = true
			old := g.spawn(spec)
			if err := g.r.Stop(g.ctx, old); err != nil {
				t.Fatal(err)
			}
			before := g.sandbox(name)
			if before == nil || !ownsScopedVolume(before) {
				t.Fatal("the fixture did not start with a scoped kept volume")
			}
			fail(t, g, status(corev1.PodPending, initFailed))
			if stale {
				takeDowns[0].act(t, g, old)
				if value, marked := mark(g); marked {
					t.Errorf("suspending a failed scoped pod wrote the destructive reset mark %q", value)
				}
				marker := initContainer + " exited 1 in pod " + old.Sandbox.PodUID
				if _, err := g.r.annotate(g.ctx, g.sandbox(name), map[string]*string{volumeResetAnnotation: &marker}); err != nil {
					t.Fatal(err)
				}
				g.eventually("the Sandboxes informer to see the stale reset mark", func() bool {
					s, err := g.r.storedSandbox(name)
					return err == nil && s != nil && s.Annotations[volumeResetAnnotation] == marker
				})
				if !g.r.IssueKeepsVolume(testTree, before.CreationTimestamp.AddDate(0, 0, 1)) {
					t.Error("a stale reset mark hid the scoped issue's retained volume")
				}
			}
			g.clearActions()
			loc := g.spawn(nextGeneration(spec, 2))
			keeps(t, g, log, loc, before, old.Sandbox.PodUID, true)
			after := g.sandbox(name)
			if !slices.EqualFunc(before.Spec.VolumeClaimTemplates, after.Spec.VolumeClaimTemplates, sameClaimTemplate) ||
				!ownsScopedVolume(after) {
				t.Fatal("the replacement changed the scoped claim template")
			}
			if disk := podDiskSource(t, g.pod(name).Spec).PersistentVolumeClaim; disk == nil || disk.ClaimName != claimName {
				t.Fatalf("the replacement mounts %+v, want the same claim %s", disk, claimName)
			}
			if value, marked := mark(g); marked {
				t.Fatalf("the replacement left the destructive reset mark %q", value)
			}
		})
	}

	t.Run("workspace-init ended 3 past its restart grace", func(t *testing.T) {
		t.Parallel()
		log := &logBuffer{}
		g, old, before := launched(t, kept, log)
		fail(t, g, status(corev1.PodPending, restarting(initContainer, initRestartGrace+1, workspace.InitExitOutsideVolume)))
		keeps(t, g, log, next(t, g), before, old.Sandbox.PodUID, true)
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
			if len(bodies) != 1 || !isMergePatch(bodies[0]) || modePatched(t, bodies[0], modeSuspended) ||
				!strings.Contains(bodies[0], volumeResetAnnotation) || !strings.Contains(bodies[0], roundDisplacedAnnotation) {
				t.Fatalf("%s patched the Sandbox with %q, want one merge patch that records the round's decision and the reset mark and suspends nothing", down.name, bodies)
			}
			if pod := g.pod(name); pod == nil || string(pod.UID) != old.Sandbox.PodUID {
				t.Fatalf("%s left the pod %v, want %s standing until the next launch evicts it", down.name, pod, old.Sandbox.PodUID)
			}
			want := initContainer + " exited 1 in pod " + old.Sandbox.PodUID
			if value, _ := mark(g); value != want {
				t.Fatalf("%s left the mark %q on the Sandbox, want %q", down.name, value, want)
			}
			before := g.sandbox(name)
			reset(t, g, log, next(t, g), before, old.Sandbox.PodUID, initContainer)
		})
	}

	for _, live := range []bool{true, false} {
		t.Run(map[bool]string{true: "workspace-init ended 1, and the record of a live pod's displacement", false: "workspace-init ended 1, and the record of an owned pod's own end"}[live], func(t *testing.T) {
			t.Parallel()
			g, old, _ := launched(t, kept, &logBuffer{})
			fail(t, g, func(p *corev1.Pod) {
				status(corev1.PodPending, initFailed)(p)
				if !live {
					p.Status.Reason, p.Status.Message = "Evicted", "the node was low on ephemeral storage"
				}
			})
			if mode := g.sandbox(name).mode(); mode == modeSuspended {
				t.Fatalf("the Sandbox is %s before the record, so the owned pod's end is not the case this proves", mode)
			}
			recorded, names := displacedAnnotation, "the displaced pod"
			if !live {
				recorded, names = endedPodAnnotation, "the ended pod"
			}
			if _, err := g.r.recordEnding(g.ctx, g.sandbox(name), g.pod(name), live, launchReplacement, ""); err != nil {
				t.Fatalf("record the end of pod %s: %v", old.Sandbox.PodUID, err)
			}
			s := g.sandbox(name)
			want := initContainer + " exited 1 in pod " + old.Sandbox.PodUID
			if s.Annotations[recorded] != old.Sandbox.PodUID || s.Annotations[volumeResetAnnotation] != want {
				t.Fatalf("the record of pod %s's end left %s %q and the reset mark %q, want %s and the reset mark %q",
					old.Sandbox.PodUID, names, s.Annotations[recorded], s.Annotations[volumeResetAnnotation], old.Sandbox.PodUID, want)
			}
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

func TestIssueBlockWorkFillSidecarRestartWhilePodIsPending(t *testing.T) {
	t.Parallel()
	pod := &corev1.Pod{
		Spec: corev1.PodSpec{InitContainers: []corev1.Container{
			{Name: "workdisk-mount"},
			{Name: "workdisk", RestartPolicy: new(corev1.ContainerRestartPolicyAlways)},
			{Name: initContainer},
		}},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			InitContainerStatuses: []corev1.ContainerStatus{
				{Name: "workdisk-mount", State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0, Reason: "Completed"}}},
				{Name: "workdisk", RestartCount: 1,
					State:                corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
					LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "OOMKilled"}},
				},
			},
		},
	}
	if name, exit := failedInit(pod); exit != nil {
		t.Errorf("the restarted fill sidecar on a Pending Pod counts as failed: %s: %+v", name, exit)
	}
	if provisioning(pod) {
		t.Error("the fill sidecar alone extends launcher provisioning")
	}
	pod.Status.InitContainerStatuses = append(pod.Status.InitContainerStatuses, corev1.ContainerStatus{
		Name: initContainer, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
	})
	if !provisioning(pod) {
		t.Error("the running workspace checkout should still extend launcher provisioning")
	}
	pod.Status.InitContainerStatuses[1].RestartCount = initRestartGrace + 1
	if name, exit := failedInit(pod); exit != nil {
		t.Errorf("a Pending Pod's recovered fill sidecar still counts as failed: %s: %+v", name, exit)
	}
	pod.Status.InitContainerStatuses[1].State = corev1.ContainerState{
		Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"},
	}
	if name, exit := failedInit(pod); name != "workdisk" || exit == nil {
		t.Errorf("a Pending Pod's fill sidecar still waiting to restart after its grace should fail: %s: %+v", name, exit)
	}
}

func TestIssueBlockWorkMountHasNoRestartAllowance(t *testing.T) {
	t.Parallel()
	pod := &corev1.Pod{
		Spec: corev1.PodSpec{InitContainers: []corev1.Container{
			{Name: "workdisk-mount"},
			{Name: "workdisk", RestartPolicy: new(corev1.ContainerRestartPolicyAlways)},
			{Name: initContainer},
		}},
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			InitContainerStatuses: []corev1.ContainerStatus{{
				Name: "workdisk-mount", RestartCount: 1,
				State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
				LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 128, Reason: "StartError"}},
			}},
		},
	}
	if name, exit := failedInit(pod); name != "workdisk-mount" || exit == nil {
		t.Errorf("a mount that failed and cannot attach its disk again = %s: %+v, want the Pod failed at once", name, exit)
	}
	if provisioning(pod) {
		t.Error("a failed mount extends launcher provisioning")
	}
}

func blockWorkPod(phase corev1.PodPhase, roles *corev1.ContainerStatus, inits ...corev1.ContainerStatus) *corev1.Pod {
	pod := &corev1.Pod{
		Spec: corev1.PodSpec{
			Volumes: []corev1.Volume{{Name: issueVolume, VolumeSource: corev1.VolumeSource{Ephemeral: &corev1.EphemeralVolumeSource{
				VolumeClaimTemplate: &corev1.PersistentVolumeClaimTemplate{Spec: corev1.PersistentVolumeClaimSpec{VolumeMode: new(corev1.PersistentVolumeBlock)}},
			}}}},
			InitContainers: []corev1.Container{
				{Name: "workdisk-mount"},
				{Name: "workdisk", RestartPolicy: new(corev1.ContainerRestartPolicyAlways)},
				{Name: initContainer},
				{Name: "workdisk-seed"},
			},
			Containers: []corev1.Container{{Name: (issuePod{}).container()}},
		},
		Status: corev1.PodStatus{Phase: phase, InitContainerStatuses: inits},
	}
	if roles != nil {
		pod.Status.ContainerStatuses = []corev1.ContainerStatus{*roles}
	}
	return pod
}

func TestIssueBlockWorkKeepsAPodWhoseRolesRanWhenItsDiskStepsFailAgain(t *testing.T) {
	t.Parallel()
	failed := corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}}
	rolesBeforeTheVMRestart := &corev1.ContainerStatus{Name: (issuePod{}).container(),
		State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}},
		LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "Error"}},
	}
	crashLooping := corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}
	for _, tc := range []struct {
		name         string
		status       corev1.ContainerStatus
		kept         string
		controlFails bool
		says         string
	}{
		{"a second mount fails", corev1.ContainerStatus{Name: "workdisk-mount", State: failed}, "workdisk-mount", true,
			"init container workdisk-mount exited 1 (Error) after they ran and cannot attach the disk again in this guest VM"},
		{"the fill sidecar waits behind the mount past its grace", corev1.ContainerStatus{Name: "workdisk", RestartCount: initRestartGrace + 2,
			State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}}, LastTerminationState: failed}, "", true, ""},
		{"the fill sidecar crash-loops past its grace", corev1.ContainerStatus{Name: "workdisk", RestartCount: initRestartGrace + 1,
			State: crashLooping, LastTerminationState: failed}, "workdisk", true,
			"init container workdisk keeps failing after they ran (last exit 1, Error), past its restart allowance"},
		{"the fill sidecar crash-loops within its grace", corev1.ContainerStatus{Name: "workdisk", RestartCount: 1,
			State: crashLooping, LastTerminationState: failed}, "", false, ""},
		{"the Lean seed fails again", corev1.ContainerStatus{Name: "workdisk-seed", State: failed}, "workdisk-seed", true,
			"init container workdisk-seed failed again after they ran (exit 1, Error) and has no restart allowance"},
		{"the checkout fails past its allowance", corev1.ContainerStatus{Name: initContainer, RestartCount: initRestartGrace + 1,
			State: crashLooping, LastTerminationState: failed}, initContainer, true,
			"init container workspace-init keeps failing after they ran (last exit 1, Error), past its restart allowance"},
		{"the checkout fails within its allowance", corev1.ContainerStatus{Name: initContainer, RestartCount: 1,
			State: crashLooping, LastTerminationState: failed}, "", false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ran := blockWorkPod(corev1.PodPending, rolesBeforeTheVMRestart, tc.status)
			if name, exit := failedInit(ran); exit != nil {
				t.Errorf("a pod whose roles ran was failed by %s: %+v; its disk holds their work", name, exit)
			}
			if name, exit := keptDiskStepFailure(ran); name != tc.kept || (exit == nil) != (tc.kept == "") {
				t.Errorf("the kept pod's failed disk step = %q: %+v, want %q", name, exit, tc.kept)
			} else if exit != nil && !strings.Contains(keptDiskStepDetail(ran, name, exit), tc.says) {
				t.Errorf("the kept pod's failed disk step reads %q, want it to say %q", keptDiskStepDetail(ran, name, exit), tc.says)
			}
			never := blockWorkPod(corev1.PodPending, nil, tc.status)
			if name, exit := failedInit(never); (exit != nil) != tc.controlFails || (tc.controlFails && name != tc.status.Name) {
				t.Errorf("control: a pod whose roles never ran = %s: %+v, want failed by %s at once %t", name, exit, tc.status.Name, tc.controlFails)
			}
			if name, exit := keptDiskStepFailure(never); exit != nil {
				t.Errorf("control: a pod whose roles never ran reads as a kept pod whose %s failed: %+v", name, exit)
			}
		})
	}
}

func TestIssueBlockWorkHungMountDoesNotExtendProvisioning(t *testing.T) {
	t.Parallel()
	mounting := corev1.ContainerStatus{Name: "workdisk-mount", State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}
	if provisioning(blockWorkPod(corev1.PodPending, nil, mounting)) {
		t.Error("a running workdisk-mount extends launcher provisioning, so a hung mount shows as launching for hours instead of ending at the start bound")
	}
	checkout := corev1.ContainerStatus{Name: initContainer, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}}
	if !provisioning(blockWorkPod(corev1.PodPending, nil, mounting, checkout)) {
		t.Error("control: the running workspace checkout no longer extends launcher provisioning")
	}
}

func TestIssueBlockWorkRestartHandlingDoesNotApplyToVirtualSidecars(t *testing.T) {
	t.Parallel()
	pod := &corev1.Pod{
		Spec: corev1.PodSpec{InitContainers: []corev1.Container{
			{Name: "vws", RestartPolicy: new(corev1.ContainerRestartPolicyAlways)},
		}},
		Status: corev1.PodStatus{
			Phase: corev1.PodRunning,
			InitContainerStatuses: []corev1.ContainerStatus{
				{Name: "vws", RestartCount: 1,
					State:                corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
					LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 137, Reason: "OOMKilled"}},
				},
			},
		},
	}
	if name, failure := failedInit(pod); name != "vws" || failure == nil {
		t.Errorf("a virtual workspace sidecar with a failed exit was hidden: %s: %+v", name, failure)
	}
	pod.Status.Phase = corev1.PodPending
	if !provisioning(pod) {
		t.Error("a Pending virtual workspace Pod lost its existing provisioning allowance")
	}
}
