package sandbox

import (
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const runningTurn = "a turn runs in it"

func (g *rig) readyCache(r *Runtime, repo ghrepo.Repository) {
	g.t.Helper()
	if err := r.EnsureRepositoryCache(g.ctx, repo); err != nil {
		g.t.Fatalf("make the repository cache of %s: %v", repo, err)
	}
	cacheStored(g, repo)
	g.editPod(CacheSandboxName(testProject, repo), "the informer reports the cache pod ready", readyCacheSince(*g.now.Load()))
	g.eventually("the informer reports the cache ready", func() bool {
		status, found := r.RepositoryCache(repo)
		return found && status.Ready
	})
}

type podHolder struct {
	mu    sync.Mutex
	freed bool
	asked int
}

func (h *podHolder) hold(o *Options) {
	o.StartTakesPod = func(claim.Token, string) runtime.PodTaking {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.asked++
		if h.freed {
			return runtime.PodTaking{}
		}
		return runtime.PodTaking{Held: runningTurn}
	}
}

func (h *podHolder) free() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.freed = true
}

func (h *podHolder) times() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.asked
}

func launchInto(g *rig, r *Runtime, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if spec.ResumeSessionFile != "" {
		if prev.Claim != spec.Claim {
			prev = nil
		}
		return r.Resume(g.ctx, prev, spec)
	}
	return r.Spawn(g.ctx, spec)
}

func (h *podHolder) wantReplacedOnceFree(t *testing.T, g *rig, r *Runtime, loc runtime.Locator, spec runtime.SpawnSpec, faults ...string) runtime.Locator {
	t.Helper()
	g.readyCache(r, spec.Repository)
	g.launcher(spec.Claim)
	before := len(startsSent(g, spec.Claim, 0))
	g.clearActions()
	_, err := launchInto(g, r, &loc, spec)
	var wait *runtime.AwaitingPodRound
	if !errors.As(err, &wait) || !errors.Is(err, runtime.ErrAwaitingPodRound) || wait.Pod.Claim != spec.Claim ||
		wait.Pod.Sandbox == nil || wait.Pod.Sandbox.PodUID != loc.Sandbox.PodUID || wait.Pod.Sandbox.Generation != spec.Generation {
		t.Fatalf("the launch beside a running turn = %v, want a wait that names the pod %s", err, loc.Sandbox.PodUID)
	}
	for _, want := range append(faults, runningTurn) {
		if !strings.Contains(wait.Reason, want) {
			t.Errorf("the wait %q does not say %q", wait.Reason, want)
		}
	}

	if writes := g.writes(); len(writes) > 0 {
		t.Errorf("the waiting launch wrote %+v, want nothing of the pod touched", writes)
	}
	if after := len(startsSent(g, spec.Claim, 0)); after != before {
		t.Errorf("the pod's launcher was sent %d starts by the waiting launch, want none", after-before)
	}
	if pod := g.pod(loc.Sandbox.Name); pod == nil || string(pod.UID) != loc.Sandbox.PodUID {
		t.Fatalf("the pod beside the waiting launch is %v, want %s still running", pod, loc.Sandbox.PodUID)
	}

	h.free()
	next, err := launchInto(g, r, &loc, spec)
	if err != nil || next.Sandbox == nil || next.Sandbox.PodUID == loc.Sandbox.PodUID {
		t.Fatalf("the launch once the turn ended = %+v, %v; want it in a new pod", next, err)
	}
	asked, first := h.times(), next.Sandbox.PodUID
	for range 3 {
		spec.Generation++
		spec.BootToken += "-again"
		again, err := launchInto(g, r, &next, spec)
		if err != nil || again.Sandbox == nil || again.Sandbox.PodUID != first {
			t.Fatalf("launch %d into the new pod %s = %+v, %v; want that pod kept", spec.Generation, first, again, err)
		}
		next = again
	}
	if h.times() != asked {
		t.Errorf("the launches into the new pod asked %d times to replace it, want none: it cures the fault", h.times()-asked)
	}
	return next
}

func TestAStartIntoAPodThatClonedAnotherRepositoryReplacesIt(t *testing.T) {
	t.Parallel()
	holder := &podHolder{}
	g := newRig(t, nil, withOptions(holder.hold))
	spec := workerSpec(t)
	loc := g.spawn(spec)
	moved := ghrepo.MustParse("sjawhar/moved-elsewhere")
	from := spec.Repository.String()
	spec.Repository, spec.Generation, spec.BootToken, spec.ResumeSessionFile = moved, 2, "boot-tester-g2", resumeSession
	next := holder.wantReplacedOnceFree(t, g, g.r, loc, spec, "its workspace is a clone of "+from, "is now "+moved.String())
	if repo, named := fetchRepository(g.pod(next.Sandbox.Name)); !named || repo != moved {
		t.Errorf("the new pod clones %s (%t), want %s", repo, named, moved)
	}
}

func TestAStartKeepsAPodBelowTheContractFloorThatItCanRunIn(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	r2 := restartedOver(t, g, loc, func(o *Options) {
		o.Contracts = Contracts{Daemon: 240, Floor: 230, FirstFloor: 219}
		o.StartTakesPod = func(claim.Token, string) runtime.PodTaking {
			t.Error("the start asked to replace a pod that it can run in")
			return runtime.PodTaking{}
		}
	})
	holdContract(t, g, r2, loc.Sandbox.Name, "225")
	if next := resumeTester(t, g, r2, loc); next.Sandbox.PodUID != loc.Sandbox.PodUID {
		t.Fatalf("the start replaced the pod %s, which is below the floor and runs its role", loc.Sandbox.PodUID)
	}
}

func TestAStartReplacesNoPodWhileTheRolesOfTheNewOneCannotBeRead(t *testing.T) {
	t.Parallel()
	down := errors.New("the store is down")
	g := planRig(t, withOptions(brokered))
	loc := podBuiltBeforeCoder(t, g)
	planFails := func(err error) {
		g.store.mu.Lock()
		defer g.store.mu.Unlock()
		g.store.planErr = err
	}
	planFails(down)
	g.launcher(coderToken)
	g.clearActions()
	_, err := g.r.Spawn(g.ctx, coderSpec(t))
	if !errors.Is(err, runtime.ErrAwaitingPodRound) || !strings.Contains(err.Error(), down.Error()) {
		t.Fatalf("the launch while the plan cannot be read = %v, want a wait that names the failed read", err)
	}
	if pod := g.pod(loc.Sandbox.Name); pod == nil || string(pod.UID) != loc.Sandbox.PodUID || len(g.writes()) != 0 {
		t.Fatalf("the launch while the plan cannot be read left the pod %v and wrote %+v, want the pod kept", pod, g.writes())
	}

	planFails(nil)
	next, err := g.r.Spawn(g.ctx, coderSpec(t))
	if err != nil || next.Sandbox.PodUID == loc.Sandbox.PodUID {
		t.Fatalf("the launch once the plan can be read = %+v, %v; want it in a new pod", next, err)
	}
}

func TestTheNewPodOfAStartHoldsEveryRoleOfThePlan(t *testing.T) {
	t.Parallel()
	const critic = claim.Token("legion-legion-legion-208-critic")
	g := newRig(t, nil, withProjectTokensOf(refusingOwnerTokens{refuse: new(atomic.Bool)},
		plannedApps(plan.PlanRole{Name: "coder", Type: "implementation"}, plan.PlanRole{Name: "critic", Type: "review"})), withOptions(brokered))
	loc := podBuiltBeforeCoder(t, g)
	g.store.plan(testTree, map[claim.Agent]claim.Role{"coder": "coder", "critic": "critic"})
	first := g.spawn(coderSpec(t))
	if first.Sandbox.PodUID == loc.Sandbox.PodUID {
		t.Fatalf("coder was launched into the pod %s, which was built without it", loc.Sandbox.PodUID)
	}
	spec := testSpec(t, critic, "critic", testTree)
	spec.PlanRole = true
	if second := g.spawn(spec); second.Sandbox.PodUID != first.Sandbox.PodUID {
		t.Errorf("critic's start replaced the pod %s that coder's start had made, want one replacement for both", first.Sandbox.PodUID)
	}
}

func TestAStartThatReplacesItsPodSaysWhyBeforeThePodGoesAndReadsNoWorkspace(t *testing.T) {
	t.Parallel()
	var took tookLaunches
	logs := &lockedLog{}
	ends := []string{"implementer " + string(deploymentImplementer)}
	g := planRig(t, withWorkspaceRead(oneCommitRead), withOptions(brokered), withOptions(func(o *Options) {
		o.Log = slog.New(slog.NewTextHandler(logs, nil))
		o.LaunchTook = took.record
		o.StartTakesPod = func(claim.Token, string) runtime.PodTaking { return runtime.PodTaking{Ends: ends} }
	}))
	loc := podBuiltBeforeCoder(t, g)
	g.clearActions()
	var said atomic.Bool
	g.dyn.PrependReactor("patch", "sandboxes", func(a k8stesting.Action) (bool, k8sruntime.Object, error) {
		if modePatched(t, string(a.(k8stesting.PatchAction).GetPatch()), modeSuspended) {
			said.Store(strings.Contains(logs.String(), "this start replaces the issue's pod"))
		}
		return false, nil, nil
	})
	g.spawn(coderSpec(t))
	if !said.Load() {
		t.Errorf("the pod was suspended before the log said why:\n%s", logs.String())
	}
	for _, want := range []string{"issue=" + testTree, "uid=" + loc.Sandbox.PodUID, "role=coder", "it was built without coder", ends[0]} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("the log of the replacement does not say %q:\n%s", want, logs.String())
		}
	}
	if handed := took.all(); len(handed) != 0 {
		t.Errorf("the replacement handed the daemon %+v to tell, want its log line alone", handed)
	}
	noReadSent(t, g, deploymentImplementer, coderToken, workerToken)
}

func TestAStartMakesTheRepositoryCacheReadyBeforeItTakesThePod(t *testing.T) {
	t.Parallel()
	g := planRig(t, withOptions(brokered))
	loc := podBuiltBeforeCoder(t, g)
	spec := coderSpec(t)
	cache := CacheSandboxName(testProject, spec.Repository)
	if err := errors.Join(g.dyn.Tracker().Delete(sandboxGVR, testNamespace, cache), g.kube.Tracker().Delete(podsGVR, testNamespace, cache)); err != nil {
		t.Fatal(err)
	}
	g.eventually("the informer to lose the cache", func() bool {
		_, found := g.r.RepositoryCache(spec.Repository)
		return !found
	})
	g.launcher(coderToken)
	_, err := g.r.Spawn(g.ctx, spec)
	if !errors.Is(err, runtime.ErrAwaitingPodRound) || !strings.Contains(err.Error(), "the repository cache of "+spec.Repository.String()) {
		t.Fatalf("the launch with no repository cache = %v, want a wait that names it", err)
	}
	if pod := g.pod(loc.Sandbox.Name); pod == nil || string(pod.UID) != loc.Sandbox.PodUID {
		t.Fatalf("the launch with no repository cache left the pod %v, want %s kept", pod, loc.Sandbox.PodUID)
	}
	if g.sandbox(cache) == nil {
		t.Fatal("the waiting launch did not make the repository cache again")
	}
	g.readyCache(g.r, spec.Repository)
	next, err := g.r.Spawn(g.ctx, spec)
	if err != nil || next.Sandbox.PodUID == loc.Sandbox.PodUID {
		t.Fatalf("the launch once the cache is ready = %+v, %v; want it in a new pod", next, err)
	}
}
