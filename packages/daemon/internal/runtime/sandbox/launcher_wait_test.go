package sandbox

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/tools/cache"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func requireLauncherTimeout(t *testing.T, err error, token claim.Token, want time.Duration) string {
	t.Helper()
	var failure *fault.Error
	if !errors.As(err, &failure) || failure.Boundary != fault.WorkerRuntimeBoundary || failure.Op != fault.RegisterWorker ||
		failure.Class != fault.Transient || failure.Code != "RegistrationTimeout" || failure.Err == nil ||
		!strings.Contains(err.Error(), "wait for its role launcher: "+failure.Error()) {
		t.Fatalf("launch = %v, want a transient registration timeout waiting for the role launcher", err)
	}
	detail := failure.Err.Error()
	wait, timeout := strings.CutPrefix(detail, "timed out after ")
	duration, launcher, waiting := strings.Cut(wait, " waiting for role launcher ")
	got, _, _ := strings.Cut(launcher, ";")
	if !timeout || !waiting || got != string(token) {
		t.Fatalf("registration failure = %q, want a timeout waiting for role launcher %s", detail, token)
	}
	if elapsed, err := time.ParseDuration(duration); err != nil || elapsed <= 0 {
		t.Fatalf("registration failure = %q, want a positive wait", detail)
	}
	if want > 0 && duration != want.String() {
		t.Fatalf("registration failure = %q, want a timeout after %s", detail, want)
	}
	return detail
}

func initializing(p *corev1.Pod) {
	p.Status = corev1.PodStatus{Phase: corev1.PodPending, InitContainerStatuses: []corev1.ContainerStatus{
		{Name: initContainer, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}},
	}}
}

func pulling(p *corev1.Pod) {
	p.Status = corev1.PodStatus{Phase: corev1.PodPending, InitContainerStatuses: []corev1.ContainerStatus{
		{Name: initContainer, State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}}},
	}}
}

const unstartedNode = "ip-192-0-2-9"

func notReadyToStart(reported time.Time) func(*corev1.Pod) {
	return func(p *corev1.Pod) {
		pulling(p)
		p.Spec.NodeName = unstartedNode
		at := metav1.NewTime(reported)
		p.Status.Conditions = []corev1.PodCondition{
			{Type: corev1.PodScheduled, Status: corev1.ConditionTrue, LastTransitionTime: at},
			{Type: corev1.PodReadyToStartContainers, Status: corev1.ConditionFalse, LastTransitionTime: at},
			{Type: corev1.PodInitialized, Status: corev1.ConditionFalse, Reason: "ContainersNotInitialized", LastTransitionTime: at},
		}
	}
}

func (g *rig) pendingPod(name string, status func(*corev1.Pod)) time.Time {
	g.t.Helper()
	testwait.Eventually(g.t, "the new Pending pod", func() bool { return g.pod(name) != nil })
	appeared := time.Now()
	g.update(g.pod(name), status)
	return appeared
}

func TestALauncherReportWakesTheRoleStart(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		r, err := configure(testOptions())
		if err != nil {
			t.Fatal(err)
		}
		loc := sandboxLocator(childToken, "child-pod")
		labels := claimLabels(claim.RoleImplementer)
		labels[labelIssue] = childIssue
		const sandboxUID = "child-sandbox"
		object := sandboxObject(t, loc.Sandbox.Name, sandboxUID, modeRunning, labels)
		pod := podObject(loc.Sandbox.Name, loc.Sandbox.PodUID, sandboxUID, labels, corev1.PodStatus{Phase: corev1.PodRunning})
		r.sandboxes = cache.NewSharedIndexInformer(nil, object, 0, nil)
		r.pods = cache.NewSharedIndexInformer(nil, pod, 0, nil)
		if err := r.sandboxes.GetStore().Add(object); err != nil {
			t.Fatal(err)
		}
		if err := r.pods.GetStore().Add(pod); err != nil {
			t.Fatal(err)
		}
		s, err := decodeSandbox(object)
		if err != nil {
			t.Fatal(err)
		}
		session := r.launchers.Accept(loc.Claim, labels[labelIssue], time.Time{}, shimwire.LauncherHello{
			LauncherID: "child-launcher", PodUID: loc.Sandbox.PodUID,
		})
		writer, _ := serveLauncherPipe(t, session)
		ctx, cancel := context.WithTimeout(t.Context(), recheckInterval/2)
		defer cancel()
		result := make(chan error, 1)
		go func() {
			ended, _, err := r.awaitRoleLauncher(ctx, loc, s, claim.RoleImplementer, false)
			if ended {
				t.Error("the role start lost its pod")
			}
			result <- err
		}()
		synctest.Wait()
		select {
		case err := <-result:
			t.Fatalf("the role start returned before its launcher reported: %v", err)
		default:
		}
		sendFrame(t, writer, shimwire.LauncherState{})
		synctest.Wait()
		if _, ready := r.launchers.State(loc.Claim, loc.Sandbox.PodUID); !ready {
			t.Fatalf("launcher %s in Sandbox %s (pod %s) did not report", loc.Claim, loc.Sandbox.Name, loc.Sandbox.PodUID)
		}
		if err := <-result; err != nil {
			t.Fatalf("role start returned %v after launcher %s reported in Sandbox %s (pod %s)", err, loc.Claim, loc.Sandbox.Name, loc.Sandbox.PodUID)
		}
	})
}

const measuredCapacityReason = "0/465 nodes are available: 192 Insufficient cpu, 192 Insufficient memory, 2 node(s) were unschedulable, 227 node(s) had untolerated taint(s), 44 node(s) didn't match Pod's node affinity/selector."

func unscheduledBecause(age time.Duration, reason string) func(*corev1.Pod) {
	return func(p *corev1.Pod) {
		p.Spec.NodeName = ""
		p.Status = unscheduledFor(age)
		p.Status.Conditions[0].Message = reason
	}
}

func TestIssueLaunchWaitsForClusterRoomAndKeepsItsPod(t *testing.T) {
	t.Parallel()
	for _, native := range []bool{false, true} {
		name := "retained role"
		if native {
			name = "converted task"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			podFailures := make(chan runtime.PodFailure, 4)
			g := newRig(t, nil, withTestBootTimeout(), withOptions(func(o *Options) {
				o.PodFailed = func(_ context.Context, failure runtime.PodFailure) error {
					podFailures <- failure
					return nil
				}
			}))
			g.autoStart.Store(false)
			fc := clocktest.New(rigNow)
			spec := workerSpec(t)
			if native {
				spec.PrepareTaskPodStart = func(context.Context, runtime.Locator) error { return nil }
				start, err := g.r.prepare(spec)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := g.r.ensureSandbox(g.ctx, start); err != nil {
					t.Fatal(err)
				}
				g.eventually("the empty Sandbox suspended", func() bool {
					s := g.sandbox(start.name).condition(conditionSuspended)
					return s != nil && s.Status == metav1.ConditionTrue
				})
			}
			l := g.launchOnFakeClock(fc, spec, g.r.bootTimeout)
			g.update(g.pod(l.name), unscheduledBecause(0, measuredCapacityReason))
			g.eventually("the scheduler report in the runtime's pod store", func() bool {
				pod := g.r.storedPod(l.name)
				c := podCondition(pod, corev1.PodScheduled)
				return c != nil && c.Message == measuredCapacityReason
			})
			uid := g.pod(l.name).UID
			g.advance(g.r.bootTimeout)
			g.stepTo(fc, l.began.Add(g.r.bootTimeout), l.ended)
			if l.ended() {
				t.Fatalf("launch returned at the threshold, before the scheduler report qualified: %v", <-l.result)
			}
			if len(podFailures) != 0 {
				t.Fatalf("a capacity wait was reported before the worker boot timeout: %+v", <-podFailures)
			}
			g.advance(recheckInterval)
			g.step(fc, l.ended)
			err := testwait.Receive(t, "the launch waiting for cluster room", l.result)
			if !errors.Is(err, supervise.ErrLaunchWaits) || errors.Is(err, runtime.ErrPodFailed) ||
				!strings.Contains(err.Error(), measuredCapacityReason) {
				t.Fatalf("start with the cluster full = %v, want the scheduler wait and no pod failure", err)
			}
			if native && !errors.Is(err, runtime.ErrTaskPodHeld) {
				t.Fatalf("converted task start = %v, want the issue recheck for a held pod", err)
			}
			retry := make(chan error, 1)
			go func() { _, err := g.r.Spawn(g.ctx, spec); retry <- err }()
			if err := testwait.Receive(t, "second start while still full", retry); !errors.Is(err, supervise.ErrLaunchWaits) || !strings.Contains(err.Error(), measuredCapacityReason) {
				t.Fatalf("second start while still full = %v, want the same scheduler wait", err)
			}
			if got := g.pod(l.name); got == nil || got.UID != uid || g.sandbox(l.name).mode() != modeRunning {
				t.Fatalf("the capacity wait did not keep pending pod %s and its running Sandbox: pod=%v", uid, got)
			}
			if got := len(podFailures); got != 2 {
				t.Fatalf("the two long waits reported %d waits for capacity, want two", got)
			}
			for range 2 {
				f := <-podFailures
				if !f.WaitingForCapacity || f.Frozen || f.Update || f.PodUID != string(uid) {
					t.Errorf("capacity wait was reported as %+v, want a capacity wait for pod %s", f, uid)
				}
			}
			g.launcherConnects(spec.Claim, l.name)
			g.autoStart.Store(true)
			loc := g.spawn(spec)
			if loc.Sandbox.PodUID != string(uid) {
				t.Fatalf("the first launch after scheduling ran in %s, not the waiting pod %s", loc.Sandbox.PodUID, uid)
			}
		})
	}
}

func TestIssueLaunchStartsAfterAShortSchedulingDelay(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withTestBootTimeout())
	g.autoStart.Store(false)
	fc := clocktest.New(rigNow)
	spec := workerSpec(t)
	l := g.launchOnFakeClock(fc, spec, g.r.bootTimeout)
	g.update(g.pod(l.name), unscheduledBecause(time.Second, measuredCapacityReason))
	g.eventually("the scheduler report in the runtime's pod store", func() bool {
		c := podCondition(g.r.storedPod(l.name), corev1.PodScheduled)
		return c != nil && c.Message == measuredCapacityReason
	})
	g.step(fc, l.ended)
	if l.ended() {
		t.Fatalf("launch returned during a short scheduling delay: %v", <-l.result)
	}
	g.update(g.pod(l.name), func(p *corev1.Pod) { p.Spec.NodeName = unstartedNode })
	g.eventually("the assigned node in the runtime's pod store", func() bool {
		return g.r.storedPod(l.name).Spec.NodeName == unstartedNode
	})
	g.advance(g.r.bootTimeout)
	g.stepTo(fc, l.began.Add(g.r.bootTimeout), l.ended)
	if l.ended() {
		t.Fatalf("launch ran out of start time after scheduling succeeded: %v", <-l.result)
	}
	g.launcherConnects(spec.Claim, l.name)
	if err := testwait.Receive(t, "the launch that scheduled during the initial wait", l.result); err != nil {
		t.Fatalf("start after a short scheduling delay = %v, want the launch to succeed", err)
	}
}

func TestALaunchGivesUpTheBootTimeoutAfterItsPodStopsProvisioning(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withTestBootTimeout())
	g.autoStart.Store(false)
	fc := clocktest.New(rigNow)
	spec := workerSpec(t)
	l := g.timedLaunchOnFakeClock(fc, spec, g.r.bootTimeout)
	g.provisions(l.name, initializing)
	g.stepTo(fc, l.began.Add(g.r.bootTimeout+time.Second), l.ended)
	if l.ended() {
		t.Fatalf("the launch gave up %s after its pod appeared, while the pod was still provisioning: %v", fc.Now().Sub(l.began), <-l.result)
	}

	lastProvisioned := fc.Now()
	g.update(g.pod(l.name), func(p *corev1.Pod) { p.Status = runningStatusOf(p.Spec) })
	g.eventually("the store to hold the pod past workspace-init", func() bool {
		pod := g.r.storedPod(l.name)
		return pod != nil && !provisioning(pod)
	})
	g.stepTo(fc, lastProvisioned.Add(g.r.bootTimeout-recheckInterval), l.ended)
	if l.ended() {
		t.Fatalf("the launch gave up %s after its pod provisioned, want about the boot timeout %s: %v", fc.Now().Sub(lastProvisioned), g.r.bootTimeout, <-l.result)
	}
	g.stepTo(fc, lastProvisioned.Add(g.r.bootTimeout), l.ended)

	err := testwait.Receive(t, "the launch", l.result)
	requireLauncherTimeout(t, err, spec.Claim, 2*g.r.bootTimeout+time.Second)
	if waited := l.endedAt.Sub(lastProvisioned); waited < g.r.bootTimeout-2*recheckInterval {
		t.Fatalf("the launch gave up %s after its pod provisioned, want about the boot timeout %s", waited, g.r.bootTimeout)
	}
	if waited := l.endedAt.Sub(l.began); waited < 2*g.r.bootTimeout {
		t.Fatalf("the launch gave up %s after its pod appeared, want the boot timeout counted from the end of provisioning", waited)
	}
}

func TestNativeTaskDoesNotHoldAfterItsPodInitFailsBeforeStart(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withTestBootTimeout())
	g.autoStart.Store(false)
	fc := clocktest.New(rigNow)
	spec := workerSpec(t)
	var prepared bool
	spec.PrepareTaskPodStart = func(context.Context, runtime.Locator) error {
		prepared = true
		return nil
	}
	start, err := g.r.prepare(spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.r.ensureSandbox(g.ctx, start); err != nil {
		t.Fatal(err)
	}
	g.eventually("the controller to report the empty Sandbox suspended", func() bool {
		s := g.sandbox(start.name)
		if s == nil {
			return false
		}
		suspended := s.condition(conditionSuspended)
		return suspended != nil && suspended.Status == metav1.ConditionTrue
	})
	l := g.launchOnFakeClock(fc, spec, g.r.bootTimeout)
	g.update(g.pod(l.name), func(p *corev1.Pod) {
		p.Status.Phase = corev1.PodPending
		p.Status.InitContainerStatuses = []corev1.ContainerStatus{{
			Name: initContainer, RestartCount: initRestartGrace + 1,
			State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}},
		}}
	})
	g.eventually("the launcher's Pod read to see the failed init", func() bool {
		_, ended := failedInit(g.r.storedPod(l.name))
		return ended != nil
	})
	g.stepTo(fc, fc.Now().Add(recheckInterval), l.ended)
	err = testwait.Receive(t, "the launch with a failed init", l.result)
	if err == nil || errors.Is(err, runtime.ErrTaskPodHeld) ||
		!strings.Contains(err.Error(), "init container "+initContainer) || prepared {
		t.Fatalf("init failure must diagnose the failed container before task preparation: err=%v prepared=%t", err, prepared)
	}
}

func TestAPodNotReadyToStartHasNeverStartedOnceCreatedPastTheBoundAndScheduledPastItsMargin(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 17, 15, 8, 0, 0, time.UTC)
	bound, short := 10*time.Minute, 90*time.Second
	waited := 15 * time.Minute
	const undated time.Duration = -1
	for _, tc := range []struct {
		name                            string
		phase                           corev1.PodPhase
		bound                           time.Duration
		created, scheduledAgo, readyAgo time.Duration
		scheduled, ready                corev1.ConditionStatus
		unstarted                       time.Duration
		never                           bool
	}{
		{name: "a pod with no conditions", created: time.Hour},
		{name: "a pod not scheduled", created: time.Hour, scheduledAgo: time.Hour, readyAgo: time.Hour,
			scheduled: corev1.ConditionFalse, ready: corev1.ConditionFalse},
		{name: "a pod scheduled whose node reports no readiness to start", created: time.Hour, scheduledAgo: time.Hour,
			scheduled: corev1.ConditionTrue},
		{name: "a pod ready to start whose init container waits", created: time.Hour, scheduledAgo: time.Hour, readyAgo: time.Hour,
			scheduled: corev1.ConditionTrue, ready: corev1.ConditionTrue},
		{name: "a pod not ready to start created less than the bound ago", created: bound - time.Second, scheduledAgo: bound - time.Second, readyAgo: bound - time.Second,
			scheduled: corev1.ConditionTrue, ready: corev1.ConditionFalse, unstarted: bound - time.Second},
		{name: "a pod not ready to start created exactly the bound ago", created: bound, scheduledAgo: bound, readyAgo: bound,
			scheduled: corev1.ConditionTrue, ready: corev1.ConditionFalse, unstarted: bound},
		{name: "a pod not ready to start created longer than the bound ago", created: bound + time.Second, scheduledAgo: bound + time.Second, readyAgo: bound + time.Second,
			scheduled: corev1.ConditionTrue, ready: corev1.ConditionFalse, unstarted: bound + time.Second, never: true},
		{name: "a pod created longer than the bound ago whose node reported it not ready to start 30 s later", created: bound + 2*time.Second,
			scheduledAgo: bound - 28*time.Second, readyAgo: bound - 28*time.Second,
			scheduled: corev1.ConditionTrue, ready: corev1.ConditionFalse, unstarted: bound + 2*time.Second, never: true},
		{name: "a pod created 15 min ago that waited unscheduled until its node got it 5 s ago", created: waited, scheduledAgo: 5 * time.Second, readyAgo: 5 * time.Second,
			scheduled: corev1.ConditionTrue, ready: corev1.ConditionFalse, unstarted: waited},
		{name: "a pod created 15 min ago that its node got exactly a minute ago", created: waited, scheduledAgo: time.Minute, readyAgo: time.Minute,
			scheduled: corev1.ConditionTrue, ready: corev1.ConditionFalse, unstarted: waited},
		{name: "a pod created 15 min ago that its node got a minute and 1 s ago", created: waited, scheduledAgo: time.Minute + time.Second, readyAgo: time.Minute + time.Second,
			scheduled: corev1.ConditionTrue, ready: corev1.ConditionFalse, unstarted: waited, never: true},
		{name: "against a 90 s bound, a pod created 15 min ago that its node got exactly half the bound ago", bound: short, created: waited,
			scheduledAgo: short / 2, readyAgo: short / 2, scheduled: corev1.ConditionTrue, ready: corev1.ConditionFalse, unstarted: waited},
		{name: "against a 90 s bound, a pod created 15 min ago that its node got half the bound and 1 s ago", bound: short, created: waited,
			scheduledAgo: short/2 + time.Second, readyAgo: short/2 + time.Second, scheduled: corev1.ConditionTrue, ready: corev1.ConditionFalse, unstarted: waited, never: true},
		{name: "a pod created 15 min ago that its node got 6 min ago and reported not ready to start 30 s ago", created: waited,
			scheduledAgo: 6 * time.Minute, readyAgo: 30 * time.Second, scheduled: corev1.ConditionTrue, ready: corev1.ConditionFalse, unstarted: waited, never: true},
		{name: "a pod created 15 min ago that its node got 30 s ago and reported not ready to start with no time", created: waited,
			scheduledAgo: 30 * time.Second, readyAgo: undated, scheduled: corev1.ConditionTrue, ready: corev1.ConditionFalse, unstarted: waited},
		{name: "a pod not ready to start whose creation is unknown", created: undated, scheduledAgo: time.Hour, readyAgo: time.Hour,
			scheduled: corev1.ConditionTrue, ready: corev1.ConditionFalse},
		{name: "a pod not ready to start whose scheduling time is unknown", created: time.Hour, scheduledAgo: undated, readyAgo: time.Hour,
			scheduled: corev1.ConditionTrue, ready: corev1.ConditionFalse},
		{name: "a pod Running whose node has since stopped making it ready", phase: corev1.PodRunning, created: time.Hour,
			scheduledAgo: time.Hour, readyAgo: time.Hour, scheduled: corev1.ConditionTrue, ready: corev1.ConditionFalse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := &corev1.Pod{}
			pulling(pod)
			if tc.phase != "" {
				pod.Status.Phase = tc.phase
			}
			at := func(ago time.Duration) metav1.Time {
				if ago == undated {
					return metav1.Time{}
				}
				return metav1.NewTime(now.Add(-ago))
			}
			pod.CreationTimestamp = at(tc.created)
			for _, condition := range []corev1.PodCondition{
				{Type: corev1.PodScheduled, Status: tc.scheduled, LastTransitionTime: at(tc.scheduledAgo)},
				{Type: corev1.PodReadyToStartContainers, Status: tc.ready, LastTransitionTime: at(tc.readyAgo)},
			} {
				if condition.Status != "" {
					pod.Status.Conditions = append(pod.Status.Conditions, condition)
				}
			}
			judged, scheduledFor := bound, time.Duration(0)
			if tc.bound != 0 {
				judged = tc.bound
			}
			if tc.unstarted != 0 {
				scheduledFor = tc.scheduledAgo
			}
			if unstarted, scheduled, never := neverStarted(pod, now, judged); unstarted != tc.unstarted || scheduled != scheduledFor || never != tc.never {
				t.Fatalf("neverStarted = %s, %s, %t; want %s, %s, %t", unstarted, scheduled, never, tc.unstarted, scheduledFor, tc.never)
			}
		})
	}
}

func TestALaunchReplacesAPodItsNodeNeverStartedOncePastTheBootTimeout(t *testing.T) {
	t.Parallel()
	const said = neverStartedWarning
	boot := testOptions().BootTimeout
	for _, tc := range []struct {
		name            string
		reported, aged  time.Duration
		scheduledBefore time.Duration
		replaces        bool
	}{
		{name: "not started for longer than the boot timeout", aged: boot + time.Second, replaces: true},
		{name: "reported a while after the pod appeared, the next try just past the boot timeout", reported: boot / 2, aged: boot + boot/4, replaces: true},
		{name: "not started for less than the boot timeout", aged: boot - time.Second},
		{name: "unscheduled past the boot timeout, its node got it just before the next try", aged: 3 * boot, scheduledBefore: boot / 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			logs := &lockedLog{}
			g := newRig(t, nil, withOptions(func(o *Options) {
				o.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
			}), withTestBootTimeout())
			g.autoStart.Store(false)
			spec := workerSpec(t)
			name := SandboxName(spec.Claim)
			was, fc := g.r.clock, clocktest.New(rigNow)
			g.r.clock = fc
			result := make(chan error, 1)
			go func() { _, err := g.r.Spawn(g.ctx, spec); result <- err }()
			status := notReadyToStart(g.now.Load().Add(tc.reported))
			if tc.scheduledBefore > 0 {
				status = func(p *corev1.Pod) { p.Status = unscheduledFor(0) }
			}
			g.pendingPod(name, status)
			g.eventually("the store to hold the pod's status", func() bool {
				pod := g.r.storedPod(name)
				return pod != nil && equality.Semantic.DeepEqual(pod.Status, g.pod(name).Status)
			})
			stuck := g.pod(name).UID
			g.givesUpAt(fc, g.launcherWaitBegun(fc, g.r.bootTimeout), g.r.bootTimeout, func() bool { return len(result) > 0 }, "the launch for a pod that never started")
			err := testwait.Receive(t, "the launch for a pod that never started", result)
			requireLauncherTimeout(t, err, spec.Claim, g.opts.BootTimeout)
			g.r.clock = was

			g.advance(tc.aged)
			if tc.scheduledBefore > 0 {
				g.update(g.pod(name), notReadyToStart(g.now.Load().Add(-tc.scheduledBefore)))
			}
			g.eventually("the store to see the pod on its node", func() bool {
				pod := g.r.storedPod(name)
				return pod != nil && pod.Spec.NodeName == unstartedNode
			})
			g.autoStart.Store(true)
			spec.Generation = 2
			loc := g.spawn(spec)
			if replaced := loc.Sandbox.PodUID != string(stuck); replaced != tc.replaces {
				t.Fatalf("the next try launched in pod %s, the pod that never started being %s: replaced %t, want %t",
					loc.Sandbox.PodUID, stuck, replaced, tc.replaces)
			}
			logged := logs.String()
			if !tc.replaces {
				if strings.Contains(logged, said) {
					t.Fatalf("the try that kept the pod logged %q", logged)
				}
				return
			}
			for _, want := range []string{said, "pod=" + name, "uid=" + string(stuck), "node=" + unstartedNode,
				"notStartedFor=" + tc.aged.Round(time.Second).String(), "scheduledFor=" + (tc.aged - tc.reported).Round(time.Second).String()} {
				if !strings.Contains(logged, want) {
					t.Errorf("the try that replaced the pod logged %q, want it to say %q", logged, want)
				}
			}
			if displaced := g.sandbox(name).Annotations[displacedAnnotation]; displaced == string(stuck) {
				t.Errorf("the Sandbox names the pod that never started, %s, displaced", stuck)
			}
		})
	}
}

func TestTheLauncherDeadlineFollowsProvisioningUpToItsBound(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 10, 13, 17, 49, 23, 0, time.UTC)
	boot, bound := 2*time.Minute, 30*time.Minute
	for _, tc := range []struct {
		name        string
		first, last time.Duration
		want        time.Duration
	}{
		{"provisioning at the start", 0, 0, boot},
		{"provisioning ten minutes in", 0, 10 * time.Minute, 10*time.Minute + boot},
		{"provisioning right up to the bound", 0, bound, bound + boot},
		{"provisioning past the bound", 0, bound + time.Minute, bound + boot},
		{"a pull, then workspace-init", time.Minute, 32*time.Minute + 30*time.Second, time.Minute + bound + boot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := launcherDeadline(start.Add(tc.first), start.Add(tc.last), boot, bound).Sub(start); got != tc.want {
				t.Fatalf("launcherDeadline = start + %s, want start + %s", got, tc.want)
			}
		})
	}
}

func TestTheLauncherWaitOutlastsTheFetchsWholeBudget(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	start := time.Date(2026, 10, 16, 23, 0, 0, 0, time.UTC)
	first, boot := start.Add(time.Minute), 2*time.Minute
	for _, tc := range []struct {
		name string
		last time.Duration
		want time.Duration
	}{
		{"a fill waiting 35 minutes for its repository's cache", 35 * time.Minute, 35*time.Minute + boot},
		{"a fill running its whole budget", workspace.FetchBudget, workspace.FetchBudget + boot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := launcherDeadline(first, first.Add(tc.last), boot, g.r.ProvisionBound()).Sub(first); got != tc.want {
				t.Fatalf("launcherDeadline = first provisioning + %s, want + %s: the fill's own bound ends first", got, tc.want)
			}
		})
	}
}

func TestALaunchThatGivesUpOnWorkspaceInitNamesTheRepositorysCache(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withTestBootTimeout())
	g.autoStart.Store(false)
	g.r.provisionBound = time.Second
	spec := workerSpec(t)
	fc := clocktest.New(rigNow)
	l := g.launchOnFakeClock(fc, spec, g.r.bootTimeout)
	g.provisions(l.name, initializing)
	g.stepTo(fc, l.began.Add(2*g.opts.BootTimeout+5*time.Second), l.ended)
	if !l.ended() {
		t.Fatalf("the launch still waits %s into its wait, past its bound, on a pod whose workspace-init is still running", fc.Now().Sub(l.began))
	}

	err := testwait.Receive(t, "the launch", l.result)
	want := "; its workspace-init is still running; the repository cache of " + spec.Repository.String() + ", which workspace-init fills the clone from, is "
	if !strings.Contains(requireLauncherTimeout(t, err, spec.Claim, 0), want) {
		t.Fatalf("Spawn = %v, want the launcher wait's timeout naming workspace-init and %q", err, want)
	}
}

func TestALaunchCountsItsProvisioningBoundFromTheFirstInitContainer(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withTestBootTimeout())
	g.autoStart.Store(false)
	g.r.provisionBound = 3 * time.Second
	g.launchProvisioningUntil(clocktest.New(rigNow), workerSpec(t), g.r.bootTimeout, time.Second, 5500*time.Millisecond)
}

func TestIssueBlockWorkPreservesTheSeedAllowanceAfterCheckout(t *testing.T) {
	t.Parallel()
	spec := workerSpec(t)
	vm := testMicroVM()
	vm.BlockWork = &BlockWork{Image: testWorkDiskImage, Issues: []string{spec.Issue}}
	g := newRig(t, nil, withTestBootTimeout(), withOptions(func(o *Options) {
		o.Sandbox = SandboxConfig{Type: SandboxMicroVM, MicroVM: vm}
	}))
	g.autoStart.Store(false)
	g.r.provisionBound = 3 * time.Second
	fc := clocktest.New(rigNow)
	g.r.clock = fc
	launch := &fakeClockLaunch{name: SandboxName(spec.Claim), result: make(chan error, 1)}
	go func() { _, err := g.r.Spawn(g.ctx, spec); launch.result <- err }()
	g.pendingPod(launch.name, pulling)
	launch.began = fc.Now()
	base := launch.began.Add(launcherBackstop(g.r.bootTimeout+workDiskSeedDeadline, g.r.bootTimeout, g.r.ProvisionBound()))
	fc.AwaitArmedWhere(t, "the role-launcher wait", func(armed []time.Time) bool {
		// Either bound reaches the runtime assertion below. Merely moving the backstop is insufficient.
		return slices.ContainsFunc(armed, func(at time.Time) bool {
			return at.Equal(base) || at.Equal(base.Add(workDiskSeedDeadline))
		})
	})
	g.provisions(launch.name, initializing)
	g.stepTo(fc, launch.began.Add(g.r.ProvisionBound()), launch.ended)
	g.provisions(launch.name, func(p *corev1.Pod) {
		p.Status = corev1.PodStatus{Phase: corev1.PodPending, InitContainerStatuses: []corev1.ContainerStatus{{
			Name: workDiskSeed, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}},
		}}}
	})
	almostAtSeedLimit := g.r.ProvisionBound() + g.r.bootTimeout + workDiskSeedDeadline - recheckInterval
	g.stepTo(fc, launch.began.Add(almostAtSeedLimit), launch.ended)
	if launch.ended() {
		t.Fatalf("the launcher stopped waiting while Lean was still seeding: %v", <-launch.result)
	}
	g.launcherConnects(spec.Claim, launch.name)
	if err := testwait.Receive(t, "the launch after Lean seeding", launch.result); err != nil {
		t.Fatalf("Spawn = %v after the launcher connected", err)
	}
}

func TestIssueBlockWorkKeptPodWaitsOnItsCheckoutRestartsSinceItsGuestVMStarted(t *testing.T) {
	t.Parallel()
	spec := workerSpec(t)
	g := blockWorkRig(t, withTestBootTimeout())
	g.autoStart.Store(false)
	g.r.provisionBound = 3 * time.Second
	fc := clocktest.New(rigNow)
	g.r.clock = fc
	l := &fakeClockLaunch{name: SandboxName(spec.Claim), result: make(chan error, 1)}
	go func() { _, err := g.r.Spawn(g.ctx, spec); l.result <- err }()
	g.pendingPod(l.name, pulling)
	s := g.sandbox(l.name)
	start, bound := g.r.startBound(s), g.r.ProvisionBound()+workDiskSeedAllowance(&s.Spec.PodTemplate.Spec)
	l.began = fc.Now()
	awaitArmedAt(t, fc, "the launch's wait for its role launcher", l.began.Add(launcherBackstop(start, g.r.bootTimeout, bound)), nil)
	const lifetime = initRestartGrace + 4
	g.update(g.pod(l.name), func(p *corev1.Pod) {
		p.Status = corev1.PodStatus{Phase: corev1.PodPending,
			Conditions: []corev1.PodCondition{{Type: corev1.PodReadyToStartContainers, Status: corev1.ConditionTrue, LastTransitionTime: metav1.NewTime(l.began.Add(-time.Minute))}},
			InitContainerStatuses: []corev1.ContainerStatus{
				{Name: workDiskMounter, State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0, Reason: "Completed"}}},
				{Name: workDiskFill, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}},
				{Name: initContainer, RestartCount: lifetime,
					State:                corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}},
					LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Reason: "Error"}}},
			},
			ContainerStatuses: rolesRanBeforeTheVMRestart,
		}
	})
	g.eventually("the store to hold the kept pod's checkout restarting", func() bool {
		status := initContainerStatus(g.r.storedPod(l.name), initContainer)
		return status != nil && status.RestartCount == lifetime
	})
	g.stepTo(fc, l.began.Add(start+recheckInterval), l.ended)
	if l.ended() {
		t.Fatalf("the launch into a kept pod whose checkout restarted %d times in its life and none since its guest VM started ended at its start bound %s: %v", lifetime, start, <-l.result)
	}
	g.stepTo(fc, l.began.Add(launcherBackstop(start, g.r.bootTimeout, bound)), l.ended)
	err := testwait.Receive(t, "the launch", l.result)
	const fetching = "; its workspace-init is starting again, restarted 0 times"
	if !strings.Contains(requireLauncherTimeout(t, err, spec.Claim, 0), fetching) {
		t.Fatalf("Spawn = %v, want the launcher wait's timeout naming the checkout's restarts since its guest VM started, %q", err, fetching)
	}
}

type fakeClockLaunch struct {
	name   string
	began  time.Time
	result chan error
}

func (l *fakeClockLaunch) ended() bool { return len(l.result) > 0 }

func (g *rig) launchOnFakeClock(fc *clocktest.Fake, spec runtime.SpawnSpec, start time.Duration) *fakeClockLaunch {
	g.t.Helper()
	g.r.clock = fc
	l := &fakeClockLaunch{name: SandboxName(spec.Claim), result: make(chan error, 1)}
	go func() { _, err := g.r.Spawn(g.ctx, spec); l.result <- err }()
	testwait.Eventually(g.t, "the new Pending pod", func() bool {
		select {
		case err := <-l.result:
			g.t.Fatalf("the launch returned before it made its Pod: %v", err)
		default:
		}
		return g.pod(l.name) != nil
	})
	g.update(g.pod(l.name), pulling)
	l.began = g.launcherWaitBegun(fc, start)
	return l
}

type timedFakeClockLaunch struct {
	fakeClockLaunch
	endedAt time.Time
}

func (g *rig) timedLaunchOnFakeClock(fc *clocktest.Fake, spec runtime.SpawnSpec, start time.Duration) *timedFakeClockLaunch {
	g.t.Helper()
	g.r.clock = fc
	l := &timedFakeClockLaunch{fakeClockLaunch: fakeClockLaunch{name: SandboxName(spec.Claim), result: make(chan error, 1)}}
	go func() {
		_, err := g.r.Spawn(g.ctx, spec)
		l.endedAt = fc.Now()
		l.result <- err
	}()
	g.pendingPod(l.name, pulling)
	l.began = g.launcherWaitBegun(fc, start)
	return l
}

func (g *rig) launchProvisioningUntil(fc *clocktest.Fake, spec runtime.SpawnSpec, start, provisionAt, connectAt time.Duration) {
	g.t.Helper()
	l := g.launchOnFakeClock(fc, spec, start)
	g.stepTo(fc, l.began.Add(provisionAt), l.ended)
	g.provisions(l.name, initializing)
	g.stepTo(fc, l.began.Add(connectAt), l.ended)
	if l.ended() {
		g.t.Fatalf("Spawn ended %s into its wait for the launcher of a pod still provisioning, before its cap: %v", fc.Now().Sub(l.began), <-l.result)
	}
	g.launcherConnects(spec.Claim, l.name)
	if err := testwait.Receive(g.t, "the launch", l.result); err != nil {
		g.t.Fatalf("Spawn = %v %s into its wait, want the role started", err, fc.Now().Sub(l.began))
	}
}

func (g *rig) launcherWaitBegun(fc *clocktest.Fake, start time.Duration) time.Time {
	g.t.Helper()
	began := fc.Now()
	awaitArmedAt(g.t, fc, "the launch's wait for its role launcher", began.Add(launcherBackstop(start, g.r.bootTimeout, g.r.ProvisionBound())), nil)
	return began
}

func (g *rig) stepTo(fc *clocktest.Fake, at time.Time, ended func() bool) {
	g.t.Helper()
	if ahead := at.Sub(fc.Now()); ahead < 0 || ahead%recheckInterval != 0 {
		g.t.Fatalf("stepTo %s, %s from the fake clock's moment: want a whole number of rechecks (%s) ahead", at.Format(time.RFC3339Nano), ahead, recheckInterval)
	}
	for fc.Now().Before(at) && !ended() {
		g.step(fc, ended)
	}
}

func (g *rig) givesUpAt(fc *clocktest.Fake, began time.Time, after time.Duration, ended func() bool, what string) {
	g.t.Helper()
	g.stepTo(fc, began.Add(after-recheckInterval), ended)
	if ended() {
		g.t.Fatalf("%s ended %s into its wait, before %s", what, fc.Now().Sub(began), after)
	}
	g.stepTo(fc, began.Add(after), ended)
	if !ended() {
		g.t.Fatalf("%s still waits %s into its wait, at %s", what, fc.Now().Sub(began), after)
	}
}

func (g *rig) provisions(name string, status func(*corev1.Pod)) {
	g.t.Helper()
	g.update(g.pod(name), status)
	g.eventually("the store to hold the pod in workspace-init", func() bool {
		pod := g.r.storedPod(name)
		return pod != nil && provisioning(pod)
	})
}

func (g *rig) launcherConnects(token claim.Token, name string) {
	g.t.Helper()
	g.update(g.pod(name), func(p *corev1.Pod) { p.Status = runningStatusOf(p.Spec) })
	g.launcher(token)
	uid := string(g.pod(name).UID)
	g.eventually("the runtime to hold the launcher's state", func() bool {
		_, ready := g.r.launchers.State(token, uid)
		return ready
	})
	g.update(g.pod(name), func(*corev1.Pod) {})
}

const neverStartedWarning = "sandbox runtime: replacing a pod older than its start bound that its node has not made ready to start its containers"

func TestAKeptVolumePodWaitsOutADetach(t *testing.T) {
	t.Parallel()
	const boot, infraBoot = 120 * time.Second, 600 * time.Second
	for _, tc := range []struct {
		name       string
		boot, aged time.Duration
		kept       bool
		bound      time.Duration
		stuck      bool
	}{
		{name: "a kept pod 5 minutes after its creation", boot: boot, aged: 5 * time.Minute, kept: true, bound: 7 * time.Minute},
		{name: "a kept pod 8 minutes after its creation", boot: boot, aged: 8 * time.Minute, kept: true, bound: 7 * time.Minute, stuck: true},
		{name: "a pod with an ephemeral volume 3 minutes after its creation", boot: boot, aged: 3 * time.Minute, bound: boot, stuck: true},
		{name: "a kept pod at a boot timeout of 600 s, 9 minutes after its creation", boot: infraBoot, aged: 9 * time.Minute, kept: true, bound: infraBoot},
		{name: "a kept pod at a boot timeout of 600 s, 11 minutes after its creation", boot: infraBoot, aged: 11 * time.Minute, kept: true, bound: infraBoot, stuck: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := &lockedLog{}
			g := newRig(t, nil, withOptions(func(o *Options) {
				keptVolumes(SandboxMicroVM, childIssue)(o)
				o.BootTimeout = tc.boot
				o.Log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
			}))
			g.autoStart.Store(false)
			spec := childSpec(t)
			if tc.kept {
				spec = workerSpec(t)
			}
			name := SandboxName(spec.Claim)
			awaitingItsRoleLauncher(t, g, spec)
			unstarted := g.pod(name)
			g.update(unstarted, notReadyToStart(unstarted.CreationTimestamp.Time))
			g.eventually("the store to see the pod on its node", func() bool {
				pod := g.r.storedPod(name)
				return pod != nil && pod.Spec.NodeName == unstartedNode
			})
			s := g.sandbox(name)
			if kept := ownsKeptVolume(s); kept != tc.kept {
				t.Fatalf("the issue's Sandbox owns a kept volume: %t, want %t", kept, tc.kept)
			}
			g.advance(tc.aged)
			if got := g.r.startBound(s); got != tc.bound {
				t.Fatalf("startBound = %s, want %s", got, tc.bound)
			}
			if _, _, never := neverStarted(g.r.storedPod(name), g.r.now(), g.r.startBound(s)); never != tc.stuck {
				t.Fatalf("neverStarted %s after the pod's creation = %t, want %t", tc.aged, never, tc.stuck)
			}

			g.autoStart.Store(true)
			spec.Generation = 2
			loc := g.spawn(spec)
			if replaced := loc.Sandbox.PodUID != string(unstarted.UID); replaced != tc.stuck {
				t.Fatalf("the next launch ran in pod %s, the pod that never started being %s: replaced %t, want %t",
					loc.Sandbox.PodUID, unstarted.UID, replaced, tc.stuck)
			}
			if after := g.sandbox(name); after == nil || after.UID != s.UID || ownsKeptVolume(after) != tc.kept {
				t.Fatalf("the issue's Sandbox after the launch = %+v, want %s, the same Sandbox", after, s.UID)
			}
			logged := logs.String()
			if !tc.stuck {
				if strings.Contains(logged, neverStartedWarning) {
					t.Fatalf("the launch that kept the pod logged %q", logged)
				}
				return
			}
			for _, want := range []string{neverStartedWarning, "uid=" + string(unstarted.UID),
				"notStartedFor=" + tc.aged.String(), "startBound=" + tc.bound.String()} {
				if !strings.Contains(logged, want) {
					t.Errorf("the launch that replaced the pod logged %q, want it to say %q", logged, want)
				}
			}
		})
	}

	t.Run("the start bound of each Sandbox", func(t *testing.T) {
		stored := func(template func(*testing.T, *unstructured.Unstructured) *unstructured.Unstructured) func(*testing.T, *Runtime) *sandbox {
			return func(t *testing.T, _ *Runtime) *sandbox {
				t.Helper()
				s, err := decodeSandbox(template(t, sandboxObject(t, SandboxName(workerToken), "uid-sandbox", modeRunning, claimLabels(claim.RoleTester))))
				if err != nil {
					t.Fatal(err)
				}
				return s
			}
		}
		kept := stored(func(t *testing.T, u *unstructured.Unstructured) *unstructured.Unstructured {
			return withKeptTemplate(t, u, true)
		})
		for _, tc := range []struct {
			name    string
			boot    time.Duration
			sandbox func(*testing.T, *Runtime) *sandbox
			want    time.Duration
		}{
			{"a kept volume's, at the default boot timeout", boot, kept, 7 * time.Minute},
			{"an ephemeral volume's", boot, stored(func(_ *testing.T, u *unstructured.Unstructured) *unstructured.Unstructured { return u }), boot},
			{"the unlabelled issue template's of the release before the pod-owned disk", boot, stored(withSupersededDisk), boot},
			{"the controller's", boot, func(t *testing.T, r *Runtime) *sandbox {
				s := r.sandboxManifest(launchOf(t, r, controllerSpec(t)))
				return &s
			}, boot},
			{"a kept volume's, at a boot timeout of 10 minutes", 10 * time.Minute, kept, 10 * time.Minute},
		} {
			t.Run(tc.name, func(t *testing.T) {
				r := sandboxRuntime(t, SandboxConfig{Type: SandboxMicroVM, MicroVM: keptMicroVM()}, func(o *Options) { o.BootTimeout = tc.boot })
				if got := r.startBound(tc.sandbox(t, r)); got != tc.want {
					t.Fatalf("startBound = %s, want %s", got, tc.want)
				}
			})
		}
	})

	for _, tc := range []struct {
		name       string
		boot, kept time.Duration
		keeps      bool
		want       time.Duration
	}{
		{"a kept pod, the kept-volume bound longer than the boot timeout", time.Second, 3 * time.Second, true, 3 * time.Second},
		{"a pod with an ephemeral volume, at the same bounds", time.Second, 3 * time.Second, false, time.Second},
		{"a kept pod, the kept-volume bound shorter than the boot timeout", 2 * time.Second, time.Second, true, 2 * time.Second},
	} {
		t.Run("a launch whose launcher never connects: "+tc.name, func(t *testing.T) {
			g := newRig(t, nil, withOptions(func(o *Options) {
				keptVolumes(SandboxMicroVM, childIssue)(o)
				o.BootTimeout = tc.boot
			}))
			g.r.keptVolumeBound = tc.kept
			g.autoStart.Store(false)
			spec := childSpec(t)
			if tc.keeps {
				spec = workerSpec(t)
			}
			fc := clocktest.New(rigNow)
			l := g.launchOnFakeClock(fc, spec, tc.want)

			g.stepTo(fc, l.began.Add(tc.want-recheckInterval), l.ended)
			if l.ended() {
				t.Fatalf("the launch gave up %s into its wait, want its start bound %s: %v", fc.Now().Sub(l.began), tc.want, <-l.result)
			}
			g.stepTo(fc, l.began.Add(tc.want), l.ended)
			err := testwait.Receive(t, "the launch", l.result)
			requireLauncherTimeout(t, err, spec.Claim, tc.want)
			if kept := ownsKeptVolume(g.sandbox(l.name)); kept != tc.keeps {
				t.Fatalf("the issue's Sandbox owns a kept volume: %t, want %t", kept, tc.keeps)
			}
		})
	}

	t.Run("a kept pod first seen provisioning just before its start bound", func(t *testing.T) {
		const boot, kept, provision = 2 * time.Second, 8 * time.Second, 3 * time.Second
		g := newRig(t, nil, withOptions(func(o *Options) {
			keptVolumes(SandboxMicroVM)(o)
			o.BootTimeout = boot
		}))
		g.r.keptVolumeBound, g.r.provisionBound = kept, provision
		g.autoStart.Store(false)
		spec := workerSpec(t)
		g.launchProvisioningUntil(clocktest.New(rigNow), spec, kept, kept-time.Second-recheckInterval, 10*time.Second)
		if !ownsKeptVolume(g.sandbox(SandboxName(spec.Claim))) {
			t.Fatal("the issue's Sandbox owns no kept volume")
		}
	})

	t.Run("LaunchBound counts the kept-volume bound once keep_volume is on", func(t *testing.T) {
		const grace = 10 * time.Second
		at := func(block *MicroVM) *Runtime {
			return sandboxRuntime(t, SandboxConfig{Type: SandboxMicroVM, MicroVM: block}, func(o *Options) { o.TerminationGrace = grace })
		}
		on, off := at(keptMicroVM()), at(testMicroVM())
		if got, want := on.LaunchBound(), off.LaunchBound()+keptVolumeAttachWait-boot; got != want {
			t.Fatalf("LaunchBound with keep_volume on = %s, want %s: %s more than with it off", got, want, keptVolumeAttachWait-boot)
		}
	})
}
