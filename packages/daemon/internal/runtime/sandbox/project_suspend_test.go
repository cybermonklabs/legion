package sandbox

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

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

// runningWrites are the Sandboxes the rig's recorded patches set Running.
func runningWrites(t *testing.T, g *rig) []string {
	t.Helper()
	var running []string
	for _, w := range g.writes() {
		if w.verb == "patch" && w.resource == "sandboxes" && modePatched(t, w.patch, modeRunning) {
			running = append(running, w.name)
		}
	}
	return running
}

func awaitClosed(t *testing.T, what string, c <-chan struct{}) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(time.Minute):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func TestAPauseHoldsEachPodStartAcrossItsInventoryAndItsResumeRestoresAllOrNone(t *testing.T) {
	t.Parallel()

	// In the two subtests below the hold reads true but for the reads each stages, so no warm-pool
	// pass makes a pod until the test asks the runtime's one warm-pool loop for a pass (refill); a
	// pass of the test's own would overlap it. A staged read waits in the hold itself, not in a
	// reactor of the fake client, which holds its lock for each call and so would hold the pause's
	// list as well.
	t.Run("a warm-pool pass under way when the pause takes its inventory starts no pod after it", func(t *testing.T) {
		t.Parallel()
		held, staged, created := &atomic.Bool{}, &atomic.Bool{}, &atomic.Bool{}
		held.Store(true)
		reading, letGo, readAgain, ran := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
		var again, running sync.Once
		holds := func() bool {
			if staged.CompareAndSwap(true, false) {
				// The pass read no hold, and goes on only once the pause has taken its inventory.
				close(reading)
				<-letGo
				return false
			}
			if created.Load() {
				again.Do(func() { close(readAgain) })
			}
			return held.Load()
		}
		g := newWarmRig(t, 1, withOptions(func(o *Options) { o.PauseHoldsSandboxes = holds }))
		g.dyn.PrependReactor("create", "sandboxes", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
			created.Store(true)
			return false, nil, nil
		})
		g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
			if modePatchedBody(string(a.(k8stesting.PatchAction).GetPatch()), modeRunning) {
				running.Do(func() { close(ran) })
			}
			return false, nil, nil
		})
		g.eventually("the runtime's stores to sync", g.r.synced)
		staged.Store(true)
		g.r.pool.refill()
		awaitClosed(t, "the pass to read the hold", reading)

		if _, err := g.r.SuspendProject(g.ctx, projectPause); err != nil {
			t.Fatalf("suspend the project: %v", err)
		}
		close(letGo)
		select {
		case <-readAgain:
		case <-ran:
			t.Fatalf("after the pause took its inventory the pass set %v Running, want no pod started", runningWrites(t, g))
		case <-time.After(time.Minute):
			t.Fatal("timed out waiting for the pass to make its warm Sandbox and start it or read the hold")
		}
		if running := runningWrites(t, g); len(running) != 0 {
			t.Fatalf("after the pause took its inventory the pass set %v Running, want no pod started", running)
		}
	})

	t.Run("a warm pod whose start was under way at the inventory is suspended with the others", func(t *testing.T) {
		t.Parallel()
		held, staged, created := &atomic.Bool{}, &atomic.Bool{}, &atomic.Bool{}
		held.Store(true)
		starting, letGo, ranUnread := make(chan struct{}), make(chan struct{}), make(chan struct{})
		var running sync.Once
		holds := func() bool {
			if !staged.Load() {
				return held.Load()
			}
			if !created.Load() {
				return false // the pass's read before the pause
			}
			if staged.CompareAndSwap(true, false) {
				// The warm pod's start read no hold, and its write waits until the pause has begun.
				close(starting)
				<-letGo
				return false
			}
			return held.Load()
		}
		g := newWarmRig(t, 1, withOptions(func(o *Options) { o.PauseHoldsSandboxes = holds }))
		var guest atomic.Value
		g.dyn.PrependReactor("create", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
			if object, ok := a.(k8stesting.CreateAction).GetObject().(*unstructured.Unstructured); ok {
				guest.Store(object.GetName())
			}
			created.Store(true)
			return false, nil, nil
		})
		g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
			if staged.Load() && modePatchedBody(string(a.(k8stesting.PatchAction).GetPatch()), modeRunning) {
				running.Do(func() { close(ranUnread) })
			}
			return false, nil, nil
		})
		g.eventually("the runtime's stores to sync", g.r.synced)
		staged.Store(true)
		g.r.pool.refill()
		select {
		case <-starting:
		case <-ranUnread:
			t.Fatalf("the pass set %v Running and never read the pause's hold after it made the warm Sandbox, want the start to read it", runningWrites(t, g))
		case <-time.After(time.Minute):
			t.Fatal("timed out waiting for the warm pod's start")
		}
		name, _ := guest.Load().(string)

		type answer struct {
			suspended []string
			err       error
		}
		answered := make(chan answer, 1)
		go func() {
			suspended, err := g.r.SuspendProject(g.ctx, projectPause)
			answered <- answer{suspended, err}
		}()
		// The start is let go once the inventory answers, or after a while if the inventory waits for it.
		var got answer
		early := false
		select {
		case got = <-answered:
			early = true
		case <-time.After(2 * time.Second):
		}
		close(letGo)
		if !early {
			got = <-answered
		}
		if got.err != nil {
			t.Fatalf("suspend the project: %v", got.err)
		}
		if !slices.Contains(got.suspended, name) {
			t.Fatalf("the pause suspended %v, want the warm pod %s whose start was under way", got.suspended, name)
		}
		s := g.sandbox(name)
		if s.mode() != modeSuspended || s.Annotations[suspendedByPauseAnnotation] != strconv.FormatInt(projectPause, 10) {
			t.Fatalf("after the pause the warm pod %s is %s marked %q, want it suspended by pause %d",
				name, s.mode(), s.Annotations[suspendedByPauseAnnotation], projectPause)
		}
	})

	t.Run("a resume whose patch fails sets Running none of the Sandboxes the pause suspended, and keeps its record", func(t *testing.T) {
		t.Parallel()
		g, _ := pauseHeldRig(t, nil)
		spec := workerSpec(t)
		loc := g.spawn(spec)
		if err := g.r.EnsureRepositoryCache(g.ctx, cacheRepo); err != nil {
			t.Fatal(err)
		}
		project := []string{loc.Sandbox.Name, CacheSandboxName(testProject, spec.Repository), CacheSandboxName(testProject, cacheRepo)}
		if _, err := g.r.SuspendProject(g.ctx, projectPause); err != nil {
			t.Fatal(err)
		}
		podsGone := func() bool { return !slices.ContainsFunc(project, func(s string) bool { return g.pod(s) != nil }) }
		g.eventually("the paused Sandboxes' pods to go", podsGone)

		refused := errors.New("the API server refused the patch")
		var restores atomic.Int32
		var refusedName atomic.Value
		var refusing atomic.Bool
		refusing.Store(true)
		g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
			patch := a.(k8stesting.PatchAction)
			if !refusing.Load() || !modePatchedBody(string(patch.GetPatch()), modeRunning) || restores.Add(1) != 2 {
				return false, nil, nil
			}
			refusedName.Store(patch.GetName())
			return true, nil, refused
		})
		restored, err := g.r.RestoreProject(g.ctx, projectPause)
		second, _ := refusedName.Load().(string)
		if !errors.Is(err, refused) || second == "" || !strings.Contains(err.Error(), second) {
			t.Fatalf("the restore whose second patch was refused = %v, want the refusal naming %q", err, second)
		}
		if len(restored) != 0 {
			t.Fatalf("the failed restore answered %v set Running, want none", restored)
		}
		mark := strconv.FormatInt(projectPause, 10)
		for _, still := range project {
			s := g.sandbox(still)
			if s.mode() != modeSuspended || s.Annotations[suspendedByPauseAnnotation] != mark {
				t.Fatalf("after the failed restore the Sandbox %s is %s marked %q, want it suspended by pause %d", still, s.mode(),
					s.Annotations[suspendedByPauseAnnotation], projectPause)
			}
		}
		g.eventually("every pod of the paused Sandboxes to be gone after the failed restore", podsGone)

		refusing.Store(false)
		restored, err = g.r.RestoreProject(g.ctx, projectPause)
		if err != nil {
			t.Fatalf("the restore after the refusal ended: %v", err)
		}
		if want := sortedNames(project); !slices.Equal(sortedNames(restored), want) {
			t.Fatalf("the retried restore set %v Running, want %v", restored, want)
		}
	})
}
