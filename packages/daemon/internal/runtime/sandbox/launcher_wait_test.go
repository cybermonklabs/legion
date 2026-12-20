package sandbox

import (
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// initializing is a pod's status while workspace-init runs.
func initializing(p *corev1.Pod) {
	p.Status = corev1.PodStatus{Phase: corev1.PodPending, InitContainerStatuses: []corev1.ContainerStatus{
		{Name: initContainer, State: corev1.ContainerState{Running: &corev1.ContainerStateRunning{}}},
	}}
}

// pulling is a pod's status before workspace-init has started: an image pull.
func pulling(p *corev1.Pod) {
	p.Status = corev1.PodStatus{Phase: corev1.PodPending, InitContainerStatuses: []corev1.ContainerStatus{
		{Name: initContainer, State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "PodInitializing"}}},
	}}
}

// unstartedNode is the node a pod that never started is scheduled on (notReadyToStart).
const unstartedNode = "ip-192-0-2-9"

// notReadyToStart is a pod's status on a node that has not made it ready to start its containers,
// as a node that cannot surface the pod's new disk leaves it (FailedMount): scheduled there,
// PodReadyToStartContainers False, and its init containers waiting, each condition written at
// reported.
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

// pendingPod waits, as long as a loaded machine needs, for the pod named name that the launch
// under test makes, sets its status with status, and returns when it first saw the pod: the wait
// for the pod's launcher begins once the runtime's store holds it, so no earlier.
func (g *rig) pendingPod(name string, status func(*corev1.Pod)) time.Time {
	g.t.Helper()
	testwait.Eventually(g.t, "the new Pending pod", func() bool { return g.pod(name) != nil })
	appeared := time.Now()
	g.update(g.pod(name), status)
	return appeared
}

// A pod's role launchers start only once workspace-init has finished. Its fill, with retries of a
// transient failure, may run past the boot timeout. A launch whose pod is still provisioning then
// keeps waiting for its launcher, and starts the role in that same pod once the launcher connects:
// the claim is charged no launch failure. The wait runs on the rig's fake clock, moved one recheck
// at a time (stepTo) a second past the boot timeout while the pod provisions, and the launch starts
// the role with that clock standing still once the launcher connects (launcherConnects).
func TestALaunchWaitsForAPodProvisioningPastTheBootTimeout(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withTestBootTimeout())
	g.autoStart.Store(false)
	spec := workerSpec(t)
	machine, _, _ := supervisedSandboxMachine(t, g, spec)
	fc := clocktest.New(rigNow)
	g.r.clock = fc
	launched := make(chan error, 1)
	go func() { launched <- machine.Handle(g.ctx, supervise.RequestSpawn{Claim: spec.Claim}) }()
	name := SandboxName(spec.Claim)
	g.pendingPod(name, initializing)
	uid := g.pod(name).UID
	ended := func() bool { return len(launched) > 0 }

	began := g.launcherWaitBegun(fc, g.r.bootTimeout)
	g.stepTo(fc, began.Add(g.r.bootTimeout+time.Second), ended)
	if ended() {
		t.Fatalf("the launch ended %s into its wait, while its pod was still in workspace-init: %v", fc.Now().Sub(began), <-launched)
	}
	g.launcherConnects(spec.Claim, name)
	if err := testwait.Receive(t, "the launch to start the role once its launcher connected", launched); err != nil {
		t.Fatalf("the launch failed once its pod had provisioned: %v", err)
	}
	got := machine.Claim()
	if got.Budgets.LaunchFailures != 0 || got.Locator == nil || got.Locator.Sandbox.PodUID != string(uid) {
		t.Fatalf("claim after the launch = %+v, want it launched in pod %s with no launch failure", got, uid)
	}
	if !slices.ContainsFunc(g.sent(spec.Claim), func(frame shimwire.Frame) bool {
		start, ok := frame.(shimwire.LauncherStart)
		return ok && start.Generation == got.Generation
	}) {
		t.Fatalf("the launcher was sent %v, want the generation %d start", g.sent(spec.Claim), got.Generation)
	}
}

// The wait provisioning extends is still bounded once provisioning ends: the launcher then has the
// boot timeout to connect, and a launch whose launcher never does fails then, not at the end of
// ProvisionBound. The wait runs on the rig's fake clock, moved one recheck at a time (stepTo): the
// pod provisions until a second past the boot timeout from its appearance, the launch still waits
// one recheck short of the boot timeout after that, and gives up at it.
func TestALaunchGivesUpTheBootTimeoutAfterItsPodStopsProvisioning(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withTestBootTimeout())
	g.autoStart.Store(false)
	fc := clocktest.New(rigNow)
	l := g.timedLaunchOnFakeClock(fc, workerSpec(t), g.r.bootTimeout)
	g.provisions(l.name)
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
	if err == nil || !strings.Contains(err.Error(), "wait for its role launcher: timed out after") {
		t.Fatalf("Spawn = %v, want it timed out waiting for the role launcher", err)
	}
	if waited := l.endedAt.Sub(lastProvisioned); waited < g.r.bootTimeout-2*recheckInterval {
		t.Fatalf("the launch gave up %s after its pod provisioned, want about the boot timeout %s", waited, g.r.bootTimeout)
	}
	if waited := l.endedAt.Sub(l.began); waited < 2*g.r.bootTimeout {
		t.Fatalf("the launch gave up %s after its pod appeared, want the boot timeout counted from the end of provisioning", waited)
	}
}

// A pod that never runs an init container, as one whose image pull never finishes, is not
// provisioning: its launch gives up at the boot timeout, on the rig's fake clock (givesUpAt).
func TestALaunchWhosePodNeverProvisionsGivesUpAtTheBootTimeout(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withTestBootTimeout())
	g.autoStart.Store(false)
	fc := clocktest.New(rigNow)
	l := g.launchOnFakeClock(fc, workerSpec(t), g.r.bootTimeout)
	g.givesUpAt(fc, l.began, g.r.bootTimeout, l.ended, "the launch for a pod that never provisioned")

	err := testwait.Receive(t, "the launch for a pod that never provisioned", l.result)
	want := "wait for its role launcher: timed out after " + g.opts.BootTimeout.String() + " waiting for role launcher " + string(workerToken)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("Spawn = %v, want %q", err, want)
	}
}

// A pod has never started only while it is scheduled, still Pending, and its node has not made it
// ready to start its containers, once it was created longer than the bound ago and scheduled longer
// than its margin ago: half the bound, or a minute where that is less. Its age counts from its
// creation, not from the conditions, which come seconds after it (the row 30 s later); and a pod
// that waited unscheduled for room for longer than the bound reads the same in the seconds after
// its node gets it, so its scheduling must be old too (the rows of a pod created 15 min ago,
// against the minute at the 10 min bound and against half of a 90 s bound). The scheduling clock is
// PodScheduled's, not PodReadyToStartContainers', which the kubelet writes later (the rows where
// the two differ). A pod whose node reports no readiness to start is the launcher wait's, as an
// image pull is; a pod not scheduled is the scheduler's; a pod ready to start whose init container
// still waits is starting; a pod whose creation or scheduling time is unknown is not judged; and a
// pod that has left Pending has started, whatever its node reports of it since.
func TestAPodNotReadyToStartHasNeverStartedOnceCreatedPastTheBoundAndScheduledPastItsMargin(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 17, 15, 8, 0, 0, time.UTC)
	bound, short := 10*time.Minute, 90*time.Second
	waited := 15 * time.Minute
	// undated stands for a time the pod does not carry: its creation or a condition's, unknown.
	const undated time.Duration = -1
	for _, tc := range []struct {
		name  string
		phase corev1.PodPhase
		// bound is the bound the row is judged against, the 10 min one where it is 0.
		bound time.Duration
		// created is how long ago the pod was created, scheduledAgo how long ago PodScheduled took
		// its status, and readyAgo how long ago PodReadyToStartContainers did, each undated where
		// that time is unknown. scheduled and ready are the two conditions' statuses, "" for a
		// condition the pod does not carry.
		created, scheduledAgo, readyAgo time.Duration
		scheduled, ready                corev1.ConditionStatus
		// unstarted is the pod's age as neverStarted counts it, 0 for a pod it does not judge. The
		// scheduling age it counts is scheduledAgo for every pod it judges, and 0 for the others.
		unstarted time.Duration
		never     bool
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

// A node that cannot surface a pod's new disk leaves the pod scheduled and never ready to start its
// containers, so its launcher never connects and the launch gives up at the boot timeout, with the
// error the supervisor charges as a launch failure. The next try finds the pod created longer than
// the boot timeout ago and still not ready to start, and replaces it — a new pod, which for this
// issue pod is a new disk — and says so, naming the pod, its node, how long it has not started and
// how long its node has had it, rather than waiting on the same pod again at every try until the
// claim's launch budget runs out. The replaced pod ran no role, so nothing is named displaced from
// it. A pod created less than the boot timeout ago is kept, as a try keeps every pod of its own
// still coming up.
// The launch's wait starts once the store holds the pod, so it gives up about a boot timeout after
// the pod's creation, and the next try follows it by a backoff of a second or two, while the pod's
// conditions come seconds after its creation: so the pod's age counts from its creation, since
// from the conditions that try would find it younger than the boot timeout, keep it and wait on it
// once more. The second row is that case at the rig's 2 s boot timeout: the conditions written a
// second after the pod appeared, the next try half a second past the boot timeout. The first try's
// wait runs on the rig's fake clock, which gives up at the boot timeout (givesUpAt), and the next
// try on the real clock again; the rig's present, which ages the pod, moves apart from both
// (advance).
// A pod that waited unscheduled for room through the first try, and that its node got just before
// the next one, reads the same in the seconds until that node has made it ready to start, created
// longer than the boot timeout ago. The next try keeps it, since its node got it less than its
// margin ago, half the rig's boot timeout: it is about to start. The last row is that case, the
// pod placed half a second before the next try, three boot timeouts after it appeared.
func TestALaunchReplacesAPodItsNodeNeverStartedOncePastTheBootTimeout(t *testing.T) {
	t.Parallel()
	const said = neverStartedWarning
	boot := testOptions().BootTimeout
	for _, tc := range []struct {
		name string
		// reported is how long after the pod appeared its node wrote its conditions, and aged how
		// far the clock has moved since the pod appeared when the next try starts.
		reported, aged time.Duration
		// scheduledBefore, for a pod that waited unscheduled through the first try, is how long
		// before the next try its node got it and wrote its conditions; 0 for a pod its node got
		// at once.
		scheduledBefore time.Duration
		replaces        bool
	}{
		{name: "not started for longer than the boot timeout", aged: boot + time.Second, replaces: true},
		{name: "reported a while after the pod appeared, the next try just past the boot timeout", reported: boot / 2, aged: boot + boot/4, replaces: true},
		{name: "not started for less than the boot timeout", aged: boot - time.Second},
		{name: "unscheduled past the boot timeout, its node got it just before the next try", aged: 3 * boot, scheduledBefore: boot / 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
			stuck := g.pod(name).UID
			g.givesUpAt(fc, g.launcherWaitBegun(fc, g.r.bootTimeout), g.r.bootTimeout, func() bool { return len(result) > 0 }, "the launch for a pod that never started")
			err := testwait.Receive(t, "the launch for a pod that never started", result)
			want := "wait for its role launcher: timed out after " + g.opts.BootTimeout.String()
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("Spawn = %v, want %q, the failure the supervisor charges", err, want)
			}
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

// The launcher's deadline is the boot timeout after the pod was last seen provisioning, and never
// past the boot timeout plus ProvisionBound from the first time it was. The last row is the edge a
// cap counted from the wait's start got wrong: a 60 s image pull, then workspace-init running until
// its launcher connects 32 min 30 s after the wait began.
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

// The launch's wait for its pod's launcher outlasts the fill's whole clocked budget, which its
// waits and clocked stages keep to, so a fill still within it is never cut short by the launch, and
// one that runs out of one of those bounds fails, naming why, before the launch would give up. The
// stream from the repository cache is the one part outside them, on the low-speed bound rather than
// a clock (workspace.CacheStreamLowSpeedBytes), and it runs on into the slack this wait holds over
// what the fill actually waited. With the default 2-minute boot timeout and the runtime's own
// bound: a pod pulled in a minute whose fill waits 35 minutes for its repository's cache is still
// waited on, and one whose fill runs its whole FetchBudget keeps the boot timeout.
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

// A launch that gives up on a pod whose workspace-init is still running says so, with the state of
// the repository cache that fills its clone: workspace-init's own failure, which would name it, has
// not come. The wait runs on the rig's fake clock, moved one recheck at a time (stepTo), and must
// have given up by twice the boot timeout and 5 s into it.
func TestALaunchThatGivesUpOnWorkspaceInitNamesTheRepositorysCache(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withTestBootTimeout())
	g.autoStart.Store(false)
	g.r.provisionBound = time.Second
	spec := workerSpec(t)
	fc := clocktest.New(rigNow)
	l := g.launchOnFakeClock(fc, spec, g.r.bootTimeout)
	g.provisions(l.name)
	g.stepTo(fc, l.began.Add(2*g.opts.BootTimeout+5*time.Second), l.ended)
	if !l.ended() {
		t.Fatalf("the launch still waits %s into its wait, past its bound, on a pod whose workspace-init is still running", fc.Now().Sub(l.began))
	}

	err := testwait.Receive(t, "the launch", l.result)
	want := "; its workspace-init is still running; the repository cache of " + spec.Repository.String() + ", which workspace-init fills the clone from, is "
	if err == nil || !strings.Contains(err.Error(), "wait for its role launcher: timed out after") || !strings.Contains(err.Error(), want) {
		t.Fatalf("Spawn = %v, want the launcher wait's timeout naming workspace-init and %q", err, want)
	}
}

// The cap is counted from the first time the wait sees the pod provisioning, not from the wait's
// start: an image pull before workspace-init does not eat into the fill's bound. With a 2 s boot
// timeout and a 3 s bound, the pod pulls for the wait's first second and provisions until 5.5 s
// after the wait began, past the 5 s a cap from the wait's start would allow; its launcher
// connects then, and the launch starts the role. The wait runs on the rig's fake clock, moved one
// recheck at a time once the wait has checked what the stores hold (step), so the wait first sees
// the pod provisioning at 1 or 1.5 s on any machine, and its cap is 6 or 6.5 s.
func TestALaunchCountsItsProvisioningBoundFromTheFirstInitContainer(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withTestBootTimeout())
	g.autoStart.Store(false)
	g.r.provisionBound = 3 * time.Second
	g.launchProvisioningUntil(clocktest.New(rigNow), workerSpec(t), g.r.bootTimeout, time.Second, 5500*time.Millisecond)
}

// fakeClockLaunch is a launch started on a goroutine of its own on a rig whose runtime waits on fc,
// its pod pulling its image: began is the moment its wait for its role launcher began, and result
// receives what the launch returns.
type fakeClockLaunch struct {
	name   string
	began  time.Time
	result chan error
}

// ended reports whether the launch has returned.
func (l *fakeClockLaunch) ended() bool { return len(l.result) > 0 }

// launchOnFakeClock has g's runtime wait on fc, starts a launch of spec, puts its pod in its image
// pull, and returns once the launch waits for its role launcher (launcherWaitBegun), given start,
// the pod's start bound.
func (g *rig) launchOnFakeClock(fc *clocktest.Fake, spec runtime.SpawnSpec, start time.Duration) *fakeClockLaunch {
	g.t.Helper()
	g.r.clock = fc
	l := &fakeClockLaunch{name: SandboxName(spec.Claim), result: make(chan error, 1)}
	go func() { _, err := g.r.Spawn(g.ctx, spec); l.result <- err }()
	g.pendingPod(l.name, pulling)
	l.began = g.launcherWaitBegun(fc, start)
	return l
}

// timedFakeClockLaunch is a fakeClockLaunch that also keeps endedAt, fc's moment as the launch
// returned, written before result receives, so it is read only once result has been.
type timedFakeClockLaunch struct {
	fakeClockLaunch
	endedAt time.Time
}

// timedLaunchOnFakeClock is launchOnFakeClock for a test that reads when, on fc, the launch
// returned: its goroutine notes fc's moment as Spawn returns (endedAt), before result receives.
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

// launchProvisioningUntil launches spec on fc (launchOnFakeClock), its pod pulling its image until
// provisionAt into the launch's wait for its role launcher and in workspace-init from then, and
// connects the launcher at connectAt: it fails the test unless the launch still waits then and
// starts the role once the launcher has connected.
func (g *rig) launchProvisioningUntil(fc *clocktest.Fake, spec runtime.SpawnSpec, start, provisionAt, connectAt time.Duration) {
	g.t.Helper()
	l := g.launchOnFakeClock(fc, spec, start)
	g.stepTo(fc, l.began.Add(provisionAt), l.ended)
	g.provisions(l.name)
	g.stepTo(fc, l.began.Add(connectAt), l.ended)
	if l.ended() {
		g.t.Fatalf("Spawn ended %s into its wait for the launcher of a pod still provisioning, before its cap: %v", fc.Now().Sub(l.began), <-l.result)
	}
	g.launcherConnects(spec.Claim, l.name)
	if err := testwait.Receive(g.t, "the launch", l.result); err != nil {
		g.t.Fatalf("Spawn = %v %s into its wait, want the role started", err, fc.Now().Sub(l.began))
	}
}

// launcherWaitBegun waits until the launch under test is in its wait for its role launcher
// (awaitRoleLauncher) on fc, the clock its rig's runtime waits on, and returns the moment the wait
// began: fc stands still until the test moves it, and the wait's backstop (launcherBackstop), given
// start, the pod's start bound, is the one deadline that far past it.
func (g *rig) launcherWaitBegun(fc *clocktest.Fake, start time.Duration) time.Time {
	g.t.Helper()
	began := fc.Now()
	awaitArmedAt(g.t, fc, "the launch's wait for its role launcher", began.Add(launcherBackstop(start, g.r.bootTimeout, g.r.ProvisionBound())), nil)
	return began
}

// stepTo moves fc one recheck at a time (step) until it stands at at, or the wait under test is
// over. at must lie a whole number of rechecks ahead: step moves by recheckInterval only.
func (g *rig) stepTo(fc *clocktest.Fake, at time.Time, ended func() bool) {
	g.t.Helper()
	if ahead := at.Sub(fc.Now()); ahead < 0 || ahead%recheckInterval != 0 {
		g.t.Fatalf("stepTo %s, %s from the fake clock's moment: want a whole number of rechecks (%s) ahead", at.Format(time.RFC3339Nano), ahead, recheckInterval)
	}
	for fc.Now().Before(at) && !ended() {
		g.step(fc, ended)
	}
}

// givesUpAt moves fc one recheck at a time (stepTo) to a recheck short of after past began, and
// fails the test if the wait under test has ended by then (ended); it then moves fc to after past
// began, and fails the test unless the wait has ended there: both sides of a wait that must give up
// at after. what names the wait in the failure.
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

// provisions moves the pod named name into workspace-init and waits until the runtime's store
// holds it there, so the next check of the launch's wait sees it provisioning.
func (g *rig) provisions(name string) {
	g.t.Helper()
	g.update(g.pod(name), initializing)
	g.eventually("the store to hold the pod in workspace-init", func() bool {
		pod := g.r.storedPod(name)
		return pod != nil && provisioning(pod)
	})
}

// launcherConnects ends provisioning for the pod named name, connects token's launcher, and once
// the runtime holds the launcher's state nudges the pod, so the launch's wait reads it with fc
// standing still: the launcher's state wakes no wait, and a recheck comes only when fc moves.
func (g *rig) launcherConnects(token claim.Token, name string) {
	g.t.Helper()
	g.update(g.pod(name), func(p *corev1.Pod) { p.Status = runningStatusOf(p.Spec) })
	g.launcher(token)
	uid := string(g.pod(name).UID)
	g.eventually("the runtime to hold the launcher's state", func() bool {
		_, ready := g.r.launchers.state(token, uid)
		return ready
	})
	g.update(g.pod(name), func(*corev1.Pod) {})
}

// neverStartedWarning is what a launch logs when it replaces a pod that its node never started
// (neverStarted).
const neverStartedWarning = "sandbox runtime: replacing a pod older than its start bound that its node has not made ready to start its containers"

// A pod with a kept volume (keptVolume) can stand Pending on its new node, scheduled and not ready
// to start its containers, while its volume moves to that node. The upstream attach-detach
// controller force-detaches the volume 6 minutes after the old pod is gone from the API, and the
// attach takes up to one minute more. So a launch gives such a pod its start bound (startBound) in
// place of the boot timeout: the kept-volume bound of 7 minutes (keptVolumeAttachWait), or the
// boot timeout where that is longer. Every other pod, the controller's too, keeps the boot
// timeout. neverStarted counts the bound from the pod's creation, with its scheduling margin.
// awaitRoleLauncher counts it from the start of its wait until it first sees the pod
// provisioning.
//
// On the rig's clock, at a boot timeout of 120 s, a kept pod that was created and scheduled at the
// same moment has not yet failed to start 5 minutes after its creation. It has failed 8 minutes
// after it. A pod with an ephemeral volume has failed at 3 minutes. At INFRA's boot timeout of
// 600 s, the kept pod has not failed at 9 minutes and has failed at 11: its bound is then the boot
// timeout, not a fixed 7 minutes. A relaunch keeps a pod that has not failed. It replaces a pod
// that has failed, names the start bound, and keeps the Sandbox and its uid, so a kept volume's
// next pod mounts the same claim.
//
// On the rig's fake clock, at short boot timeouts and kept-volume bounds, a launch whose launcher
// never connects gives up at its pod's start bound and names it: the kept-volume bound for a kept
// pod where that bound is longer, the boot timeout for a pod with an ephemeral volume in the same
// rig, and the boot timeout for a kept pod where the timeout is longer. On the same clock, when
// the wait first sees a kept pod provisioning just before its start bound, the wait runs on to the
// deadline that launcherDeadline sets, and the wait's backstop does not end it first. With
// keep_volume on, the launch try's own bound (LaunchBound) counts a start of 7 minutes.
func TestAKeptVolumePodWaitsOutADetach(t *testing.T) {
	t.Parallel()
	const boot, infraBoot = 120 * time.Second, 600 * time.Second
	for _, tc := range []struct {
		name string
		// boot is the rig's boot timeout, and aged is how long after the pod's creation and
		// scheduling the next launch reads it.
		boot, aged time.Duration
		// kept is whether the pod keeps its volume: LEGION-208's pod does, and the pod of the
		// canary LEGION-209 runs in gVisor on a volume of its own.
		kept bool
		// bound is the pod's start bound, and stuck is whether the pod has never started at aged.
		bound time.Duration
		stuck bool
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
			// The pod's node got it at its creation and has not made it ready to start since.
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
		if keptVolumeAttachWait != 7*time.Minute {
			t.Fatalf("keptVolumeAttachWait = %s, want 7m0s: 6 minutes to the force-detach and one minute for the attach", keptVolumeAttachWait)
		}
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
				if r.keptVolumeBound != keptVolumeAttachWait {
					t.Fatalf("the runtime's kept-volume bound = %s, want %s", r.keptVolumeBound, keptVolumeAttachWait)
				}
				if got := r.startBound(tc.sandbox(t, r)); got != tc.want {
					t.Fatalf("startBound = %s, want %s", got, tc.want)
				}
			})
		}
	})

	for _, tc := range []struct {
		name string
		// boot is the rig's boot timeout and kept its kept-volume bound.
		boot, kept time.Duration
		// keeps is whether the launch's pod keeps its volume, and want is the start bound it waits.
		keeps bool
		want  time.Duration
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

			// The wait's checks run one recheck apart on the fake clock, so the launch is still
			// waiting one recheck short of its start bound and has given up at it.
			g.stepTo(fc, l.began.Add(tc.want-recheckInterval), l.ended)
			if l.ended() {
				t.Fatalf("the launch gave up %s into its wait, want its start bound %s: %v", fc.Now().Sub(l.began), tc.want, <-l.result)
			}
			g.stepTo(fc, l.began.Add(tc.want), l.ended)
			err := testwait.Receive(t, "the launch", l.result)
			want := "wait for its role launcher: timed out after " + tc.want.String() + " waiting for role launcher " + string(spec.Claim)
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("Spawn = %v, want %q", err, want)
			}
			if kept := ownsKeptVolume(g.sandbox(l.name)); kept != tc.keeps {
				t.Fatalf("the issue's Sandbox owns a kept volume: %t, want %t", kept, tc.keeps)
			}
		})
	}

	// The start bound is 8 s and ProvisionBound 3 s. The wait first sees the pod provisioning at
	// 6.5 or 7 s of its own, and from then on its deadline is the boot timeout after the last time
	// it sees the pod provisioning, up to the boot timeout plus ProvisionBound after the first
	// (launcherDeadline): 11.5 or 12 s. The launcher connects at 10 s, past the 8 s backstop that
	// twice the boot timeout would set (2*boot + ProvisionBound + 2*recheckInterval), and before the
	// 14 s the start bound sets. The wait runs on the rig's fake clock, moved one recheck at a time
	// once the wait has checked what the stores hold (step), so no step depends on the machine.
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
		// 6 h 15 min 11 s: launchBound at the default boot timeout and grace over ProvisionBound's 295
		// minutes, the fetch's whole budget, its attempt on the cache's bucket among its terms, with
		// the shared clone's bound and the checkout's.
		if got, want := off.LaunchBound(), launchBound(boot, boot, off.ProvisionBound(), grace, len(claim.Roles)); got != want || want != 6*time.Hour+15*time.Minute+11*time.Second {
			t.Fatalf("LaunchBound with keep_volume off = %s, want %s (6h15m11s)", got, want)
		}
		if got, want := on.LaunchBound(), launchBound(boot, keptVolumeAttachWait, on.ProvisionBound(), grace, len(claim.Roles)); got != want || got != off.LaunchBound()+keptVolumeAttachWait-boot {
			t.Fatalf("LaunchBound with keep_volume on = %s, want %s: %s more than with it off", got, want, keptVolumeAttachWait-boot)
		}
	})
}
