package sandbox

import (
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const projectPause int64 = 7

func pauseHeldRig(t *testing.T, objects []k8sruntime.Object, options ...rigOption) (*rig, *atomic.Bool) {
	t.Helper()
	held := &atomic.Bool{}
	opts := append([]rigOption{withOptions(func(o *Options) { o.PauseHoldsSandboxes = held.Load })}, options...)
	return newRig(t, objects, opts...), held
}

func wantPauseHeld(t *testing.T, g *rig, what string, err error) {
	t.Helper()
	if !errors.Is(err, runtime.ErrPauseHoldsSandboxes) {
		t.Fatalf("%s while the pause holds the Sandboxes = %v, want runtime.ErrPauseHoldsSandboxes", what, err)
	}
	if made := madePods(g); len(made) != 0 {
		t.Fatalf("%s while the pause holds the Sandboxes wrote %v, want nothing that makes a pod", what, made)
	}
}

func addSandboxes(t *testing.T, g *rig, objects ...*unstructured.Unstructured) {
	t.Helper()
	for _, object := range objects {
		if err := g.dyn.Tracker().Create(sandboxGVR, object, testNamespace); err != nil {
			t.Fatal(err)
		}
	}
}

func parkedSandbox(t *testing.T) *unstructured.Unstructured {
	return sandboxObject(t, "legion-legion-legion-300", "uid-parked", modeSuspended,
		map[string]string{labelProject: testProject, labelTree: "LEGION-300", labelIssue: "LEGION-300"})
}

func sortedNames(names []string) []string { return slices.Sorted(slices.Values(names)) }

func TestAPauseThatSuspendsRunningStopsTheTurnAndItsResumeBringsTheAgentBack(t *testing.T) {
	t.Parallel()

	t.Run("the pause suspends each running Sandbox, a turn under way included, holds them, and the resume brings the agent back", func(t *testing.T) {
		t.Parallel()
		g, held := pauseHeldRig(t, nil)
		spec := workerSpec(t)
		loc := g.spawn(spec)
		name := loc.Sandbox.Name
		if err := g.r.EnsureRepositoryCache(g.ctx, cacheRepo); err != nil {
			t.Fatal(err)
		}
		cache := CacheSandboxName(testProject, cacheRepo)
		launched := CacheSandboxName(testProject, spec.Repository)
		project := []string{name, launched, cache}
		parked, other := parkedSandbox(t), sandboxObject(t, "legion-widgets-widgets-1", "uid-other", modeRunning,
			map[string]string{labelProject: "widgets", labelTree: "WIDGETS-1", labelIssue: "WIDGETS-1"})
		addSandboxes(t, g, parked, other)
		if obs, err := g.r.Probe(g.ctx, loc); err != nil || obs.Kind != runtime.Alive {
			t.Fatalf("the role's turn before the pause is %s (%v), want alive", obs.Kind, err)
		}

		held.Store(true)
		g.clearActions()
		suspended, err := g.r.SuspendProject(g.ctx, projectPause)
		if err != nil {
			t.Fatalf("suspend the project: %v", err)
		}
		if want := sortedNames(project); !slices.Equal(sortedNames(suspended), want) {
			t.Fatalf("the pause suspended %v, want the project's running Sandboxes %v", suspended, want)
		}
		for _, running := range project {
			if mode := g.sandbox(running).mode(); mode != modeSuspended {
				t.Fatalf("after the pause the Sandbox %s is %s, want it suspended", running, mode)
			}
		}
		g.eventually("the paused role's turn to end with its pod", func() bool {
			obs, err := g.r.Probe(g.ctx, loc)
			return err == nil && endsProcess(obs.Kind)
		})
		g.eventually("the paused Sandboxes' pods to go", func() bool {
			return g.pod(name) == nil && g.pod(launched) == nil && g.pod(cache) == nil
		})

		g.clearActions()
		_, err = g.r.Spawn(g.ctx, nextGeneration(spec, spec.Generation+1))
		wantPauseHeld(t, g, "the relaunch of the stopped role", err)
		g.clearActions()
		wantPauseHeld(t, g, "the repository cache's pod made again", g.r.reconcileCachePod(g.ctx, g.sandbox(cache), cacheRepo))
		for _, still := range project {
			if mode := g.sandbox(still).mode(); mode != modeSuspended {
				t.Fatalf("while the pause holds, the Sandbox %s is %s, want it suspended", still, mode)
			}
		}

		g.clearActions()
		restored, err := g.r.RestoreProject(g.ctx, projectPause)
		if err != nil {
			t.Fatalf("restore the project: %v", err)
		}
		if want := sortedNames(project); !slices.Equal(sortedNames(restored), want) {
			t.Fatalf("the resume restored %v, want the Sandboxes the pause suspended, %v", restored, want)
		}
		for _, back := range project {
			if mode := g.sandbox(back).mode(); mode != modeRunning {
				t.Fatalf("after the resume the Sandbox %s is %s, want it running", back, mode)
			}
		}
		if mode := g.sandbox(parked.GetName()).mode(); mode != modeSuspended {
			t.Fatalf("after the resume the Sandbox suspended before the pause is %s, want it suspended", mode)
		}
		if mode := g.sandbox(other.GetName()).mode(); mode != modeRunning {
			t.Fatalf("after the resume the other project's Sandbox is %s, want it running as it was", mode)
		}

		held.Store(false)
		next := g.relaunchOnNewPod(loc, &spec)
		if obs, err := g.r.Probe(g.ctx, next); err != nil || obs.Kind != runtime.Alive {
			t.Fatalf("the role relaunched after the resume is %s (%v), want alive", obs.Kind, err)
		}
	})

	t.Run("a patch that fails names its Sandbox and leaves the others suspended", func(t *testing.T) {
		t.Parallel()
		g, _ := pauseHeldRig(t, nil)
		spec := workerSpec(t)
		loc := g.spawn(spec)
		if err := g.r.EnsureRepositoryCache(g.ctx, cacheRepo); err != nil {
			t.Fatal(err)
		}
		cache := CacheSandboxName(testProject, cacheRepo)
		refused := errors.New("the API server refused the patch")
		g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
			if a.(k8stesting.PatchAction).GetName() == cache {
				return true, nil, refused
			}
			return false, nil, nil
		})
		suspended, err := g.r.SuspendProject(g.ctx, projectPause)
		if !errors.Is(err, refused) || !strings.Contains(err.Error(), cache) {
			t.Fatalf("the suspension with a refused patch = %v, want the refusal, naming %s", err, cache)
		}
		want := sortedNames([]string{loc.Sandbox.Name, CacheSandboxName(testProject, spec.Repository)})
		if !slices.Equal(sortedNames(suspended), want) {
			t.Fatalf("the suspension with a refused patch suspended %v, want %v", suspended, want)
		}
		for _, through := range want {
			if mode := g.sandbox(through).mode(); mode != modeSuspended {
				t.Fatalf("the Sandbox %s whose patch went through is %s, want it suspended", through, mode)
			}
		}
		if mode := g.sandbox(cache).mode(); mode != modeRunning {
			t.Fatalf("the Sandbox %s whose patch was refused is %s, want it running", cache, mode)
		}
	})

	t.Run("the record of the suspended Sandboxes survives a restart of the daemon", func(t *testing.T) {
		t.Parallel()
		g, _ := pauseHeldRig(t, nil)
		spec := workerSpec(t)
		loc := g.spawn(spec)
		name := loc.Sandbox.Name
		if err := g.r.EnsureRepositoryCache(g.ctx, cacheRepo); err != nil {
			t.Fatal(err)
		}
		cache := CacheSandboxName(testProject, cacheRepo)
		launched := CacheSandboxName(testProject, spec.Repository)
		parked := parkedSandbox(t)
		addSandboxes(t, g, parked)
		if _, err := g.r.SuspendProject(g.ctx, projectPause); err != nil {
			t.Fatal(err)
		}
		g.eventually("the paused Sandboxes' pods to go", func() bool {
			return g.pod(name) == nil && g.pod(launched) == nil && g.pod(cache) == nil
		})
		var kept []k8sruntime.Object
		for _, sandbox := range []string{name, launched, cache, parked.GetName()} {
			object, err := g.dyn.Tracker().Get(sandboxGVR, testNamespace, sandbox)
			if err != nil {
				t.Fatal(err)
			}
			copied := object.(*unstructured.Unstructured).DeepCopy()
			copied.SetResourceVersion("")
			kept = append(kept, copied)
		}
		g.stop()

		restarted, _ := pauseHeldRig(t, kept, withoutController())
		if restored, err := restarted.r.RestoreProject(restarted.ctx, projectPause+1); err != nil || len(restored) != 0 {
			t.Fatalf("the restore of another pause set %v running (%v), want none of the Sandboxes this pause suspended", restored, err)
		}
		restored, err := restarted.r.RestoreProject(restarted.ctx, projectPause)
		if err != nil {
			t.Fatalf("restore after the restart: %v", err)
		}
		if want := sortedNames([]string{name, launched, cache}); !slices.Equal(sortedNames(restored), want) {
			t.Fatalf("after the restart the resume restored %v, want %v", restored, want)
		}
		if mode := restarted.sandbox(parked.GetName()).mode(); mode != modeSuspended {
			t.Fatalf("after the restart the Sandbox suspended before the pause is %s, want it suspended", mode)
		}
	})

	t.Run("the warm pool makes no pod while the pause holds", func(t *testing.T) {
		t.Parallel()
		held := &atomic.Bool{}
		held.Store(true)
		g := newWarmRig(t, 1, withOptions(func(o *Options) { o.PauseHoldsSandboxes = held.Load }))
		g.eventually("the runtime's stores to sync", g.r.synced)
		g.r.keepWarmPool(g.ctx)
		if made := madePods(g); len(made) != 0 {
			t.Fatalf("the warm pool wrote %v while the pause holds, want nothing that makes a pod", made)
		}
		held.Store(false)
		g.r.pool.refill()
		g.awaitReadyGuests(1)
	})
}
