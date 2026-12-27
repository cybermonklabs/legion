package sandbox

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func evictionsOf(g *rig) []types.UID {
	var named []types.UID
	for _, a := range g.requests() {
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

// TestTheFakeEnforcesTheEvictionsRecordedIdentityAndBudget is an instrument control: the fake
// clientset alone evicts whatever pod holds the name and ignores disruption budgets, so every test
// of an eviction would pass against behaviour the API server does not have without the rig's reactor.
func TestTheFakeEnforcesTheEvictionsRecordedIdentityAndBudget(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	name, uid := loc.Sandbox.Name, types.UID(loc.Sandbox.PodUID)
	evict := func(precondition *types.UID) error {
		eviction := &policyv1.Eviction{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace}}
		if precondition != nil {
			eviction.DeleteOptions = &metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: precondition}}
		}
		return g.kube.CoreV1().Pods(testNamespace).EvictV1(g.ctx, eviction)
	}
	wrong := types.UID("not-the-pod")
	bare := kubefake.NewClientset(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace, UID: uid}})
	if err := bare.CoreV1().Pods(testNamespace).EvictV1(g.ctx, &policyv1.Eviction{
		ObjectMeta:    metav1.ObjectMeta{Name: name, Namespace: testNamespace},
		DeleteOptions: &metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &wrong}},
	}); err != nil {
		t.Fatalf("the bare fake clientset refused an eviction of the wrong identity (%v), so this control no longer shows the rig's reactor is what refuses one", err)
	}
	err := evict(&wrong)
	if !apierrors.IsConflict(err) {
		t.Fatalf("the eviction of the wrong recorded identity = %v, want a conflict; the fake does not enforce the precondition", err)
	}
	if pod := g.pod(name); pod == nil || pod.UID != uid {
		t.Fatalf("after a refused eviction the pod is %v, want it untouched with UID %s", pod, uid)
	}
	g.budget("the-issues-budget", map[string]string{labelIssue: g.pod(name).Labels[labelIssue]})
	if err := evict(&uid); !apierrors.IsTooManyRequests(err) {
		t.Fatalf("the eviction under a budget that allows no disruption = %v, want 429; the fake does not enforce the budget", err)
	}
	if pod := g.pod(name); pod == nil || pod.UID != uid {
		t.Fatalf("after a budget refused the eviction the pod is %v, want it untouched with UID %s", pod, uid)
	}
	if err := g.kube.Tracker().Delete(pdbsGVR, testNamespace, "the-issues-budget"); err != nil {
		t.Fatal(err)
	}
	g.setHold(true)
	if err := evict(&uid); err != nil {
		t.Fatalf("the eviction of the recorded identity: %v", err)
	}
	if pod := g.pod(name); pod != nil {
		t.Fatalf("after the eviction of the recorded identity the pod is still %v", pod)
	}
}

func startedGeneration(g *rig, generation uint64) bool {
	return slices.ContainsFunc(g.sent(workerToken), func(frame shimwire.Frame) bool {
		start, ok := frame.(shimwire.LauncherStart)
		return ok && start.Generation == generation
	})
}

func testerResume(t *testing.T) runtime.SpawnSpec {
	t.Helper()
	spec := workerSpec(t)
	spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-tester-g2", resumeSession
	return spec
}

func roundOverDriftedPod(t *testing.T, options ...rigOption) (*rig, *Runtime, runtime.Locator) {
	t.Helper()
	g := newRig(t, nil, options...)
	loc := g.spawn(workerSpec(t))
	r2 := restartedOver(t, g, loc, func(o *Options) { o.Image = nextImage })
	if drifted := driftOf(t, g, r2, loc); len(drifted) == 0 {
		t.Fatal("PodDrift of the running pod is empty, so this case proves nothing: no round would replace it")
	}
	if err := r2.ReplaceIssuePod(g.ctx, testTree, loc.Sandbox.PodUID, stillDue); err != nil {
		t.Fatalf("ReplaceIssuePod: %v", err)
	}
	return g, r2, loc
}

func TestAnUpdateRoundsDecisionEndsOnlyTheRecordedPodAtTheNextLaunch(t *testing.T) {
	t.Parallel()
	g, r2, loc := roundOverDriftedPod(t)
	name, recorded := loc.Sandbox.Name, loc.Sandbox.PodUID
	s := g.sandbox(name)
	if s.mode() != modeRunning || s.Annotations[roundDisplacedAnnotation] != recorded || s.Annotations[displacedAnnotation] != recorded {
		t.Fatalf("after the round's decision the Sandbox is %s naming %q for its round and %q displaced; want it running, naming %s for both",
			s.mode(), s.Annotations[roundDisplacedAnnotation], s.Annotations[displacedAnnotation], recorded)
	}
	if pod := g.pod(name); pod == nil || string(pod.UID) != recorded || pod.DeletionTimestamp != nil {
		t.Fatalf("after the round's decision the pod is %v, want %s standing until the next launch evicts it", pod, recorded)
	}
	if evicted := evictionsOf(g); len(evicted) > 0 {
		t.Fatalf("the round's decision evicted %v, want nothing evicted before the next launch", evicted)
	}
	obs, err := r2.Probe(g.ctx, loc)
	if err != nil {
		t.Fatal(err)
	}
	if obs.Kind != runtime.Gone || !obs.Displaced {
		t.Fatalf("the tester in the pod the round decided to replace: %s, displaced %t (%s); want its process ended and reported displaced",
			obs.Kind, obs.Displaced, obs.Detail)
	}
	if drifted := driftOf(t, g, r2, loc); len(drifted) > 0 {
		t.Errorf("PodDrift of the pod the round decided to replace = %q, want nothing: the next sweep opens no round over it", drifted)
	}

	g.clearActions()
	next := resumeTester(t, g, r2, loc)
	if evicted := evictionsOf(g); !slices.Equal(evicted, []types.UID{types.UID(recorded)}) {
		t.Fatalf("the launch asked to evict %v, want exactly the pod the round recorded, %s", evicted, recorded)
	}
	if next.Sandbox.PodUID == recorded {
		t.Fatalf("the tester started in the pod the round decided to replace, %s", recorded)
	}
	pod := g.pod(name)
	if pod == nil || string(pod.UID) != next.Sandbox.PodUID {
		t.Fatalf("the Sandbox holds pod %v, want the one the tester started in, %s", pod, next.Sandbox.PodUID)
	}
	if other, drifted := imageDrift(pod, nextImage); drifted {
		t.Fatalf("the successor runs image %s, want the current template's %s", other, nextImage)
	}
	if mark, marked := g.sandbox(name).Annotations[roundDisplacedAnnotation]; marked {
		t.Errorf("the Sandbox still carries the round's decision over %q after the launch carried it out", mark)
	}
	if drifted := driftOf(t, g, r2, next); len(drifted) > 0 {
		t.Errorf("PodDrift of the launch's new pod = %q, want nothing: the next sweep opens no round over it", drifted)
	}
}

func TestTheLaunchAfterARoundLeavesAPodThatReplacedTheRecordedOneUntouched(t *testing.T) {
	t.Parallel()
	g, r2, loc := roundOverDriftedPod(t)
	name, recorded := loc.Sandbox.Name, loc.Sandbox.PodUID
	const successor types.UID = "uid-pod-successor"
	r2.launchAfterTemplate = func(context.Context, runtime.GatewayClassTarget) {
		pod := g.pod(name)
		if pod == nil {
			return
		}
		g.update(pod, func(p *corev1.Pod) { p.UID = successor })
		g.eventually("the pod store to hold the successor", func() bool {
			stored := r2.storedPod(name)
			return stored != nil && stored.UID == successor
		})
	}
	g.clearActions()
	spec := testerResume(t)
	if _, err := r2.Resume(g.ctx, &loc, spec); err == nil || !strings.Contains(err.Error(), "not built from the template this launch wrote") {
		t.Fatalf("Resume = %v, want it refused: the pod in place of the recorded one is built from the template before the launch's", err)
	}
	if pod := g.pod(name); pod == nil || pod.UID != successor || pod.DeletionTimestamp != nil {
		t.Fatalf("the pod in place of the recorded one is %v, want %s standing untouched", pod, successor)
	}
	if mode := g.sandbox(name).mode(); mode != modeRunning {
		t.Fatalf("the Sandbox is %s, want it running: no write may stop the successor", mode)
	}
	if evicted := evictionsOf(g); !slices.Equal(evicted, []types.UID{types.UID(recorded)}) {
		t.Fatalf("the launch asked to evict %v, want only the recorded pod %s", evicted, recorded)
	}
	if startedGeneration(g, spec.Generation) {
		t.Fatalf("the tester's generation %d was started, want no role started in a pod not built from the current template", spec.Generation)
	}

	r2.launchAfterTemplate = nil
	g.clearActions()
	_, err := r2.Resume(g.ctx, &loc, spec)
	var awaiting *runtime.AwaitingPodRound
	if !errors.As(err, &awaiting) || awaiting.Pod.Sandbox == nil || awaiting.Pod.Sandbox.PodUID != string(successor) {
		t.Fatalf("the next try's Resume = %v, want it refused to wait for the successor %s's own update round", err, successor)
	}
	if wrote := g.writes(); len(wrote) > 0 {
		t.Fatalf("the next try wrote %v, want nothing written: the successor is not a pod any decision recorded", wrote)
	}
	if startedGeneration(g, spec.Generation) {
		t.Fatalf("the tester's generation %d was started in the successor", spec.Generation)
	}

	reasons, err := r2.IssuePodDrift(g.ctx, testTree, string(successor), []claim.Role{claim.RoleTester})
	if err != nil || !reasons.OpensRound() {
		t.Fatalf("the next sweep's drift of the successor = %q, %v; want a reason that opens its own round", reasons.Texts(), err)
	}
	if err := r2.ReplaceIssuePod(g.ctx, testTree, string(successor), stillDue); err != nil {
		t.Fatalf("the successor's own round: %v", err)
	}
	g.clearActions()
	next := resumeTester(t, g, r2, loc)
	if evicted := evictionsOf(g); !slices.Equal(evicted, []types.UID{successor}) {
		t.Fatalf("the launch after the successor's round asked to evict %v, want exactly the UID that round recorded, %s", evicted, successor)
	}
	if next.Sandbox.PodUID == string(successor) || next.Sandbox.PodUID == recorded {
		t.Fatalf("the tester started in %s, want a pod built from the current template", next.Sandbox.PodUID)
	}
	if other, drifted := imageDrift(g.pod(name), nextImage); drifted {
		t.Fatalf("the pod after the successor's round runs image %s, want the current template's %s", other, nextImage)
	}
	if drifted := driftOf(t, g, r2, next); len(drifted) > 0 {
		t.Errorf("PodDrift of the pod after the successor's round = %q, want nothing: the next sweep opens no round", drifted)
	}
}

func TestARoundThatCannotStopARoleFailsAndStaysOpen(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	defer close(release)
	g := newRig(t, nil, withHeldStops(release))
	loc := g.spawn(workerSpec(t))
	name, pod := loc.Sandbox.Name, loc.Sandbox.PodUID
	bounded, cancel := context.WithTimeout(g.ctx, 300*time.Millisecond)
	defer cancel()
	err := g.r.ReplaceIssuePod(bounded, testTree, pod, stillDue)
	if err == nil || !strings.Contains(err.Error(), "stop the roles in pod") {
		t.Fatalf("ReplaceIssuePod whose role's launcher never answers its stop = %v, want it failed so the round stays open", err)
	}
	if p := g.pod(name); p == nil || string(p.UID) != pod || p.DeletionTimestamp != nil {
		t.Fatalf("the failed round left the pod %v, want %s untouched", p, pod)
	}
	if mode := g.sandbox(name).mode(); mode != modeRunning {
		t.Fatalf("the failed round left the Sandbox %s, want it running", mode)
	}
	if evicted := evictionsOf(g); len(evicted) > 0 {
		t.Fatalf("the failed round asked to evict %v, want nothing", evicted)
	}
}

func TestTheLaunchAdoptsACurrentPodInPlaceOfTheRecordedOne(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ held bool }{
		"the controller made it again before the eviction": {},
		"no pod stood at the eviction":                     {held: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g, r2, loc := roundOverDriftedPod(t)
			sandboxName, recorded := loc.Sandbox.Name, loc.Sandbox.PodUID
			r2.launchAfterTemplate = func(context.Context, runtime.GatewayClassTarget) {
				if g.pod(sandboxName) == nil {
					return
				}
				if tc.held {
					g.setHold(true)
					go func() {
						for len(evictionsOf(g)) == 0 && g.ctx.Err() == nil {
							time.Sleep(5 * time.Millisecond)
						}
						g.hold.Store(false)
					}()
				}
				if err := g.kube.Tracker().Delete(podsGVR, testNamespace, sandboxName); err != nil {
					t.Error(err)
					return
				}
				if tc.held {
					return
				}
				g.eventually("the controller to make the pod again from the template the launch wrote", func() bool {
					pod := r2.storedPod(sandboxName)
					return pod != nil && string(pod.UID) != recorded
				})
			}
			g.clearActions()
			next := resumeTester(t, g, r2, loc)
			if evicted := evictionsOf(g); !slices.Equal(evicted, []types.UID{types.UID(recorded)}) {
				t.Fatalf("the launch asked to evict %v, want only the recorded pod %s, which was already gone", evicted, recorded)
			}
			pod := g.pod(sandboxName)
			if pod == nil || string(pod.UID) != next.Sandbox.PodUID || next.Sandbox.PodUID == recorded {
				t.Fatalf("the tester started in %s and the Sandbox holds %v, want the pod in place of %s adopted", next.Sandbox.PodUID, pod, recorded)
			}
			if other, drifted := imageDrift(pod, nextImage); drifted {
				t.Fatalf("the adopted pod runs image %s, want the current template's %s", other, nextImage)
			}
		})
	}
}

func TestADisruptionBudgetHoldsTheRecordedPod(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil, withTestBootTimeout())
	loc := g.spawn(workerSpec(t))
	name, recorded := loc.Sandbox.Name, loc.Sandbox.PodUID
	g.budget("the-issues-budget", map[string]string{labelIssue: g.pod(name).Labels[labelIssue]})
	r2 := restartedOver(t, g, loc, func(o *Options) { o.Image = nextImage })
	if err := r2.ReplaceIssuePod(g.ctx, testTree, recorded, stillDue); err != nil {
		t.Fatalf("ReplaceIssuePod: %v", err)
	}
	if pod := g.pod(name); pod == nil || string(pod.UID) != recorded || pod.DeletionTimestamp != nil {
		t.Fatalf("the round's decision under a disruption budget left the pod %v, want %s untouched", pod, recorded)
	}
	_, err := r2.Resume(g.ctx, &loc, testerResume(t))
	if err == nil || !strings.Contains(err.Error(), "disruption budget") {
		t.Fatalf("Resume under a disruption budget = %v, want it refused naming the budget", err)
	}
	if pod := g.pod(name); pod == nil || string(pod.UID) != recorded || pod.DeletionTimestamp != nil {
		t.Fatalf("the refused eviction left the pod %v, want %s untouched", pod, recorded)
	}
	if mode := g.sandbox(name).mode(); mode != modeRunning {
		t.Fatalf("the Sandbox is %s after the refused eviction, want it running: nothing falls back to a suspension", mode)
	}
	if evicted := evictionsOf(g); len(evicted) < 2 || slices.ContainsFunc(evicted, func(uid types.UID) bool { return string(uid) != recorded }) {
		t.Fatalf("the launch asked to evict %v, want the recorded pod %s asked again within the launch's bound", evicted, recorded)
	}
}

func TestARestartAfterTheRoundsDecisionEvictsTheRecordedPodAtTheNextLaunch(t *testing.T) {
	t.Parallel()
	g, _, loc := roundOverDriftedPod(t)
	name, recorded := loc.Sandbox.Name, loc.Sandbox.PodUID
	r3 := secondRuntime(t, g, func(o *Options) { o.Image = nextImage })()
	if g.pod(name) != nil {
		g.connect(workerToken)
	}
	g.clearActions()
	next := resumeTester(t, g, r3, loc)
	if evicted := evictionsOf(g); !slices.Equal(evicted, []types.UID{types.UID(recorded)}) {
		t.Fatalf("the restarted daemon's launch asked to evict %v, want exactly the pod the round recorded, %s", evicted, recorded)
	}
	if next.Sandbox.PodUID == recorded {
		t.Fatalf("the tester started in the pod the round decided to replace, %s", recorded)
	}
	if other, drifted := imageDrift(g.pod(name), nextImage); drifted {
		t.Fatalf("the successor runs image %s, want the current template's %s", other, nextImage)
	}
}

func TestARestartAfterTheEvictionAdoptsTheSuccessorAndEvictsNothingElse(t *testing.T) {
	t.Parallel()
	g, r2, loc := roundOverDriftedPod(t)
	name, recorded := loc.Sandbox.Name, loc.Sandbox.PodUID
	launching, crash := context.WithCancel(g.ctx)
	defer crash()
	g.onEviction(func(string, types.UID) { crash() })
	if _, err := r2.Resume(launching, &loc, testerResume(t)); err == nil {
		t.Fatal("Resume whose daemon stopped right after the eviction = nil, want it ended before its role started")
	}
	g.onEviction(nil)
	if evicted := evictionsOf(g); !slices.Equal(evicted, []types.UID{types.UID(recorded)}) {
		t.Fatalf("the launch asked to evict %v, want exactly the recorded pod %s", evicted, recorded)
	}
	g.eventually("the controller to make the successor", func() bool {
		pod := g.pod(name)
		return pod != nil && string(pod.UID) != recorded
	})
	successor := g.pod(name).UID
	r3 := secondRuntime(t, g, func(o *Options) { o.Image = nextImage })()
	g.connect(workerToken)
	g.clearActions()
	next := resumeTester(t, g, r3, loc)
	if evicted := evictionsOf(g); len(evicted) > 0 {
		t.Fatalf("the restarted daemon's launch asked to evict %v, want nothing: the successor is built from the current template", evicted)
	}
	if next.Sandbox.PodUID != string(successor) {
		t.Fatalf("the tester started in %s, want the successor %s adopted", next.Sandbox.PodUID, successor)
	}
	if pod := g.pod(name); pod == nil || pod.UID != successor {
		t.Fatalf("the Sandbox holds %v, want the successor %s alone", pod, successor)
	}
	if mark, marked := g.sandbox(name).Annotations[roundDisplacedAnnotation]; marked {
		t.Errorf("the Sandbox still carries the round's decision over %q after the adoption", mark)
	}
}

func TestOrdinaryImageDriftEvictsNothing(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	r2 := restartedOver(t, g, loc, func(o *Options) { o.Image = nextImage })
	g.clearActions()
	next := resumeTester(t, g, r2, loc)
	if next.Sandbox.PodUID != loc.Sandbox.PodUID {
		t.Fatalf("the tester resumed in %s, want the pod it ran in, %s: an image drift is the update round's to act on", next.Sandbox.PodUID, loc.Sandbox.PodUID)
	}
	if evicted := evictionsOf(g); len(evicted) > 0 {
		t.Fatalf("the launch asked to evict %v, want nothing", evicted)
	}
}
