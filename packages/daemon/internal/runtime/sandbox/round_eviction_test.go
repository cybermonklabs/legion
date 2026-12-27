package sandbox

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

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
	return roundOver(t, func(o *Options) { o.Image = nextImage }, options...)
}

func roundOver(t *testing.T, now func(*Options), options ...rigOption) (*rig, *Runtime, runtime.Locator) {
	t.Helper()
	g := newRig(t, nil, options...)
	loc := g.spawn(workerSpec(t))
	r2 := restartedOver(t, g, loc, now)
	if drifted := driftOf(t, g, r2, loc); len(drifted) == 0 {
		t.Fatal("PodDrift of the running pod is empty, so this case proves nothing: no round would replace it")
	}
	if _, err := r2.ReplaceIssuePod(g.ctx, testTree, loc.Sandbox.PodUID, stillDue); err != nil {
		t.Fatalf("ReplaceIssuePod: %v", err)
	}
	return g, r2, loc
}

// successorBeforeTheLaunch ends the recorded pod from outside, as a node drain does, so the
// controller builds its successor from the template the Sandbox records, before any launch.
func successorBeforeTheLaunch(t *testing.T, g *rig, r *Runtime, name, recorded string) types.UID {
	t.Helper()
	if err := g.kube.Tracker().Delete(podsGVR, testNamespace, name); err != nil {
		t.Fatal(err)
	}
	var successor types.UID
	g.eventually("the controller to build a successor from the template the Sandbox records, and the store to see it", func() bool {
		pod := r.storedPod(name)
		if pod == nil || string(pod.UID) == recorded {
			return false
		}
		successor = pod.UID
		return true
	})
	return successor
}

// successorAfterTheLaunchsRead puts a pod built from the template the Sandbox records in place of
// the recorded one at the launch's read of the recorded pod: the read answers the recorded pod, and
// the successor stands before the launch writes its template.
func successorAfterTheLaunchsRead(g *rig, name string, successor types.UID) *atomic.Bool {
	var armed, fired atomic.Bool
	g.kube.PrependReactor("*", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		if verb := a.GetVerb(); verb == "create" || verb == "update" || verb == "patch" {
			armed.Store(true)
		}
		return false, nil, nil
	})
	g.kube.PrependReactor("get", "pods", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		if a.(k8stesting.GetAction).GetName() != name || !armed.Load() || !fired.CompareAndSwap(false, true) {
			return false, nil, nil
		}
		stored, err := g.kube.Tracker().Get(podsGVR, testNamespace, name)
		if err != nil {
			return true, nil, err
		}
		read := stored.(*corev1.Pod).DeepCopy()
		g.update(read, func(p *corev1.Pod) { p.UID = successor })
		return true, read, nil
	})
	return &fired
}

// successorAtTheTemplateWrite puts a pod built from the template the launch read in place of the
// recorded one once the launch has written its template: the pod the controller builds where the
// recorded one ends between the launch's read and its write. The launch observes the same state
// whether or not it reads the recorded pod before its write.
func successorAtTheTemplateWrite(g *rig, r *Runtime, name string, successor types.UID) *atomic.Bool {
	var fired atomic.Bool
	r.launchAfterTemplate = func(context.Context, runtime.GatewayClassTarget) {
		pod := g.pod(name)
		if pod == nil || !fired.CompareAndSwap(false, true) {
			return
		}
		g.update(pod, func(p *corev1.Pod) { p.UID = successor })
		g.eventually("the pod store to hold the successor", func() bool {
			stored := r.storedPod(name)
			return stored != nil && stored.UID == successor
		})
	}
	return &fired
}

func templateRunsImage(s *sandbox, image string) bool {
	_, other := imageOtherThan(&s.Spec.PodTemplate.Spec, image)
	return !other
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

func TestASuccessorIsJudgedByTheDriftTheSweepReadsAgainstTheTemplateItWasBuiltFrom(t *testing.T) {
	t.Parallel()
	compatible := func(o *Options) { o.Image = nextImage }
	breaking := func(o *Options) { o.Image, o.Pod.ServiceAccount = nextImage, otherAccount }
	const (
		beforeTheLaunch = iota
		afterTheRead
		atTheTemplateWrite
	)
	for name, tc := range map[string]struct {
		now       func(*Options)
		arrives   int
		replaceIt bool
	}{
		"compatible drift, the successor built before the launch":                 {now: compatible},
		"compatible drift, the successor built after the launch read its pod":     {now: compatible, arrives: afterTheRead},
		"compatible drift, the successor built from the template the launch read": {now: compatible, arrives: atTheTemplateWrite},
		"replacing drift, the successor built before the launch":                  {now: breaking, replaceIt: true},
		"replacing drift, the successor built after the launch read its pod":      {now: breaking, arrives: afterTheRead, replaceIt: true},
		"replacing drift, the successor built from the template the launch read":  {now: breaking, arrives: atTheTemplateWrite, replaceIt: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g, r2, loc := roundOver(t, tc.now)
			sandboxName, recorded := loc.Sandbox.Name, loc.Sandbox.PodUID
			spec := testerResume(t)
			successor := types.UID("uid-pod-successor")
			if tc.arrives != beforeTheLaunch {
				var fired *atomic.Bool
				if tc.arrives == afterTheRead {
					fired = successorAfterTheLaunchsRead(g, sandboxName, successor)
				} else {
					fired = successorAtTheTemplateWrite(g, r2, sandboxName, successor)
				}
				g.clearActions()
				_, err := r2.Resume(g.ctx, &loc, spec)
				r2.launchAfterTemplate = nil
				if !fired.Load() {
					t.Fatal("the successor never took the recorded pod's place during the launch, so this case proves nothing")
				}
				if err == nil || !strings.Contains(err.Error(), "is not built from the template this launch wrote") {
					t.Fatalf("Resume = %v, want it failed closed: the pod in place of the recorded one was built from the template the launch read", err)
				}
				if s := g.sandbox(sandboxName); templateRunsImage(s, nextImage) || s.mode() != modeRunning {
					t.Fatalf("after the failed launch the Sandbox is %s and its template runs image %s; want it Running with the template the launch read restored",
						s.mode(), s.Spec.PodTemplate.Spec.Containers[0].Image)
				}
				if pod := g.pod(sandboxName); pod == nil || pod.UID != successor || pod.DeletionTimestamp != nil {
					t.Fatalf("the successor is %v, want %s standing untouched", pod, successor)
				}
				if evicted := evictionsOf(g); !slices.Equal(evicted, []types.UID{types.UID(recorded)}) {
					t.Fatalf("the launch asked to evict %v, want only the recorded pod %s", evicted, recorded)
				}
				if startedGeneration(g, spec.Generation) {
					t.Fatalf("the tester's generation %d was started, want no role started", spec.Generation)
				}
				g.connect(workerToken)
			} else {
				successor = successorBeforeTheLaunch(t, g, r2, sandboxName, recorded)
			}

			g.clearActions()
			next, err := r2.Resume(g.ctx, &loc, spec)
			if !tc.replaceIt {
				if err != nil {
					t.Fatalf("Resume into a successor whose drift is compatible: %v, want it adopted", err)
				}
				if next.Sandbox.PodUID != string(successor) {
					t.Fatalf("the tester started in %s, want the successor %s adopted", next.Sandbox.PodUID, successor)
				}
				if evicted := evictionsOf(g); len(evicted) > 0 {
					t.Fatalf("the adopting launch asked to evict %v, want nothing", evicted)
				}
				s := g.sandbox(sandboxName)
				if templateRunsImage(s, nextImage) {
					t.Errorf("the Sandbox's template runs %s after the adoption, want the template the successor was built from kept as its record", nextImage)
				}
				if mark, marked := s.Annotations[roundDisplacedAnnotation]; marked {
					t.Errorf("the Sandbox still carries the round's decision over %q after the adoption", mark)
				}
				reasons, err := r2.IssuePodDrift(g.ctx, testTree, string(successor), []claim.Role{claim.RoleTester})
				if err != nil || len(reasons) == 0 || reasons.OpensRound() {
					t.Fatalf("the sweep's drift of the adopted successor = %q, %v; want its compatible drift, which opens no round", reasons.Texts(), err)
				}
				return
			}
			var awaiting *runtime.AwaitingPodRound
			if !errors.As(err, &awaiting) || awaiting.Pod.Sandbox == nil || awaiting.Pod.Sandbox.PodUID != string(successor) {
				t.Fatalf("Resume into a successor whose drift replaces it = %v, want it refused to wait for the successor %s's own round", err, successor)
			}
			if wrote := g.writes(); len(wrote) > 0 {
				t.Fatalf("the refused launch wrote %v, want nothing written", wrote)
			}
			reasons, err := r2.IssuePodDrift(g.ctx, testTree, string(successor), []claim.Role{claim.RoleTester})
			if err != nil || !reasons.Breaks() || !slices.Contains(reasons.Kinds(), runtime.DriftAccount) {
				t.Fatalf("the sweep's drift of the successor = %q, %v; want its account drift, which replaces it", reasons.Texts(), err)
			}
			if _, err := r2.ReplaceIssuePod(g.ctx, testTree, string(successor), stillDue); err != nil {
				t.Fatalf("the successor's own round: %v", err)
			}
			g.clearActions()
			next = resumeTester(t, g, r2, loc)
			if evicted := evictionsOf(g); !slices.Equal(evicted, []types.UID{successor}) {
				t.Fatalf("the launch after the successor's round asked to evict %v, want exactly the UID that round recorded, %s", evicted, successor)
			}
			pod := g.pod(sandboxName)
			if next.Sandbox.PodUID == string(successor) || pod == nil || string(pod.UID) != next.Sandbox.PodUID {
				t.Fatalf("the tester started in %s and the Sandbox holds %v, want a new pod in place of %s", next.Sandbox.PodUID, pod, successor)
			}
			if drifted := driftOf(t, g, r2, next); len(drifted) > 0 {
				t.Errorf("PodDrift of the pod after the successor's round = %q, want nothing", drifted)
			}
		})
	}
}

func TestALaunchWritesNoTemplateOnceThePodItRecordedIsGoingOrGone(t *testing.T) {
	t.Parallel()
	for name, edit := range map[string]func(*corev1.Pod){
		"another pod in its place": func(p *corev1.Pod) { p.UID = "uid-pod-in-its-place" },
		"the pod ending": func(p *corev1.Pod) {
			now := metav1.Now()
			p.DeletionTimestamp = &now
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g, r2, loc := roundOverDriftedPod(t)
			sandboxName := loc.Sandbox.Name
			var edited atomic.Bool
			g.kube.PrependReactor("*", "secrets", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
				if verb := a.GetVerb(); (verb == "create" || verb == "update" || verb == "patch") && edited.CompareAndSwap(false, true) {
					if pod := g.pod(sandboxName); pod != nil {
						g.update(pod, edit)
					}
				}
				return false, nil, nil
			})
			g.clearActions()
			_, err := r2.Resume(g.ctx, &loc, testerResume(t))
			if !edited.Load() {
				t.Fatal("the launch wrote no launcher secret before its template, so this case proves nothing")
			}
			if err == nil || !strings.Contains(err.Error(), "so this launch writes nothing") {
				t.Fatalf("Resume = %v, want it failed closed before its template write", err)
			}
			if wrote := steps(t, g.writes(), sandboxName); slices.Contains(wrote, "write template") {
				t.Fatalf("the launch wrote %v, want no template written", wrote)
			}
			if evicted := evictionsOf(g); len(evicted) > 0 {
				t.Fatalf("the launch asked to evict %v, want nothing", evicted)
			}
			if templateRunsImage(g.sandbox(sandboxName), nextImage) {
				t.Fatalf("the Sandbox's template runs %s, want the template the launch read kept", nextImage)
			}
		})
	}
}

func TestAControllerPodIsReplacedAsOnMainWithNoEviction(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	spec := controllerSpec(t)
	loc := g.spawn(spec)
	name := loc.Sandbox.Name
	r2 := secondRuntime(t, g, func(o *Options) { o.Pod.ServiceAccount = otherAccount })()
	g.connectRunning(spec.Claim, loc.Sandbox.Generation)
	g.eventually("the controller's launcher to report its child to the restarted daemon", func() bool {
		state, connected := r2.launchers.state(spec.Claim, loc.Sandbox.PodUID)
		return connected && state.Child != nil
	})
	spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-g2", controllerSession
	g.clearActions()
	next, err := r2.Resume(g.ctx, &loc, spec)
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if next.Sandbox.PodUID == loc.Sandbox.PodUID {
		t.Fatalf("the controller resumed in its drifted pod %s, want it replaced", loc.Sandbox.PodUID)
	}
	if evicted := evictionsOf(g); len(evicted) > 0 {
		t.Fatalf("the controller's replacement asked to evict %v, want no eviction: the grant to evict covers the project's workers alone", evicted)
	}
	if wrote := steps(t, g.writes(), name); len(wrote) == 0 || wrote[0] != "suspend" {
		t.Fatalf("the controller's replacement wrote %v, want it to suspend its Sandbox first, as on main", wrote)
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
	_, err := g.r.ReplaceIssuePod(bounded, testTree, pod, stillDue)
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
			if !templateRunsImage(g.sandbox(sandboxName), nextImage) {
				t.Errorf("the Sandbox's template no longer runs %s after the adoption, want the template the launch wrote kept: the pod was built from it", nextImage)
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
	if _, err := r2.ReplaceIssuePod(g.ctx, testTree, recorded, stillDue); err != nil {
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
