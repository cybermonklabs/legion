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

func TestProjectReleaseHoldsWarmPoolCreation(t *testing.T) {
	t.Parallel()
	var held atomic.Bool
	g := newWarmRig(t, 1, withOptions(func(o *Options) { o.ProjectReleaseHolds = held.Load }))
	g.awaitReadyGuests(1)
	held.Store(true)
	g.clearActions()
	err := g.r.makeGuest(g.ctx, warmRepo, map[string]bool{})
	wantReleased(t, g, "creating a warm guest", err)
	held.Store(false)
	if err := g.r.makeGuest(g.ctx, warmRepo, map[string]bool{}); err != nil {
		t.Fatalf("create a warm guest with the mark clear: %v", err)
	}
	if made := madePods(g); len(made) != 2 {
		t.Fatalf("creating the warm guest made %v, want one Sandbox create and one Running patch", made)
	}
}

func TestProjectPauseHoldsWarmPoolAfterReleaseCompletion(t *testing.T) {
	t.Parallel()
	var releasing, paused atomic.Bool
	g := newWarmRig(t, 1, withOptions(func(o *Options) {
		o.ProjectReleaseHolds, o.Paused = releasing.Load, paused.Load
	}))
	g.awaitReadyGuests(1)
	releasing.Store(true)
	paused.Store(true)
	releasing.Store(false)
	g.clearActions()
	if err := g.r.makeGuest(g.ctx, warmRepo, map[string]bool{}); err != nil {
		t.Fatalf("check the warm pool after release but during pause: %v", err)
	}
	if made := madePods(g); len(made) != 0 {
		t.Fatalf("the still-paused project created or started a Sandbox: %v", made)
	}
	paused.Store(false)
	if err := g.r.makeGuest(g.ctx, warmRepo, map[string]bool{}); err != nil {
		t.Fatalf("create a warm guest after resume: %v", err)
	}
	if made := madePods(g); len(made) != 2 {
		t.Fatalf("creating the warm guest after resume made %v, want one create and one Running patch", made)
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
		_, err := g.r.ReplacePod(g.ctx, known, func(context.Context) error {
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
		g.connectEveryRole(name)
		if _, err := g.r.ReplacePod(g.ctx, known, func(context.Context) error { return nil }); err != nil {
			t.Fatalf("the replacement with the mark clear: %v", err)
		}
		if s := g.sandbox(name); s.mode() != modeRunning || s.Annotations[roundDisplacedAnnotation] != loc.Sandbox.PodUID {
			t.Fatalf("the replacement with the mark clear left the Sandbox %s naming %q for its round, want it running and naming %s",
				s.mode(), s.Annotations[roundDisplacedAnnotation], loc.Sandbox.PodUID)
		}
	})

	t.Run("a pod update round's replacement by issue", func(t *testing.T) {
		g, held := heldRig(t)
		loc := g.spawn(workerSpec(t))
		name, pod := loc.Sandbox.Name, loc.Sandbox.PodUID
		held.Store(true)
		asked := false
		_, err := g.r.ReplaceIssuePod(g.ctx, testTree, pod, func(context.Context) error {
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
		g.connectEveryRole(name)
		if _, err := g.r.ReplaceIssuePod(g.ctx, testTree, pod, func(context.Context) error { return nil }); err != nil {
			t.Fatalf("the replacement by issue with the mark clear: %v", err)
		}
		if s := g.sandbox(name); s.mode() != modeRunning || s.Annotations[roundDisplacedAnnotation] != pod {
			t.Fatalf("the replacement by issue with the mark clear left the Sandbox %s naming %q for its round, want it running and naming %s",
				s.mode(), s.Annotations[roundDisplacedAnnotation], pod)
		}
	})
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
	g.connectEveryRole(name)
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
