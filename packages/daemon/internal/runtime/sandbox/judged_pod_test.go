package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	kubefake "k8s.io/client-go/kubernetes/fake"
	corev1client "k8s.io/client-go/kubernetes/typed/core/v1"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type gatedRequest struct {
	verb, resource, subresource, name, patch string
	eviction                                 *policyv1.Eviction
}

func (q gatedRequest) String() string {
	s := q.verb + " " + q.resource
	if q.subresource != "" {
		s += "/" + q.subresource
	}
	return s + " " + q.name
}

func endsAPod(q gatedRequest) bool {
	switch {
	case q.resource == "pods" && q.subresource == "eviction":
		return true
	case q.resource == "sandboxes" && q.verb == "delete":
		return true
	case q.resource == "sandboxes" && q.verb == "patch":
		return modePatchedBody(q.patch, modeSuspended)
	}
	return false
}

func suspensionOf(name string) func(gatedRequest) bool {
	return func(q gatedRequest) bool {
		return q.name == name && q.resource == "sandboxes" && q.verb == "patch" && modePatchedBody(q.patch, modeSuspended)
	}
}

type requestGates struct {
	mu      sync.Mutex
	before  []func(gatedRequest) error
	after   []func(gatedRequest, error)
	answer  []func(gatedRequest, error) error
	rewrite func(gatedRequest) (string, bool)
}

func (g *requestGates) onRewrite(step func(gatedRequest) (string, bool)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.rewrite = step
}

func (g *requestGates) rewritten(q gatedRequest, body []byte) []byte {
	g.mu.Lock()
	step := g.rewrite
	g.mu.Unlock()
	if step == nil {
		return body
	}
	if replaced, ok := step(q); ok {
		return []byte(replaced)
	}
	return body
}

func (g *requestGates) onBefore(step func(gatedRequest) error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.before = append(g.before, step)
}

func (g *requestGates) onAfter(step func(gatedRequest, error)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.after = append(g.after, step)
}

func (g *requestGates) onAnswer(step func(gatedRequest, error) error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.answer = append(g.answer, step)
}

func (g *requestGates) send(q gatedRequest, send func() error) error {
	g.mu.Lock()
	before, after, answer := slices.Clone(g.before), slices.Clone(g.after), slices.Clone(g.answer)
	g.mu.Unlock()
	for _, step := range before {
		if err := step(q); err != nil {
			return err
		}
	}
	err := send()
	for _, step := range after {
		step(q, err)
	}
	for _, step := range answer {
		err = step(q, err)
	}
	return err
}

func withRequestGates(gates *requestGates) rigOption {
	return func(g *rig, _ *Options) {
		g.wrapKube = func(k kubernetes.Interface) kubernetes.Interface { return gatedKube{k, gates} }
		g.wrapDynamic = func(d dynamic.Interface) dynamic.Interface { return gatedDynamic{d, gates} }
	}
}

type gatedKube struct {
	kubernetes.Interface
	gates *requestGates
}

func (k gatedKube) CoreV1() corev1client.CoreV1Interface {
	return gatedCore{k.Interface.CoreV1(), k.gates}
}

type gatedCore struct {
	corev1client.CoreV1Interface
	gates *requestGates
}

func (c gatedCore) Pods(namespace string) corev1client.PodInterface {
	return gatedPods{c.CoreV1Interface.Pods(namespace), c.gates}
}

type gatedPods struct {
	corev1client.PodInterface
	gates *requestGates
}

func (p gatedPods) Get(ctx context.Context, name string, opts metav1.GetOptions) (*corev1.Pod, error) {
	var pod *corev1.Pod
	err := p.gates.send(gatedRequest{verb: "get", resource: "pods", name: name}, func() (err error) {
		pod, err = p.PodInterface.Get(ctx, name, opts)
		return err
	})
	return pod, err
}

func (p gatedPods) EvictV1(ctx context.Context, eviction *policyv1.Eviction) error {
	q := gatedRequest{verb: "create", resource: "pods", subresource: "eviction", name: eviction.Name, eviction: eviction}
	return p.gates.send(q, func() error {
		return p.PodInterface.EvictV1(ctx, eviction)
	})
}

type gatedDynamic struct {
	dynamic.Interface
	gates *requestGates
}

func (d gatedDynamic) Resource(gvr schema.GroupVersionResource) dynamic.NamespaceableResourceInterface {
	if gvr != sandboxGVR {
		return d.Interface.Resource(gvr)
	}
	return gatedSandboxResource{d.Interface.Resource(gvr), d.gates}
}

type gatedSandboxResource struct {
	dynamic.NamespaceableResourceInterface
	gates *requestGates
}

func (r gatedSandboxResource) Namespace(namespace string) dynamic.ResourceInterface {
	return gatedSandboxes{r.NamespaceableResourceInterface.Namespace(namespace), r.gates}
}

type gatedSandboxes struct {
	dynamic.ResourceInterface
	gates *requestGates
}

func (s gatedSandboxes) Patch(ctx context.Context, name string, pt types.PatchType, data []byte, opts metav1.PatchOptions,
	subresources ...string) (*unstructured.Unstructured, error) {
	var patched *unstructured.Unstructured
	q := gatedRequest{verb: "patch", resource: "sandboxes", name: name, patch: string(data)}
	err := s.gates.send(q, func() (err error) {
		patched, err = s.ResourceInterface.Patch(ctx, name, pt, s.gates.rewritten(q, data), opts, subresources...)
		return err
	})
	return patched, err
}

func (s gatedSandboxes) Delete(ctx context.Context, name string, opts metav1.DeleteOptions, subresources ...string) error {
	return s.gates.send(gatedRequest{verb: "delete", resource: "sandboxes", name: name}, func() error {
		return s.ResourceInterface.Delete(ctx, name, opts, subresources...)
	})
}

func unbindLaunchers(g *rig, name string) {
	g.t.Helper()
	editSecret(g, roleSecretName(name, claim.RoleController), func(s *corev1.Secret) {
		if s.Annotations == nil {
			s.Annotations = map[string]string{}
		}
		s.Annotations[launcherPodUIDAnnotation] = "uid-another-pod"
	})
}

func replacePod(g *rig, name string) types.UID {
	g.setHold(true)
	defer g.setHold(false)
	if err := g.kube.Tracker().Delete(podsGVR, testNamespace, name); err != nil && !apierrors.IsNotFound(err) {
		g.t.Errorf("delete pod %s: %v", name, err)
		return ""
	}
	s := g.sandbox(name)
	if s == nil {
		g.t.Errorf("no Sandbox %s to make a pod in", name)
		return ""
	}
	g.createPod(s)
	if pod := g.pod(name); pod != nil {
		return pod.UID
	}
	g.t.Errorf("no pod stands in place of the pod of %s", name)
	return ""
}

func podInPlaceOf(g *rig, name string, gone types.UID) types.UID {
	var made types.UID
	testwait.Holds(gapWait, testwait.Poll, func() bool {
		pod := g.pod(name)
		if pod == nil || pod.UID == gone || pod.DeletionTimestamp != nil {
			return false
		}
		made = pod.UID
		return true
	})
	return made
}

func podText(pod *corev1.Pod) string {
	if pod == nil {
		return "no pod"
	}
	text := "pod " + string(pod.UID)
	if pod.DeletionTimestamp != nil {
		text += " (ending)"
	}
	return text
}

func writesToSandboxes(g *rig) []action {
	var wrote []action
	for _, w := range g.writes() {
		if w.resource == "sandboxes" {
			wrote = append(wrote, w)
		}
	}
	return wrote
}

func evictionsSince(g *rig, from int) []types.UID {
	var named []types.UID
	for _, a := range g.requests()[from:] {
		if a.verb != "create" || a.resource != "pods" || a.subresource != "eviction" {
			continue
		}
		eviction, _ := a.object.(*policyv1.Eviction)
		if eviction == nil || eviction.DeleteOptions == nil || eviction.DeleteOptions.Preconditions == nil || eviction.DeleteOptions.Preconditions.UID == nil {
			named = append(named, "")
			continue
		}
		named = append(named, *eviction.DeleteOptions.Preconditions.UID)
	}
	return named
}

func suspensionsOf(g *rig, name string) []map[string]string {
	var sent []map[string]string
	for _, w := range g.writes() {
		if w.resource != "sandboxes" || w.verb != "patch" || w.name != name || !modePatchedBody(w.patch, modeSuspended) {
			continue
		}
		var patch struct {
			Metadata struct {
				Annotations map[string]*string `json:"annotations"`
			} `json:"metadata"`
		}
		_ = json.Unmarshal([]byte(w.patch), &patch)
		annotations := map[string]string{}
		for key, value := range patch.Metadata.Annotations {
			if value != nil {
				annotations[key] = *value
			}
		}
		sent = append(sent, annotations)
	}
	return sent
}

func controllerTry(spec runtime.SpawnSpec, generation uint64) runtime.SpawnSpec {
	next := nextGeneration(spec, generation)
	next.ResumeSessionFile = controllerSession
	return next
}

func removeControllerPod(g *rig, name string) {
	g.t.Helper()
	g.setHold(true)
	if err := g.kube.Tracker().Delete(podsGVR, testNamespace, name); err != nil {
		g.t.Fatal(err)
	}
	g.eventually("the pod store to hold no pod of "+name, func() bool { return g.r.storedPod(name) == nil })
}

func heldPodAdds(name string, armed *atomic.Bool, release <-chan struct{}) rigOption {
	return withHeldPodEvents(release, func(event watch.Event) bool {
		pod, ok := event.Object.(*corev1.Pod)
		return ok && armed.Load() && event.Type == watch.Added && pod.Name == name
	})
}

func releasedOnFound(t *testing.T, gates *requestGates, name string, listening *atomic.Bool) (release <-chan struct{}) {
	t.Helper()
	held := make(chan struct{})
	var once sync.Once
	let := func() { once.Do(func() { close(held) }) }
	t.Cleanup(let)
	gates.onAfter(func(q gatedRequest, err error) {
		if listening.Load() && q.name == name && (q.resource == "pods" && q.verb == "get" && err == nil || endsAPod(q)) {
			let()
		}
	})
	return held
}

func releaseOnce(t *testing.T) (release <-chan struct{}, let func()) {
	held := make(chan struct{})
	var once sync.Once
	let = func() { once.Do(func() { close(held) }) }
	t.Cleanup(let)
	return held, let
}

func recordedGenerations(s *sandbox) []uint64 {
	var generations []uint64
	for key, value := range s.Annotations {
		if !strings.HasPrefix(key, addressesAnnotation("")) {
			continue
		}
		var record addressRecord
		if json.Unmarshal([]byte(value), &record) == nil {
			generations = append(generations, record.Generation)
		}
	}
	slices.Sort(generations)
	return generations
}

func recordLaunchOf(g *rig, name string, role claim.Role, generation uint64) {
	object, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, name)
	if err != nil {
		g.t.Errorf("read Sandbox %s: %v", name, err)
		return
	}
	record, err := json.Marshal(addressRecord{Generation: generation})
	if err != nil {
		g.t.Errorf("encode the record of generation %d: %v", generation, err)
		return
	}
	launched := object.(*unstructured.Unstructured).DeepCopy()
	annotations := launched.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[addressesAnnotation(role)] = string(record)
	launched.SetAnnotations(annotations)
	launched.SetResourceVersion(nextRigVersion())
	if err := g.dyn.Tracker().Update(sandboxGVR, launched, testNamespace); err != nil {
		g.t.Errorf("record generation %d of %s on Sandbox %s: %v", generation, role, name, err)
	}
}

func startsOf(g *rig, token claim.Token, generation uint64) int {
	started := 0
	for _, frame := range g.sent(token) {
		if start, ok := frame.(shimwire.LauncherStart); ok && start.Generation == generation {
			started++
		}
	}
	return started
}

func TestTheRigRefusesTheStalePreconditionsOfAJudgedEnd(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withFencedSandboxWrites())
	loc := g.spawn(controllerSpec(t))
	name, judged := loc.Sandbox.Name, types.UID(loc.Sandbox.PodUID)
	placed := replacePod(g, name)
	if placed == "" || placed == judged {
		t.Fatalf("the pod in place of %s is %q, so this control proves nothing", judged, placed)
	}
	evict := func(pods corev1client.PodInterface) error {
		return pods.EvictV1(g.ctx, &policyv1.Eviction{
			ObjectMeta:    metav1.ObjectMeta{Name: name, Namespace: testNamespace},
			DeleteOptions: &metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &judged}},
		})
	}
	bare := kubefake.NewClientset(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace, UID: placed}})
	if err := evict(bare.CoreV1().Pods(testNamespace)); err != nil {
		t.Fatalf("the bare fake clientset refused the eviction of %s where pod %s stands (%v), so this control no longer shows the rig's reactor is what refuses it",
			judged, placed, err)
	}
	if err := evict(g.kube.CoreV1().Pods(testNamespace)); !apierrors.IsConflict(err) {
		t.Fatalf("the eviction of the judged pod %s, where pod %s stands = %v, want a conflict: the rig does not refuse it as the API server does", judged, placed, err)
	}
	if pod := g.pod(name); pod == nil || pod.UID != placed || pod.DeletionTimestamp != nil {
		t.Fatalf("after the refused eviction the pod is %s, want pod %s untouched", podText(pod), placed)
	}

	s := g.sandbox(name)
	uid, read := s.UID, s.ResourceVersion
	setResourceVersion(g, name, "rv-written-since-the-read")
	fenced, err := json.Marshal(map[string]any{
		"metadata": map[string]any{"uid": string(uid), "resourceVersion": read},
		"spec":     map[string]any{"operatingMode": modeSuspended},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := bareCopyPatched(t, g, name, fenced); err != nil {
		t.Fatalf("the bare fake dynamic client refused the suspension fenced on resourceVersion %s (%v), so this control no longer shows the rig's reactor is what refuses it", read, err)
	}
	if _, err := g.dyn.Resource(sandboxGVR).Namespace(testNamespace).Patch(g.ctx, name, types.MergePatchType, fenced, metav1.PatchOptions{}); !apierrors.IsConflict(err) {
		t.Fatalf("the suspension of Sandbox %s fenced on resourceVersion %s, which it has moved past = %v, want a 409 conflict", name, read, err)
	}
	if mode := g.sandbox(name).mode(); mode != modeRunning {
		t.Fatalf("after the refused fenced suspension the Sandbox is %s, want it Running", mode)
	}
	stale := metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid, ResourceVersion: &read}}
	object, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, name)
	if err != nil {
		t.Fatal(err)
	}
	copied := object.(*unstructured.Unstructured).DeepCopy()
	copied.SetResourceVersion("")
	if err := newDynamic(t, copied).Resource(sandboxGVR).Namespace(testNamespace).Delete(g.ctx, name, stale); err != nil {
		t.Fatalf("the bare fake dynamic client refused the delete fenced on resourceVersion %s (%v), so this control no longer shows the rig's reactor is what refuses it", read, err)
	}
	if err := g.dyn.Resource(sandboxGVR).Namespace(testNamespace).Delete(g.ctx, name, stale); !apierrors.IsConflict(err) {
		t.Fatalf("the delete of Sandbox %s fenced on resourceVersion %s, which it has moved past = %v, want a conflict", name, read, err)
	}
	if after := g.sandbox(name); after == nil || after.UID != uid {
		t.Fatalf("after the refused delete the Sandbox is %+v, want %s kept", after, uid)
	}

	body, err := sandboxPatchBody("uid-another-sandbox", []jsonPatchOp{suspendedMode})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := g.dyn.Resource(sandboxGVR).Namespace(testNamespace).Patch(g.ctx, name, types.JSONPatchType, body, metav1.PatchOptions{}); err == nil {
		t.Fatal("a suspension whose uid test names another Sandbox was applied: the rig does not refuse it as the API server does")
	}
	if mode := g.sandbox(name).mode(); mode != modeRunning {
		t.Fatalf("after the refused suspension the Sandbox is %s, want it Running", mode)
	}
}

func TestAControllerWhosePodCannotBeMadeFromItsTemplateRecoversWithNoOperatorStep(t *testing.T) {
	t.Parallel()
	gates := &requestGates{}
	g := newRig(t, nil, withRequestGates(gates), withFencedSandboxWrites())
	spec := controllerSpec(t)
	loc := g.spawn(spec)
	name := loc.Sandbox.Name
	sandboxUID := g.sandbox(name).UID
	booted := secondRuntime(t, g, func(o *Options) { o.Pod.ServiceAccount = otherAccount })()
	removeControllerPod(g, name)
	if s := g.sandbox(name); serviceAccountOr(s.Spec.PodTemplate.Spec.ServiceAccountName) == otherAccount {
		t.Fatalf("the stored template already names %s, so this case proves nothing", otherAccount)
	}
	changes, err := g.dyn.Tracker().Watch(sandboxGVR, testNamespace)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		defer changes.Stop()
		for {
			object, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, name)
			if err == nil {
				account, _, _ := unstructured.NestedString(object.(*unstructured.Unstructured).Object, "spec", "podTemplate", "spec", "serviceAccountName")
				if account == otherAccount {
					g.hold.Store(false)
					return
				}
			}
			select {
			case <-g.ctx.Done():
				return
			case _, open := <-changes.ResultChan():
				if !open {
					return
				}
			}
		}
	}()
	g.clearActions()

	next, err := booted.Resume(g.ctx, &loc, controllerTry(spec, 2))
	if err != nil {
		t.Fatalf("the start of a controller whose stored template no pod can be made from: %v; want it to recover with no operator step", err)
	}
	pod := g.pod(name)
	if pod == nil || string(pod.UID) != next.Sandbox.PodUID {
		t.Fatalf("the start resumed in %s while the Sandbox's pod is %s", next.Sandbox.PodUID, podText(pod))
	}
	if account, drifted := accountDrift(pod, otherAccount); drifted {
		t.Fatalf("the pod the start made runs as %s, want %s", account, otherAccount)
	}
	if !slices.Contains(steps(t, g.writes(), name), "suspend") {
		t.Fatalf("the start wrote %v, want its Sandbox suspended before its template was written", steps(t, g.writes(), name))
	}
	if evicted := evictionsOf(g); len(evicted) > 0 {
		t.Fatalf("the start asked to evict %v, want nothing: no pod stood", evicted)
	}
	if s := g.sandbox(name); s == nil || s.UID != sandboxUID {
		t.Fatalf("the Sandbox is %+v, want %s kept", s, sandboxUID)
	}
}

type siblingRun struct {
	loc runtime.Locator
	err error
}

func locatedPod(loc runtime.Locator) string {
	if loc.Sandbox == nil {
		return ""
	}
	return loc.Sandbox.PodUID
}

type gapSeen struct {
	opened  bool
	made    types.UID
	bound   string
	hello   string
	inGap   *siblingRun
	sibling chan siblingRun
}

const gapWait = 3 * time.Second

func (w *gapSeen) open(g *rig, name string, made types.UID, prev runtime.Locator, sibling runtime.SpawnSpec) {
	if made == "" {
		return
	}
	w.made = made
	if !testwait.Holds(gapWait, testwait.Poll, func() bool {
		pod := g.r.storedPod(name)
		return pod != nil && pod.UID == made
	}) {
		return
	}
	w.opened = true
	w.bound = g.secret(roleSecretName(name, claim.RoleController)).Annotations[launcherPodUIDAnnotation]
	select {
	case w.hello = <-helloAsync(g, rigLauncherHello(g, name, string(made), claim.RoleController)):
	case <-time.After(gapWait):
		w.hello = "the hello was not answered within " + gapWait.String()
	}
	if w.hello == "" {
		g.connect(controllerToken)
	}
	w.sibling = make(chan siblingRun, 1)
	go func() {
		loc, err := g.r.Resume(g.ctx, &prev, sibling)
		w.sibling <- siblingRun{loc, err}
	}()
	select {
	case l := <-w.sibling:
		w.inGap = &l
	case <-time.After(gapWait):
	}
}

func TestAPodMadeWhileAStartEndsItsPodGetsNoLaunchBeforeTheEndLands(t *testing.T) {
	t.Parallel()
	name := SandboxName(controllerToken)
	for label, setup := range map[string]func(g *rig, judged types.UID, armed *atomic.Bool, let func()) func() types.UID{
		"a live pod whose launchers are not bound to it, replaced as the suspension leaves": func(g *rig, _ types.UID, _ *atomic.Bool, _ func()) func() types.UID {
			unbindLaunchers(g, name)
			return func() types.UID { return replacePod(g, name) }
		},
		"a pod that ended on its own, replaced as the suspension leaves": func(g *rig, _ types.UID, _ *atomic.Bool, _ func()) func() types.UID {
			g.editPod(name, "the pod store to hold the pod failed", func(p *corev1.Pod) { p.Status.Phase = corev1.PodFailed })
			return func() types.UID { return replacePod(g, name) }
		},
		"a pod the controller made since the pod store's read": func(g *rig, judged types.UID, armed *atomic.Bool, let func()) func() types.UID {
			armed.Store(true)
			if err := g.kube.Tracker().Delete(podsGVR, testNamespace, name); err != nil {
				g.t.Fatal(err)
			}
			var placed types.UID
			g.eventually("the controller to make a pod that the pod store does not hold", func() bool {
				pod := g.pod(name)
				if pod == nil || pod.UID == judged {
					return false
				}
				placed = pod.UID
				return g.r.storedPod(name) == nil
			})
			return func() types.UID {
				let()
				return placed
			}
		},
		"no pod, and one the controller makes as the suspension leaves": func(g *rig, judged types.UID, _ *atomic.Bool, _ func()) func() types.UID {
			removeControllerPod(g, name)
			return func() types.UID {
				g.setHold(false)
				return podInPlaceOf(g, name, judged)
			}
		},
	} {
		t.Run(label, func(t *testing.T) {
			t.Parallel()
			gates := &requestGates{}
			var armed atomic.Bool
			release, let := releaseOnce(t)
			g := newRig(t, nil, withRequestGates(gates), withFencedSandboxWrites(), heldPodAdds(name, &armed, release))
			spec := controllerSpec(t)
			loc := g.spawn(spec)
			judged := types.UID(loc.Sandbox.PodUID)
			made := setup(g, judged, &armed, let)
			suspension := suspensionOf(name)
			w := &gapSeen{}
			var opening sync.Once
			var answer error
			var answered atomic.Bool
			gates.onBefore(func(q gatedRequest) error {
				if suspension(q) {
					opening.Do(func() { w.open(g, name, made(), loc, controllerTry(spec, 3)) })
				}
				return nil
			})
			gates.onAfter(func(q gatedRequest, err error) {
				if suspension(q) && answered.CompareAndSwap(false, true) {
					answer = err
				}
			})
			g.clearActions()

			start, err := g.r.Resume(g.ctx, &loc, controllerTry(spec, 2))
			if !w.opened {
				t.Fatalf("the gap this case models never opened: no pod %q stood in the pod store as the start's suspension left (the start answered %v)", w.made, err)
			}
			t.Logf("judged pod %s; made in the gap: pod %s; its role Secret bound %q; its launcher's hello: %q; the sibling within the gap: %t; the start's suspension answered %v; the start: %v",
				judged, w.made, w.bound, w.hello, w.inGap != nil, answer, err)
			if w.hello == "" {
				t.Errorf("the launcher of pod %s, made while the start's suspension over pod %s was in flight, was accepted at its hello: its Secret was bound to %q, and the start did not hold the pod's turn",
					w.made, judged, w.bound)
			}
			if w.inGap != nil {
				t.Errorf("a sibling launch ended while the start's suspension over pod %s was in flight: it ran in pod %q (%v)", judged, locatedPod(w.inGap.loc), w.inGap.err)
			}
			if err != nil {
				t.Fatalf("the start: %v", err)
			}
			sibling := w.inGap
			if sibling == nil {
				l := testwait.Receive(t, "the sibling launch", w.sibling)
				sibling = &l
			}
			if sibling.err == nil && locatedPod(sibling.loc) == string(w.made) {
				t.Errorf("the sibling launch ran generation 3 in pod %s, made in the gap, which the start's suspension ended", w.made)
			}
			if answer != nil {
				t.Errorf("the start's suspension answered %v, want it applied over the pod made in the gap, which carried no launch", answer)
			}
			if pod := types.UID(start.Sandbox.PodUID); pod == judged || pod == w.made {
				t.Errorf("the start ran in pod %s, want a pod made after its suspension ended pod %s", pod, w.made)
			}
			if evicted := evictionsOf(g); len(evicted) > 0 {
				t.Errorf("the controller's starts asked to evict %v, want nothing: the controller's pod is never evicted", evicted)
			}
		})
	}
}

func TestADaemonThatStopsBeforeItsSuspensionLeavesThePodThatStandsToItsBoot(t *testing.T) {
	t.Parallel()
	for label, tc := range map[string]struct {
		judge func(g *rig, name string)
		made  func(g *rig)
	}{
		"a live pod whose launchers are not bound to it":              {judge: unbindLaunchers},
		"no pod, and one the controller makes after the daemon stops": {judge: removeControllerPod, made: func(g *rig) { g.setHold(false) }},
	} {
		t.Run(label, func(t *testing.T) {
			t.Parallel()
			gates := &requestGates{}
			g := newRig(t, nil, withRequestGates(gates), withFencedSandboxWrites())
			spec := controllerSpec(t)
			loc := g.spawn(spec)
			sandboxName, judged := loc.Sandbox.Name, types.UID(loc.Sandbox.PodUID)
			tc.judge(g, sandboxName)
			reached, stopped := make(chan struct{}), make(chan struct{})
			t.Cleanup(func() { close(stopped) })
			var stopping atomic.Bool
			suspension := suspensionOf(sandboxName)
			gates.onBefore(func(q gatedRequest) error {
				if !suspension(q) || !stopping.CompareAndSwap(false, true) {
					return nil
				}
				close(reached)
				<-stopped
				return errors.New("the daemon stopped before this request left it")
			})
			go func() { _, _ = g.r.Resume(g.ctx, &loc, controllerTry(spec, 2)) }()
			testwait.Receive(t, "the start to reach its suspension", reached)
			var stands types.UID
			if tc.made != nil {
				tc.made(g)
				stands = podInPlaceOf(g, sandboxName, judged)
			} else if pod := g.pod(sandboxName); pod != nil && pod.DeletionTimestamp == nil {
				stands = pod.UID
			}
			if stands == "" {
				t.Fatalf("no pod stands when the daemon stops before its suspension (the Sandbox's pod is %s), so this case proves nothing", podText(g.pod(sandboxName)))
			}

			from := len(g.requests())
			booted := secondRuntime(t, g, func(*Options) {})()
			g.eventually("the booted daemon's pod store to hold pod "+string(stands), func() bool {
				pod := booted.storedPod(sandboxName)
				return pod != nil && pod.UID == stands
			})
			next, err := booted.Resume(g.ctx, &loc, controllerTry(spec, 3))
			if err != nil {
				t.Fatalf("the booted daemon's start: %v", err)
			}
			if evicted := evictionsSince(g, from); len(evicted) > 0 {
				t.Fatalf("the booted daemon's start asked to evict %v, want nothing: the controller's pod is never evicted", evicted)
			}
			if pod := types.UID(next.Sandbox.PodUID); pod == judged || pod == stands {
				t.Fatalf("the booted daemon's start ran in pod %s, want a pod made after its own suspension ended pod %s", pod, stands)
			}
		})
	}
}

func TestASuspensionAStoppedDaemonLeftInFlightEndsNoPodItsBootLaunchedInto(t *testing.T) {
	t.Parallel()
	for _, failed := range []bool{false, true} {
		for _, stripped := range []bool{false, true} {
			label := "the suspension over the pod the start judged"
			if failed {
				label = "the suspension of a failed start"
			}
			if stripped {
				label = "control: " + label + ", with no resourceVersion precondition"
			}
			t.Run(label, func(t *testing.T) {
				t.Parallel()
				inFlightSuspension(t, failed, stripped)
			})
		}
	}
}

func inFlightSuspension(t *testing.T, failed, stripped bool) {
	name := SandboxName(controllerToken)
	gates := &requestGates{}
	var armed atomic.Bool
	release, let := releaseOnce(t)
	options := []rigOption{withRequestGates(gates), withFencedSandboxWrites(), heldPodAdds(name, &armed, release)}
	if failed {
		options = append(options, withTestBootTimeout())
	}
	g := newRig(t, nil, options...)
	spec := controllerSpec(t)
	loc := g.spawn(spec)
	judged := types.UID(loc.Sandbox.PodUID)
	unbindLaunchers(g, name)
	holdAt := int32(1)
	if failed {
		holdAt = 2
	}
	held, letGo, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(stopped) })
	answered := make(chan error, 1)
	var sent atomic.Int32
	var released, captured atomic.Bool
	suspension := suspensionOf(name)
	gates.onBefore(func(q gatedRequest) error {
		if !suspension(q) || released.Load() || sent.Add(1) != holdAt {
			return nil
		}
		close(held)
		<-letGo
		return nil
	})
	gates.onAfter(func(q gatedRequest, err error) {
		if !suspension(q) || !released.Load() || !captured.CompareAndSwap(false, true) {
			return
		}
		answered <- err
		<-stopped
	})
	armed.Store(failed)
	failure := make(chan error, 1)
	go func() {
		_, err := g.r.Resume(g.ctx, &loc, controllerTry(spec, 2))
		failure <- err
	}()
	testwait.Receive(t, "the start's suspension to reach the API server, which holds it", held)
	armed.Store(false)
	ended := g.pod(name)
	if ended == nil || ended.DeletionTimestamp != nil {
		t.Fatalf("the Sandbox's pod is %s while the start's suspension is held, want the live pod the suspension would end", podText(ended))
	}
	if !failed && ended.UID != judged {
		t.Fatalf("the Sandbox's pod is %s while the start's suspension over pod %s is held, want that pod", podText(ended), judged)
	}
	if err := g.kube.Tracker().Delete(podsGVR, testNamespace, name); err != nil {
		t.Fatal(err)
	}
	made := podInPlaceOf(g, name, ended.UID)
	if made == "" {
		t.Fatalf("the controller made no pod in place of pod %s, deleted while the start's suspension is held", ended.UID)
	}
	let()

	booted := secondRuntime(t, g, func(*Options) {})()
	g.eventually("the booted daemon's pod store to hold pod "+string(made), func() bool {
		pod := booted.storedPod(name)
		return pod != nil && pod.UID == made
	})
	if refused := testwait.Receive(t, "the hello of pod "+string(made), helloAsync(g, rigLauncherHello(g, name, string(made), claim.RoleController))); refused != "" {
		t.Fatalf("the booted daemon refused the hello of pod %s (%s); this case needs that pod's launchers bound to it, as a hello binds them when no launch holds the pod's turn", made, refused)
	}
	g.connect(controllerToken)
	next, err := booted.Resume(g.ctx, &loc, controllerTry(spec, 3))
	if err != nil {
		t.Fatalf("the booted daemon's start: %v", err)
	}
	if types.UID(next.Sandbox.PodUID) != made {
		t.Fatalf("the booted daemon's start ran in pod %s, want pod %s, whose launchers are bound to it", next.Sandbox.PodUID, made)
	}

	if stripped {
		gates.onRewrite(func(q gatedRequest) (string, bool) {
			if !suspension(q) || !released.Load() || captured.Load() {
				return "", false
			}
			var body map[string]any
			if err := json.Unmarshal([]byte(q.patch), &body); err != nil {
				return "", false
			}
			if meta, ok := body["metadata"].(map[string]any); ok {
				delete(meta, "resourceVersion")
			}
			out, err := json.Marshal(body)
			return string(out), err == nil
		})
	}
	released.Store(true)
	close(letGo)
	answer := testwait.Receive(t, "the API server's answer to the stopped daemon's suspension", answered)
	t.Logf("the stopped daemon's start held its suspension over pod %s (a failed start: %t); the booted daemon started generation 3 in pod %s; the held suspension (resourceVersion precondition removed: %t) then answered: %v",
		ended.UID, failed, made, stripped, answer)
	if failed {
		select {
		case err := <-failure:
			t.Fatalf("the stopped daemon's start answered %v while its suspension was held, want it held in that suspension", err)
		default:
		}
	}
	if stripped {
		if answer != nil {
			t.Fatalf("the held suspension with no resourceVersion precondition answered %v, want it applied, so this control shows what the precondition stops", answer)
		}
		g.eventually("the API server to end pod "+string(made)+", which runs generation 3, under the suspension with no precondition", func() bool {
			pod := g.pod(name)
			return pod == nil || pod.UID != made || pod.DeletionTimestamp != nil
		})
		return
	}
	if mode := g.sandbox(name).mode(); mode != modeRunning {
		t.Fatalf("the stopped daemon's suspension, held until the booted daemon started generation 3 in pod %s, was applied (answer %v): the Sandbox is %s; want it refused and the Sandbox Running",
			made, answer, mode)
	}
	if !apierrors.IsConflict(answer) {
		t.Errorf("the stopped daemon's held suspension answered %v, want a 409 conflict", answer)
	}
	if pod := g.pod(name); pod == nil || pod.UID != made || pod.DeletionTimestamp != nil {
		t.Fatalf("after the held suspension the Sandbox's pod is %s, want pod %s, which runs generation 3, untouched", podText(pod), made)
	}
	if obs, err := booted.Probe(g.ctx, next); err != nil || obs.Kind != runtime.Alive {
		t.Fatalf("generation 3 in pod %s after the held suspension: %s %q, %v; want it Alive", made, obs.Kind, obs.Detail, err)
	}
}

func TestARefusedOrUnansweredSuspensionIsSentAgainOnlyWhileItsJudgmentHolds(t *testing.T) {
	t.Parallel()
	name := SandboxName(controllerToken)
	dropped := errors.New("the connection to the API server dropped before its answer arrived")
	for label, tc := range map[string]struct {
		before   func(g *rig) error
		answer   func(err error) error
		abandons bool
		sent     int
	}{
		"a conflict, the judged pod replaced since its judgment": {
			before: func(g *rig) error {
				replacePod(g, name)
				setResourceVersion(g, name, "rv-a-write-since-the-read")
				return nil
			},
			abandons: true, sent: 1,
		},
		"a conflict, a launch recorded since its judgment": {
			before: func(g *rig) error {
				recordLaunchOf(g, name, claim.RoleController, 9)
				return nil
			},
			abandons: true, sent: 1,
		},
		"a conflict, nothing its judgment read changed": {
			before: func(g *rig) error {
				setResourceVersion(g, name, "rv-a-write-since-the-read")
				return nil
			},
			sent: 2,
		},
		"a lost answer, the suspension applied": {
			answer: func(err error) error {
				if err == nil {
					return dropped
				}
				return err
			},
			sent: 1,
		},
		"a lost answer, the suspension never reached the API server": {
			before: func(*rig) error { return apierrors.NewTimeoutError("the request did not complete in time", 0) },
			sent:   2,
		},
	} {
		t.Run(label, func(t *testing.T) {
			t.Parallel()
			gates := &requestGates{}
			g := newRig(t, nil, withRequestGates(gates), withFencedSandboxWrites())
			spec := controllerSpec(t)
			loc := g.spawn(spec)
			judged := types.UID(loc.Sandbox.PodUID)
			unbindLaunchers(g, name)
			suspension := suspensionOf(name)
			var mu sync.Mutex
			sent := 0
			var answers []error
			var standing types.UID
			gates.onBefore(func(q gatedRequest) error {
				if !suspension(q) {
					return nil
				}
				mu.Lock()
				sent++
				first := sent == 1
				mu.Unlock()
				if !first {
					return nil
				}
				var err error
				if tc.before != nil {
					err = tc.before(g)
				}
				if pod := g.pod(name); pod != nil {
					mu.Lock()
					standing = pod.UID
					mu.Unlock()
				}
				return err
			})
			gates.onAfter(func(q gatedRequest, err error) {
				if suspension(q) {
					mu.Lock()
					defer mu.Unlock()
					answers = append(answers, err)
				}
			})
			if tc.answer != nil {
				var rewritten atomic.Bool
				gates.onAnswer(func(q gatedRequest, err error) error {
					if suspension(q) && rewritten.CompareAndSwap(false, true) {
						return tc.answer(err)
					}
					return err
				})
			}
			g.clearActions()

			next, err := g.r.Resume(g.ctx, &loc, controllerTry(spec, 2))
			mu.Lock()
			count, server, stood := sent, slices.Clone(answers), standing
			mu.Unlock()
			applied := 0
			for _, answer := range server {
				if answer == nil {
					applied++
				}
			}
			t.Logf("the start judged pod %s; it sent %d suspensions, which the API server answered %v; the start answered %v", judged, count, server, err)
			if tc.abandons {
				if applied > 0 {
					t.Fatalf("the start's suspension was applied %d times after its judgment changed, want it abandoned with nothing written: the Sandbox is %s and its pod is %s",
						applied, g.sandbox(name).mode(), podText(g.pod(name)))
				}
				if count != tc.sent {
					t.Fatalf("the start sent %d suspensions, want %d: the refused one, and none after its judgment changed", count, tc.sent)
				}
				if err == nil {
					t.Fatal("the start succeeded after its judgment changed, want it to abandon its suspension and fail")
				}
				if mode := g.sandbox(name).mode(); mode != modeRunning {
					t.Fatalf("the abandoned suspension left the Sandbox %s, want it Running", mode)
				}
				if pod := g.pod(name); pod == nil || pod.UID != stood || pod.DeletionTimestamp != nil {
					t.Fatalf("the abandoned suspension left %s, want pod %s untouched", podText(pod), stood)
				}
				return
			}
			if err != nil {
				t.Fatalf("the start: %v; want its suspension applied once and the start to go on", err)
			}
			if count != tc.sent || applied != 1 {
				t.Fatalf("the start sent %d suspensions, which the API server answered %v, want %d sent and exactly one applied", count, server, tc.sent)
			}
			if tc.before != nil && tc.sent == 2 && len(server) == 2 && !apierrors.IsConflict(server[0]) {
				t.Fatalf("the API server answered the first suspension %v, want a conflict", server[0])
			}
			if pod := types.UID(next.Sandbox.PodUID); pod == judged {
				t.Fatalf("the start ran in pod %s, which it judged and suspended", pod)
			}
			if evicted := evictionsOf(g); len(evicted) > 0 {
				t.Fatalf("the start asked to evict %v, want nothing: the controller's pod is never evicted", evicted)
			}
		})
	}
}

type startSeen struct {
	mu     sync.Mutex
	g      *rig
	name   string
	want   uint64
	before string
	starts int
	wrong  []string
}

func (s *startSeen) watch(r *Runtime) {
	r.launchers.beforeStart = func(_ context.Context, token claim.Token) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.starts++
		stored := s.g.sandbox(s.name)
		if stored == nil {
			s.wrong = append(s.wrong, fmt.Sprintf("%s started generation %d with no Sandbox %s", token, s.want, s.name))
			return
		}
		recorded := recordedGenerations(stored)
		if !slices.Contains(recorded, s.want) || stored.ResourceVersion == s.before {
			s.wrong = append(s.wrong, fmt.Sprintf("%s started generation %d while Sandbox %s, at resourceVersion %s (%q before the launch), recorded generations %v",
				token, s.want, s.name, stored.ResourceVersion, s.before, recorded))
		}
	}
}

func (s *startSeen) launch(t *testing.T, what, name string, generation uint64, run func() (runtime.Locator, error)) runtime.Locator {
	t.Helper()
	s.mu.Lock()
	s.name, s.want, s.starts, s.wrong, s.before = name, generation, 0, nil, ""
	if stored := s.g.sandbox(name); stored != nil {
		s.before = stored.ResourceVersion
	}
	s.mu.Unlock()
	loc, err := run()
	if err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.wrong) > 0 || s.starts != 1 {
		t.Fatalf("%s: %d starts, %v; want one start, after the launch recorded its generation on the Sandbox", what, s.starts, s.wrong)
	}
	return loc
}

func TestEveryLaunchRecordsItselfOnItsSandboxBeforeItStartsARole(t *testing.T) {
	t.Parallel()
	t.Run("the controller", func(t *testing.T) {
		t.Parallel()
		g := newRig(t, nil)
		seen := &startSeen{g: g}
		seen.watch(g.r)
		spec := controllerSpec(t)
		name := SandboxName(controllerToken)
		g.launcher(spec.Claim)
		first := seen.launch(t, "its first launch", name, 1, func() (runtime.Locator, error) { return g.r.Spawn(g.ctx, spec) })
		kept := seen.launch(t, "a launch into the pod it keeps", name, 2, func() (runtime.Locator, error) {
			return g.r.Resume(g.ctx, &first, controllerTry(spec, 2))
		})
		if kept.Sandbox.PodUID != first.Sandbox.PodUID {
			t.Fatalf("the launch into the pod it keeps ran in pod %s, want %s", kept.Sandbox.PodUID, first.Sandbox.PodUID)
		}
		unbindLaunchers(g, name)
		replaced := seen.launch(t, "a launch that replaces its pod", name, 3, func() (runtime.Locator, error) {
			return g.r.Resume(g.ctx, &kept, controllerTry(spec, 3))
		})
		if replaced.Sandbox.PodUID == kept.Sandbox.PodUID {
			t.Fatalf("the launch that replaces its pod ran in pod %s, which it replaced", replaced.Sandbox.PodUID)
		}
		if err := g.kube.Tracker().Delete(podsGVR, testNamespace, name); err != nil {
			t.Fatal(err)
		}
		made := podInPlaceOf(g, name, types.UID(replaced.Sandbox.PodUID))
		if made == "" {
			t.Fatal("the controller made no pod in place of the deleted one")
		}
		booted := secondRuntime(t, g, func(*Options) {})()
		seen.watch(booted)
		g.eventually("the booted daemon's pod store to hold pod "+string(made), func() bool {
			pod := booted.storedPod(name)
			return pod != nil && pod.UID == made
		})
		if refused := testwait.Receive(t, "the hello of pod "+string(made), helloAsync(g, rigLauncherHello(g, name, string(made), claim.RoleController))); refused != "" {
			t.Fatalf("the booted daemon refused the hello of pod %s: %s", made, refused)
		}
		g.connect(controllerToken)
		bound := seen.launch(t, "a booted daemon's launch into a pod bound at its hello", name, 4, func() (runtime.Locator, error) {
			return booted.Resume(g.ctx, &replaced, controllerTry(spec, 4))
		})
		if types.UID(bound.Sandbox.PodUID) != made {
			t.Fatalf("the booted daemon's launch ran in pod %s, want pod %s, bound at its hello", bound.Sandbox.PodUID, made)
		}
	})
	t.Run("an issue", func(t *testing.T) {
		t.Parallel()
		g := supersededIssue(t)
		seen := &startSeen{g: g}
		seen.watch(g.r)
		name := SandboxName(workerToken)
		g.launcher(workerToken)
		first := seen.launch(t, "a launch that replaces its Sandbox for its disk shape", name, 1, func() (runtime.Locator, error) {
			return g.r.Spawn(g.ctx, workerSpec(t))
		})
		if s := g.sandbox(name); s == nil || s.UID == "uid-sandbox-superseded" {
			t.Fatalf("the issue's Sandbox is %+v, want it replaced", s)
		}
		kept := seen.launch(t, "a launch into the pod it keeps", name, 2, func() (runtime.Locator, error) {
			return g.r.Resume(g.ctx, &first, testerResume(t))
		})
		if kept.Sandbox.PodUID != first.Sandbox.PodUID {
			t.Fatalf("the launch into the pod it keeps ran in pod %s, want %s", kept.Sandbox.PodUID, first.Sandbox.PodUID)
		}
	})
}

func TestTheHeldEvictionOfAPodItsRoundDecidedEndsNoPodMadeInItsPlace(t *testing.T) {
	t.Parallel()
	for label, stripped := range map[string]bool{
		"the eviction keeps its UID precondition":                               false,
		"control: the eviction reaches the API server with no UID precondition": true,
	} {
		t.Run(label, func(t *testing.T) {
			t.Parallel()
			gates := &requestGates{}
			g := newRig(t, nil, withRequestGates(gates))
			architect := g.spawn(rootSpec(t))
			name, decided := architect.Sandbox.Name, types.UID(architect.Sandbox.PodUID)
			roundDecides(t, g, g.r, testTree, string(decided))
			held, letGo := make(chan struct{}), make(chan struct{})
			var holding, released atomic.Bool
			answered := make(chan error, 1)
			eviction := func(q gatedRequest) bool { return q.name == name && q.subresource == "eviction" }
			gates.onBefore(func(q gatedRequest) error {
				if !eviction(q) || !holding.CompareAndSwap(false, true) {
					return nil
				}
				close(held)
				<-letGo
				if stripped && q.eviction != nil && q.eviction.DeleteOptions != nil {
					q.eviction.DeleteOptions.Preconditions = nil
				}
				return nil
			})
			gates.onAfter(func(q gatedRequest, err error) {
				if eviction(q) && released.CompareAndSwap(false, true) {
					answered <- err
				}
			})
			spec := rootSpec(t)
			spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-root-g2", resumeSession
			retried := make(chan siblingRun, 1)
			go func() {
				loc, err := g.r.Resume(g.ctx, &architect, spec)
				retried <- siblingRun{loc, err}
			}()
			testwait.Receive(t, "the retry's eviction of pod "+string(decided)+" to reach the API server, which holds it", held)
			successor := replacePod(g, name)
			if successor == "" || successor == decided {
				t.Fatalf("the pod in place of %s is %q, so this case proves nothing", decided, successor)
			}
			g.eventually("the pod store to hold pod "+string(successor), func() bool {
				pod := g.r.storedPod(name)
				return pod != nil && pod.UID == successor
			})
			g.connectRunning(otherToken, 7)
			if state, ready := g.r.launchers.state(otherToken, string(successor)); !ready || state.Child == nil || state.Child.Generation != 7 {
				t.Fatalf("the reviewer's launcher in pod %s reads %+v (ready %t), want generation 7 running, the work this case guards", successor, state, ready)
			}
			close(letGo)
			answer := testwait.Receive(t, "the API server's answer to the held eviction", answered)
			t.Logf("the round decided pod %s; pod %s took its place and runs the reviewer's generation 7; the held eviction (UID precondition removed: %t) answered %v",
				decided, successor, stripped, answer)
			if stripped {
				if answer != nil {
					t.Fatalf("the held eviction with no UID precondition answered %v, want it applied, so this control shows what the precondition stops", answer)
				}
				g.eventually("the API server to evict pod "+string(successor)+" under the eviction with no precondition", func() bool {
					pod := g.pod(name)
					return pod == nil || pod.UID != successor || pod.DeletionTimestamp != nil
				})
				return
			}
			if !apierrors.IsConflict(answer) {
				t.Fatalf("the held eviction of pod %s answered %v, want a conflict: pod %s stands in its place", decided, answer, successor)
			}
			if pod := g.pod(name); pod == nil || pod.UID != successor || pod.DeletionTimestamp != nil {
				t.Fatalf("after the held eviction the Sandbox's pod is %s, want pod %s untouched", podText(pod), successor)
			}
			if state, ready := g.r.launchers.state(otherToken, string(successor)); !ready || state.Child == nil || state.Child.Generation != 7 {
				t.Fatalf("after the held eviction the reviewer's launcher in pod %s reads %+v (ready %t), want generation 7 still running", successor, state, ready)
			}
			retry := testwait.Receive(t, "the retry", retried)
			t.Logf("the retry answered %v in pod %q", retry.err, locatedPod(retry.loc))
		})
	}
}

func TestALaunchThatWaitsForItsPodsRoundStartsOnceInThePodMadeAfterIt(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	architect := g.spawn(rootSpec(t))
	name, recorded := architect.Sandbox.Name, types.UID(architect.Sandbox.PodUID)
	unbindRole(t, g, name, claim.RoleReviewer)
	reviewer := testSpec(t, otherToken, claim.RoleReviewer, testTree)
	g.launcher(reviewer.Claim)
	g.clearActions()

	err := failedLaunch(t, g, reviewer)
	var awaiting *runtime.AwaitingPodRound
	if !errors.As(err, &awaiting) {
		t.Fatalf("the launch into a pod whose role launchers are not bound to it = %v, want it to wait for that pod's update round", err)
	}
	if wrote := writesToSandboxes(g); len(wrote) > 0 {
		t.Fatalf("the waiting launch wrote %v, want nothing written to its Sandbox", wrote)
	}
	if evicted := evictionsOf(g); len(evicted) > 0 {
		t.Fatalf("the waiting launch asked to evict %v, want nothing", evicted)
	}
	g.connectEveryRole(name)
	if _, err := g.r.ReplaceIssuePod(g.ctx, testTree, string(recorded), stillDue); err != nil {
		t.Fatalf("the update round over pod %s: %v", recorded, err)
	}

	retry := nextGeneration(reviewer, 2)
	wakes := 1
	var tries []siblingRun
	for wake := 0; wake < wakes; wake++ {
		loc, err := g.r.Spawn(g.ctx, retry)
		tries = append(tries, siblingRun{loc, err})
	}
	if started := startsOf(g, reviewer.Claim, retry.Generation); started != 1 {
		t.Fatalf("the waiting launch of %s generation %d started %d times after its round (tries %+v), want exactly once", reviewer.Claim, retry.Generation, started, tries)
	}
	if tries[0].err != nil {
		t.Fatalf("the retry after the round: %v", tries[0].err)
	}
	if pod := types.UID(locatedPod(tries[0].loc)); pod == recorded || pod == "" {
		t.Fatalf("the retry started in pod %q, want a pod made after the round's pod %s ended", pod, recorded)
	}
	if evicted := evictionsOf(g); !slices.Equal(evicted, []types.UID{recorded}) {
		t.Fatalf("the retry asked to evict %v, want exactly the pod the round recorded, %s", evicted, recorded)
	}
}

func TestAnIssueSandboxIsReplacedOnlyAfterItsSuspensionOverItsJudgedPod(t *testing.T) {
	t.Parallel()
	name := SandboxName(workerToken)
	for label, before := range map[string]func(g *rig) types.UID{
		"the judged pod is gone when the start reads it before its suspension": func(g *rig) types.UID {
			g.setHold(true)
			if err := g.kube.Tracker().Delete(podsGVR, testNamespace, name); err != nil {
				g.t.Errorf("delete pod %s: %v", name, err)
			}
			return ""
		},
		"the judged pod is replaced when the start reads it before its suspension": func(g *rig) types.UID { return replacePod(g, name) },
	} {
		t.Run(label, func(t *testing.T) {
			t.Parallel()
			gates := &requestGates{}
			g := supersededIssue(t, withRequestGates(gates), withFencedSandboxWrites())
			var mu sync.Mutex
			var takes []runtime.TakenPod
			var endedAtTake []int
			g.r.launchTakes = func(_ context.Context, taken runtime.TakenPod) error {
				mu.Lock()
				defer mu.Unlock()
				takes, endedAtTake = append(takes, taken), append(endedAtTake, len(evictionsOf(g))+len(suspensionsOf(g, name)))
				return nil
			}
			judgedRead := func(q gatedRequest) bool {
				mu.Lock()
				defer mu.Unlock()
				return q.verb == "get" && q.resource == "pods" && q.name == name && len(takes) > 0
			}
			var once sync.Once
			var placed types.UID
			gates.onBefore(func(q gatedRequest) error {
				if judgedRead(q) {
					once.Do(func() { placed = before(g) })
				}
				return nil
			})
			gates.onAfter(func(q gatedRequest, _ error) {
				if judgedRead(q) {
					g.hold.Store(false)
				}
			})
			g.launcher(workerToken)

			_, err := g.r.Spawn(g.ctx, workerSpec(t))
			if made := sandboxRemakes(g, name); len(made) > 0 {
				t.Fatalf("the start wrote %v of the issue's Sandbox though its read of the judged pod uid-pod-old before its suspension found no pod or another (%q); want the Sandbox kept and the next try to judge the pod that stands",
					made, placed)
			}
			if err == nil {
				t.Fatal("the start succeeded though its read before its suspension found no judged pod; want it refused")
			}
			if s := g.sandbox(name); s == nil || s.UID != "uid-sandbox-superseded" {
				t.Fatalf("the issue's Sandbox is %+v, want uid-sandbox-superseded kept", s)
			}
			if placed != "" {
				if pod := g.pod(name); pod == nil || pod.UID != placed || pod.DeletionTimestamp != nil {
					t.Fatalf("the refused try left %s, want pod %s, which replaced the judged one, untouched", podText(pod), placed)
				}
			}
			if evicted, suspended := evictionsOf(g), suspensionsOf(g, name); len(evicted) != 0 || len(suspended) != 0 {
				t.Fatalf("the refused try asked to evict %v and sent suspensions %v, want neither: its read found no judged pod uid-pod-old", evicted, suspended)
			}
			mu.Lock()
			if len(takes) == 0 || takes[0].PodUID != "uid-pod-old" || endedAtTake[0] != 0 {
				t.Errorf("the start recorded %+v with %v evictions and suspensions sent before each, want its act over uid-pod-old recorded before any", takes, endedAtTake)
			}
			mu.Unlock()

			var standing types.UID
			g.eventually("the pod store to hold the pod that stands in the kept Sandbox", func() bool {
				pod := g.r.storedPod(name)
				if pod == nil || pod.UID == "uid-pod-old" || pod.DeletionTimestamp != nil {
					return false
				}
				standing = pod.UID
				return true
			})
			next, err := g.r.Spawn(g.ctx, workerSpec(t))
			if err != nil {
				t.Fatalf("the next try: %v", err)
			}
			if evicted, suspended := evictionsOf(g), suspensionsOf(g, name); len(evicted) != 0 || len(suspended) != 1 || suspended[0][displacedAnnotation] != string(standing) {
				t.Fatalf("the tries asked to evict %v and sent suspensions %v, want no eviction and one suspension that names %s, which the next try judged, as displaced", evicted, suspended, standing)
			}
			if made := sandboxRemakes(g, name); !slices.Equal(made, []string{"delete", "create"}) {
				t.Fatalf("the next try wrote %v of the issue's Sandbox, want it deleted and created", made)
			}
			if next.Sandbox.PodUID == string(standing) {
				t.Fatalf("the next try started in pod %s, which its suspension ended", standing)
			}
		})
	}
}

func TestAnIssueSandboxIsNotDeletedOverAPodItsStartNeverObserved(t *testing.T) {
	t.Parallel()
	name := SandboxName(workerToken)
	gates := &requestGates{}
	var armed, listening atomic.Bool
	g := newRig(t, []k8sruntime.Object{withSupersededDisk(t, sandboxObject(t, name, "uid-sandbox-superseded", modeRunning, claimLabels(claim.RoleTester)))},
		withRequestGates(gates), withFencedSandboxWrites(), withHeld(), heldPodAdds(name, &armed, releasedOnFound(t, gates, name, &listening)))
	armed.Store(true)
	g.setHold(false)
	var placed types.UID
	g.eventually("the controller to make a pod that the pod store does not hold", func() bool {
		pod := g.pod(name)
		if pod == nil {
			return false
		}
		placed = pod.UID
		return g.r.storedPod(name) == nil
	})
	g.launcher(workerToken)

	listening.Store(true)
	_, err := g.r.Spawn(g.ctx, workerSpec(t))
	if made := sandboxRemakes(g, name); len(made) > 0 {
		t.Fatalf("the start wrote %v of the issue's Sandbox while pod %s, which it never observed or judged, stood in it (now %s)", made, placed, podText(g.pod(name)))
	}
	if err == nil {
		t.Fatalf("the start succeeded with pod %s standing, which it never judged; want it refused", placed)
	}
	if pod := g.pod(name); pod == nil || pod.UID != placed || pod.DeletionTimestamp != nil {
		t.Fatalf("the refused try left %s, want pod %s untouched", podText(pod), placed)
	}
	if evicted := evictionsOf(g); len(evicted) > 0 {
		t.Fatalf("the refused try asked to evict %v, want nothing", evicted)
	}
	g.eventually("the pod store to hold pod "+string(placed), func() bool {
		pod := g.r.storedPod(name)
		return pod != nil && pod.UID == placed
	})
	next, err := g.r.Spawn(g.ctx, workerSpec(t))
	if err != nil {
		t.Fatalf("the next try: %v", err)
	}
	if evicted, suspended := evictionsOf(g), suspensionsOf(g, name); len(evicted) != 0 || len(suspended) != 1 || suspended[0][displacedAnnotation] != string(placed) {
		t.Fatalf("the next try asked to evict %v and sent suspensions %v, want no eviction and one suspension that names pod %s, which it judged, as displaced", evicted, suspended, placed)
	}
	if made := sandboxRemakes(g, name); !slices.Equal(made, []string{"delete", "create"}) {
		t.Fatalf("the next try wrote %v of the issue's Sandbox, want it deleted and created", made)
	}
	if next.Sandbox.PodUID == string(placed) {
		t.Fatalf("the next try started in pod %s, which its suspension ended", placed)
	}
}

func TestAnIssueSandboxIsDeletedOnlyWhileTheReadItsDeleteIsFencedOnShowsItSuspended(t *testing.T) {
	t.Parallel()
	name := SandboxName(workerToken)
	gates := &requestGates{}
	g := newRig(t, []k8sruntime.Object{withSupersededDisk(t, sandboxObject(t, name, "uid-sandbox-superseded", modeSuspended, claimLabels(claim.RoleTester)))},
		withRequestGates(gates), withFencedSandboxWrites())
	var once sync.Once
	var placed types.UID
	gates.onBefore(func(q gatedRequest) error {
		if q.name != name || q.resource != "sandboxes" || q.verb != "delete" {
			return nil
		}
		once.Do(func() {
			object, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, name)
			if err != nil {
				t.Errorf("read Sandbox %s: %v", name, err)
				return
			}
			resumed := object.(*unstructured.Unstructured).DeepCopy()
			if err := unstructured.SetNestedField(resumed.Object, modeRunning, "spec", "operatingMode"); err != nil {
				t.Errorf("resume Sandbox %s: %v", name, err)
				return
			}
			resumed.SetResourceVersion(nextRigVersion())
			if err := g.dyn.Tracker().Update(sandboxGVR, resumed, testNamespace); err != nil {
				t.Errorf("resume Sandbox %s: %v", name, err)
				return
			}
			testwait.Holds(gapWait, testwait.Poll, func() bool {
				if pod := g.pod(name); pod != nil {
					placed = pod.UID
					return true
				}
				return false
			})
		})
		return nil
	})
	g.launcher(workerToken)

	_, err := g.r.Spawn(g.ctx, workerSpec(t))
	if placed == "" {
		t.Fatal("the controller made no pod once another resumed the Sandbox, so this case proves nothing")
	}
	if s := g.sandbox(name); s == nil || s.UID != "uid-sandbox-superseded" {
		t.Fatalf("the start deleted the issue's Sandbox, resumed by another since the read that showed it Suspended, and so ended pod %s, which it never judged (the Sandbox's pod now is %s)",
			placed, podText(g.pod(name)))
	}
	if err == nil {
		t.Fatal("the start succeeded over a Sandbox resumed by another; want it refused")
	}
	if pod := g.pod(name); pod == nil || pod.UID != placed || pod.DeletionTimestamp != nil {
		t.Fatalf("the refused try left %s, want pod %s untouched", podText(pod), placed)
	}
	if mode := g.sandbox(name).mode(); mode != modeRunning {
		t.Fatalf("the refused try left the Sandbox %s, want it as the other left it, Running", mode)
	}
}

func TestAnIssueSandboxWithNoPodIsReplacedOnceTheAPIServerReadsNone(t *testing.T) {
	t.Parallel()
	name := SandboxName(workerToken)
	gates := &requestGates{}
	g := newRig(t, []k8sruntime.Object{withSupersededDisk(t, sandboxObject(t, name, "uid-sandbox-superseded", modeRunning, claimLabels(claim.RoleTester)))},
		withRequestGates(gates), withFencedSandboxWrites(), withHeld())
	gates.onAfter(func(q gatedRequest, _ error) {
		if q.name == name && q.resource == "sandboxes" && q.verb == "delete" {
			g.hold.Store(false)
		}
	})
	g.launcher(workerToken)

	next, err := g.r.Spawn(g.ctx, workerSpec(t))
	if err != nil {
		t.Fatalf("the start over an issue Sandbox of the other disk shape with no pod: %v; want the API server's read of no pod to let it replace the Sandbox", err)
	}
	if made := sandboxRemakes(g, name); !slices.Equal(made, []string{"delete", "create"}) {
		t.Fatalf("the start wrote %v of the issue's Sandbox, want it deleted and created", made)
	}
	if evicted := evictionsOf(g); len(evicted) > 0 {
		t.Fatalf("the start asked to evict %v, want nothing: no pod stood", evicted)
	}
	if s := g.sandbox(name); s == nil || s.UID == "uid-sandbox-superseded" || next.Sandbox == nil || next.Sandbox.PodUID == "" {
		t.Fatalf("the start left Sandbox %+v and ran in %+v, want a new Sandbox and a pod of it", s, next.Sandbox)
	}
}

func withFencedSandboxWrites() rigOption {
	return func(g *rig, _ *Options) {
		g.dyn.PrependReactor("patch", "sandboxes", fenceSandboxMergePatches(g))
		g.dyn.PrependReactor("delete", "sandboxes", fenceSandboxDeletes(g))
	}
}

func bareCopyPatched(t *testing.T, g *rig, name string, patch []byte) error {
	t.Helper()
	object, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, name)
	if err != nil {
		t.Fatal(err)
	}
	copied := object.(*unstructured.Unstructured).DeepCopy()
	copied.SetResourceVersion("")
	_, err = newDynamic(t, copied).Resource(sandboxGVR).Namespace(testNamespace).Patch(g.ctx, name, types.MergePatchType, patch, metav1.PatchOptions{})
	return err
}
