package sandbox

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/tools/cache"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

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

func issuePodSpec(issue string) corev1.PodSpec {
	return corev1.PodSpec{
		InitContainers: []corev1.Container{{Name: "workspace-init", Command: []string{"legion-workspace-init", "--issue", issue}}},
		Containers:     []corev1.Container{{Name: "launcher", Command: []string{"legion-launcher"}}},
	}
}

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

type wakes struct{ n atomic.Int64 }

func (w *wakes) wake()        { w.n.Add(1) }
func (w *wakes) count() int64 { return w.n.Load() }

func (g *rig) watchCallers() *wakes {
	w := &wakes{}
	g.r.WatchCallers(w.wake)
	return w
}

func (g *rig) awaitWake(w *wakes, before int64, what string) {
	g.t.Helper()
	g.eventually(what, func() bool { return w.count() > before })
}

func (g *rig) awaitCallersInStep() {
	g.t.Helper()
	g.eventually("the runtime's Sandbox and pod stores are in step", func() bool { return g.r.callersInStep() == nil })
}

func (g *rig) callers() []runtime.Caller {
	g.t.Helper()
	callers, err := g.r.Callers(g.ctx)
	if err != nil {
		g.t.Fatalf("Callers: %v", err)
	}
	return callers
}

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

func (g *rig) setPodIssue(name, issue string) {
	g.t.Helper()
	g.update(g.pod(name), func(p *corev1.Pod) { p.Labels[labelIssue] = issue })
	g.eventually("the store holds pod "+name+" labelled "+issue, func() bool {
		stored := g.r.storedPod(name)
		return stored != nil && stored.Labels[labelIssue] == issue
	})
}

func TestTheCallersAreIssuePodsTheControllerAndAdoptedWarmPodsOnly(t *testing.T) {
	controller := SandboxName(claim.ControllerToken(testProject))
	finished := callerPod("issue-done", "pod-done", "sb-done", projectLabels(labelIssue, "LEGION-207"), issuePodSpec("LEGION-207"))
	finished.Status.Phase = corev1.PodSucceeded
	g := newRig(t, []k8sruntime.Object{
		sandboxObject(t, "issue-a", "sb-a", modeRunning, projectLabels(labelIssue, "LEGION-201")),
		callerPod("issue-a", "pod-a", "sb-a", projectLabels(labelIssue, "LEGION-201"), issuePodSpec("LEGION-201")),
		sandboxObject(t, controller, "sb-ctl", modeRunning, projectLabels()),
		callerPod(controller, "pod-ctl", "sb-ctl", projectLabels(), plainPodSpec()),
		sandboxObject(t, "pool-adopted", "sb-w", modeRunning, projectLabels(labelPool, poolGuest, labelIssue, "LEGION-211")),
		callerPod("pool-adopted", "pod-w", "sb-w", projectLabels(labelPool, poolGuest, labelIssue, "LEGION-211"), warmPodSpec()),

		sandboxObject(t, "probe", "sb-probe", modeRunning, projectLabels(labelProbe, "true")),
		callerPod("probe", "pod-probe", "sb-probe", projectLabels(), issuePodSpec("LEGION-202")),
		sandboxObject(t, "cache", "sb-cache", modeRunning, projectLabels(labelCache, "true")),
		callerPod("cache", "pod-cache", "sb-cache", projectLabels(), issuePodSpec("LEGION-203")),
		sandboxObject(t, "pool-waiting", "sb-u", modeRunning, projectLabels(labelPool, poolGuest)),
		callerPod("pool-waiting", "pod-u", "sb-u", projectLabels(labelPool, poolGuest), warmPodSpec()),
		sandboxObject(t, "pool-unbound", "sb-x", modeRunning, projectLabels(labelPool, poolGuest)),
		callerPod("pool-unbound", "pod-x", "sb-x", projectLabels(labelPool, poolGuest, labelIssue, "LEGION-204"), warmPodSpec()),
		sandboxObject(t, "other-issue", "sb-o", modeRunning, map[string]string{labelProject: "other", labelIssue: "LEGION-205"}),
		callerPod("other-issue", "pod-o", "sb-o", map[string]string{labelProject: "other", labelIssue: "LEGION-205"}, issuePodSpec("LEGION-205")),
		sandboxObject(t, "issue-old", "sb-new", modeRunning, projectLabels(labelIssue, "LEGION-206")),
		callerPod("issue-old", "pod-old", "sb-older", projectLabels(labelIssue, "LEGION-206"), issuePodSpec("LEGION-206")),
		sandboxObject(t, "issue-done", "sb-done", modeRunning, projectLabels(labelIssue, "LEGION-207")),
		finished,
	}, withoutController(), keepingSandboxes())
	g.awaitCallersInStep()

	want := []runtime.Caller{
		{UID: "pod-a", Issue: "LEGION-201"},
		{UID: "pod-ctl", Controller: true},
		{UID: "pod-w", Issue: "LEGION-211"},
	}
	if callers := g.callers(); !slices.Equal(callers, want) {
		t.Fatalf("Callers = %+v\nwant %+v", callers, want)
	}
}

func TestAWarmPodBecomesACallerOnceAnIssueAdoptsIt(t *testing.T) {
	g := newRig(t, []k8sruntime.Object{
		sandboxObject(t, "pool-w", "sb-w", modeRunning, projectLabels(labelPool, poolGuest)),
		callerPod("pool-w", "pod-w", "sb-w", projectLabels(labelPool, poolGuest), warmPodSpec()),
	}, withoutController(), keepingSandboxes())
	w := g.watchCallers()
	g.awaitCallersInStep()
	if callers := g.callers(); len(callers) != 0 {
		t.Fatalf("Callers = %+v before an adoption, want none", callers)
	}

	before := w.count()
	g.setSandboxIssue("pool-w", "LEGION-211")
	g.awaitWake(w, before, "a wake for the Sandbox's adoption label")
	if callers := g.callers(); len(callers) != 0 {
		t.Fatalf("Callers = %+v while the warm pod's own label names no issue, want none: a warm pod serves its own pod's issue", callers)
	}

	before = w.count()
	g.setPodIssue("pool-w", "LEGION-211")
	g.awaitWake(w, before, "a wake for the pod's adoption label")
	want := []runtime.Caller{{UID: "pod-w", Issue: "LEGION-211"}}
	if callers := g.callers(); !slices.Equal(callers, want) {
		t.Fatalf("Callers after the adoption = %+v, want %+v", callers, want)
	}
}

func TestARelabelledSandboxKeepsItsPodsOwnIssue(t *testing.T) {
	g := newRig(t, []k8sruntime.Object{
		sandboxObject(t, "issue-r", "sb-r", modeRunning, projectLabels(labelIssue, "LEGION-209")),
		callerPod("issue-r", "pod-r", "sb-r", projectLabels(labelIssue, "LEGION-209"), issuePodSpec("LEGION-209")),
	}, withoutController())
	w := g.watchCallers()
	g.awaitCallersInStep()
	want := []runtime.Caller{{UID: "pod-r", Issue: "LEGION-209"}}
	if callers := g.callers(); !slices.Equal(callers, want) {
		t.Fatalf("Callers = %+v, want %+v", callers, want)
	}

	before := w.count()
	g.setSandboxIssue("issue-r", "LEGION-208")
	g.awaitWake(w, before, "a wake for the Sandbox's new issue label")
	if callers := g.callers(); !slices.Equal(callers, want) {
		t.Fatalf("Callers after the relabel = %+v, want %+v: the pod serves the issue it was started for", callers, want)
	}
}

func TestCallersSkipsASandboxThatDoesNotDecodeAndSaysTheListIsIncomplete(t *testing.T) {
	g := newRig(t, []k8sruntime.Object{
		sandboxObject(t, "issue-a", "sb-a", modeRunning, projectLabels(labelIssue, "LEGION-201")),
		callerPod("issue-a", "pod-a", "sb-a", projectLabels(labelIssue, "LEGION-201"), issuePodSpec("LEGION-201")),
	}, withoutController())
	g.awaitCallersInStep()
	want := []runtime.Caller{{UID: "pod-a", Issue: "LEGION-201"}}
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

func TestTheCallerWatchWakesOnEachChangeThatCanStartReplaceOrEndACaller(t *testing.T) {
	r := &Runtime{}
	w := &wakes{}
	r.WatchCallers(w.wake)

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
	relabelled := running.DeepCopy()
	relabelled.Labels[labelIssue] = "LEGION-208"
	warm := callerPod("p", "pod-1", "sb-1", projectLabels(labelPool, poolGuest), warmPodSpec())
	adopted := warm.DeepCopy()
	adopted.Labels[labelIssue] = "LEGION-211"

	sb := sandboxObject(t, "p", "sb-1", modeRunning, projectLabels(labelIssue, "LEGION-201"))
	sbLater := sb.DeepCopy()
	sbLater.SetResourceVersion("2")
	if err := unstructured.SetNestedField(sbLater.Object, "a later status write", "status", "message"); err != nil {
		t.Fatal(err)
	}
	sbRelabelled := sb.DeepCopy()
	sbRelabelled.SetLabels(projectLabels(labelIssue, "LEGION-208"))
	sbReplaced := sb.DeepCopy()
	sbReplaced.SetUID("sb-2")

	for _, tc := range []struct {
		name   string
		change func()
		want   int64
	}{
		{"a pod added", func() { r.podCallerChange(nil, running, false) }, 1},
		{"a status change of a running pod", func() { r.podCallerChange(running, ready, false) }, 0},
		{"a pod replaced by one of another UID", func() { r.podCallerChange(running, replaced, false) }, 1},
		{"a pod that finished", func() { r.podCallerChange(running, finished, false) }, 1},
		{"a finished pod written again", func() { r.podCallerChange(finished, finishedLater, false) }, 0},
		{"a pod given another controller", func() { r.podCallerChange(running, recontrolled, false) }, 1},
		{"a pod given another issue label", func() { r.podCallerChange(running, relabelled, false) }, 1},
		{"a warm pod's adoption label", func() { r.podCallerChange(warm, adopted, false) }, 1},
		{"a pod deleted", func() { r.podCallerChange(nil, running, true) }, 1},
		{"a pod delete the watch reported late", func() {
			r.podCallerChange(nil, cache.DeletedFinalStateUnknown{Key: testNamespace + "/p", Obj: running}, true)
		}, 1},
		{"a Sandbox added", func() { r.sandboxCallerChange(nil, sb) }, 1},
		{"a status change of a Sandbox that keeps its UID and issue label", func() { r.sandboxCallerChange(sb, sbLater) }, 0},
		{"a Sandbox given another issue label", func() { r.sandboxCallerChange(sb, sbRelabelled) }, 1},
		{"a Sandbox replaced by one of another UID", func() { r.sandboxCallerChange(sb, sbReplaced) }, 1},
		{"a Sandbox deleted", func() { r.sandboxCallerChange(nil, sb) }, 1},
		{"a Sandbox delete the watch reported late", func() {
			r.sandboxCallerChange(nil, cache.DeletedFinalStateUnknown{Key: testNamespace + "/p", Obj: sb})
		}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := w.count()
			tc.change()
			if got := w.count() - before; got != tc.want {
				t.Fatalf("the change woke the watch %d times, want %d", got, tc.want)
			}
		})
	}

	later := &wakes{}
	r.WatchCallers(later.wake)
	before := w.count()
	r.podCallerChange(nil, running, true)
	if w.count() != before || later.count() != 1 {
		t.Fatalf("after a second WatchCallers the first wake ran %d more times and the second %d, want 0 and 1", w.count()-before, later.count())
	}

	r.WatchCallers(nil)
	r.podCallerChange(nil, running, true)
	r.sandboxCallerChange(nil, sb)
	if w.count() != before || later.count() != 1 {
		t.Fatalf("with the watch removed the wakes ran %d and %d more times, want none", w.count()-before, later.count()-1)
	}
}
