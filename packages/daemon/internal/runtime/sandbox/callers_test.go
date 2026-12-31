package sandbox

import (
	"cmp"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/cache"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// testCallerIssuer is a synthetic token issuer: no cluster's.
const testCallerIssuer = "https://issuer.example/clusters/test"

func callerKeyOf(uid string) runtime.CallerKey {
	return runtime.CallerKey{Issuer: testCallerIssuer, UID: uid}
}

func withCallerIssuer() rigOption {
	return withOptions(func(o *Options) { o.CallerIssuer = testCallerIssuer })
}

// keepingSandboxes refuses every delete of a Sandbox, so the runtime's warm pool keeper, which
// deletes each warm pod of a repository that has no pool, leaves the test's warm pods in place.
func keepingSandboxes() rigOption {
	return func(g *rig, _ *Options) {
		g.dyn.PrependReactor("delete", "sandboxes", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
			return true, nil, apierrors.NewForbidden(sandboxGVR.GroupResource(), "", errors.New("the test keeps its Sandboxes"))
		})
	}
}

func projectLabels(pairs ...string) map[string]string {
	labels := map[string]string{labelProject: testProject}
	for i := 0; i+1 < len(pairs); i += 2 {
		labels[pairs[i]] = pairs[i+1]
	}
	return labels
}

// issuePodSpec is the spec of a pod started for issue: its workspace-init provisions the issue.
func issuePodSpec(issue string) corev1.PodSpec {
	return corev1.PodSpec{
		InitContainers: []corev1.Container{{Name: "workspace-init", Command: []string{"legion-workspace-init", "--issue", issue}}},
		Containers:     []corev1.Container{{Name: "launcher", Command: []string{"legion-launcher"}}},
	}
}

// warmPodSpec is the spec of a warm pod: its launcher waits in the pool, and no workspace-init
// names an issue.
func warmPodSpec() corev1.PodSpec {
	return corev1.PodSpec{Containers: []corev1.Container{{Name: "launcher", Command: []string{"legion-launcher", "--pool"}}}}
}

func plainPodSpec() corev1.PodSpec {
	return corev1.PodSpec{Containers: []corev1.Container{{Name: "launcher", Command: []string{"legion-launcher"}}}}
}

func callerPod(name, uid, sandboxUID string, labels map[string]string, spec corev1.PodSpec) *corev1.Pod {
	pod := podObject(name, uid, sandboxUID, labels, corev1.PodStatus{Phase: corev1.PodRunning})
	pod.Spec.InitContainers, pod.Spec.Containers = spec.InitContainers, spec.Containers
	return pod
}

type callerEvents struct {
	mu     sync.Mutex
	events []runtime.CallerEvent
}

func (c *callerEvents) note(e runtime.CallerEvent) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = append(c.events, e)
}

func (c *callerEvents) all() []runtime.CallerEvent {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.events)
}

func (c *callerEvents) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.events = nil
}

func (g *rig) watchCallers() *callerEvents {
	events := &callerEvents{}
	g.r.WatchCallers(events.note)
	return events
}

func (g *rig) awaitCallerEvent(events *callerEvents, what string, want runtime.CallerEvent) {
	g.t.Helper()
	g.eventually(what, func() bool { return slices.Contains(events.all(), want) })
}

func (g *rig) awaitCallersInStep() {
	g.t.Helper()
	g.eventually("the runtime's Sandbox and pod stores are in step", func() bool { return g.r.callersInStep() == nil })
}

func (g *rig) callerAtPlace(place string) (runtime.Caller, bool) {
	g.t.Helper()
	c, running, err := g.r.CallerAt(g.ctx, place)
	if err != nil {
		g.t.Fatalf("CallerAt(%s): %v", place, err)
	}
	return c, running
}

// setSandboxIssue writes issue as the Sandbox's issue label, as an adoption or a relabel does, and
// waits until the runtime's store holds it.
func (g *rig) setSandboxIssue(name, issue string) {
	g.t.Helper()
	s := g.sandbox(name)
	s.Labels = maps.Clone(s.Labels)
	s.Labels[labelIssue] = issue
	u, err := encodeSandbox(*s)
	if err != nil {
		g.t.Fatal(err)
	}
	if err := g.dyn.Tracker().Update(sandboxGVR, u, testNamespace); err != nil {
		g.t.Fatal(err)
	}
	g.eventually("the store holds Sandbox "+name+" labelled "+issue, func() bool {
		stored, err := g.r.storedSandbox(name)
		return err == nil && stored != nil && stored.Labels[labelIssue] == issue
	})
}

// setPodIssue writes issue as the pod's issue label, as a warm pod's adoption does, and waits until
// the runtime's store holds it.
func (g *rig) setPodIssue(name, issue string) {
	g.t.Helper()
	g.update(g.pod(name), func(p *corev1.Pod) { p.Labels[labelIssue] = issue })
	g.eventually("the store holds pod "+name+" labelled "+issue, func() bool {
		stored := g.r.storedPod(name)
		return stored != nil && stored.Labels[labelIssue] == issue
	})
}

func byPlace(callers []runtime.Caller) []runtime.Caller {
	sorted := slices.Clone(callers)
	slices.SortFunc(sorted, func(a, b runtime.Caller) int { return cmp.Compare(a.Place, b.Place) })
	return sorted
}

func TestTheCallersAreIssuePodsTheControllerAndAdoptedWarmPodsOnly(t *testing.T) {
	controller := SandboxName(claim.ControllerToken(testProject))
	finished := callerPod("issue-done", "pod-done", "sb-done", projectLabels(labelIssue, "LEGION-207"), issuePodSpec("LEGION-207"))
	finished.Status.Phase = corev1.PodSucceeded
	g := newRig(t, []k8sruntime.Object{
		// An issue pod: a caller of the issue its workspace-init provisions.
		sandboxObject(t, "issue-a", "sb-a", modeRunning, projectLabels(labelIssue, "LEGION-201")),
		callerPod("issue-a", "pod-a", "sb-a", projectLabels(labelIssue, "LEGION-201"), issuePodSpec("LEGION-201")),
		// The controller's pod.
		sandboxObject(t, controller, "sb-ctl", modeRunning, projectLabels()),
		callerPod(controller, "pod-ctl", "sb-ctl", projectLabels(), plainPodSpec()),
		// A warm pod an issue adopted: the adoption labels its Sandbox and its pod with the issue.
		sandboxObject(t, "pool-adopted", "sb-w", modeRunning, projectLabels(labelPool, poolGuest, labelIssue, "LEGION-211")),
		callerPod("pool-adopted", "pod-w", "sb-w", projectLabels(labelPool, poolGuest, labelIssue, "LEGION-211"), warmPodSpec()),

		// No other is a caller. A probe and a repository cache, whose pods are shaped as issue pods:
		sandboxObject(t, "probe", "sb-probe", modeRunning, projectLabels(labelProbe, "true")),
		callerPod("probe", "pod-probe", "sb-probe", projectLabels(), issuePodSpec("LEGION-202")),
		sandboxObject(t, "cache", "sb-cache", modeRunning, projectLabels(labelCache, "true")),
		callerPod("cache", "pod-cache", "sb-cache", projectLabels(), issuePodSpec("LEGION-203")),
		// a warm pod no issue adopted;
		sandboxObject(t, "pool-waiting", "sb-u", modeRunning, projectLabels(labelPool, poolGuest)),
		callerPod("pool-waiting", "pod-u", "sb-u", projectLabels(labelPool, poolGuest), warmPodSpec()),
		// a warm pod whose own label names an issue that no adoption binds to its Sandbox;
		sandboxObject(t, "pool-unbound", "sb-x", modeRunning, projectLabels(labelPool, poolGuest)),
		callerPod("pool-unbound", "pod-x", "sb-x", projectLabels(labelPool, poolGuest, labelIssue, "LEGION-204"), warmPodSpec()),
		// another project's issue pod;
		sandboxObject(t, "other-issue", "sb-o", modeRunning, map[string]string{labelProject: "other", labelIssue: "LEGION-205"}),
		callerPod("other-issue", "pod-o", "sb-o", map[string]string{labelProject: "other", labelIssue: "LEGION-205"}, issuePodSpec("LEGION-205")),
		// a pod an older Sandbox of the same name controls;
		sandboxObject(t, "issue-old", "sb-new", modeRunning, projectLabels(labelIssue, "LEGION-206")),
		callerPod("issue-old", "pod-old", "sb-older", projectLabels(labelIssue, "LEGION-206"), issuePodSpec("LEGION-206")),
		// and a pod that finished.
		sandboxObject(t, "issue-done", "sb-done", modeRunning, projectLabels(labelIssue, "LEGION-207")),
		finished,
	}, withoutController(), keepingSandboxes(), withCallerIssuer())
	g.awaitCallersInStep()

	want := byPlace([]runtime.Caller{
		{CallerKey: callerKeyOf("pod-a"), Place: "issue-a", Issue: "LEGION-201"},
		{CallerKey: callerKeyOf("pod-ctl"), Place: controller, Controller: true},
		{CallerKey: callerKeyOf("pod-w"), Place: "pool-adopted", Issue: "LEGION-211"},
	})
	callers, err := g.r.Callers(g.ctx)
	if err != nil || !slices.Equal(callers, want) {
		t.Fatalf("Callers = %+v, %v\nwant %+v", callers, err, want)
	}
	for _, c := range want {
		if got, running := g.callerAtPlace(c.Place); !running || got != c {
			t.Errorf("CallerAt(%s) = %+v, %v, want %+v", c.Place, got, running, c)
		}
	}
	for _, place := range []string{"probe", "cache", "pool-waiting", "pool-unbound", "other-issue", "issue-old", "issue-done", "no-such-sandbox"} {
		if got, running := g.callerAtPlace(place); running {
			t.Errorf("CallerAt(%s) = %+v, want no caller", place, got)
		}
	}
	// The adopted issue's place, which the gateway-class lane names, is the warm pod that runs it.
	if place, err := g.r.CallerPlace(runtime.GatewayClassTarget{Issue: "LEGION-211"}); err != nil || place != "pool-adopted" {
		t.Fatalf("CallerPlace(LEGION-211) = %q, %v, want pool-adopted", place, err)
	}
}

func TestAWarmPodBecomesACallerOnceAnIssueAdoptsIt(t *testing.T) {
	g := newRig(t, []k8sruntime.Object{
		sandboxObject(t, "pool-w", "sb-w", modeRunning, projectLabels(labelPool, poolGuest)),
		callerPod("pool-w", "pod-w", "sb-w", projectLabels(labelPool, poolGuest), warmPodSpec()),
	}, withoutController(), keepingSandboxes(), withCallerIssuer())
	events := g.watchCallers()
	g.awaitCallersInStep()
	if c, running := g.callerAtPlace("pool-w"); running {
		t.Fatalf("CallerAt(pool-w) = %+v before an adoption, want no caller", c)
	}

	// An adoption labels the warm pod's Sandbox with the issue, and then its pod.
	g.setSandboxIssue("pool-w", "LEGION-211")
	g.awaitCallerEvent(events, "the caller event of the Sandbox's adoption label", runtime.CallerEvent{Place: "pool-w"})
	if c, running := g.callerAtPlace("pool-w"); running {
		t.Fatalf("CallerAt(pool-w) = %+v while its pod names no issue, want no caller: a warm pod serves its own pod's issue", c)
	}

	events.reset()
	g.setPodIssue("pool-w", "LEGION-211")
	g.awaitCallerEvent(events, "the caller event of the pod's adoption label", runtime.CallerEvent{Place: "pool-w"})
	want := runtime.Caller{CallerKey: callerKeyOf("pod-w"), Place: "pool-w", Issue: "LEGION-211"}
	if c, running := g.callerAtPlace("pool-w"); !running || c != want {
		t.Fatalf("CallerAt(pool-w) after the adoption = %+v, %v, want %+v", c, running, want)
	}
	if callers, err := g.r.Callers(g.ctx); err != nil || !slices.Equal(callers, []runtime.Caller{want}) {
		t.Fatalf("Callers after the adoption = %+v, %v, want [%+v]", callers, err, want)
	}
}

func TestARelabelledSandboxKeepsItsPodsOwnIssue(t *testing.T) {
	g := newRig(t, []k8sruntime.Object{
		sandboxObject(t, "issue-r", "sb-r", modeRunning, projectLabels(labelIssue, "LEGION-209")),
		callerPod("issue-r", "pod-r", "sb-r", projectLabels(labelIssue, "LEGION-209"), issuePodSpec("LEGION-209")),
	}, withoutController(), withCallerIssuer())
	events := g.watchCallers()
	g.awaitCallersInStep()
	want := runtime.Caller{CallerKey: callerKeyOf("pod-r"), Place: "issue-r", Issue: "LEGION-209"}
	if c, running := g.callerAtPlace("issue-r"); !running || c != want {
		t.Fatalf("CallerAt(issue-r) = %+v, %v, want %+v", c, running, want)
	}

	// The Sandbox's label now names another issue, while the pod started for LEGION-209 runs on.
	g.setSandboxIssue("issue-r", "LEGION-208")
	g.awaitCallerEvent(events, "the caller event of the Sandbox's new issue label", runtime.CallerEvent{Place: "issue-r"})
	if c, running := g.callerAtPlace("issue-r"); !running || c != want {
		t.Fatalf("CallerAt(issue-r) after the relabel = %+v, %v, want %+v: the pod serves the issue it was started for", c, running, want)
	}
	if callers, err := g.r.Callers(g.ctx); err != nil || !slices.Equal(callers, []runtime.Caller{want}) {
		t.Fatalf("Callers after the relabel = %+v, %v, want [%+v]", callers, err, want)
	}
}

func TestCallersSkipsASandboxThatDoesNotDecodeAndSaysTheListIsIncomplete(t *testing.T) {
	g := newRig(t, []k8sruntime.Object{
		sandboxObject(t, "issue-a", "sb-a", modeRunning, projectLabels(labelIssue, "LEGION-201")),
		callerPod("issue-a", "pod-a", "sb-a", projectLabels(labelIssue, "LEGION-201"), issuePodSpec("LEGION-201")),
	}, withoutController(), withCallerIssuer())
	g.awaitCallersInStep()
	want := []runtime.Caller{{CallerKey: callerKeyOf("pod-a"), Place: "issue-a", Issue: "LEGION-201"}}
	if callers, err := g.r.Callers(g.ctx); err != nil || !slices.Equal(callers, want) {
		t.Fatalf("Callers = %+v, %v before any Sandbox fails to decode, want %+v and no error", callers, err, want)
	}

	bad := sandboxObject(t, "issue-undecodable", "sb-bad", modeRunning, projectLabels(labelIssue, "LEGION-202"))
	if err := unstructured.SetNestedField(bad.Object, int64(7), "spec", "operatingMode"); err != nil {
		t.Fatal(err)
	}
	if _, err := decodeSandbox(bad); err == nil {
		t.Fatal("the fixture's Sandbox decodes; the test needs one that does not")
	}
	if err := g.dyn.Tracker().Create(sandboxGVR, bad, testNamespace); err != nil {
		t.Fatal(err)
	}
	g.eventually("the store holds the Sandbox that does not decode", func() bool {
		_, held, err := g.r.sandboxes.GetStore().GetByKey(testNamespace + "/issue-undecodable")
		return err == nil && held
	})
	callers, err := g.r.Callers(g.ctx)
	if !errors.Is(err, runtime.ErrCallersIncomplete) || !strings.Contains(err.Error(), "issue-undecodable") {
		t.Fatalf("Callers error = %v, want one that wraps runtime.ErrCallersIncomplete and names issue-undecodable", err)
	}
	if !slices.Equal(callers, want) {
		t.Fatalf("Callers = %+v beside the Sandbox that does not decode, want the others' callers %+v", callers, want)
	}
}

func TestTheCallerWatchNotesEachChangeThatCanStartReplaceOrEndACaller(t *testing.T) {
	r := &Runtime{callerIssuer: testCallerIssuer}
	events := &callerEvents{}
	r.WatchCallers(events.note)

	running := callerPod("p", "pod-1", "sb-1", projectLabels(labelIssue, "LEGION-201"), issuePodSpec("LEGION-201"))
	ready := running.DeepCopy()
	ready.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	replaced := running.DeepCopy()
	replaced.UID = "pod-2"
	finished := running.DeepCopy()
	finished.Status.Phase = corev1.PodSucceeded
	finishedLater := finished.DeepCopy()
	finishedLater.Status.Message = "a later status write"
	recontrolled := running.DeepCopy()
	recontrolled.OwnerReferences[0].UID = "sb-2"
	warm := callerPod("p", "pod-1", "sb-1", projectLabels(labelPool, poolGuest), warmPodSpec())
	adopted := warm.DeepCopy()
	adopted.Labels[labelIssue] = "LEGION-211"

	sb := sandboxObject(t, "p", "sb-1", modeRunning, projectLabels(labelIssue, "LEGION-201"))
	sbLater := sb.DeepCopy()
	sbLater.SetResourceVersion("2")
	sbRelabelled := sb.DeepCopy()
	sbRelabelled.SetLabels(projectLabels(labelIssue, "LEGION-208"))
	sbReplaced := sb.DeepCopy()
	sbReplaced.SetUID("sb-2")

	noted := runtime.CallerEvent{Place: "p"}
	ended := func(uid string) runtime.CallerEvent { return runtime.CallerEvent{Place: "p", Ended: callerKeyOf(uid)} }
	for _, tc := range []struct {
		name   string
		change func()
		want   []runtime.CallerEvent
	}{
		{"a pod added", func() { r.podCallerChange(nil, running, false) }, []runtime.CallerEvent{noted}},
		{"a status change of a running pod", func() { r.podCallerChange(running, ready, false) }, nil},
		{"a pod replaced by one of another UID", func() { r.podCallerChange(running, replaced, false) }, []runtime.CallerEvent{ended("pod-1")}},
		{"a pod that finished", func() { r.podCallerChange(running, finished, false) }, []runtime.CallerEvent{ended("pod-1")}},
		{"a finished pod written again", func() { r.podCallerChange(finished, finishedLater, false) }, nil},
		{"a pod given another controller", func() { r.podCallerChange(running, recontrolled, false) }, []runtime.CallerEvent{noted}},
		{"a warm pod's adoption label", func() { r.podCallerChange(warm, adopted, false) }, []runtime.CallerEvent{noted}},
		{"a pod deleted", func() { r.podCallerChange(nil, running, true) }, []runtime.CallerEvent{ended("pod-1")}},
		{"a pod delete the watch reported late", func() {
			r.podCallerChange(nil, cache.DeletedFinalStateUnknown{Key: testNamespace + "/p", Obj: running}, true)
		}, []runtime.CallerEvent{ended("pod-1")}},
		{"a Sandbox added", func() { r.sandboxCallerChange(nil, sb) }, []runtime.CallerEvent{noted}},
		{"a Sandbox change that keeps its UID and issue label", func() { r.sandboxCallerChange(sb, sbLater) }, nil},
		{"a Sandbox given another issue label", func() { r.sandboxCallerChange(sb, sbRelabelled) }, []runtime.CallerEvent{noted}},
		{"a Sandbox replaced by one of another UID", func() { r.sandboxCallerChange(sb, sbReplaced) }, []runtime.CallerEvent{noted}},
		{"a Sandbox delete the watch reported late", func() {
			r.sandboxCallerChange(nil, cache.DeletedFinalStateUnknown{Key: testNamespace + "/p", Obj: sb})
		}, []runtime.CallerEvent{noted}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			events.reset()
			tc.change()
			if got := events.all(); !slices.Equal(got, tc.want) {
				t.Fatalf("events = %+v, want %+v", got, tc.want)
			}
		})
	}

	r.WatchCallers(nil)
	events.reset()
	r.podCallerChange(nil, running, true)
	r.sandboxCallerChange(nil, sb)
	if got := events.all(); len(got) != 0 {
		t.Fatalf("events = %+v with the watch removed, want none", got)
	}
}
