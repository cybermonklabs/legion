package sandbox

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	k8stesting "k8s.io/client-go/testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestSuspendStopsOnlyTheRecordedRoleProcess(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	root := g.spawn(rootSpec(t))
	loc := g.spawn(workerSpec(t))
	g.clearActions()
	if err := g.r.Stop(g.ctx, loc); err != nil {
		t.Fatal(err)
	}
	name := SandboxName(workerToken)
	stops := 0
	for _, frame := range g.sent(workerToken) {
		if stop, ok := frame.(shimwire.LauncherStop); ok {
			stops++
			if stop.Generation != loc.Sandbox.Generation {
				t.Fatalf("stop of generation %d, want the recorded %d", stop.Generation, loc.Sandbox.Generation)
			}
		}
	}
	if stops != 1 {
		t.Fatalf("%d stops sent to the tester's launcher, want 1", stops)
	}
	for _, frame := range g.sent(rootToken) {
		if _, ok := frame.(shimwire.LauncherStop); ok {
			t.Fatal("the architect's launcher was sent a stop for the tester's suspension")
		}
	}
	expectSteps(t, steps(t, g.writes(), name))
	if g.sandbox(name).mode() != modeRunning || g.secret(roleSecretName(name, claim.RoleTester)) == nil {
		t.Fatal("suspend changed the issue pod or removed what a resume needs")
	}
	if obs, err := g.r.Probe(g.ctx, root); err != nil || obs.Kind != runtime.Alive {
		t.Fatalf("the architect after the tester's suspension: %s, %v", obs.Kind, err)
	}
}

func TestSuspendWithAStaleLocator(t *testing.T) {
	t.Parallel()
	name := SandboxName(workerToken)
	stopsOf := func(g *rig) int {
		n := 0
		for _, frame := range g.sent(workerToken) {
			if _, ok := frame.(shimwire.LauncherStop); ok {
				n++
			}
		}
		return n
	}
	t.Run("a newer generation of the role is left alone", func(t *testing.T) {
		g := newRig(t, nil)
		old := g.spawn(workerSpec(t))
		if err := g.r.Stop(g.ctx, old); err != nil {
			t.Fatal(err)
		}
		spec := workerSpec(t)
		spec.Generation = old.Sandbox.Generation + 1
		newer := g.spawn(spec)
		g.clearActions()
		stops := stopsOf(g)
		if err := g.r.Stop(g.ctx, old); err != nil {
			t.Fatalf("a stale locator is stopped, not an error: %v", err)
		}
		if writes := g.writes(); len(writes) > 0 || stopsOf(g) != stops {
			t.Fatalf("a stale Stop wrote %v and sent %d stops", writes, stopsOf(g)-stops)
		}
		if newer.Sandbox.PodUID != old.Sandbox.PodUID {
			t.Fatalf("the newer generation ran in pod %s, want the same issue pod %s", newer.Sandbox.PodUID, old.Sandbox.PodUID)
		}
		if obs, err := g.r.Probe(g.ctx, newer); err != nil || obs.Kind != runtime.Alive {
			t.Fatalf("the newer generation after the stale Stop: %s, %v", obs.Kind, err)
		}
	})
	t.Run("a pod the controller recreated is not the recorded process", func(t *testing.T) {
		g := newRig(t, nil)
		loc := g.spawn(workerSpec(t))
		g.recreatePod(name, loc.Sandbox.PodUID)
		g.clearActions()
		if err := g.r.Stop(g.ctx, loc); err != nil {
			t.Fatal(err)
		}
		if writes := g.writes(); len(writes) > 0 || stopsOf(g) != 0 {
			t.Fatalf("Stop of the replaced pod's process wrote %v and sent %d stops", writes, stopsOf(g))
		}
	})
	t.Run("no pod", func(t *testing.T) {
		g := newRig(t, nil)
		loc := g.spawn(workerSpec(t))
		g.setHold(true)
		if err := g.kube.Tracker().Delete(podsGVR, testNamespace, name); err != nil {
			t.Fatal(err)
		}
		g.eventually("the store to lose the pod", func() bool { return g.r.storedPod(name) == nil })
		g.clearActions()
		if err := g.r.Stop(g.ctx, loc); err != nil {
			t.Fatal(err)
		}
		if writes := g.writes(); len(writes) > 0 || stopsOf(g) != 0 {
			t.Fatalf("Stop with no pod wrote %v and sent %d stops", writes, stopsOf(g))
		}
	})
}

func TestStopRequiresProofWhenTheLauncherNoLongerReportsTheChild(t *testing.T) {
	t.Parallel()
	for name, state := range map[string]shimwire.LauncherState{
		"empty":              {},
		"other generation":   {Child: &shimwire.LauncherChild{Generation: 2, PID: 42}},
		"early exit":         {LastExit: &shimwire.LauncherExit{Generation: 1}},
		"another exit":       {LastExit: &shimwire.LauncherExit{Generation: 2, ScopeEnded: true}},
		"contradictory exit": {Child: &shimwire.LauncherChild{Generation: 1, PID: 42}, LastExit: &shimwire.LauncherExit{Generation: 1, ScopeEnded: true}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			loc := g.spawn(workerSpec(t))
			g.reportLauncher(workerToken, state)
			if kind, err := g.r.ExecutionScopeEnd(g.ctx, loc, 1); err != nil || kind != "" {
				t.Fatalf("unproved state returned %q, %v", kind, err)
			}
			if proven, err := g.r.TaskScopeEnd(g.ctx, loc, 1); proven || err != nil {
				t.Fatalf("scope ended %t, error %v, for %+v", proven, err, state)
			}
			ctx, cancel := context.WithTimeout(g.ctx, 150*time.Millisecond)
			defer cancel()
			if err := g.r.Stop(ctx, loc); err == nil {
				t.Fatal("Stop accepted a state without exact closure")
			}
			if current, ok := g.r.recorded(workerToken); !ok || current.Incarnation != loc.Incarnation {
				t.Fatal("the stop lost its unresolved scope")
			}
			g.reportLauncher(workerToken, shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: 1, ScopeEnded: true}})
			if kind, err := g.r.ExecutionScopeEnd(g.ctx, loc, 1); err != nil || kind != runtime.ScopeEnded {
				t.Fatalf("final launcher report returned %q, %v", kind, err)
			}
			if err := g.r.Stop(g.ctx, loc); err != nil {
				t.Fatalf("stop after final report: %v", err)
			}
		})
	}
}

func TestControllerReleaseCannotForgetOrDeleteASuccessor(t *testing.T) {
	t.Parallel()
	for _, replaced := range []bool{false, true} {
		t.Run(map[bool]string{true: "new pod", false: "same pod"}[replaced], func(t *testing.T) {
			t.Parallel()
			g := newRig(t, nil)
			spec := controllerSpec(t)
			old := g.spawn(spec)
			if replaced {
				g.recreatePod(old.Sandbox.Name, old.Sandbox.PodUID)
			} else if err := g.r.Stop(g.ctx, old); err != nil {
				t.Fatal(err)
			}
			next := g.spawn(nextGeneration(spec, old.Sandbox.Generation+1))
			if (next.Sandbox.PodUID != old.Sandbox.PodUID) != replaced {
				t.Fatalf("wrong successor: %s after %s", next.Incarnation, old.Incarnation)
			}
			g.clearActions()
			stops := stopsSent(g, controllerToken)
			if err := g.r.Release(g.ctx, runtime.Known{Claim: controllerToken, Locator: &old}); err == nil {
				t.Error("the stale release was accepted")
			}
			if current, ok := g.r.recorded(controllerToken); !ok || current.Incarnation != next.Incarnation {
				t.Fatalf("the stale release forgot the new generation %s", next.Incarnation)
			}
			if g.sandbox(next.Sandbox.Name) == nil || len(g.writes()) != 0 || stopsSent(g, controllerToken) != stops {
				t.Fatalf("the stale release acted on the successor: %v", g.writes())
			}
		})
	}
}

func TestATerminatingLauncherDoesNotHideLossOfItsPod(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	loc := g.spawn(workerSpec(t))
	g.reportLauncher(workerToken, shimwire.LauncherState{LastExit: &shimwire.LauncherExit{Generation: 1}})
	next := g.pod(loc.Sandbox.Name)
	next.UID = "replacement"
	g.kube.PrependReactor("get", "pods", func(k8stesting.Action) (bool, k8sruntime.Object, error) {
		return true, next, nil
	})
	if proven, err := g.r.TaskScopeEnd(g.ctx, loc, 1); err != nil || !proven {
		t.Fatalf("the API reports a successor but the old launcher still has no proof: %t, %v", proven, err)
	}
	if kind, err := g.r.ExecutionScopeEnd(g.ctx, loc, 1); err != nil || kind != runtime.ScopePodLost {
		t.Fatalf("a verified successor returned %q, %v", kind, err)
	}
	if err := g.r.Stop(g.ctx, loc); err != nil || stopsSent(g, workerToken) != 0 {
		t.Fatalf("stopping an absent pod sent a stop or failed: %v", err)
	}
}

func TestReleaseNeverDeletesTheIssueSandbox(t *testing.T) {
	t.Parallel()
	name := SandboxName(workerToken)
	for label, locate := range map[string]func(runtime.Locator) *runtime.Locator{
		"current": func(loc runtime.Locator) *runtime.Locator { return &loc },
		"stale": func(runtime.Locator) *runtime.Locator {
			stale := sandboxLocator(workerToken, "uid-pod-long-gone")
			return &stale
		},
		"no locator": func(runtime.Locator) *runtime.Locator { return nil },
	} {
		t.Run(label, func(t *testing.T) {
			g := newRig(t, nil)
			g.issueLaunchers(workerToken)
			loc := g.spawn(workerSpec(t))
			if label != "current" {
				if err := g.r.Stop(g.ctx, loc); err != nil {
					t.Fatal(err)
				}
			}
			g.clearActions()
			if err := g.r.Release(g.ctx, runtime.Known{Claim: workerToken, Locator: locate(loc)}); err != nil {
				t.Fatal(err)
			}
			if g.sandbox(name) == nil || g.pod(name) == nil || g.sandbox(name).mode() != modeRunning {
				t.Fatal("claim release changed the issue pod; only the durable issue-resource cleanup may do that")
			}
			for _, write := range g.writes() {
				if write.resource == "sandboxes" {
					t.Fatalf("claim release wrote the issue Sandbox: %+v", write)
				}
			}
			if err := g.r.Release(g.ctx, runtime.Known{Claim: workerToken}); err != nil {
				t.Fatalf("releasing an already released claim: %v", err)
			}
		})
	}
}

func TestReleaseRefusesALocatorOfAnotherClaim(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	g.spawn(workerSpec(t))
	other := g.spawn(testSpec(t, otherToken, claim.RoleReviewer, testTree))
	g.clearActions()
	if err := g.r.Release(g.ctx, runtime.Known{Claim: workerToken, Locator: &other}); err == nil || !strings.Contains(err.Error(), string(otherToken)) {
		t.Fatalf("Release = %v, want a refusal naming the locator's claim", err)
	}
	for _, token := range []claim.Token{workerToken, otherToken} {
		for _, frame := range g.sent(token) {
			if _, ok := frame.(shimwire.LauncherStop); ok {
				t.Fatalf("the refused release sent %s's launcher a stop", token)
			}
		}
	}
	if writes := g.writes(); len(writes) > 0 {
		t.Fatalf("the refused release wrote %v", writes)
	}
	if g.sandbox(SandboxName(workerToken)) == nil {
		t.Fatal("a refused release deleted the issue sandbox")
	}
}

func TestTheOrphanSweepKeepsTheSandboxesOfALiveTreeUnknownClaimsLaunched(t *testing.T) {
	t.Parallel()
	g := newRig(t, nil)
	var known []runtime.Known
	g.spawn(workerSpec(t))
	g.setHold(true)
	g.launcher(childToken)
	launching := make(chan error, 1)
	go func() {
		_, err := g.r.Spawn(g.ctx, childSpec(t))
		launching <- err
	}()
	g.eventually("the launching child issue's sandbox in the runtime's store", func() bool {
		_, ok, _ := g.r.sandboxes.GetStore().GetByKey(testNamespace + "/" + SandboxName(childToken))
		return ok
	})
	if err := g.r.ReconcileOrphans(g.ctx, known, 0); err != nil {
		t.Fatal(err)
	}
	if g.sandbox(SandboxName(workerToken)) == nil {
		t.Fatal("a sandbox launched after the claims were read was swept as an orphan")
	}
	if g.sandbox(SandboxName(childToken)) == nil {
		t.Fatal("a sandbox still launching was swept as an orphan")
	}
	g.setHold(false)
	if err := testwait.Receive(t, "the child issue's launch", launching); err != nil {
		t.Fatalf("the child issue's launch: %v", err)
	}
}

func TestALaunchBegunDuringAnOrphansDeleteWaitsForIt(t *testing.T) {
	t.Parallel()
	leftover := SandboxName(workerToken)
	var armed atomic.Bool
	got := make(chan struct{}, 1)
	launching := make(chan error, 1)
	var g *rig
	hooks := &sandboxHooks{
		beforeDelete: func(name string) {
			if name != leftover || !armed.CompareAndSwap(true, false) {
				return
			}
			go func() {
				_, err := g.r.Spawn(g.ctx, workerSpec(t))
				launching <- err
			}()
			select {
			case <-got:
			case <-time.After(time.Second):
			}
		},
		afterGet: func(name string) {
			if name == leftover {
				select {
				case got <- struct{}{}:
				default:
				}
			}
		},
	}
	g = newRig(t, []k8sruntime.Object{
		sandboxObject(t, leftover, "uid-sandbox-leftover", modeSuspended, claimLabels(claim.RoleTester)),
	}, withSandboxHooks(hooks))
	g.launcher(workerToken)
	g.store.close(testTree)
	armed.Store(true)
	if err := g.r.ReconcileOrphans(g.ctx, nil, 0); err != nil {
		t.Fatal(err)
	}
	if armed.Load() {
		t.Fatal("the sweep never deleted the leftover")
	}
	if err := testwait.Receive(t, "the launch begun during the delete", launching); err != nil {
		t.Fatalf("the launch begun during the leftover's delete: %v", err)
	}
	if s := g.sandbox(leftover); s == nil || s.UID == "uid-sandbox-leftover" {
		t.Fatalf("the claim's sandbox after its launch is %+v, want one of its own", s)
	}
}

func TestTheOrphanSweepDeletesOnlySandboxesOfClosedTreesPastTheGrace(t *testing.T) {
	t.Parallel()
	orphan := claim.Token("legion-legion-legion-9-planner")
	probe := "legion-probe-legion-1d10089a0000"
	unlabelled := "legion-legion-legion-77"
	g := newRig(t, []k8sruntime.Object{
		sandboxObject(t, SandboxName(orphan), "uid-sandbox-orphan", modeSuspended,
			map[string]string{labelProject: testProject, labelTree: "LEGION-9", labelIssue: "LEGION-9"}),
		sandboxObject(t, SandboxName(rootToken), "uid-sandbox-root", modeSuspended, claimLabels(claim.RoleArchitect)),
		sandboxObject(t, probe, "uid-sandbox-probe", modeRunning, map[string]string{labelProject: testProject, labelProbe: "image"}),
		sandboxObject(t, unlabelled, "uid-sandbox-unlabelled", modeSuspended, map[string]string{labelProject: testProject}),
	})
	g.store.close("LEGION-9")
	deletes := map[string]metav1.DeleteOptions{}
	g.dyn.PrependReactor("delete", "sandboxes", func(action k8stesting.Action) (bool, k8sruntime.Object, error) {
		delete := action.(k8stesting.DeleteAction)
		deletes[delete.GetName()] = delete.GetDeleteOptions()
		return false, nil, nil
	})
	created := g.sandbox(SandboxName(orphan)).CreationTimestamp.Time
	g.now.Store(new(created.Add(time.Minute)))
	if err := g.r.ReconcileOrphans(g.ctx, nil, 2*time.Minute); err != nil {
		t.Fatal(err)
	}
	if g.sandbox(SandboxName(orphan)) == nil {
		t.Fatal("an orphan inside the grace was deleted")
	}
	g.now.Store(new(created.Add(3 * time.Minute)))
	if err := g.r.ReconcileOrphans(g.ctx, nil, 2*time.Minute); err == nil || !strings.Contains(err.Error(), unlabelled) {
		t.Fatalf("sweep past the grace = %v, want the unlabelled Sandbox %s reported", err, unlabelled)
	}
	if g.sandbox(SandboxName(orphan)) != nil {
		t.Fatal("an orphan of a closed tree past the grace survived")
	}
	if policy := deletes[SandboxName(orphan)].PropagationPolicy; policy == nil || *policy != metav1.DeletePropagationForeground {
		t.Fatalf("the orphan's delete propagation = %v, want foreground, so its PVC is gone before its Sandbox is", policy)
	}
	if g.sandbox(SandboxName(rootToken)) == nil {
		t.Fatal("the live tree's root Sandbox, and with it the issue's volume, was deleted though no claim of it was known")
	}
	for _, kept := range []string{probe, unlabelled} {
		if g.sandbox(kept) == nil {
			t.Fatalf("Sandbox %s was swept as an orphan", kept)
		}
	}
}

func TestAnIssueSandboxReadmittedSinceItsDeleteWasDecidedStays(t *testing.T) {
	t.Parallel()
	orphan := claim.Token("legion-legion-legion-209-architect")
	name := SandboxName(orphan)
	oldTree := map[string]string{labelProject: testProject, labelTree: labelValue(testTree), labelIssue: labelValue("LEGION-209")}
	spec := testSpec(t, orphan, claim.RoleArchitect, "LEGION-209")
	spec.Tree = "LEGION-209"
	var g *rig
	var loc runtime.Locator
	store := &readmittingStore{fakeStore: newFakeStore(), tree: testTree}
	store.readmit = func() { loc = g.spawn(spec) }
	g = newRig(t, []k8sruntime.Object{sandboxObject(t, name, "uid-sandbox-old-tree", modeSuspended, oldTree)},
		withOptions(func(o *Options) { o.Store = store }))
	g.dyn.PrependReactor("delete", "sandboxes", fenceSandboxDeletes(g))
	store.close(testTree)
	if err := g.r.ReconcileOrphans(g.ctx, nil, 0); err != nil {
		t.Fatal(err)
	}
	if !store.readmitted.Load() {
		t.Fatal("the sweep never read the old tree's lifecycle, so the re-admission never ran between its decision and its delete")
	}
	kept := func(when string) {
		t.Helper()
		s := g.sandbox(name)
		if s == nil || s.UID != "uid-sandbox-old-tree" || s.Labels[labelTree] != labelValue("LEGION-209") || s.mode() != modeRunning {
			t.Fatalf("the re-admitted issue's Sandbox %s = %+v; want the relabelled Sandbox uid-sandbox-old-tree kept Running under tree LEGION-209", when, s)
		}
		if pod := g.pod(name); pod == nil || string(pod.UID) != loc.Sandbox.PodUID {
			t.Fatalf("the re-admitted issue's pod %s = %+v; want the launch's pod %s still running", when, pod, loc.Sandbox.PodUID)
		}
	}
	kept("after the sweep that decided on the old tree's Sandbox")
	g.eventually("the runtime's store to hold the Sandbox relabelled", func() bool {
		s, _ := g.r.storedSandbox(name)
		return s != nil && s.Labels[labelTree] == labelValue("LEGION-209")
	})
	if err := g.r.ReconcileOrphans(g.ctx, nil, 0); err != nil {
		t.Fatal(err)
	}
	kept("after the next sweep")
}

type readmittingStore struct {
	*fakeStore
	tree       string
	once       sync.Once
	readmit    func()
	readmitted atomic.Bool
}

func (s *readmittingStore) TreeLive(ctx context.Context, project, tree string) (bool, error) {
	if tree == s.tree {
		s.once.Do(func() {
			s.readmit()
			s.readmitted.Store(true)
		})
	}
	return s.fakeStore.TreeLive(ctx, project, tree)
}
