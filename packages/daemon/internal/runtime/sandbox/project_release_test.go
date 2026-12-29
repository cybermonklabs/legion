package sandbox

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func heldRig(t *testing.T, options ...rigOption) (*rig, *atomic.Bool) {
	t.Helper()
	held := &atomic.Bool{}
	opts := append([]rigOption{withOptions(func(o *Options) { o.ProjectReleaseHolds = held.Load })}, options...)
	g := newRig(t, nil, opts...)
	return g, held
}

func madePods(g *rig) []string {
	var made []string
	for _, w := range g.writes() {
		switch {
		case w.verb == "create" && w.resource == "sandboxes":
			made = append(made, w.String())
		case w.verb == "patch" && w.resource == "sandboxes" && strings.Contains(w.patch, `"`+modeRunning+`"`):
			made = append(made, w.String())
		}
	}
	return made
}

func wantReleased(t *testing.T, g *rig, what string, err error) {
	t.Helper()
	if !errors.Is(err, runtime.ErrProjectReleased) {
		t.Fatalf("%s while the project release holds = %v, want runtime.ErrProjectReleased", what, err)
	}
	if made := madePods(g); len(made) != 0 {
		t.Fatalf("%s while the project release holds wrote %v, want nothing that makes a pod", what, made)
	}
}

func TestProjectReleaseHoldsEverySandboxTheRuntimeWouldMake(t *testing.T) {
	t.Parallel()
	t.Run("a launch into an issue with no sandbox", func(t *testing.T) {
		g, held := heldRig(t)
		held.Store(true)
		g.clearActions()
		_, err := g.r.Spawn(g.ctx, workerSpec(t))
		wantReleased(t, g, "the launch", err)
		held.Store(false)
		if loc := g.spawn(workerSpec(t)); g.sandbox(loc.Sandbox.Name) == nil {
			t.Fatal("the launch with the mark clear made no Sandbox")
		}
	})

	t.Run("a relaunch into a suspended sandbox", func(t *testing.T) {
		g, held := heldRig(t)
		spec := workerSpec(t)
		loc := g.spawn(spec)
		name := loc.Sandbox.Name
		if _, err := g.r.suspend(g.ctx, g.sandbox(name)); err != nil {
			t.Fatal(err)
		}
		g.eventually("the suspended Sandbox's pod to go", func() bool { return g.pod(name) == nil })
		held.Store(true)
		g.clearActions()
		spec.Generation, spec.BootToken = 2, "boot-"+string(spec.Claim)+"-g2"
		_, err := g.r.Spawn(g.ctx, spec)
		wantReleased(t, g, "the relaunch", err)
		if mode := g.sandbox(name).mode(); mode != modeSuspended {
			t.Fatalf("the refused relaunch left the Sandbox %s, want it suspended", mode)
		}
		held.Store(false)
		if _, err := g.r.Spawn(g.ctx, spec); err != nil {
			t.Fatalf("the relaunch with the mark clear: %v", err)
		}
		if mode := g.sandbox(name).mode(); mode != modeRunning {
			t.Fatalf("the relaunch with the mark clear left the Sandbox %s, want it running", mode)
		}
	})

	t.Run("a launch of another role into a kept pod", func(t *testing.T) {
		g, held := heldRig(t)
		loc := g.spawn(workerSpec(t))
		name := loc.Sandbox.Name
		spec := roleSpec(t, claim.RoleImplementer)
		g.launcher(spec.Claim)
		held.Store(true)
		g.clearActions()
		_, err := g.r.Spawn(g.ctx, spec)
		wantReleased(t, g, "the launch into the kept pod", err)
		started := func() bool { return countOf(g.sent(spec.Claim), shimwire.TypeLauncherStart) > 0 }
		if started() {
			t.Fatal("the launch into the kept pod started its role while the project release holds")
		}
		if mode := g.sandbox(name).mode(); mode != modeRunning {
			t.Fatalf("the refused launch left the Sandbox %s, want it running", mode)
		}
		held.Store(false)
		if _, err := g.r.Spawn(g.ctx, spec); err != nil {
			t.Fatalf("the launch with the mark clear: %v", err)
		}
		if !started() {
			t.Fatal("the launch with the mark clear sent its role's launcher no start")
		}
	})

	t.Run("a repository cache", func(t *testing.T) {
		g, held := heldRig(t)
		held.Store(true)
		g.clearActions()
		wantReleased(t, g, "the cache", g.r.EnsureRepositoryCache(g.ctx, cacheRepo))
		held.Store(false)
		if err := g.r.EnsureRepositoryCache(g.ctx, cacheRepo); err != nil {
			t.Fatalf("the cache with the mark clear: %v", err)
		}
		if g.sandbox(CacheSandboxName(testProject, cacheRepo)) == nil {
			t.Fatal("the cache with the mark clear made no Sandbox")
		}
	})

	t.Run("a repository cache's pod made again", func(t *testing.T) {
		g, held := heldRig(t)
		if err := g.r.EnsureRepositoryCache(g.ctx, cacheRepo); err != nil {
			t.Fatal(err)
		}
		name := CacheSandboxName(testProject, cacheRepo)
		if _, err := g.r.suspend(g.ctx, g.sandbox(name)); err != nil {
			t.Fatal(err)
		}
		g.eventually("the suspended cache's pod to go", func() bool { return g.pod(name) == nil })
		held.Store(true)
		g.clearActions()
		wantReleased(t, g, "the cache pod made again", g.r.reconcileCachePod(g.ctx, g.sandbox(name), cacheRepo))
		held.Store(false)
		if err := g.r.reconcileCachePod(g.ctx, g.sandbox(name), cacheRepo); err != nil {
			t.Fatalf("the cache pod made again with the mark clear: %v", err)
		}
		if mode := g.sandbox(name).mode(); mode != modeRunning {
			t.Fatalf("the cache pod made again with the mark clear left its Sandbox %s, want it running", mode)
		}
	})

	t.Run("an image probe", func(t *testing.T) {
		g, held := heldRig(t)
		const name = "legion-probe-project-release"
		manifest := func() (*unstructured.Unstructured, error) {
			u := &unstructured.Unstructured{}
			u.SetAPIVersion(sandboxGVR.GroupVersion().String())
			u.SetKind("Sandbox")
			u.SetNamespace(testNamespace)
			u.SetName(name)
			u.SetLabels(map[string]string{labelProject: testProject})
			return u, nil
		}
		held.Store(true)
		g.clearActions()
		_, outcome, created := g.r.createProbe(g.ctx, name, "sha256:probe", manifest, time.Second)
		if created {
			t.Fatal("the probe Sandbox was created while the project release holds")
		}
		wantReleased(t, g, "the probe", outcome.Refusal)
		held.Store(false)
		if _, outcome, created := g.r.createProbe(g.ctx, name, "sha256:probe", manifest, time.Second); !created {
			t.Fatalf("the probe Sandbox with the mark clear was not created: %+v", outcome)
		}
	})

	t.Run("a pod update round's replacement", func(t *testing.T) {
		g, held := heldRig(t)
		loc := g.spawn(workerSpec(t))
		name := loc.Sandbox.Name
		known := runtime.Known{Claim: workerToken, Locator: &loc}
		held.Store(true)
		asked := false
		err := g.r.ReplacePod(g.ctx, known, func(context.Context) error {
			asked = true
			return nil
		})
		if !errors.Is(err, runtime.ErrProjectReleased) || asked {
			t.Fatalf("the replacement while the project release holds = %v (asked whether due: %t), want the refusal before anything", err, asked)
		}
		if mode := g.sandbox(name).mode(); mode != modeRunning {
			t.Fatalf("the refused replacement left the Sandbox %s, want it running", mode)
		}
		held.Store(false)
		connectRoundRoles(g, name)
		if err := g.r.ReplacePod(g.ctx, known, func(context.Context) error { return nil }); err != nil {
			t.Fatalf("the replacement with the mark clear: %v", err)
		}
		assertProjectReleaseUnblocksPodRound(t, g, name, loc.Sandbox.PodUID)
	})

	t.Run("a pod update round's replacement by issue", func(t *testing.T) {
		g, held := heldRig(t)
		loc := g.spawn(workerSpec(t))
		name, pod := loc.Sandbox.Name, loc.Sandbox.PodUID
		held.Store(true)
		asked := false
		err := g.r.ReplaceIssuePod(g.ctx, testTree, pod, func(context.Context) error {
			asked = true
			return nil
		})
		if !errors.Is(err, runtime.ErrProjectReleased) || asked {
			t.Fatalf("the replacement by issue while the project release holds = %v (asked whether due: %t), want the refusal before anything", err, asked)
		}
		if want := "replace " + testTree + "'s pod"; !strings.Contains(err.Error(), want) {
			t.Fatalf("the refusal %q does not name the act, %q", err, want)
		}
		if mode := g.sandbox(name).mode(); mode != modeRunning {
			t.Fatalf("the refused replacement by issue left the Sandbox %s, want it running", mode)
		}
		held.Store(false)
		connectRoundRoles(g, name)
		if err := g.r.ReplaceIssuePod(g.ctx, testTree, pod, func(context.Context) error { return nil }); err != nil {
			t.Fatalf("the replacement by issue with the mark clear: %v", err)
		}
		assertProjectReleaseUnblocksPodRound(t, g, name, pod)
	})
}

func assertProjectReleaseUnblocksPodRound(t *testing.T, g *rig, name, uid string) {
	t.Helper()
	standing, owner := g.pod(name), g.sandbox(name)
	if standing == nil || string(standing.UID) != uid || owner == nil || owner.mode() != modeRunning ||
		owner.Annotations[roundDisplacedAnnotation] != uid || owner.Annotations[roundSandboxUIDAnnotation] != string(owner.UID) {
		t.Fatalf("clearing the release mark must record the original Pod %s on its running Sandbox: Pod %+v, Sandbox %+v",
			uid, standing, owner)
	}
	state, decided, err := readAct(g, uid)
	if err != nil || !decided || state != runtime.ActDecided || len(dueWorkerEvictions(g)) != 0 {
		t.Fatalf("the original Pod must stand while its replacement is pending: decision %v, recorded %t, error %v, eviction UIDs %v",
			state, decided, err, dueWorkerEvictions(g))
	}
}

func TestProjectReleaseRefusesALaunchIntoACoveredPodBeforeRoundPodEnds(t *testing.T) {
	t.Parallel()
	var asked []roundAsk
	g, held := heldRig(t, withRoundPodEnds(true, nil, &asked))
	loc := g.spawn(workerSpec(t))
	name, pod := loc.Sandbox.Name, loc.Sandbox.PodUID
	spec := workerSpec(t)
	spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-tester-g2", resumeSession
	held.Store(true)
	g.clearActions()
	_, err := g.r.Resume(g.ctx, &loc, spec)
	wantReleased(t, g, "the launch into the covered pod", err)
	if len(asked) != 0 {
		t.Fatalf("RoundPodEnds was asked %+v while the project release holds, want refusal first", asked)
	}
	if mode := g.sandbox(name).mode(); mode != modeRunning {
		t.Fatalf("the refused launch left the Sandbox %s, want it running", mode)
	}
	held.Store(false)
	if _, err := g.r.Resume(g.ctx, &loc, spec); err != nil {
		t.Fatalf("the launch into the covered pod with the mark clear: %v", err)
	}
	if want := []roundAsk{{token: workerToken, pod: pod}}; !slices.Equal(asked, want) {
		t.Fatalf("the launch with the mark clear asked RoundPodEnds %+v, want %+v", asked, want)
	}
}

func TestAProjectReleaseDeleteRefusesASandboxWrittenSinceItWasRead(t *testing.T) {
	t.Parallel()
	cache := CacheSandboxName(testProject, cacheRepo)
	for name, tc := range map[string]struct {
		sandbox  string
		objects  func(t *testing.T) []k8sruntime.Object
		start    func(t *testing.T, g *rig)
		deleteIt func(g *rig) error
	}{
		"the controller's": {
			sandbox: SandboxName(controllerToken),
			objects: func(*testing.T) []k8sruntime.Object { return nil },
			start: func(t *testing.T, g *rig) {
				g.spawn(controllerSpec(t))
				setResourceVersion(g, SandboxName(controllerToken), "rv-read")
				g.eventually("the store to hold the Sandbox as read", func() bool { return storedVersion(g, SandboxName(controllerToken)) == "rv-read" })
			},
			deleteIt: func(g *rig) error { return g.r.ReleaseProjectController(g.ctx, controllerToken) },
		},
		"a repository cache's": {
			sandbox: cache,
			objects: func(t *testing.T) []k8sruntime.Object {
				return []k8sruntime.Object{cacheObject(t, cacheRepo, "uid-cache", modeRunning, "")}
			},
			start:    func(*testing.T, *rig) {},
			deleteIt: func(g *rig) error { return g.r.DeleteProjectSandbox(g.ctx, cache) },
		},
	} {
		t.Run(name, func(t *testing.T) {
			var written atomic.Bool
			var g *rig
			hooks := &sandboxHooks{
				beforeDelete: func(name string) {
					if name == tc.sandbox && written.CompareAndSwap(true, false) {
						setResourceVersion(g, name, "rv-written")
					}
				},
				afterGet: func(string) {},
			}
			g = newRig(t, tc.objects(t), withSandboxHooks(hooks))
			g.dyn.PrependReactor("delete", "sandboxes", fenceSandboxDeletes(g))
			tc.start(t, g)

			written.Store(true)
			if err := tc.deleteIt(g); !errors.Is(err, errWrittenSinceRead) || !strings.Contains(err.Error(), tc.sandbox) {
				var stands string
				if s := g.sandbox(tc.sandbox); s != nil {
					stands = fmt.Sprintf("rv %q, deletion %v, labels %v", s.ResourceVersion, s.DeletionTimestamp, s.Labels)
				}
				t.Fatalf("the release's delete of a Sandbox written since it was read = %v, want the refusal naming %s (delete asked: %t; the Sandbox: %s; writes %v)",
					err, tc.sandbox, !written.Load(), stands, g.writes())
			}
			if written.Load() {
				t.Fatal("the Sandbox was never asked to be deleted")
			}
			if g.sandbox(tc.sandbox) == nil {
				t.Fatal("a Sandbox written since the release's delete was decided was deleted")
			}

			g.eventually("the store to hold the Sandbox as written", func() bool { return storedVersion(g, tc.sandbox) == "rv-written" })
			if err := tc.deleteIt(g); err != nil {
				t.Fatalf("the release's delete of a Sandbox unwritten since it was read: %v", err)
			}
			if s := g.sandbox(tc.sandbox); s != nil {
				t.Fatalf("the Sandbox %s, unwritten since the second delete read it, is still there", s.Name)
			}
		})
	}
}

func TestProjectSandboxesFromAPIListsASandboxTheStoreHasNotHeardOf(t *testing.T) {
	t.Parallel()
	held := make(chan struct{})
	close(held)
	g := newRig(t, nil, withoutController(), withHeldSandboxInformer(held, make(chan struct{})))
	late := sandboxObject(t, "legion-legion-legion-300", "uid-late", modeSuspended,
		map[string]string{labelProject: testProject, labelTree: "LEGION-300", labelIssue: "LEGION-300"})
	cache := sandboxObject(t, "legion-legion-cache-late", "uid-cache", modeSuspended,
		map[string]string{labelProject: testProject, labelCache: cacheMarker})
	going := sandboxObject(t, "legion-legion-legion-301", "uid-going", modeSuspended,
		map[string]string{labelProject: testProject, labelTree: "LEGION-301", labelIssue: "LEGION-301"})
	going.SetDeletionTimestamp(&metav1.Time{Time: rigNow})
	other := sandboxObject(t, "legion-widgets-widgets-1", "uid-other", modeSuspended,
		map[string]string{labelProject: "widgets", labelTree: "WIDGETS-1", labelIssue: "WIDGETS-1"})
	for _, object := range []*unstructured.Unstructured{late, cache, going, other} {
		if err := g.dyn.Tracker().Create(sandboxGVR, object, testNamespace); err != nil {
			t.Fatal(err)
		}
	}

	stored, err := g.r.ProjectSandboxes(g.ctx)
	if err != nil || len(stored) != 0 {
		t.Fatalf("the store's list = %+v, %v; want none of the Sandboxes it has not heard of yet", stored, err)
	}
	listed, err := g.r.ProjectSandboxesFromAPI(g.ctx)
	if err != nil {
		t.Fatalf("the API server's list: %v", err)
	}
	want := []runtime.ProjectSandbox{
		{Name: "legion-legion-cache-late", Kind: runtime.ProjectSandboxCache},
		{Name: "legion-legion-legion-300", Kind: runtime.ProjectSandboxIssue, Issue: "LEGION-300", Tree: "LEGION-300"},
	}
	if !slices.Equal(listed, want) {
		t.Fatalf("the API server's list = %+v, want the project's Sandboxes not being deleted, in name order: %+v", listed, want)
	}
}

func TestAProjectReleaseDeletionOfTheControllerIsAnIntendedEnd(t *testing.T) {
	t.Parallel()
	cache, controller := CacheSandboxName(testProject, cacheRepo), SandboxName(controllerToken)
	g := newRig(t, []k8sruntime.Object{
		cacheObject(t, cacheRepo, "uid-cache", modeRunning, ""),
		sandboxObject(t, probeSandboxName, "uid-probe", modeRunning, map[string]string{labelProject: testProject, labelProbe: "image"}),
	})
	g.spawn(controllerSpec(t))
	g.eventually("the pods of the controller, the repository cache and the image probe", func() bool {
		return g.pod(controller) != nil && g.pod(cache) != nil && g.pod(probeSandboxName) != nil
	})
	for _, tc := range []struct {
		name, sandbox string
		release       func() error
	}{
		{"the controller's", controller, func() error { return g.r.ReleaseProjectController(g.ctx, controllerToken) }},
		{"a repository cache's", cache, func() error { return g.r.DeleteProjectSandbox(g.ctx, cache) }},
		{"an image probe's", probeSandboxName, func() error { return g.r.DeleteProjectSandbox(g.ctx, probeSandboxName) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := g.pod(tc.sandbox)
			if err := tc.release(); err != nil {
				t.Fatalf("the release's delete of %s: %v", tc.sandbox, err)
			}
			if g.sandbox(tc.sandbox) != nil {
				t.Fatalf("the Sandbox %s stands after the release's delete", tc.sandbox)
			}
			deleted := metav1.NewTime(rigNow)
			g.update(pod, func(p *corev1.Pod) { p.DeletionTimestamp = &deleted })
			if end := g.awaitEndReading(string(pod.UID)); end.reading != runtime.PodEndOurs || end.words != daemonDeletedAct {
				t.Fatalf("read %+v of the pod of %s once the release deleted its Sandbox, want %s under the act %q", end, tc.sandbox,
					runtime.PodEndOurs, daemonDeletedAct)
			}
		})
	}
	if held := g.intendedEnds(); held != 0 {
		t.Errorf("the runtime holds %d records of an intended end, want none: each record goes with the pod it names", held)
	}
}

func TestProjectReleaseStopsTheExactAPIPodDespiteStaleInformer(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"missing", "stale", "successor in API", "same Pod UID with changed owner"} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil)
			loc := g.spawn(workerSpec(t))
			var target runtime.ProjectSandbox
			g.eventually("the exact worker in the release inventory", func() bool {
				listed, err := g.r.ProjectSandboxes(g.ctx)
				if err != nil {
					return false
				}
				for _, sandbox := range listed {
					if sandbox.Name == loc.Sandbox.Name && sandbox.PodUID == loc.Sandbox.PodUID {
						target = sandbox
						return true
					}
				}
				return false
			})
			pod := g.r.storedPod(target.Name)
			if pod == nil {
				t.Fatal("the inventoried Pod is absent before the control changes the cache")
			}
			cache := g.r.pods.GetStore()
			switch name {
			case "missing":
				if err := cache.Delete(pod); err != nil || g.r.storedPod(target.Name) != nil {
					t.Fatalf("remove the informer Pod: %v", err)
				}
			case "stale":
				old := pod.DeepCopy()
				old.UID = "stale-pod"
				if err := cache.Update(old); err != nil {
					t.Fatalf("replace the informer Pod with the stale Pod: %v", err)
				}
				if cached := g.r.storedPod(target.Name); cached == nil || cached.UID != old.UID {
					t.Fatalf("the informer did not retain the stale Pod: %+v", cached)
				}
			case "successor in API", "same Pod UID with changed owner":
				replacement := pod.DeepCopy()
				if name == "successor in API" {
					replacement.UID = "successor-pod"
				} else {
					found := false
					for i := range replacement.OwnerReferences {
						if string(replacement.OwnerReferences[i].UID) == target.UID {
							replacement.OwnerReferences[i].UID = "successor-sandbox"
							found = true
						}
					}
					if !found {
						t.Fatal("the inventoried Pod lacked its Sandbox owner")
					}
				}
				if _, err := g.kube.CoreV1().Pods(testNamespace).Update(g.ctx, replacement, metav1.UpdateOptions{}); err != nil {
					t.Fatal(err)
				}
			}
			apiPod, err := g.r.apiPod(g.ctx, target.Name)
			if err != nil || (string(apiPod.UID) == target.PodUID) == (name == "successor in API") {
				t.Fatalf("the control changed the wrong Pod: API Pod %+v, error %v", apiPod, err)
			}
			if owner := metav1.GetControllerOf(apiPod); owner == nil ||
				(string(owner.UID) == target.UID) == (name == "same Pod UID with changed owner") {
				t.Fatalf("the control changed the wrong Sandbox owner: %+v", owner)
			}
			state, connected := g.r.launchers.state(loc.Claim, target.PodUID)
			if !connected || state.Child == nil || state.Child.Generation != loc.Sandbox.Generation {
				t.Fatalf("the original launcher lost its child before STOP: %+v", state)
			}
			before := len(g.sent(loc.Claim))
			err = g.r.Stop(runtime.WithProjectReleaseWorker(g.ctx, target), loc)
			var stops []shimwire.LauncherStop
			for _, frame := range g.sent(loc.Claim)[before:] {
				if stop, ok := frame.(shimwire.LauncherStop); ok {
					stops = append(stops, stop)
				}
			}
			if name == "successor in API" || name == "same Pod UID with changed owner" {
				if !errors.Is(err, runtime.ErrProjectStopNotSent) || len(stops) != 0 {
					t.Fatalf("release with %s = %v, STOP frames %+v, want certified pre-frame refusal", name, err, stops)
				}
				return
			}
			if err != nil || len(stops) != 1 || stops[0].Generation != loc.Sandbox.Generation {
				t.Fatalf("release STOP with %s informer Pod = %v, STOP frames %+v, want generation %d once",
					name, err, stops, loc.Sandbox.Generation)
			}
		})
	}
}

func TestProjectReleaseSuspensionDoesNotTakeAnUnselectedIssueWorker(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"original", "successor under same Sandbox UID", "successor under new Sandbox UID", "no recorded Pod"} {
		t.Run(name, func(t *testing.T) {
			g := newRig(t, nil)
			loc := g.spawn(workerSpec(t))
			sandboxName := loc.Sandbox.Name
			owner, err := g.r.sandboxClient().Get(g.ctx, sandboxName, metav1.GetOptions{})
			if err != nil {
				t.Fatal(err)
			}
			original, err := g.r.apiPod(g.ctx, sandboxName)
			if err != nil || original == nil || !ownedBy(original, owner.GetUID()) ||
				string(original.UID) != loc.Sandbox.PodUID || owner.GetUID() == "" {
				t.Fatalf("expected the original Pod and its Sandbox in the API, got %v, %v", original, err)
			}
			target := runtime.ProjectSandbox{Name: sandboxName, UID: string(owner.GetUID()), Kind: runtime.ProjectSandboxIssue,
				Issue: testTree, Tree: testTree, PodUID: loc.Sandbox.PodUID}
			worker := runtime.WithProjectReleaseWorker(g.ctx, target)
			if err := g.r.Stop(worker, loc); err != nil {
				t.Fatalf("STOP of the original generation: %v", err)
			}
			standing := original
			standingOwner := owner.GetUID()
			if name == "no recorded Pod" {
				target.PodUID = ""
			}
			if name == "successor under same Sandbox UID" || name == "successor under new Sandbox UID" {
				standing = original.DeepCopy()
				standing.UID = "successor-worker"
				standing.ResourceVersion = "successor-version"
				if name == "successor under new Sandbox UID" {
					owner.SetUID("successor-owner")
					standingOwner = owner.GetUID()
					standing.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(owner, sandboxGVR.GroupVersion().WithKind("Sandbox"))}
					if err := g.dyn.Tracker().Update(sandboxGVR, owner, testNamespace); err != nil {
						t.Fatal(err)
					}
				}
				if err := g.kube.Tracker().Update(podsGVR, standing, testNamespace); err != nil {
					t.Fatal(err)
				}
			}
			seen, err := g.r.apiPod(g.ctx, sandboxName)
			if err != nil || seen == nil || seen.UID != standing.UID || !ownedBy(seen, standingOwner) || terminal(seen) {
				t.Fatalf("fixture did not install the standing worker before deletion: %+v, %v", seen, err)
			}
			ctx, cancel := context.WithTimeout(runtime.WithProjectReleaseWorker(g.ctx, target), 5*time.Second)
			defer cancel()
			err = g.r.SuspendIssue(ctx, target.Issue, target.Tree, func(context.Context) (bool, error) { return true, nil })
			pod, podErr := g.r.apiPod(ctx, sandboxName)
			now := g.sandbox(sandboxName)
			if name == "original" {
				if err != nil || now != nil || podErr != nil || pod != nil {
					t.Fatalf("original release: error %v, parent %v, Pod %v/%v", err, now, pod, podErr)
				}
				return
			}
			if err == nil || now == nil || now.UID != standingOwner || now.mode() != modeRunning ||
				podErr != nil || pod == nil || pod.UID != standing.UID || !ownedBy(pod, standingOwner) ||
				pod.DeletionTimestamp != nil || terminal(pod) {
				t.Fatalf("release of an unselected worker did not leave it standing: release %v, parent %v, Pod %v/%v",
					err, now, pod, podErr)
			}
		})
	}
}

func TestProjectReleaseCanOnlyProvePodAbsenceWithoutTheHistoricalTree(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"absent Pod", "successor at the original Pod name"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			loc := g.spawn(workerSpec(t))
			podName := loc.Sandbox.Name
			target := runtime.ProjectSandbox{Name: podName, Kind: runtime.ProjectSandboxIssue,
				Issue: testTree, PodUID: loc.Sandbox.PodUID}
			ctx := runtime.WithProjectReleaseWorker(g.ctx, target)
			original, err := g.r.apiPod(ctx, podName)
			if err != nil || original == nil || string(original.UID) != target.PodUID || terminal(original) {
				t.Fatalf("wanted the original live Pod: %+v, %v", original, err)
			}
			observation, err := g.r.Probe(ctx, loc)
			if err == nil && observation.Kind == runtime.Gone {
				t.Fatalf("a missing tree proved a live original ended: %+v", observation)
			}
			if err := g.r.Stop(ctx, loc); !errors.Is(err, runtime.ErrProjectStopNotSent) {
				t.Fatalf("the original STOP did not require its historical tree: %v", err)
			}
			g.reportLauncher(loc.Claim, shimwire.LauncherState{LastExit: &shimwire.LauncherExit{
				Generation: loc.Sandbox.Generation, Code: 143,
			}})
			observation, err = g.r.Probe(ctx, loc)
			if err == nil && observation.Kind == runtime.Gone {
				t.Fatalf("an exit frame alone proved a present Pod ended without its owner tree: %+v", observation)
			}
			if name == "absent Pod" {
				if err := g.kube.Tracker().Delete(podsGVR, testNamespace, podName); err != nil {
					t.Fatal(err)
				}
			} else {
				successor := original.DeepCopy()
				successor.UID = "successor-pod"
				if err := g.kube.Tracker().Update(podsGVR, successor, testNamespace); err != nil {
					t.Fatal(err)
				}
			}
			observation, err = g.r.Probe(ctx, loc)
			if err != nil || observation.Kind != runtime.Gone || observation.Displaced || observation.At.IsZero() ||
				observation.Locator.Incarnation != loc.Incarnation || observation.Locator.Sandbox.PodUID != target.PodUID {
				t.Fatalf("the fresh API could not prove absence of the original UID without a historical tree: %+v, %v", observation, err)
			}
			for _, frame := range g.sent(loc.Claim) {
				if _, stopped := frame.(shimwire.LauncherStop); stopped {
					t.Fatalf("proof of historical absence sent STOP: %+v", frame)
				}
			}
			if name != "absent Pod" {
				current, err := g.r.apiPod(ctx, podName)
				if err != nil || current == nil || current.UID != "successor-pod" || terminal(current) {
					t.Fatalf("fresh absence proof changed the successor: %+v, %v", current, err)
				}
			}
		})
	}
}

func TestProjectReleaseProbeUsesTheAPIForItsOriginalProcess(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	name := loc.Sandbox.Name
	owner, err := g.r.sandboxClient().Get(g.ctx, name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	target := runtime.ProjectSandbox{Name: name, UID: string(owner.GetUID()), Kind: runtime.ProjectSandboxIssue,
		Issue: testTree, Tree: testTree, PodUID: loc.Sandbox.PodUID}
	pod := g.r.storedPod(name)
	if pod == nil || !ownedBy(pod, owner.GetUID()) || string(pod.UID) != loc.Sandbox.PodUID {
		t.Fatalf("the fixture did not cache the original Pod: %+v", pod)
	}
	if err := g.r.pods.GetStore().Delete(pod); err != nil || g.r.storedPod(name) != nil {
		t.Fatalf("the informer still holds the original worker: %v", err)
	}
	standing, err := g.r.apiPod(g.ctx, name)
	state, connected := g.r.launchers.state(loc.Claim, loc.Sandbox.PodUID)
	if err != nil || standing == nil || standing.UID != pod.UID || terminal(standing) ||
		!connected || state.Child == nil || state.Child.Generation != loc.Sandbox.Generation {
		t.Fatalf("the worker must still stand in the API with its original generation: %+v, %+v, %v", standing, state, err)
	}
	ctx := runtime.WithProjectReleaseWorker(g.ctx, target)
	before, err := g.r.Probe(ctx, loc)
	if err != nil || before.Kind == runtime.Gone || before.Kind == runtime.NotRecordedProcess {
		t.Errorf("the stale cache ended a live original launch: %+v, %v", before, err)
	}
	watching, cancel := context.WithCancel(g.ctx)
	defer cancel()
	observations, err := g.r.Observe(watching)
	if err != nil {
		t.Fatal(err)
	}
	ordinary := next(t, observations)
	if ordinary.Kind != runtime.Gone || ordinary.Displaced || ordinary.At.IsZero() ||
		ordinary.Locator.Claim != loc.Claim || ordinary.Locator.Incarnation != loc.Incarnation {
		t.Fatalf("ordinary observation did not emit the false end of the exact live generation: %+v", ordinary)
	}
	stillRunning, err := g.r.apiPod(g.ctx, name)
	state, connected = g.r.launchers.state(loc.Claim, loc.Sandbox.PodUID)
	if err != nil || stillRunning == nil || stillRunning.UID != pod.UID || terminal(stillRunning) ||
		!connected || state.Child == nil || state.Child.Generation != loc.Sandbox.Generation {
		t.Fatalf("the worker changed while ordinary observation ran: %+v, %+v, %v", stillRunning, state, err)
	}
	t.Logf("ordinary watch emitted %s for original claim %s, incarnation %s, while its API Pod and launcher still reported it live",
		ordinary.Kind, ordinary.Locator.Claim, ordinary.Locator.Incarnation)
	standing.Status.Phase = corev1.PodFailed
	if err := g.kube.Tracker().Update(podsGVR, standing, testNamespace); err != nil {
		t.Fatal(err)
	}
	after, err := g.r.Probe(ctx, loc)
	if err != nil || after.Kind != runtime.Gone || after.Locator.Incarnation != loc.Incarnation {
		t.Fatalf("a fresh terminal status must end the original process: %+v, %v", after, err)
	}
}

func TestProjectReleaseCanRemoveAConfirmedPodlessIssueSandbox(t *testing.T) {
	t.Parallel()
	name := SandboxName(workerToken)
	object := sandboxObject(t, name, "podless-owner", modeSuspended,
		map[string]string{labelProject: testProject, labelTree: testTree, labelIssue: testTree})
	g := newRig(t, []k8sruntime.Object{object}, withoutController())
	target := runtime.ProjectSandbox{Name: name, UID: string(object.GetUID()), Kind: runtime.ProjectSandboxIssue, Issue: testTree, Tree: testTree}
	if pod, err := g.r.apiPod(g.ctx, name); err != nil || pod != nil {
		t.Fatalf("the Podless control must start without a Pod: %+v, %v", pod, err)
	}
	ctx, cancel := context.WithTimeout(runtime.WithProjectReleaseWorker(g.ctx, target), 5*time.Second)
	defer cancel()
	if err := g.r.SuspendIssue(ctx, target.Issue, target.Tree, func(context.Context) (bool, error) { return true, nil }); err != nil {
		t.Fatal(err)
	}
	if standing := g.sandbox(name); standing != nil {
		t.Fatalf("the original Podless Sandbox still stands: %+v", standing)
	}
}

func TestProjectReleaseStopsTheOriginalProcessWhenInventoryMissesTheSandbox(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	name := loc.Sandbox.Name
	pod := g.r.storedPod(name)
	cached, err := g.r.storedObject(name)
	if err != nil || pod == nil || cached == nil || !ownedBy(pod, cached.GetUID()) ||
		string(pod.UID) != loc.Sandbox.PodUID {
		t.Fatalf("the fixture did not start over the original Pod and Sandbox: %v, %v, %v", pod, cached, err)
	}
	if err := g.r.pods.GetStore().Delete(pod); err != nil {
		t.Fatal(err)
	}
	if err := g.r.sandboxes.GetStore().Delete(cached); err != nil {
		t.Fatal(err)
	}
	standing, err := g.r.apiPod(g.ctx, name)
	if err != nil || standing == nil || standing.UID != pod.UID || terminal(standing) {
		t.Fatalf("the original Pod disappeared from the API: %v, %v", standing, err)
	}
	if cached, err := g.r.storedObject(name); err != nil || cached != nil || g.r.storedPod(name) != nil {
		t.Fatalf("the informer miss was not installed: Sandbox %v, error %v", cached, err)
	}
	target := runtime.ProjectSandbox{Name: name, Kind: runtime.ProjectSandboxIssue, Issue: testTree, Tree: testTree, PodUID: loc.Sandbox.PodUID}
	before := len(g.sent(loc.Claim))
	err = g.r.Stop(runtime.WithProjectReleaseWorker(g.ctx, target), loc)
	var stops []shimwire.LauncherStop
	for _, frame := range g.sent(loc.Claim)[before:] {
		if stop, ok := frame.(shimwire.LauncherStop); ok {
			stops = append(stops, stop)
		}
	}
	if err != nil || len(stops) != 1 || stops[0].Generation != loc.Sandbox.Generation {
		t.Fatalf("release over an inventory miss: error %v, frames %+v, want one STOP to original generation %d",
			err, stops, loc.Sandbox.Generation)
	}
}
